package main

import (
	"context"
	"errors"
	"math/big"
	"os"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
)

func TestBeta3AdversarialCatchupEnvelope(t *testing.T) {
	s := readBeta3Stock(t)
	t.Run("128_requires_longer_stock_capture", func(t *testing.T) {
		if s.chain[beta3Knot+1+128] == nil {
			t.Skip("pinned stock capture ends before the 128-height target")
		}
		t.Fatal("extend the measured envelope when a longer stock capture is available")
	})
	for _, tc := range []struct {
		name         string
		gap          uint64
		rangeEvery   int
		byHeight     bool
		emptyRounds  bool
		slowOptional bool
		missingExact bool
		wantReady    bool
		wantDepth    bool
	}{
		{name: "31_exact", gap: 31, wantReady: true},
		{name: "32_exact", gap: 32, wantReady: true},
		{name: "33_range_only", gap: 33, rangeEvery: 1, wantReady: true},
		{name: "42_by_height_only", gap: 42, byHeight: true, wantReady: true},
		{name: "42_combined_slow_optional", gap: 42, rangeEvery: 1, byHeight: true, slowOptional: true, wantReady: true},
		{name: "64_partial_range", gap: 64, rangeEvery: 2, byHeight: true, wantReady: true},
		{name: "64_intermittent_empty", gap: 64, rangeEvery: 1, emptyRounds: true, wantReady: true},
		{name: "64_range_only", gap: 64, rangeEvery: 1, wantReady: true},
		{name: "64_by_height_only", gap: 64, byHeight: true, wantDepth: true},
		{name: "persistent_unavailable_before_depth", gap: 42, missingExact: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, window := s.frontier(t)
			n, p, ids := beta3MockPeers(t, 1)
			beta3Connect(t, n, p, ids[0])
			const initial = beta3Knot + 1
			target := s.chain[initial+tc.gap]
			now := time.Unix(int64(s.chain[initial].Time()), 0)
			b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
			var step, saves int
			var announced time.Time
			available := true
			absent := errors.New("scripted stock witness unavailable")
			p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
				_, ranged := kind.([]*types.WorkObjectBlockView)
				_, byHeight := query.(*big.Int)
				if ranged || byHeight {
					if tc.slowOptional {
						timer := time.NewTimer(120 * time.Millisecond)
						defer timer.Stop()
						select {
						case <-ctx.Done():
							return nil, nil, ctx.Err()
						case <-timer.C:
						}
					}
					if step == 1 || ranged && (tc.rangeEvery == 0 || (step-2)%tc.rangeEvery != 0) || byHeight && !tc.byHeight {
						return nil, nil, absent
					}
				} else if tc.missingExact {
					return nil, nil, absent
				}
				return s.reply(ctx, h, id, loc, query, kind)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			err := p.followFrontiers(ctx, f, b, func() error {
				saves++
				return nil
			}, func() error { return nil }, func(context.Context) (*pubsub.Message, error) {
				step++
				switch step {
				case 1:
					return beta3Announcement(t, s.chain[initial]), nil
				case 2:
					now = time.Unix(int64(target.Time()), 0)
					announced = now
					return beta3Announcement(t, target), nil
				default:
					if step == 29 || (b.ready && window.Head().Hash() == target.Hash()) {
						cancel()
						return nil, context.Canceled
					}
					now = now.Add(4 * time.Second)
					if tc.emptyRounds {
						if available {
							if err := n.DisconnectPeers(p.host.ID(), ids[0]); err != nil {
								t.Fatal(err)
							}
						} else {
							beta3Connect(t, n, p, ids[0])
						}
						available = !available
					}
					return nil, nil
				}
			})
			snapshot := b.timing.snapshot()
			stats := snapshot.RequestOutcomes
			heads, _ := f.best()
			t.Logf("gap=%d elapsed=%s range_rounds=%d successor_rounds=%d dispatch_range/by_height/exact=%d/%d/%d io_errors_range/by_height/exact=%d/%d/%d verified=%d saved=%d selected=%d installed=%d ready=%t err=%v",
				tc.gap, now.Sub(announced), snapshot.Operations["range_recovery"].Count, snapshot.Operations["optional_poll"].Count,
				stats["range.zone.dispatched"], stats["by_height.zone.dispatched"], stats["exact.zone.dispatched"],
				stats["range.zone.io_error"], stats["by_height.zone.io_error"], stats["exact.zone.io_error"],
				snapshot.Operations["verified_admission"].Count, saves, f.get(2, heads[2]).NumberU64(2), window.Head().NumberU64(2), b.ready, err)
			if tc.wantDepth && os.Getenv("QUAI_BETA3_REQUIRE_64_BY_HEIGHT") == "1" {
				if err != nil || !b.ready || window.Head().Hash() != target.Hash() {
					t.Fatalf("healthy by-height catch-up reached the existing budget before the exact bridge: %v", err)
				}
				return
			}
			if b.ready != tc.wantReady || (b.ready && window.Head().Hash() != target.Hash()) ||
				(tc.wantDepth && !errors.Is(err, errFrontierDepth)) || (!tc.wantDepth && err != nil) {
				t.Fatalf("unexpected catch-up result: ready=%t head=%d err=%v", b.ready, window.Head().NumberU64(2), err)
			}
			if tc.missingExact && (now.Sub(announced) <= 90*time.Second || window.Head().NumberU64(2) != initial) {
				t.Fatal("pre-depth missing witness did not remain fenced past 90 seconds")
			}
		})
	}
}
