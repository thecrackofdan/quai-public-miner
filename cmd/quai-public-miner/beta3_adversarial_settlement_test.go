package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
)

func TestBeta3AdversarialFinalSettlement(t *testing.T) {
	s := readBeta3Stock(t)
	for _, tc := range []struct {
		name, trigger     string
		wall, unavailable bool
	}{
		{name: "last_poll_then_transient_failure", trigger: "unsuccessful opportunity allowance"},
		{name: "elapsed_limit_then_transient_failure", trigger: "ordinary time allowance", wall: true},
		{name: "unavailable_witness_preserves_refusal", trigger: "unsuccessful opportunity allowance", unavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, window := s.frontier(t)
			n, p, ids := beta3MockPeers(t, 1)
			beta3Connect(t, n, p, ids[0])
			const initial = 11479116
			head, target := s.chain[initial], s.chain[initial+1]
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err := f.followPath(ctx, s.chain[initial-1], s.fetch); err != nil {
				t.Fatal(err)
			}
			if err := f.selectWindow(window); err != nil {
				t.Fatal(err)
			}
			order, err := f.order(target)
			if err != nil || order != common.PRIME_CTX || target.ParentHash(common.ZONE_CTX) != head.Hash() {
				t.Fatalf("fixture requires an immediate Prime witness: order=%d err=%v", order, err)
			}
			now := time.Unix(int64(target.Time()), 0)
			b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
			dir := t.TempDir()
			if err := recordReviewRequired(dir); err != nil {
				t.Fatal(err)
			}
			unavailable := errors.New("scripted missing Prime witness")
			var step, ordinary, finalReads int
			var finalTrigger string
			p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
				if hash, ok := query.(common.Hash); ok && loc.Context() == common.PRIME_CTX && hash == target.Hash() {
					work := recoveryFromContext(ctx)
					if !work.final {
						ordinary++
						return nil, nil, unavailable
					}
					finalReads++
					finalTrigger = work.recovery.finalReason
					if work.recovery.finalPasses == 1 || tc.unavailable {
						return nil, nil, unavailable
					}
				}
				return s.reply(ctx, h, id, loc, query, kind)
			}
			err = p.followFrontiers(ctx, f, b, func() error {
				return saveFrontierCheckpoint(dir, s.chain[beta3Knot].Hash(), beta3Knot, window.Headers(), f)
			}, func() error { return nil }, func(context.Context) (*pubsub.Message, error) {
				step++
				switch step {
				case 1:
					return beta3Announcement(t, head), nil
				case 2:
					return beta3Announcement(t, target), nil
				default:
					if window.Head().Hash() == target.Hash() || step > recoveryUnsuccessfulLimit+5 {
						cancel()
						return nil, context.Canceled
					}
					if b.ready {
						t.Fatal("unresolved candidate reopened issuance")
					}
					if tc.wall {
						now = now.Add(recoveryOrdinaryTime)
					} else {
						now = now.Add(4 * time.Second)
					}
					return nil, nil
				}
			})
			if ordinary == 0 || finalReads != 2 || finalTrigger != tc.trigger {
				t.Fatalf("fixture did not exercise both final passes: ordinary=%d final=%d trigger=%q err=%v", ordinary, finalReads, finalTrigger, err)
			}
			want := target.Hash()
			if tc.unavailable {
				want = head.Hash()
				if !errors.Is(err, unavailable) || !errors.Is(err, errFrontierWitnessUnavailable) ||
					errors.Is(err, errFrontierDepth) || b.ready || checkAutomaticRecovery(dir) == nil {
					t.Fatalf("missing witness did not retain durable refusal: ready=%t err=%v", b.ready, err)
				}
			} else if err != nil || b.ready == tc.wall {
				t.Fatalf("final witness should settle with readiness determined by freshness: ready=%t err=%v", b.ready, err)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "verified-window.json"))
			if err != nil {
				t.Fatal(err)
			}
			var saved struct {
				Heads [3]common.Hash `json:"selected_frontier"`
			}
			if err := json.Unmarshal(raw, &saved); err != nil || saved.Heads[2] != want || window.Head().Hash() != want {
				t.Fatalf("installed %s, checkpoint %s, want %s: %v", window.Head().Hash(), saved.Heads[2], want, err)
			}
			if !tc.unavailable {
				phase := frontierPhase(b.frontierPhase.Load())
				if phase == frontierUnresolved || phase == frontierUnresolvedCompetition || phase == frontierVerifying {
					t.Fatalf("settled shutdown would keep the unresolved marker: %v", phase)
				}
				if err := clearReviewRequired(dir); err != nil {
					t.Fatal(err)
				}
				if err := checkAutomaticRecovery(dir); err != nil {
					t.Fatalf("clean settled shutdown left automatic recovery blocked: %v", err)
				}
			}
		})
	}
}

func TestBeta3AdversarialFinalSettlementMultipleBridges(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	ctx := context.Background()
	n, p, ids := beta3MockPeers(t, 1)
	beta3Connect(t, n, p, ids[0])
	candidates := []*types.WorkObject{s.chain[beta3Knot+41], s.chain[beta3Knot+42]}
	depthWait := make(map[common.Hash]*frontierDepthError, len(candidates))
	for _, candidate := range candidates {
		err := f.followPath(ctx, candidate, s.fetch)
		var depth *frontierDepthError
		if !errors.As(err, &depth) {
			t.Fatalf("fixture candidate has no missing bridge: %v", err)
		}
		depthWait[candidate.Hash()] = depth
	}
	if err := f.followPath(ctx, s.chain[beta3Knot+10], s.fetch); err != nil {
		t.Fatal(err)
	}
	p.request = s.reply
	err := p.settleDepth(ctx, f, candidates, depthWait, func(hash common.Hash) {
		delete(depthWait, hash)
	})
	if err != nil || len(depthWait) != 0 {
		t.Fatalf("eligible final candidates not settled: waiting=%d err=%v", len(depthWait), err)
	}
	if err := f.selectWindow(window); err != nil || window.Head().Hash() != candidates[1].Hash() {
		t.Fatalf("wrong selected head after final settlement: %v", err)
	}
}
