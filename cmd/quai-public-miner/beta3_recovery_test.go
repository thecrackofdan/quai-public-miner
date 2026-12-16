package main

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/cmd/utils"
	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/dominant-strategies/go-quai/internal/stockpilot"
	"github.com/dominant-strategies/go-quai/p2p/protocol"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	pubsubpb "github.com/libp2p/go-libp2p-pubsub/pb"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	mocknet "github.com/libp2p/go-libp2p/p2p/net/mock"
	"google.golang.org/protobuf/proto"
)

const beta3Knot = uint64(11479105)

type beta3Stock struct {
	objects [3]map[common.Hash]*types.WorkObject
	chain   map[uint64]*types.WorkObject
}

func readBeta3Stock(t *testing.T) beta3Stock {
	t.Helper()
	f, err := os.Open("testdata/beta3-stock-checkpoint.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	reader, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	raw, err := io.ReadAll(io.LimitReader(reader, 8<<20))
	if err != nil {
		t.Fatal(err)
	}
	const checksum = "03fca5bdde5b8af3203f861b5a9763fc840c937911aa8fe1e2ca16fcf19becdf"
	if got := fmt.Sprintf("%x", sha256.Sum256(raw)); got != checksum {
		t.Fatalf("stock archive checksum %s, want %s", got, checksum)
	}
	var checkpoint struct {
		Genesis common.Hash               `json:"genesis"`
		Heads   [3]common.Hash            `json:"selected_frontier"`
		Views   []checkpointContextObject `json:"retained_context_views"`
	}
	if err := json.Unmarshal(raw, &checkpoint); err != nil {
		t.Fatal(err)
	}
	if checkpoint.Genesis != genesis || len(checkpoint.Views) != 256 {
		t.Fatal("unexpected checkpoint identity or view count")
	}
	stock := beta3Stock{chain: make(map[uint64]*types.WorkObject)}
	for axis := range stock.objects {
		stock.objects[axis] = make(map[common.Hash]*types.WorkObject)
	}
	for _, entry := range checkpoint.Views {
		if entry.Context < 0 || entry.Context > common.ZONE_CTX {
			t.Fatalf("invalid context %d", entry.Context)
		}
		var message types.ProtoWorkObjectBlockView
		if err := proto.Unmarshal(entry.Body, &message); err != nil {
			t.Fatal(err)
		}
		var view types.WorkObjectBlockView
		if err := view.ProtoDecode(&message, zone[:entry.Context]); err != nil {
			t.Fatal(err)
		}
		w := view.WorkObject
		if w.WorkObjectHeader().HeaderHash() != w.Header().Hash() {
			t.Fatalf("invalid header binding for %s", w.Hash())
		}
		stock.objects[entry.Context][w.Hash()] = w
	}
	for w := stock.objects[2][checkpoint.Heads[2]]; w != nil; w = stock.objects[2][w.ParentHash(2)] {
		stock.chain[w.NumberU64(2)] = w
	}
	for h := beta3Knot; h <= beta3Knot+83; h++ {
		if stock.chain[h] == nil {
			t.Fatalf("selected stock chain missing height %d", h)
		}
	}
	return stock
}

func (s beta3Stock) fetch(_ context.Context, axis int, hash common.Hash, height uint64) (*types.WorkObject, error) {
	w := s.objects[axis][hash]
	if w == nil || w.NumberU64(axis) != height {
		return nil, fmt.Errorf("archive missing context %d height %d hash %s", axis, height, hash)
	}
	return w, nil
}

func (s beta3Stock) frontier(t *testing.T) (*publicFrontier, *core.PublicMiningWindow) {
	t.Helper()
	window := core.NewPublicMiningWindow()
	t.Cleanup(func() { _ = window.Close() })
	f := newPublicFrontier(window)
	t.Cleanup(f.verify.Close)
	if err := f.bootstrap(context.Background(), s.chain[beta3Knot], s.fetch); err != nil {
		t.Fatal(err)
	}
	if err := f.selectWindow(window); err != nil {
		t.Fatal(err)
	}
	return f, window
}

func beta3Announcement(t *testing.T, w *types.WorkObject) *pubsub.Message {
	t.Helper()
	view, err := w.ConvertToBlockView().ProtoEncode()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := proto.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	return &pubsub.Message{Message: &pubsubpb.Message{Data: raw}}
}

func TestBeta3ExactDepthAndBridge(t *testing.T) {
	s := readBeta3Stock(t)
	for _, count := range []uint64{31, 32, 33} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			f, _ := s.frontier(t)
			target := s.chain[beta3Knot+count]
			err := f.followPath(context.Background(), target, s.fetch)
			if count == 33 {
				if !errors.Is(err, errFrontierDepth) || f.get(2, target.Hash()) != nil {
					t.Fatalf("33 unknown blocks = %v, want depth refusal without admission", err)
				}
				return
			}
			if err != nil || f.get(2, target.Hash()) == nil {
				t.Fatalf("%d unknown blocks = %v, want verified admission", count, err)
			}
		})
	}
	for _, farFirst := range []bool{false, true} {
		name := "near_first"
		if farFirst {
			name = "far_first"
		}
		t.Run(name, func(t *testing.T) {
			f, window := s.frontier(t)
			near, far := s.chain[beta3Knot+10], s.chain[beta3Knot+42]
			if farFirst {
				if err := f.followPath(context.Background(), far, s.fetch); !errors.Is(err, errFrontierDepth) {
					t.Fatalf("far before bridge = %v, want depth refusal", err)
				}
			}
			for _, target := range []*types.WorkObject{near, far} {
				if err := f.followPath(context.Background(), target, s.fetch); err != nil {
					t.Fatalf("bounded bridge to %d: %v", target.NumberU64(2), err)
				}
			}
			if err := f.selectWindow(window); err != nil || window.Head().Hash() != far.Hash() {
				t.Fatalf("verified far target was not installed: %v", err)
			}
		})
	}
}

func beta3MockPeers(t *testing.T, count int) (mocknet.Mocknet, *publicPeers, []peer.ID) {
	t.Helper()
	n, err := mocknet.WithNPeers(count + 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Close() })
	if err := n.LinkAll(); err != nil {
		t.Fatal(err)
	}
	hosts := n.Hosts()
	ids := make([]peer.ID, count)
	for i, h := range hosts[1:] {
		ids[i] = h.ID()
	}
	clock := time.Unix(1700000000, 0)
	p := &publicPeers{host: hosts[0], timing: &frontierTiming{}, requestClock: func() time.Time { return clock }}
	p.requestWait = func(ctx context.Context, wait time.Duration) error {
		clock = clock.Add(wait)
		return ctx.Err()
	}
	return n, p, ids
}

func beta3Connect(t *testing.T, n mocknet.Mocknet, p *publicPeers, id peer.ID) {
	t.Helper()
	if _, err := n.ConnectPeers(p.host.ID(), id); err != nil {
		t.Fatal(err)
	}
}

func (s beta3Stock) reply(_ context.Context, _ host.Host, _ peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
	switch q := query.(type) {
	case *big.Int:
		if w := s.chain[q.Uint64()]; w != nil {
			return w.ConvertToBlockView(), nil, nil
		}
	case common.Hash:
		w := s.objects[loc.Context()][q]
		if w == nil {
			break
		}
		if _, rangeRequest := kind.([]*types.WorkObjectBlockView); !rangeRequest {
			return w.ConvertToBlockView(), nil, nil
		}
		var views []*types.WorkObjectBlockView
		for h := w.NumberU64(2); len(views) < protocol.C_NumPrimeBlocksToDownload; h++ {
			child := s.chain[h]
			if child == nil || (len(views) > 0 && child.ParentHash(2) != views[len(views)-1].Hash()) {
				return nil, nil, errors.New("archive range incomplete")
			}
			views = append(views, child.ConvertToBlockView())
		}
		return views, nil, nil
	}
	return nil, nil, errors.New("archive reply unavailable")
}

func TestPublishedBeta2DepthBeforeNextPoll(t *testing.T) {
	if os.Getenv("QUAI_PUBLISHED_BETA2_CONTROLS") != "1" {
		t.Skip("historical beta.2 oracle; run against the published beta.2 checkout")
	}
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	n, p, ids := beta3MockPeers(t, 1)
	beta3Connect(t, n, p, ids[0])
	initial := beta3Knot + 1
	target := s.chain[initial+82]
	firstTime := time.Unix(int64(s.chain[initial].Time()), 0)
	now := firstTime
	b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var polls, ranges, step int
	var installed []uint64
	dir := t.TempDir()
	if err := recordReviewRequired(dir); err != nil {
		t.Fatal(err)
	}
	p.request = func(ctx context.Context, host host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
		switch kind.(type) {
		case []*types.WorkObjectBlockView:
			ranges++
			if step == 1 {
				return nil, nil, errors.New("initial range unavailable")
			}
		default:
			if _, ok := query.(*big.Int); ok {
				polls++
				if step == 1 {
					return nil, nil, errors.New("initial poll unavailable")
				}
			}
		}
		return s.reply(ctx, host, id, loc, query, kind)
	}
	save := func() error {
		installed = append(installed, window.Head().NumberU64(2))
		return saveFrontierCheckpoint(dir, s.chain[beta3Knot].Hash(), beta3Knot, window.Headers(), f)
	}
	err := p.followFrontiers(ctx, f, b, save, func() error { return nil }, func(context.Context) (*pubsub.Message, error) {
		step++
		switch step {
		case 1:
			return beta3Announcement(t, s.chain[initial]), nil
		case 2:
			if !b.ready || window.Head().NumberU64(2) != initial {
				t.Fatalf("initial verified head was not ready: height=%d ready=%t", window.Head().NumberU64(2), b.ready)
			}
			now = time.Unix(int64(target.Time()), 0)
			if due := firstTime.Add(4 * time.Second); now.Before(due) {
				now = due
			}
			return beta3Announcement(t, target), nil
		case 3, 4, 5, 6:
			height := initial + uint64(step-2)*10
			if window.Head().NumberU64(2) != height || b.ready {
				t.Fatalf("want installed %d and fenced, got height=%d ready=%t", height, window.Head().NumberU64(2), b.ready)
			}
			if step < 6 {
				now = now.Add(4 * time.Second)
				return nil, nil
			}
			if err := b.issuedJobGuard(window.Head().Hash(), height, now, false)(func() error {
				t.Fatal("issued work dispatched while recovery pending")
				return nil
			}); err == nil {
				t.Fatal("issued work guard allowed unresolved recovery")
			}
			stockWork := s.chain[height]
			c := stockpilot.Candidate{Work: stockWork, Lane: stockWork.AuxPow().PowID(), Identity: stockWork.WorkObjectHeader().PowIdentity()}
			if err := b.authorizePublication(c, func() error {
				t.Fatal("work published while recovery pending")
				return nil
			}); err == nil || !strings.Contains(err.Error(), "no longer eligible") {
				t.Fatalf("publication refusal: %v", err)
			}
			now = now.Add(time.Second)
			return nil, nil
		default:
			cancel()
			return nil, context.Canceled
		}
	})
	var review *reviewedFrontierError
	if !errors.As(err, &review) || !errors.Is(err, errFrontierDepth) || review.hash != target.Hash() || step != 6 {
		t.Fatalf("expected beta.2 depth termination before due poll; step=%d, err=%v", step, err)
	}
	wantInstalled := []uint64{initial, initial + 10, initial + 20, initial + 30, initial + 40}
	if !slices.Equal(installed, wantInstalled) || b.ready || ranges != 4 || polls != 5 {
		t.Fatalf("installed=%v ready=%t range=%d by-height=%d", installed, b.ready, ranges, polls)
	}
	if err := checkAutomaticRecovery(dir); err == nil {
		t.Fatal("unresolved termination lost the automatic-restart refusal")
	}
	// The exact same retained graph and replies have a bounded continuation.
	// Reproduce the next due range and by-height tick through production paths.
	if _, err := p.frontierRange(ctx, f, window.Head()); err != nil {
		t.Fatal(err)
	}
	heads, _ := f.best()
	bridge := f.get(2, heads[2])
	if bridge.NumberU64(2) != initial+49 {
		t.Fatalf("next available range did not advance: %d", bridge.NumberU64(2))
	}
	successor, err := p.pollFrontier(ctx, initial+50)
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []*types.WorkObject{successor, target} {
		if err := f.followPath(ctx, candidate, s.fetch); err != nil {
			t.Fatalf("bounded continuation to %d: %v", candidate.NumberU64(2), err)
		}
	}
	if err := f.selectWindow(window); err != nil || window.Head().Hash() != target.Hash() {
		t.Fatalf("bounded continuation did not install target: %v", err)
	}
	t.Logf("verified installations %v; beta.2 returned %v; next bounded range and successor allowed target installation", installed, review)
}

func TestBeta3PeerAvailability(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	n, p, ids := beta3MockPeers(t, 2)
	ctx := context.Background()
	tip := window.Head()
	var dispatched int
	p.request = func(context.Context, host.Host, peer.ID, common.Location, any, any) (any, []byte, error) {
		dispatched++
		return nil, nil, errors.New("stock view unavailable")
	}
	if _, err := p.frontierRange(ctx, f, tip); err != nil {
		t.Fatal(err)
	}
	_, _ = p.pollFrontier(ctx, beta3Knot+1)
	snapshot := p.timing.snapshot()
	if dispatched != 0 || snapshot.Operations["range_recovery"].Count != 1 ||
		snapshot.Operations["optional_poll"].Count != 1 || snapshot.Operations["peer_io_zone"].Count != 0 ||
		snapshot.RequestOutcomes["by_height.zone.sources_exhausted"] != 1 {
		t.Fatalf("empty sources = dispatches %d, operations %v, exhausted %d", dispatched, snapshot.Operations, snapshot.RequestOutcomes["by_height.zone.sources_exhausted"])
	}
	beta3Connect(t, n, p, ids[0])
	if _, err := p.pollFrontier(ctx, beta3Knot+1); err == nil {
		t.Fatal("unusable source supplied a successor")
	}
	expired, stop := context.WithDeadline(ctx, time.Unix(1, 0))
	defer stop()
	if _, err := p.frontierRange(expired, f, tip); err != nil {
		t.Fatal(err)
	}
	snapshot = p.timing.snapshot()
	if dispatched != 1 || snapshot.Operations["peer_io_zone"].Count != 1 ||
		snapshot.RequestOutcomes["by_height.zone.io_error"] != 1 || snapshot.RequestOutcomes["range.zone.pre_dispatch_deadline"] != 1 ||
		snapshot.Operations["request_pacing"].Count != 0 {
		t.Fatalf("unusable/expired source counters: dispatches=%d outcomes=%v", dispatched, snapshot.RequestOutcomes)
	}
	if err := n.DisconnectPeers(p.host.ID(), ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := p.pollFrontier(ctx, beta3Knot+1); err == nil || dispatched != 1 {
		t.Fatalf("disconnected source lookup: dispatches=%d err=%v", dispatched, err)
	}
	beta3Connect(t, n, p, ids[1])
	p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
		dispatched++
		if _, ok := kind.([]*types.WorkObjectBlockView); ok {
			return nil, nil, errors.New("range unavailable")
		}
		return s.reply(ctx, h, id, loc, query, kind)
	}
	if _, err := p.frontierRange(ctx, f, tip); err != nil {
		t.Fatal(err)
	}
	next, err := p.pollFrontier(ctx, beta3Knot+1)
	if err != nil || f.get(2, next.Hash()) != nil || window.Head().Hash() != tip.Hash() {
		t.Fatalf("decoded fallback must precede admission and installation: %v", err)
	}
	if err := f.followPath(ctx, next, s.fetch); err != nil || f.get(2, next.Hash()) == nil || window.Head().Hash() != tip.Hash() {
		t.Fatalf("verified fallback must precede installation: %v", err)
	}
	if err := f.selectWindow(window); err != nil || window.Head().Hash() != next.Hash() {
		t.Fatalf("fallback successor not installed: %v", err)
	}
	snapshot = p.timing.snapshot()
	if dispatched != 3 || snapshot.Operations["peer_io_zone"].Count != 3 ||
		snapshot.RequestOutcomes["by_height.zone.decoded_reply"] != 1 {
		t.Fatalf("recovery counters: dispatches=%d outcomes=%v", dispatched, snapshot.RequestOutcomes)
	}
	t.Log("empty and disconnected snapshots dispatched zero requests; connected unusable peer completed I/O; pre-dispatch deadline added no I/O; restored by-height reply was verified and installed")
}

func TestBeta3RangeFirstSource(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	n, p, ids := beta3MockPeers(t, 2)
	for _, id := range ids {
		beta3Connect(t, n, p, id)
	}
	// Zone source ordering belongs to the host. Make the first actual range
	// attempt unavailable, regardless of the order returned by mocknet.
	var failing peer.ID
	var ranged []peer.ID
	p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
		if _, rangeRequest := kind.([]*types.WorkObjectBlockView); rangeRequest {
			ranged = append(ranged, id)
			if failing == "" {
				failing = id
			}
			if failing == id {
				return nil, nil, errors.New("first source cannot serve range")
			}
		}
		return s.reply(ctx, h, id, loc, query, kind)
	}
	tip := window.Head()
	if _, err := p.frontierRange(context.Background(), f, tip); err != nil {
		t.Fatal(err)
	}
	if len(ranged) != 1 || f.get(2, s.chain[beta3Knot+1].Hash()) != nil {
		t.Fatalf("expected beta.2 to stop after the first failed range: attempts=%v", ranged)
	}
	if err := n.DisconnectPeers(p.host.ID(), failing); err != nil {
		t.Fatal(err)
	}
	if _, err := p.frontierRange(context.Background(), f, tip); err != nil {
		t.Fatal(err)
	}
	heads, _ := f.best()
	if len(ranged) != 2 || heads[2] != s.chain[beta3Knot+9].Hash() {
		t.Fatalf("alternate did not verify nine successors: attempts=%v", ranged)
	}
	t.Log("both sources connected: one failed range attempt and zero admissions; alternate alone: one range reply and nine verified admissions")
}

func TestBeta3AncestryAndRecoveryFloor(t *testing.T) {
	s := readBeta3Stock(t)
	t.Run("wrong_exact_hash", func(t *testing.T) {
		f, window := s.frontier(t)
		target := s.chain[beta3Knot+2]
		wrong := func(context.Context, int, common.Hash, uint64) (*types.WorkObject, error) {
			return s.chain[beta3Knot], nil
		}
		err := f.followPath(context.Background(), target, wrong)
		if err == nil || !strings.Contains(err.Error(), "does not match exact hash") || f.get(2, target.Hash()) != nil ||
			window.Head().Hash() != s.chain[beta3Knot].Hash() {
			t.Fatalf("mismatched ancestry changed verified state: %v", err)
		}
	})
	t.Run("wrong_body_commitment", func(t *testing.T) {
		f, window := s.frontier(t)
		target := s.chain[beta3Knot+1]
		wire, err := target.ConvertToBlockView().ProtoEncode()
		if err != nil {
			t.Fatal(err)
		}
		var view types.WorkObjectBlockView
		if err := view.ProtoDecode(wire, zone); err != nil {
			t.Fatal(err)
		}
		w := view.WorkObject
		w.Body().SetUncles(append(w.Uncles(), s.chain[beta3Knot].WorkObjectHeader()))
		if w.Hash() != target.Hash() || w.SealHash() != target.SealHash() {
			t.Fatal("tampered body changed the claimed block identity")
		}
		err = f.followPath(context.Background(), w, s.fetch)
		if err == nil || !strings.Contains(err.Error(), "missing origin commitments") ||
			f.get(2, target.Hash()) != nil || window.Head().Hash() != s.chain[beta3Knot].Hash() {
			t.Fatalf("bad body commitment changed verified state: %v", err)
		}
	})
	winner := s.chain[11479131]
	competitor := s.objects[2][common.HexToHash("0x627e1c606c675e954c707e3791b6f503716a956ea1b800b7d5851fd2ab82c603")]
	if competitor == nil {
		t.Fatal("stock competitor is missing")
	}
	for _, tc := range []struct {
		name          string
		first, second *types.WorkObject
	}{
		{"stock_losing_branch", winner, competitor},
		{"stock_same_height_replacement", competitor, winner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, window := s.frontier(t)
			for _, candidate := range []*types.WorkObject{tc.first, tc.second} {
				if err := f.followPath(context.Background(), candidate, s.fetch); err != nil {
					t.Fatalf("verifying stock candidate %s: %v", candidate.Hash(), err)
				}
				if err := f.selectWindow(window); err != nil {
					t.Fatal(err)
				}
				want := candidate
				if candidate == tc.second {
					want = winner
				}
				if window.Head().Hash() != want.Hash() || window.Head().NumberU64(2) != winner.NumberU64(2) ||
					f.get(2, candidate.Hash()) == nil {
					t.Fatalf("verified candidate %s: installed %s, want %s", candidate.Hash(), window.Head().Hash(), want.Hash())
				}
			}
			if f.get(2, tc.first.Hash()) == nil {
				t.Fatal("stock selection discarded the initially verified candidate")
			}
			t.Logf("both stock candidates verified; height stayed %d while winner changed=%t", winner.NumberU64(2), tc.first != winner)
		})
	}
	t.Run("stock_competitor_below_floor", func(t *testing.T) {
		f, window := s.frontier(t)
		winner := s.chain[beta3Knot+57]
		for h := beta3Knot + 20; ; h += 20 {
			if h > winner.NumberU64(2) {
				h = winner.NumberU64(2)
			}
			if err := f.followPath(context.Background(), s.chain[h], s.fetch); err != nil {
				t.Fatal(err)
			}
			if h == winner.NumberU64(2) {
				break
			}
		}
		if err := f.selectWindow(window); err != nil {
			t.Fatal(err)
		}
		f.prune()
		target := s.objects[2][common.HexToHash("0x627e1c606c675e954c707e3791b6f503716a956ea1b800b7d5851fd2ab82c603")]
		const forkHeight = uint64(11479129)
		if target == nil || f.floor != forkHeight+1 || f.get(2, target.Hash()) != nil {
			t.Fatalf("unexpected stock fork setup: target=%v floor=%d", target != nil, f.floor)
		}
		branchParent := s.objects[2][target.ParentHash(2)]
		if branchParent == nil || branchParent.ParentHash(2) != s.chain[forkHeight].Hash() ||
			branchParent.Hash() == s.chain[f.floor].Hash() {
			t.Fatal("stock competitor does not diverge below the recovery floor")
		}
		err := f.followPath(context.Background(), target, s.fetch)
		if !errors.Is(err, errFrontierFloor) || f.get(2, target.Hash()) != nil || window.Head().Hash() != winner.Hash() {
			t.Fatalf("target=%s fork=%d floor=%d: %v", target.Hash(), forkHeight, f.floor, err)
		}
		t.Logf("stock side branch %s at %d diverged from retained winner below floor %d (common ancestor %d)", target.Hash(), target.NumberU64(2), f.floor, forkHeight)
	})
}

func TestPublishedBeta2PendingLimitAndRestartRefusal(t *testing.T) {
	if os.Getenv("QUAI_PUBLISHED_BETA2_CONTROLS") != "1" {
		t.Skip("historical beta.2 oracle; run against the published beta.2 checkout")
	}
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	_, p, _ := beta3MockPeers(t, 0)
	p.request = func(context.Context, host.Host, peer.ID, common.Location, any, any) (any, []byte, error) {
		t.Fatal("request dispatched with no peers")
		return nil, nil, errors.New("unreachable")
	}
	initial := beta3Knot + 1
	now := time.Unix(int64(s.chain[initial].Time()), 0)
	b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
	dir := t.TempDir()
	if err := recordReviewRequired(dir); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var step, checkpoints int
	err := p.followFrontiers(ctx, f, b, func() error {
		checkpoints++
		return saveFrontierCheckpoint(dir, s.chain[beta3Knot].Hash(), beta3Knot, window.Headers(), f)
	}, func() error { return nil }, func(context.Context) (*pubsub.Message, error) {
		step++
		if step == 1 {
			return beta3Announcement(t, s.chain[initial]), nil
		}
		if step > core.PublicMiningHistory+2 {
			cancel()
			return nil, context.Canceled
		}
		w := s.chain[initial+uint64(step)] // Skip the only immediately admissible successor.
		now = time.Unix(int64(w.Time()), 0)
		return beta3Announcement(t, w), nil
	})
	var review *reviewedFrontierError
	if !errors.As(err, &review) || !strings.Contains(err.Error(), "pending observation budget exhausted") ||
		step != core.PublicMiningHistory+2 || checkpoints != 1 || b.ready || window.Head().NumberU64(2) != initial {
		t.Fatalf("step=%d checkpoints=%d ready=%t err=%v", step, checkpoints, b.ready, err)
	}
	if err := checkAutomaticRecovery(dir); err == nil {
		t.Fatal("automatic startup ignored the pending-budget review marker")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "verified-window.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Heads [3]common.Hash `json:"selected_frontier"`
	}
	if err := json.Unmarshal(raw, &saved); err != nil || saved.Heads[2] != window.Head().Hash() {
		t.Fatalf("last good checkpoint missing: %v", err)
	}
	t.Logf("retained 32 unresolved observations; refused the 33rd with checkpoint and restart refusal intact")
}

func TestBeta3GraphAndCheckpointLimits(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	target := s.chain[beta3Knot+1]
	// Test the stores independently of candidate admission. No raw fixture
	// object is added to the frontier used for the good checkpoint.
	countStore := &publicFrontier{objects: make(map[frontierKey]frontierObject)}
	for axis, entries := range s.objects {
		for _, work := range entries {
			if err := countStore.keep(axis, work); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(countStore.objects) != frontierObjects {
		t.Fatalf("fixture has %d objects, want %d", len(countStore.objects), frontierObjects)
	}
	extra := types.EmptyZoneWorkObject()
	extra.SetNumber(big.NewInt(100), common.ZONE_CTX)
	extra.WorkObjectHeader().SetNonce(types.EncodeNonce(51))
	if err := countStore.keep(2, extra); !errors.Is(err, errFrontierCapacity) || len(countStore.objects) != frontierObjects {
		t.Fatalf("graph count limit: %v", err)
	}
	byteStore := &publicFrontier{objects: make(map[frontierKey]frontierObject), bytes: frontierBytes - 1}
	if err := byteStore.keep(2, target); !errors.Is(err, errFrontierCapacity) || len(byteStore.objects) != 0 {
		t.Fatalf("graph byte limit: %v", err)
	}
	dir := t.TempDir()
	history := make([]*types.WorkObject, core.PublicMiningHistory+1)
	for i := range history {
		history[i] = s.chain[beta3Knot+uint64(i)]
	}
	err := saveFrontierCheckpoint(dir, s.chain[beta3Knot].Hash(), beta3Knot, history, nil)
	if err == nil || !strings.Contains(err.Error(), "header count bound") {
		t.Fatalf("checkpoint header count limit: %v", err)
	}
	if err := saveFrontierCheckpoint(dir, s.chain[beta3Knot].Hash(), beta3Knot, window.Headers(), f); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "verified-window.json"))
	if err != nil || info.Size() > checkpointLimit || info.Mode().Perm() != 0600 {
		t.Fatalf("checkpoint size or mode is outside bounds: %v", err)
	}
	path := filepath.Join(dir, "verified-window.json")
	if err := os.Truncate(path, checkpointLimit+1); err != nil {
		t.Fatal(err)
	}
	if _, err := automaticFloor(dir); err == nil || !strings.Contains(err.Error(), "unsafe checkpoint") {
		t.Fatalf("oversize restart checkpoint refusal: %v", err)
	}
}

func TestBeta3SelectedHeightDoesNotMeasureGraphProgress(t *testing.T) {
	// Synthetic stock-selector inputs. Entropy values are test inputs and
	// these objects are never submitted as verified frontier admissions.
	newHeader := func(height int64, parent common.Hash, nonce uint64) *types.WorkObject {
		w := types.EmptyZoneWorkObject()
		w.SetNumber(big.NewInt(height), common.ZONE_CTX)
		w.SetParentHash(parent, common.ZONE_CTX)
		w.WorkObjectHeader().SetNonce(types.EncodeNonce(nonce))
		return w
	}
	knot := newHeader(100, common.Hash{}, 1)
	selector := utils.NewPublicMiningSelector(knot, [3]*big.Int{big.NewInt(100), big.NewInt(100), big.NewInt(100)})
	winner := newHeader(101, knot.Hash(), 2)
	loser := newHeader(101, knot.Hash(), 3)
	replacement := newHeader(101, knot.Hash(), 4)
	for i, candidate := range []*types.WorkObject{winner, loser, replacement} {
		if err := selector.Add(candidate, common.ZONE_CTX, big.NewInt([]int64{120, 110, 130}[i])); err != nil {
			t.Fatal(err)
		}
		heads, _ := selector.Best()
		want := winner
		if candidate == replacement {
			want = replacement
		}
		if !selector.ContextHeads()[2][candidate.Hash()] || heads[2] != want.Hash() || want.NumberU64(2) != 101 {
			t.Fatalf("candidate %d: winner=%s, want %s with candidate retained", i, heads[2], want.Hash())
		}
	}
	t.Log("retaining the losing candidate and replacing the winner both left the best Zone height at 101")
}
