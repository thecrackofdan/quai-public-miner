package main

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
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
		name        string
		wall        bool
		unavailable bool
	}{
		{name: "last_poll_then_transient_failure"},
		{name: "elapsed_limit_then_transient_failure", wall: true},
		{name: "unavailable_witness_preserves_refusal", unavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, window := s.frontier(t)
			n, p, ids := beta3MockPeers(t, 1)
			beta3Connect(t, n, p, ids[0])
			const initial = beta3Knot + 1
			target := s.chain[initial+42]
			now := time.Unix(int64(s.chain[initial].Time()), 0)
			b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			dir := t.TempDir()
			if err := recordReviewRequired(dir); err != nil {
				t.Fatal(err)
			}
			bridgeStep := 14
			if tc.wall {
				bridgeStep = 3
			}
			unavailable := errors.New("scripted missing exact witness")
			var step, finalReads int
			p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
				if _, rangeRequest := kind.([]*types.WorkObjectBlockView); rangeRequest && step != bridgeStep {
					return nil, nil, unavailable
				}
				if _, byHeight := query.(*big.Int); byHeight {
					if step != bridgeStep {
						return nil, nil, unavailable
					}
					if tc.wall {
						now = now.Add(time.Second)
					}
				}
				if hash, exact := query.(common.Hash); exact && loc.Context() == common.ZONE_CTX &&
					hash == target.ParentHash(2) && step >= bridgeStep {
					finalReads++
					if finalReads <= 2 || tc.unavailable {
						return nil, nil, unavailable
					}
				}
				return s.reply(ctx, h, id, loc, query, kind)
			}
			err := p.followFrontiers(ctx, f, b, func() error {
				return saveFrontierCheckpoint(dir, s.chain[beta3Knot].Hash(), beta3Knot, window.Headers(), f)
			}, func() error { return nil }, func(context.Context) (*pubsub.Message, error) {
				step++
				switch step {
				case 1:
					return beta3Announcement(t, s.chain[initial]), nil
				case 2:
					now = time.Unix(int64(target.Time()), 0)
					return beta3Announcement(t, target), nil
				default:
					if step > bridgeStep {
						cancel()
						return nil, context.Canceled
					}
					if b.ready {
						t.Fatal("unresolved candidate reopened issuance")
					}
					if tc.wall {
						now = now.Add(89 * time.Second)
					} else {
						now = now.Add(4 * time.Second)
					}
					return nil, nil
				}
			})
			want := target.Hash()
			if tc.unavailable {
				want = s.chain[initial].Hash()
				if !errors.Is(err, unavailable) || errors.Is(err, errFrontierDepth) || b.ready ||
					checkAutomaticRecovery(dir) == nil || finalReads < 2 {
					t.Fatalf("missing witness should retain distinct durable refusal: reads=%d ready=%t err=%v", finalReads, b.ready, err)
				}
			} else if err != nil || !b.ready || finalReads < 3 {
				t.Fatalf("final bridge should settle after transient failures: reads=%d ready=%t err=%v", finalReads, b.ready, err)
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
