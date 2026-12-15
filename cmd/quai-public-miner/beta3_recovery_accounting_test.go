package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
)

func TestBeta3RecoverySettlementBoundaries(t *testing.T) {
	s := readBeta3Stock(t)
	for _, tc := range []struct {
		name, reason string
		exhaust      func(*frontierRecovery) time.Duration
		persistent   bool
	}{
		{"rounds", "ordinary round allowance", func(r *frontierRecovery) time.Duration {
			r.optional, r.exact = 44, 2
			return 0
		}, false},
		{"positions", "provisional forward position allowance", func(r *frontierRecovery) time.Duration {
			r.provisional, r.exact = 32, 2
			return 0
		}, false},
		{"unsuccessful", "unsuccessful opportunity allowance", func(r *frontierRecovery) time.Duration {
			r.unsuccessful = 13
			return 0
		}, false},
		{"dispatch", "ordinary dispatch allowance", func(r *frontierRecovery) time.Duration {
			r.ordinaryDispatches = 512
			return 0
		}, false},
		{"time", "ordinary time allowance", func(*frontierRecovery) time.Duration {
			return 332 * time.Second
		}, false},
		{"persistent_final_witness", "ordinary time allowance", func(*frontierRecovery) time.Duration {
			return 332 * time.Second
		}, true},
		{"simultaneous", "ordinary time allowance", func(r *frontierRecovery) time.Duration {
			r.optional, r.exact, r.unsuccessful, r.provisional, r.ordinaryDispatches = 44, 2, 13, 32, 512
			return 332 * time.Second
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, window := s.frontier(t)
			n, p, ids := beta3MockPeers(t, 1)
			beta3Connect(t, n, p, ids[0])
			start := time.Now()
			r := newFrontierRecovery(start, window.Head())
			now := start.Add(tc.exhaust(r))
			b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
			ctx := context.Background()
			target := s.chain[beta3Knot+42]
			var depth *frontierDepthError
			if err := f.followPath(ctx, target, s.fetch); !errors.As(err, &depth) {
				t.Fatalf("expected authenticated bounded walk dependency, got %v", err)
			}
			if err := f.followPath(ctx, s.chain[beta3Knot+10], s.fetch); err != nil {
				t.Fatal(err)
			}
			r.candidates[target.Hash()] = &recoveryCandidate{depth: depth, last: depth}
			if got := r.exhausted(now, r.exactReady(f, target, r.candidates[target.Hash()])); got != tc.reason {
				t.Fatalf("exhaustion = %q, expected %q", got, tc.reason)
			}
			ordinary := r.ordinaryDispatches
			reads := 0
			p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
				if !recoveryFromContext(ctx).final {
					t.Fatal("exhausted ordinary budget dispatched")
				}
				reads++
				if reads == 1 || tc.persistent {
					return nil, nil, errors.New("scripted transient final witness failure")
				}
				return s.reply(ctx, h, id, loc, query, kind)
			}
			resolve := func(hash common.Hash) { delete(r.candidates, hash) }
			err := p.finalRecovery(ctx, f, b, r, []*types.WorkObject{target}, resolve, tc.reason)
			if tc.persistent {
				var review *reviewedFrontierError
				if !errors.As(err, &review) || review.hash != target.Hash() || !errors.Is(err, errFrontierWitnessUnavailable) ||
					errors.Is(err, errFrontierDepth) || reads != 2 || r.finalPasses != 2 || b.ready || f.get(common.ZONE_CTX, target.Hash()) != nil {
					t.Fatalf("persistent final witness failure: reads=%d passes=%d ready=%v err=%v", reads, r.finalPasses, b.ready, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if r.ordinaryDispatches != ordinary || r.finalDispatches != reads || r.attempts != 2 || r.failures != 1 ||
				r.relevant == 0 || len(r.candidates) != 0 || f.get(common.ZONE_CTX, target.Hash()) == nil {
				t.Fatalf("final accounting mismatch: ordinary=%d final=%d reads=%d attempts=%d failures=%d relevant=%d pending=%d",
					r.ordinaryDispatches, r.finalDispatches, reads, r.attempts, r.failures, r.relevant, len(r.candidates))
			}
			if b.ready {
				t.Fatal("final verification opened readiness before follower installation")
			}
		})
	}
}

func TestBeta3RecoveryDispatchAccounting(t *testing.T) {
	emptyRangeTip := readBeta3Stock(t).chain[beta3Knot]
	n, p, ids := beta3MockPeers(t, 2)
	for _, id := range ids {
		beta3Connect(t, n, p, id)
	}
	start := time.Now()
	now := start
	r := newFrontierRecovery(start, nil)
	r.ordinaryDispatches, r.finalDispatches = 511, 79
	r.optional, r.provisional, r.unsuccessful = 44, 32, 12
	if reason := r.exhausted(now, true); reason != "" {
		t.Fatalf("optional exhaustion consumed reserved exact rounds: %s", reason)
	}
	var reads int
	p.request = func(context.Context, host.Host, peer.ID, common.Location, any, any) (any, []byte, error) {
		reads++
		return nil, nil, errors.New("scripted transport failure")
	}
	for _, final := range []bool{false, true} {
		work, cancel := r.work(context.Background(), func() time.Time { return now }, final)
		_, _ = p.pollFrontier(work, 123)
		_, _ = p.frontierFetch(work, common.ZONE_CTX, common.Hash{1}, 123)
		_, _ = p.frontierRange(work, nil, emptyRangeTip)
		cancel()
	}
	if r.ordinaryDispatches != 512 || r.finalDispatches != 80 || reads != 2 || r.failures != 2 || r.preDispatch != 8 {
		t.Fatalf("ordinary=%d final=%d reads=%d failures=%d blocked=%d", r.ordinaryDispatches, r.finalDispatches, reads, r.failures, r.preDispatch)
	}
	r.finalDispatches = 79
	now = start.Add(344 * time.Second)
	work, cancel := r.work(context.Background(), func() time.Time { return now }, true)
	defer cancel()
	_, _ = p.pollFrontier(work, 123)
	if reads != 2 || r.finalDispatches != 79 {
		t.Fatal("final route dispatched at the absolute scheduling horizon")
	}
}

func TestBeta3RecoveryLosingBranchProgress(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	main := s.chain[11479131]
	loser := s.objects[common.ZONE_CTX][common.HexToHash("0x627e1c606c675e954c707e3791b6f503716a956ea1b800b7d5851fd2ab82c603")]
	parent := s.objects[common.ZONE_CTX][loser.ParentHash(common.ZONE_CTX)]
	ctx := context.Background()
	if err := f.followPath(ctx, main, s.fetch); err != nil {
		t.Fatal(err)
	}
	if err := f.selectWindow(window); err != nil || window.Head().Hash() != main.Hash() {
		t.Fatalf("fixture must select the main branch: %v", err)
	}
	r := newFrontierRecovery(time.Now(), window.Head())
	state := &recoveryCandidate{}
	r.candidates[loser.Hash()] = state
	if r.exactReady(f, loser, state) || r.relevant != 0 {
		t.Fatal("a verified object at the expected height is not the authenticated parent")
	}
	if err := f.followPath(ctx, parent, s.fetch); err != nil {
		t.Fatal(err)
	}
	if !r.exactReady(f, loser, state) || r.relevant != 0 {
		t.Fatal("look-up should detect the authenticated parent without counting a full admission")
	}
	work, cancel := r.work(ctx, time.Now, false)
	defer cancel()
	if err := f.followPath(recoveryCandidateContext(work, state), loser, s.fetch); err != nil {
		t.Fatal(err)
	}
	winner, _ := f.best()
	if r.relevant != 1 || r.admissions != 1 || winner[common.ZONE_CTX] != main.Hash() || r.installed != 0 {
		t.Fatalf("losing branch counters: relevant=%d admissions=%d installed=%d winner=%s", r.relevant, r.admissions, r.installed, winner[common.ZONE_CTX])
	}
}
