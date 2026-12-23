// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
)

func TestBeta5FreshBootstrapRecoveryClassification(t *testing.T) {
	w := types.EmptyZoneWorkObject()
	w.SetNumber(big.NewInt(100), common.ZONE_CTX)
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"depth", frontierRecoveryRequired(w, errFrontierDepth), true},
		{"witness", frontierRecoveryRequired(w, errFrontierWitnessUnavailable), true},
		{"dispatch", frontierRecoveryRequired(w, errRecoveryDispatchLimit), true},
		{"joined_conflict", frontierRecoveryRequired(w, errors.Join(errFrontierDepth, errFrontierEvidenceConflict)), false},
		{"floor", frontierRecoveryRequired(w, errFrontierFloor), false},
		{"capacity", frontierRecoveryRequired(w, errFrontierCapacity), false},
		{"representation", frontierRecoveryRequired(w, errFrontierRepresentation), false},
		{"conflict", frontierRecoveryRequired(w, errFrontierEvidenceConflict), false},
		{"unclassified_review", frontierRecoveryRequired(w, errors.New("invalid stock coincidence")), false},
		{"plain_depth", errFrontierDepth, false},
		{"ordinary_error", errors.New("checkpoint failed"), false},
		{"nil", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := freshBootstrapRecoverable(tc.err); got != tc.want {
				t.Fatalf("freshBootstrapRecoverable(%v) = %t, want %t", tc.err, got, tc.want)
			}
		})
	}
	if !freshBootstrapIntegrityFailure(frontierRecoveryRequired(w, errors.New("invalid stock coincidence"))) {
		t.Fatal("unclassified reviewed-frontier failure was not retained for review")
	}
	if freshBootstrapIntegrityFailure(frontierRecoveryRequired(w, errFrontierDepth)) {
		t.Fatal("recoverable depth exhaustion was misclassified as an integrity failure")
	}
}

func beta5FreshCandidate(t *testing.T, s beta3Stock, p *publicPeers, floor uint64) *freshFrontier {
	t.Helper()
	discoveries := 0
	discover := func(context.Context) error {
		discoveries++
		return nil
	}
	automatic := func(ctx context.Context, _ *publicPeers, _ *core.PublicMiningWindow, f *publicFrontier, gotFloor uint64) (*types.WorkObject, error) {
		if gotFloor != floor {
			t.Fatalf("automatic bootstrap floor=%d, want %d", gotFloor, floor)
		}
		if err := f.bootstrap(ctx, s.chain[beta3Knot], s.fetch); err != nil {
			return nil, err
		}
		return s.chain[beta3Knot], nil
	}
	now := func() time.Time { return time.Unix(int64(s.chain[beta3Knot].Time()), 0) }
	candidate, err := freshPublicFrontierWith(context.Background(), p, floor, discover, automatic, now)
	if err != nil {
		t.Fatal(err)
	}
	if discoveries != 1 || candidate == nil || candidate.window.Head().Hash() != s.chain[beta3Knot].Hash() {
		t.Fatalf("fresh candidate was not independently verified: discoveries=%d candidate=%v", discoveries, candidate != nil)
	}
	return candidate
}

func TestBeta5FreshPublicFrontierVerification(t *testing.T) {
	s := readBeta3Stock(t)
	_, p, _ := beta3MockPeers(t, 0)
	candidate := beta5FreshCandidate(t, s, p, beta3Knot-1)
	defer candidate.close()
	if candidate.frontier.selector == nil || candidate.frontier.get(common.ZONE_CTX, s.chain[beta3Knot].Hash()) == nil {
		t.Fatal("fresh frontier did not contain the independently verified anchor")
	}
}

func beta5RuntimeForTest(t *testing.T, s beta3Stock, dir string) (*frontierRuntime, *core.PublicMiningWindow) {
	t.Helper()
	window := core.NewPublicMiningWindow()
	frontier := newPublicFrontier(window)
	if err := frontier.bootstrap(context.Background(), s.chain[beta3Knot], s.fetch); err != nil {
		t.Fatal(err)
	}
	if err := frontier.selectWindow(window); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(int64(window.Head().Time()), 0)
	backend := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{},
		templates: map[types.PowID]*types.AuxTemplate{types.SHA_BCH: nil}, ready: true}
	runtime := &frontierRuntime{backend: backend, window: window, frontier: frontier, anchor: window.Head().Hash(),
		height: window.Head().NumberU64(common.ZONE_CTX), floor: frontier.floor, checkpointDir: dir}
	t.Cleanup(runtime.close)
	return runtime, window
}

func TestBeta5FreshRecoveryInstallsOnlyVerifiedCheckpoint(t *testing.T) {
	s := readBeta3Stock(t)
	dir := t.TempDir()
	if err := recordReviewRequired(dir); err != nil {
		t.Fatal(err)
	}
	runtime, previous := beta5RuntimeForTest(t, s, dir)
	_, p, _ := beta3MockPeers(t, 0)
	candidate := beta5FreshCandidate(t, s, p, runtime.frontier.floor)
	freshWindow := candidate.window
	var gotFloor uint64
	runtime.fresh = func(_ context.Context, _ *publicPeers, floor uint64) (*freshFrontier, error) {
		gotFloor = floor
		return candidate, nil
	}
	cause := frontierRecoveryRequired(previous.Head(), errFrontierDepth)
	if err := runtime.recoverFresh(context.Background(), cause); err != nil {
		t.Fatal(err)
	}
	if gotFloor != runtime.frontier.floor || runtime.window != freshWindow {
		t.Fatal("fresh recovery did not retain the verified recovery floor")
	}
	if runtime.backend.window != runtime.window || runtime.backend.ready || runtime.backend.localSettled ||
		len(runtime.backend.templates) != 0 || frontierPhase(runtime.backend.frontierPhase.Load()) != frontierFreshBootstrap {
		t.Fatal("fresh installation did not replace state under the mining fence and invalidate templates")
	}
	if candidate.window != nil || candidate.frontier != nil || candidate.knot != nil {
		t.Fatal("installed candidate retained duplicate ownership")
	}
	if err := checkAutomaticRecovery(dir); err == nil {
		t.Fatal("fresh recovery deleted the review-required marker")
	}
	if err := runtime.backend.issuedJobGuard(previous.Head().Hash(), previous.Head().NumberU64(common.ZONE_CTX),
		runtime.backend.now(), false)(func() error { return nil }); err == nil {
		t.Fatal("old issued work became eligible during fresh bootstrap")
	}
	raw, err := os.ReadFile(filepath.Join(dir, checkpointFile))
	if err != nil {
		t.Fatal(err)
	}
	var checkpoint struct {
		Heads [3]common.Hash `json:"selected_frontier"`
	}
	if err := json.Unmarshal(raw, &checkpoint); err != nil || checkpoint.Heads[2] != runtime.window.Head().Hash() {
		t.Fatalf("fresh checkpoint does not match installed frontier: %v", err)
	}
}

func TestBeta5FreshCheckpointFailurePreservesActiveFrontier(t *testing.T) {
	s := readBeta3Stock(t)
	dir := t.TempDir()
	if err := recordReviewRequired(dir); err != nil {
		t.Fatal(err)
	}
	runtime, previous := beta5RuntimeForTest(t, s, filepath.Join(dir, "missing-checkpoint-owner"))
	_, p, _ := beta3MockPeers(t, 0)
	candidate := beta5FreshCandidate(t, s, p, runtime.frontier.floor)
	runtime.fresh = func(context.Context, *publicPeers, uint64) (*freshFrontier, error) { return candidate, nil }
	err := runtime.recoverFresh(context.Background(), frontierRecoveryRequired(previous.Head(), errFrontierWitnessUnavailable))
	if err == nil || !strings.Contains(err.Error(), "persist fresh verified checkpoint before installation") {
		t.Fatalf("checkpoint failure was not returned: %v", err)
	}
	if runtime.window != previous || runtime.backend.window != previous || runtime.window.Head().Hash() != previous.Head().Hash() {
		t.Fatal("checkpoint failure replaced the active frontier")
	}
	if candidate.window != nil || candidate.frontier != nil || candidate.knot != nil {
		t.Fatal("failed candidate was not closed")
	}
	if runtime.backend.ready || runtime.backend.localSettled {
		t.Fatal("checkpoint failure removed the mining fence")
	}
	if err := checkAutomaticRecovery(dir); err == nil {
		t.Fatal("checkpoint failure removed the review-required marker")
	}
}

func TestBeta5RuntimeFollowResumesAfterFreshRecovery(t *testing.T) {
	s := readBeta3Stock(t)
	dir := t.TempDir()
	if err := recordReviewRequired(dir); err != nil {
		t.Fatal(err)
	}
	runtime, previous := beta5RuntimeForTest(t, s, dir)
	n, p, ids := beta3MockPeers(t, 1)
	beta3Connect(t, n, p, ids[0])
	runtime.public = p
	p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
		return s.reply(ctx, h, id, loc, query, kind)
	}
	candidate := beta5FreshCandidate(t, s, p, runtime.frontier.floor)
	freshWindow := candidate.window
	freshCalls, follow, step := 0, 0, 0
	runtime.fresh = func(_ context.Context, _ *publicPeers, floor uint64) (*freshFrontier, error) {
		freshCalls++
		if floor != runtime.frontier.floor {
			t.Fatalf("fresh floor=%d, want %d", floor, runtime.frontier.floor)
		}
		follow, step = 1, 0
		return candidate, nil
	}
	const initial = beta3Knot + 1
	target := s.chain[initial+82]
	now := time.Unix(int64(s.chain[initial].Time()), 0)
	runtime.backend.now = func() time.Time { return now }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	next := func(context.Context) (*pubsub.Message, error) {
		step++
		if follow == 1 {
			switch step {
			case 1:
				now = time.Unix(int64(s.chain[initial].Time()), 0)
				return beta3Announcement(t, s.chain[initial]), nil
			default:
				cancel()
				return nil, context.Canceled
			}
		}
		switch step {
		case 1:
			return beta3Announcement(t, s.chain[initial]), nil
		case 2:
			now = time.Unix(int64(target.Time()), 0)
			if due := time.Unix(int64(s.chain[initial].Time()), 0).Add(4 * time.Second); now.Before(due) {
				now = due
			}
			return beta3Announcement(t, target), nil
		case 3, 4, 5, 6:
			now = now.Add(4 * time.Second)
			return nil, nil
		default:
			t.Fatal("deep recovery did not terminate within the archived fixture")
			return nil, nil
		}
	}
	stratumStarted := false
	startStratum := func() error {
		stratumStarted = true
		return nil
	}
	if err := runtime.follow(ctx, true, startStratum, next); err != nil {
		t.Fatal(err)
	}
	if freshCalls != 1 || !stratumStarted || runtime.window != freshWindow || runtime.backend.window != freshWindow ||
		runtime.backend.window.Head().Hash() != s.chain[initial].Hash() || !runtime.backend.ready {
		t.Fatalf("fresh runtime did not resume: fresh=%d started=%t height=%d ready=%t",
			freshCalls, stratumStarted, runtime.backend.window.Head().NumberU64(common.ZONE_CTX), runtime.backend.ready)
	}
	if previous == runtime.window {
		t.Fatal("runtime followed the exhausted window after fresh recovery")
	}
	if err := checkAutomaticRecovery(dir); err == nil {
		t.Fatal("successful fresh recovery cleared the durable review boundary before clean shutdown")
	}
}
