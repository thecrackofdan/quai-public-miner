package main

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/dominant-strategies/go-quai/internal/stockpilot"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
)

func TestBeta3BoundedRecoveryEnvelope(t *testing.T) {
	s := readBeta3Stock(t)
	t.Run("128_requires_longer_stock_capture", func(t *testing.T) {
		if s.chain[beta3Knot+1+128] == nil {
			t.Skip("pinned stock capture ends before the 128-height target")
		}
		t.Fatal("extend the measured envelope when a longer stock capture is available")
	})
	for _, tc := range []struct {
		name            string
		gap             uint64
		rangeEvery      int
		byHeight        bool
		emptyRounds     bool
		slowOptional    bool
		failedStride    int
		missingExact    bool
		emptyThroughout bool
		wantUnavailable bool
		wantDepth       bool
		stopAtStale     bool
	}{
		{name: "31_exact", gap: 31},
		{name: "32_exact", gap: 32},
		{name: "33_range_only", gap: 33, rangeEvery: 1},
		{name: "42_by_height_only", gap: 42, byHeight: true},
		{name: "42_combined_slow_optional", gap: 42, rangeEvery: 1, byHeight: true, slowOptional: true},
		{name: "64_partial_range", gap: 64, rangeEvery: 2, byHeight: true},
		{name: "64_intermittent_empty", gap: 64, rangeEvery: 1, emptyRounds: true},
		{name: "64_range_only", gap: 64, rangeEvery: 1},
		{name: "64_by_height_only", gap: 64, byHeight: true},
		{name: "64_by_height_intermittent_failures", gap: 64, byHeight: true, failedStride: 6, stopAtStale: true},
		{name: "64_by_height_slow_honest", gap: 64, byHeight: true, slowOptional: true},
		{name: "82_exceeds_provisional_lane", gap: 82, rangeEvery: 1, byHeight: true, wantDepth: true},
		{name: "persistent_no_eligible_peers", gap: 42, emptyThroughout: true, wantUnavailable: true},
		{name: "persistent_unavailable_before_depth", gap: 42, missingExact: true, wantUnavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, window := s.frontier(t)
			n, p, ids := beta3MockPeers(t, 1)
			beta3Connect(t, n, p, ids[0])
			const initial = beta3Knot + 1
			target := s.chain[initial+tc.gap]
			now := time.Unix(int64(s.chain[initial].Time()), 0)
			b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}, templates: make(map[types.PowID]*types.AuxTemplate)}
			var step, saves int
			var checkpointDir string
			var maxCheckpoint int
			if tc.wantUnavailable || tc.name == "64_by_height_only" {
				checkpointDir = t.TempDir()
				if err := recordReviewRequired(checkpointDir); err != nil {
					t.Fatal(err)
				}
			}
			var announced, firstAdvance, installed, fresh, templateAt time.Time
			payout := common.HexToAddress("0x00000000000000000000000000000000000000aa", zone)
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
					if step == 1 || ranged && (tc.rangeEvery == 0 || (step-2)%tc.rangeEvery != 0) || byHeight && (!tc.byHeight || tc.failedStride > 0 && step%tc.failedStride == 0) {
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
				height := window.Head().NumberU64(2)
				if height > initial && firstAdvance.IsZero() {
					firstAdvance = now
				}
				if window.Head().Hash() == target.Hash() && installed.IsZero() {
					installed = now
				}
				if checkpointDir != "" {
					if err := saveFrontierCheckpoint(checkpointDir, s.chain[beta3Knot].Hash(), beta3Knot, window.Headers(), f); err != nil {
						return err
					}
					raw, err := os.ReadFile(filepath.Join(checkpointDir, "verified-window.json"))
					if err != nil {
						return err
					}
					maxCheckpoint = max(maxCheckpoint, len(raw))
					var saved struct {
						Heads [3]common.Hash `json:"selected_frontier"`
					}
					if err := json.Unmarshal(raw, &saved); err != nil || saved.Heads[common.ZONE_CTX] != window.Head().Hash() {
						t.Fatalf("checkpoint differs from last good installed frontier: %v", err)
					}
				}
				return nil
			}, func() error { return nil }, func(context.Context) (*pubsub.Message, error) {
				step++
				switch step {
				case 1:
					return beta3Announcement(t, s.chain[initial]), nil
				case 2:
					if tc.emptyThroughout {
						if err := n.DisconnectPeers(p.host.ID(), ids[0]); err != nil {
							t.Fatal(err)
						}
					}
					now = time.Unix(int64(target.Time()), 0)
					announced = now
					return beta3Announcement(t, target), nil
				default:
					if step == 70 || (!installed.IsZero() && b.ready) {
						if b.ready {
							fresh = now
							if _, err := b.GetPendingHeader(types.Kawpow, payout, nil, 0); err == nil {
								t.Fatal("work issued before a signed template was available")
							}
							for height := initial + tc.gap; height <= initial+100; height++ {
								stock := s.chain[height]
								if stock == nil {
									continue
								}
								template := stock.AuxPow().ConvertToTemplate()
								if !core.PublicAuxTemplateFresh(template, now) {
									continue
								}
								b.remember(template)
								work, guard, _, err := b.GetPendingHeaderForAttributedSubmission(types.Kawpow, payout, nil, 0)
								if err != nil || work.ParentHash(2) != window.Head().Hash() {
									t.Fatalf("fresh template failed to bind to the selected frontier: %v", err)
								}
								if err := guard(func() error { return nil }); err != nil {
									t.Fatalf("issued work guard rejected qualified work: %v", err)
								}
								templateAt = now
								if os.Getenv("QUAI_BETA3_LOOPBACK_NOTIFY") == "1" && tc.name == "64_by_height_only" {
									checkRecoveryNotification(t, b, announced)
								}
								break
							}
						}
						cancel()
						return nil, context.Canceled
					}
					if installed.IsZero() || !core.PublicMiningHeadFresh(window.Head(), now) {
						if b.ready {
							t.Fatal("unresolved or stale target reopened frontier readiness")
						}
						head := window.Head()
						guard := b.issuedJobGuard(head.Hash(), head.NumberU64(common.ZONE_CTX), now, false)
						fire := func() error { t.Fatal("dispatch while fenced"); return nil }
						candidate := stockpilot.Candidate{Work: head, Lane: head.AuxPow().PowID(), Identity: head.WorkObjectHeader().PowIdentity()}
						if guard(fire) == nil || b.authorizePublication(candidate, fire) == nil {
							t.Fatal("work or publication guard reopened while fenced")
						}
					}
					if tc.stopAtStale && !installed.IsZero() {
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
			t.Logf("gap=%d elapsed=%s range_rounds=%d successor_rounds=%d dispatch_range/by_height/exact=%d/%d/%d io_errors_range/by_height/exact=%d/%d/%d verified=%d saved=%d max_checkpoint_bytes=%d selected=%d installed=%d ready=%t err=%v",
				tc.gap, now.Sub(announced), snapshot.Operations["range_recovery"].Count, snapshot.Operations["optional_poll"].Count,
				stats["range.zone.dispatched"], stats["by_height.zone.dispatched"], stats["exact.zone.dispatched"],
				stats["range.zone.io_error"], stats["by_height.zone.io_error"], stats["exact.zone.io_error"],
				snapshot.Operations["verified_admission"].Count, saves, maxCheckpoint, f.get(2, heads[2]).NumberU64(2), window.Head().NumberU64(2), b.ready, err)
			if tc.wantDepth {
				if !errors.Is(err, errFrontierDepth) || !strings.Contains(err.Error(), "provisional forward position allowance") ||
					b.ready || window.Head().Hash() == target.Hash() || window.Head().NumberU64(2) > initial+32 {
					t.Fatalf("expected review-required at the provisional ceiling: installed=%d ready=%t err=%v", window.Head().NumberU64(2), b.ready, err)
				}
				return
			}
			if tc.wantUnavailable {
				if !errors.Is(err, errFrontierWitnessUnavailable) || !strings.Contains(err.Error(), "unsuccessful opportunity allowance") ||
					b.ready || saves != 1 || checkAutomaticRecovery(checkpointDir) == nil || window.Head().NumberU64(2) != initial {
					t.Fatalf("expected bounded witness refusal and an unchanged head: ready=%t err=%v", b.ready, err)
				}
				if tc.emptyThroughout && !strings.Contains(err.Error(), "ordinary_dispatch=0") {
					t.Fatalf("empty peer sets should not consume dispatches: %v", err)
				}
				return
			}
			if err != nil || installed.IsZero() || b.ready == tc.stopAtStale {
				t.Fatalf("unexpected catch-up result: ready=%t installed=%t err=%v", b.ready, !installed.IsZero(), err)
			}
			milestone := func(at time.Time) string {
				if at.IsZero() {
					return "unavailable in fixture at the observed time"
				}
				return at.Sub(announced).String()
			}
			t.Logf("installation evidence gap=%d first_advancement=%s target_installation=%s fresh_frontier=%s signed_template_and_work_guard=%s",
				tc.gap, milestone(firstAdvance), milestone(installed), milestone(fresh), milestone(templateAt))
			if tc.stopAtStale && (window.Head().Hash() != target.Hash() || core.PublicMiningHeadFresh(window.Head(), now) || !fresh.IsZero() || !templateAt.IsZero()) {
				t.Fatal("interrupted recovery must install its exact stale target and remain fenced")
			}
			if tc.name == "64_by_height_only" && (!fresh.After(installed) || templateAt.Before(fresh)) {
				t.Fatal("by-height-only fixture must install its stale target before reaching a fresh successor with a signed template")
			}
		})
	}
}

func TestBeta3BoundedRecoveryOrdersPendingBridges(t *testing.T) {
	s := readBeta3Stock(t)
	for _, farFirst := range []bool{false, true} {
		name := "near_arrival_first"
		if farFirst {
			name = "far_arrival_first"
		}
		t.Run(name, func(t *testing.T) {
			f, window := s.frontier(t)
			n, p, ids := beta3MockPeers(t, 1)
			const initial = 11479125
			if err := f.followPath(context.Background(), s.chain[initial-1], s.fetch); err != nil {
				t.Fatal(err)
			}
			if err := f.selectWindow(window); err != nil {
				t.Fatal(err)
			}
			near, far := s.chain[initial+10], s.chain[initial+42]
			arrivals := []*types.WorkObject{near, far}
			if farFirst {
				arrivals[0], arrivals[1] = arrivals[1], arrivals[0]
			}
			now := time.Unix(int64(s.chain[initial].Time()), 0)
			b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var firstQuery common.Hash
			p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
				hash, exact := query.(common.Hash)
				if _, rangeQuery := kind.([]*types.WorkObjectBlockView); !exact || rangeQuery {
					return nil, nil, errors.New("optional replies disabled")
				}
				if firstQuery == (common.Hash{}) && loc.Context() == common.ZONE_CTX {
					firstQuery = hash
				}
				return s.reply(ctx, h, id, loc, query, kind)
			}
			step := 0
			err := p.followFrontiers(ctx, f, b, func() error { return nil }, func() error { return nil }, func(context.Context) (*pubsub.Message, error) {
				step++
				switch step {
				case 1:
					return beta3Announcement(t, s.chain[initial]), nil
				case 2, 3:
					w := arrivals[step-2]
					// Freeze delivery until both screened announcements are
					// pending, regardless of their arrival order.
					now = time.Unix(int64(far.Time()), 0).Add(-15 * time.Second)
					if !core.PublicMiningHeadFresh(w, now) {
						t.Fatal("archive announcement is outside the scripted freshness window")
					}
					return beta3Announcement(t, w), nil
				case 4:
					if b.ready || f.get(2, near.Hash()) != nil || f.get(2, far.Hash()) != nil {
						t.Fatal("pending observations settled while all peers were unavailable")
					}
					beta3Connect(t, n, p, ids[0])
					now = now.Add(4 * time.Second)
					return nil, nil
				default:
					cancel()
					return nil, context.Canceled
				}
			})
			if err != nil || firstQuery != near.ParentHash(2) || !b.ready || window.Head().Hash() != far.Hash() {
				t.Fatalf("pending priority/recovery failed: first=%s want=%s ready=%t height=%d err=%v",
					firstQuery, near.ParentHash(2), b.ready, window.Head().NumberU64(2), err)
			}
		})
	}
}

func TestBeta3BoundedRecoveryUnrelatedAndRepeatedObservations(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	const initial = 11479129
	if err := f.followPath(context.Background(), s.chain[initial-1], s.fetch); err != nil {
		t.Fatal(err)
	}
	if err := f.selectWindow(window); err != nil {
		t.Fatal(err)
	}
	target := s.chain[initial+42]
	competing := s.objects[2][common.HexToHash("0x627e1c606c675e954c707e3791b6f503716a956ea1b800b7d5851fd2ab82c603")]
	competingParent := s.objects[2][competing.ParentHash(2)]
	n, p, ids := beta3MockPeers(t, 1)
	beta3Connect(t, n, p, ids[0])
	now := time.Unix(int64(s.chain[initial].Time()), 0)
	b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	if err := recordReviewRequired(dir); err != nil {
		t.Fatal(err)
	}
	var step, targetWalks, recoveryPolls int
	p.request = func(ctx context.Context, host host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
		if _, isRange := kind.([]*types.WorkObjectBlockView); isRange {
			return nil, nil, errors.New("range unavailable")
		}
		switch query := query.(type) {
		case *big.Int:
			if step > 1 {
				recoveryPolls++
			}
			switch {
			case step >= 3 && query.Uint64() == competingParent.NumberU64(2):
				return competingParent.ConvertToBlockView(), nil, nil
			case step >= 3 && query.Uint64() == competing.NumberU64(2):
				return competing.ConvertToBlockView(), nil, nil
			default:
				return nil, nil, errors.New("forward successor unavailable")
			}
		case common.Hash:
			if loc.Context() == common.ZONE_CTX && query == target.ParentHash(2) {
				targetWalks++
			}
		}
		return s.reply(ctx, host, id, loc, query, kind)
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
		default:
			now = now.Add(4 * time.Second)
			if b.ready {
				t.Fatal("unresolved deep observation lost its fence")
			}
		}
		if step == 18 {
			cancel()
			return nil, context.Canceled
		}
		return beta3Announcement(t, target), nil
	})
	var review *reviewedFrontierError
	if !errors.As(err, &review) || !errors.Is(err, errFrontierDepth) || review.hash != target.Hash() {
		t.Fatalf("persistent unrelated recovery did not require review: %v", err)
	}
	// These unrelated forward objects spend two provisional slots, but
	// cannot give the target an authenticated bridge or refund failed rounds.
	if targetWalks != 1 || recoveryPolls != 15 || b.ready || window.Head().Hash() != competing.Hash() {
		t.Fatalf("walks=%d recovery polls=%d ready=%t final head=%s", targetWalks, recoveryPolls, b.ready, window.Head().Hash())
	}
	if err := checkAutomaticRecovery(dir); err == nil {
		t.Fatal("unresolved recovery lost its durable restart refusal")
	}
}

func TestBeta3BoundedRecoveryPendingBurstAndRestartRefusal(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	_, p, _ := beta3MockPeers(t, 0)
	p.request = func(context.Context, host.Host, peer.ID, common.Location, any, any) (any, []byte, error) {
		t.Fatal("request dispatched with no peers")
		return nil, nil, errors.New("unreachable")
	}
	initial := beta3Knot + 1
	now := time.Unix(int64(s.chain[initial].Time()), 0)
	// Replay the announcements as one burst. Select a stock span whose
	// timestamps all fit the observation freshness window at the same time.
	var burst []*types.WorkObject
	var arrival time.Time
	for height := initial + 2; s.chain[height+core.PublicMiningHistory] != nil; height++ {
		var candidates []*types.WorkObject
		latest := time.Time{}
		for i := uint64(0); i <= core.PublicMiningHistory; i++ {
			w := s.chain[height+i]
			candidates = append(candidates, w)
			if stamp := time.Unix(int64(w.Time()), 0); stamp.After(latest) {
				latest = stamp
			}
		}
		at := latest.Add(-15 * time.Second)
		if slices.IndexFunc(candidates, func(w *types.WorkObject) bool { return !core.PublicMiningHeadFresh(w, at) }) == -1 {
			burst, arrival = candidates, at
			break
		}
	}
	if len(burst) != core.PublicMiningHistory+1 {
		t.Fatal("stock capture lacks a complete fresh observation burst")
	}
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
		now = arrival
		return beta3Announcement(t, burst[step-2]), nil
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
