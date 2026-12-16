package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	"google.golang.org/protobuf/proto"
)

func TestBeta3ExactContinuitySlowHonestPeer(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	n, p, ids := beta3MockPeers(t, 1)
	beta3Connect(t, n, p, ids[0])
	// The trace measures complete 12-second production work contexts using
	// real time. The peer responds honestly to every request that can finish.
	p.requestClock, p.requestWait = nil, nil
	ctx := context.Background()
	start := time.Now()
	target := s.chain[beta3Knot+31]
	r := newFrontierRecovery(start, window.Head())
	state := &recoveryCandidate{}
	r.candidates[target.Hash()] = state
	startQuery := make([]common.Hash, 3)
	replies := make([]int, 3)
	var attempt int
	var settled bool
	p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
		if startQuery[attempt] == (common.Hash{}) {
			startQuery[attempt] = query.(common.Hash)
		}
		pause := time.NewTimer(450 * time.Millisecond)
		defer pause.Stop()
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-pause.C:
			replies[attempt]++
			return s.reply(ctx, h, id, loc, query, kind)
		}
	}
	for attempt = 0; attempt < len(replies) && !settled; attempt++ {
		work, cancel := r.work(ctx, time.Now, false)
		err := p.tryRecovery(work, f, r, target, unscreenedOrder, func(common.Hash) { settled = true })
		cancel()
		if err != nil || attempt == 0 && (!errors.Is(state.last, context.DeadlineExceeded) || settled || r.admissions != 0) {
			t.Fatalf("attempt %d: %v / %v", attempt, err, state.last)
		}
	}
	t.Logf("elapsed=%s complete_stock_replies=%v dispatches=%d verified_admissions=%d first_queries=%v", time.Since(start), replies, r.ordinaryDispatches, r.admissions, startQuery)
	if !settled || f.get(common.ZONE_CTX, target.Hash()) == nil || r.admissions != 31 || startQuery[0] == startQuery[1] ||
		r.retrievalHits < 26 || r.retrievedObjects != 0 || r.retrievedBytes != 0 || r.peakRetrievedObjects > 32 {
		t.Fatal("expected resumed exact retrieval and full stock admission within three unchanged work slices")
	}
	t.Logf("retained hits=%d peak_retained_objects=%d peak_retained_wire_bytes=%d", r.retrievalHits, r.peakRetrievedObjects, r.peakRetrievedBytes)
}

func TestBeta3FinalContinuityPacedCompetitors(t *testing.T) {
	s := readBeta3Stock(t)
	for _, withEarlier := range []bool{true, false} {
		f, window := s.frontier(t)
		n, p, ids := beta3MockPeers(t, 2)
		for _, id := range ids {
			beta3Connect(t, n, p, id)
		}
		p.requestClock, p.requestWait = nil, nil
		ctx := context.Background()
		earlier, later := s.chain[beta3Knot+42], s.chain[beta3Knot+43]
		ordered := []*types.WorkObject{later}
		if withEarlier {
			ordered = []*types.WorkObject{earlier, later}
		}
		for _, candidate := range ordered {
			if err := core.VerifyPublicMiningCommitment(candidate); err != nil {
				t.Fatal(err)
			}
		}
		states := make(map[common.Hash]*recoveryCandidate)
		for _, candidate := range ordered {
			var depth *frontierDepthError
			if err := f.followPath(ctx, candidate, s.fetch); !errors.As(err, &depth) {
				t.Fatalf("missing bounded dependency: %v", err)
			}
			states[candidate.Hash()] = &recoveryCandidate{depth: depth, last: depth}
		}
		// Keep an authenticated bridge and a substantial remaining suffix,
		// without making this real-wall-clock fairness assertion depend on
		// a maximal-depth verification finishing under race instrumentation.
		if err := f.followPath(ctx, s.chain[beta3Knot+23], s.fetch); err != nil {
			t.Fatal(err)
		}
		r := newFrontierRecovery(time.Now(), window.Head())
		r.candidates = states
		slow := states[earlier.Hash()]
		laterReads, earlierReads := 0, 0
		p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, ask, kind any) (any, []byte, error) {
			if withEarlier && recoveryFromContext(ctx).candidate == slow {
				earlierReads++
				timer := time.NewTimer(4 * time.Second)
				defer timer.Stop()
				select {
				case <-ctx.Done():
					return nil, nil, ctx.Err()
				case <-timer.C:
					return nil, nil, context.DeadlineExceeded
				}
			}
			laterReads++
			return s.reply(ctx, h, id, loc, ask, kind)
		}
		b := &miningBackend{window: window, now: time.Now, timing: &frontierTiming{}}
		start := time.Now()
		err := p.finalRecovery(ctx, f, b, r, ordered, func(hash common.Hash) { delete(states, hash) }, "review probe")
		admitted := f.get(common.ZONE_CTX, later.Hash()) != nil
		t.Logf("with_earlier=%t elapsed=%s later_reads=%d attempts=%d later_fully_verified=%t err=%v", withEarlier, time.Since(start), laterReads, r.attempts, admitted, err)
		if withEarlier && (err != nil || !admitted || len(states) != 0 || earlierReads == 0) {
			t.Fatal("expected later path to finish and legitimately resolve its verified ancestor")
		}
		if !withEarlier && (err != nil || !admitted) {
			t.Fatal("expected the same later path to verify with the whole settlement window")
		}
	}
}

// Drive the follower from an empty ledger with stock observations and eight
// connected but unavailable mock sources. No internal accounting is seeded.
func TestBeta3ContinuityNaturalDispatchExhaustion(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	n, p, ids := beta3MockPeers(t, 8)
	for _, id := range ids {
		beta3Connect(t, n, p, id)
	}
	initial := uint64(beta3Knot + 1)
	now := time.Unix(int64(s.chain[initial].Time()), 0)
	b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var rounds, dispatches, saves int
	p.request = func(ctx context.Context, _ host.Host, _ peer.ID, _ common.Location, _, _ any) (any, []byte, error) {
		dispatches++
		return nil, nil, errors.New("sandbox stock witness unavailable")
	}
	err := p.followFrontiers(ctx, f, b, func() error { saves++; return nil }, func() error { return nil }, func(context.Context) (*pubsub.Message, error) {
		rounds++
		if rounds == 1 {
			return beta3Announcement(t, s.chain[initial]), nil
		}
		if rounds >= 13 {
			cancel()
			return nil, context.Canceled
		}
		block := s.chain[initial+uint64(rounds)+1]
		stamp := time.Unix(int64(block.Time()), 0)
		now = now.Add(4 * time.Second)
		if earliest := stamp.Add(-15 * time.Second); now.Before(earliest) {
			now = earliest
		}
		if !core.PublicMiningHeadFresh(block, now) {
			t.Fatal("fixture observation must be in the freshness window")
		}
		return beta3Announcement(t, block), nil
	})
	t.Logf("handoffs=%d total_subscription_steps=%d checkpoints=%d err=%v", dispatches, rounds, saves, err)
	if err == nil || !strings.Contains(err.Error(), "ordinary dispatch allowance exhausted") ||
		dispatches != 512 || b.ready || saves != 1 || window.Head().NumberU64(2) != initial {
		t.Fatal("expected natural dispatch exhaustion while still fenced")
	}
}

func TestBeta3ContinuityLateAvailabilityAndEmptyPending(t *testing.T) {
	s := readBeta3Stock(t)
	for _, name := range []string{"last_ordinary_opportunity", "stale_empty_pending"} {
		t.Run(name, func(t *testing.T) {
			f, window := s.frontier(t)
			n, p, ids := beta3MockPeers(t, 1)
			initial := uint64(beta3Knot + 1)
			target := s.chain[initial+31]
			now := time.Unix(int64(s.chain[initial].Time()), 0)
			b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var observed *frontierRecovery
			var step, saves int
			p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
				work := recoveryFromContext(ctx)
				if work.final {
					t.Fatal("last ordinary opportunity fixture unexpectedly entered final")
				}
				if work.recovery != nil {
					observed = work.recovery
				}
				return s.reply(ctx, h, id, loc, query, kind)
			}
			err := p.followFrontiers(ctx, f, b, func() error { saves++; return nil }, func() error { return nil }, func(context.Context) (*pubsub.Message, error) {
				step++
				if step == 1 {
					return beta3Announcement(t, s.chain[initial]), nil
				}
				if name == "stale_empty_pending" {
					if step == 6 {
						cancel()
						return nil, context.Canceled
					}
					now = now.Add(100 * time.Second)
					return nil, nil
				}
				if step == 2 {
					now = time.Unix(int64(target.Time()), 0)
					return beta3Announcement(t, target), nil
				}
				if step == 15 {
					cancel()
					return nil, context.Canceled
				}
				if b.ready {
					t.Fatal("unresolved candidate lost the fence")
				}
				now = now.Add(4 * time.Second)
				if step == 14 {
					beta3Connect(t, n, p, ids[0])
				}
				return nil, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if name == "stale_empty_pending" {
				if observed != nil || b.ready || saves != 1 || window.Head().NumberU64(2) != initial {
					t.Fatal("stale empty frontier started an episode or changed its verified installation")
				}
				t.Log("stale empty frontier remained fenced across 400 logical seconds with no recovery episode")
				return
			}
			if observed == nil || observed.optional != 13 || observed.unsuccessful != 12 || saves != 2 || window.Head().Hash() != target.Hash() {
				t.Fatalf("late connectivity did not settle on the last opportunity; observed=%+v saves=%d installed=%d", observed, saves, window.Head().NumberU64(2))
			}
			t.Logf("stock target installed on ordinary round %d after %d unsuccessful opportunities with %d dispatches", observed.optional, observed.unsuccessful, observed.ordinaryDispatches)
		})
	}
}

func TestBeta3ContinuationRejectsInconsistentReplyAndSurvivesPeerChurn(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	n, p, ids := beta3MockPeers(t, 2)
	beta3Connect(t, n, p, ids[0])
	fault := s.chain[beta3Knot+12]
	bad := types.CopyWorkObject(fault)
	bad.SetParentHash(common.Hash{1}, common.ZONE_CTX)
	target := s.chain[beta3Knot+21]
	if bad.Hash() != fault.Hash() || core.VerifyPublicMiningCommitment(bad) == nil {
		t.Fatal("fixture failed to isolate the commitment mismatch")
	}
	now := time.Now()
	ctx := context.Background()
	r := newFrontierRecovery(now, window.Head())
	state := &recoveryCandidate{}
	r.candidates[target.Hash()] = state
	var badReplies, hitsBefore int
	var resumedFirst common.Hash
	p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, q, kind any) (any, []byte, error) {
		if id == ids[0] && loc.Context() == common.ZONE_CTX && q == fault.Hash() {
			badReplies++
			return bad.ConvertToBlockView(), nil, nil
		}
		if id == ids[1] && resumedFirst == (common.Hash{}) {
			resumedFirst = q.(common.Hash)
		}
		return s.reply(ctx, h, id, loc, q, kind)
	}
	settled := false
	attempt := func() {
		work, stop := r.work(ctx, time.Now, false)
		defer stop()
		if err := p.tryRecovery(work, f, r, target, unscreenedOrder, func(common.Hash) { settled = true }); err != nil {
			t.Fatal(err)
		}
	}
	attempt()
	if settled || badReplies != 1 || r.retrievedObjects == 0 || r.admissions != 0 ||
		state.retrieved[fault.Hash()].work != nil || f.get(2, fault.Hash()) != nil {
		t.Fatal("inconsistent reply was retained or admitted, or prior authenticated material was lost")
	}
	hitsBefore = r.retrievalHits
	if err := n.DisconnectPeers(p.host.ID(), ids[0]); err != nil {
		t.Fatal(err)
	}
	beta3Connect(t, n, p, ids[1])
	attempt()
	if !settled || resumedFirst != fault.Hash() || r.retrievalHits <= hitsBefore ||
		f.get(2, target.Hash()) == nil || f.get(2, fault.Hash()).SealHash() != fault.SealHash() ||
		r.retrievedBytes != 0 {
		t.Fatal("recovery failed to resume at the rejected link with an honest alternate")
	}
}

func TestBeta3ContinuationSharesPendingWireAllowance(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	ctx := context.Background()
	target := s.chain[beta3Knot+5]
	r := newFrontierRecovery(time.Now(), window.Head())
	state := &recoveryCandidate{}
	r.candidates[target.Hash()] = state
	r.pendingBytes = frontierBytes - 1
	work, stop := r.work(ctx, time.Now, false)
	defer stop()
	attempt := func() error {
		return f.followPath(recoveryCandidateContext(work, state), target, s.fetch)
	}
	if err := attempt(); !errors.Is(err, errRecoveryRetrievalBudget) || r.retrievedObjects != 0 ||
		r.retrievedBytes != 0 || f.get(2, target.Hash()) != nil {
		t.Fatalf("full pending wire budget must prevent retaining or admitting the requested view: %v", err)
	}
	r.pendingBytes = 0
	if err := attempt(); err != nil || f.get(2, target.Hash()) == nil || r.retrievedBytes != 0 {
		t.Fatalf("available shared space should allow stock verification: %v", err)
	}
}

func TestBeta3ContinuityReclaimsOldestTrailWithoutDroppingCandidate(t *testing.T) {
	s := readBeta3Stock(t)
	first, second := s.chain[beta3Knot+2], s.chain[beta3Knot+3]
	r := newFrontierRecovery(time.Now(), s.chain[beta3Knot])
	older, newer := &recoveryCandidate{lastAttempt: 1}, &recoveryCandidate{lastAttempt: 2}
	r.candidates[first.Hash()] = older
	r.candidates[second.Hash()] = newer
	ctx := context.Background()
	retain := func(candidate *recoveryCandidate, witness *types.WorkObject) {
		t.Helper()
		work, stop := r.work(ctx, time.Now, false)
		defer stop()
		w := recoveryFromContext(recoveryCandidateContext(work, candidate))
		if _, err := w.exactZoneParent(work, s.fetch, witness.Hash(), witness.NumberU64(common.ZONE_CTX)); err != nil {
			t.Fatal(err)
		}
	}
	firstView, err := first.ConvertToBlockView().ProtoEncode()
	if err != nil {
		t.Fatal(err)
	}
	secondView, err := second.ConvertToBlockView().ProtoEncode()
	if err != nil {
		t.Fatal(err)
	}
	available := max(proto.Size(firstView), proto.Size(secondView))
	r.pendingBytes = frontierBytes - available
	retain(older, first)
	retain(newer, second)
	if len(r.candidates) != 2 || older.retrievedBytes != 0 || newer.retrievedBytes == 0 ||
		r.retrievedObjects != 1 || r.pendingBytes+r.retrievedBytes > frontierBytes {
		t.Fatal("byte pressure must reclaim optional material and retain both unresolved candidates")
	}
}

func TestBeta3ContinuitySchedulingIdentityAfterPendingChanges(t *testing.T) {
	s := readBeta3Stock(t)
	f, _ := s.frontier(t)
	early, continued, added := s.chain[beta3Knot+4], s.chain[beta3Knot+6], s.chain[beta3Knot+3]
	pending := map[common.Hash]*types.WorkObject{early.Hash(): early, continued.Hash(): continued}
	ordered := resumeRecoveryOrder(f.orderedObservations(pending), continued.Hash())
	if ordered[0].Hash() != continued.Hash() {
		t.Fatal("saved candidate did not get first opportunity")
	}
	pending[added.Hash()] = added
	ordered = resumeRecoveryOrder(f.orderedObservations(pending), continued.Hash())
	if ordered[0].Hash() != continued.Hash() || len(ordered) != 3 {
		t.Fatal("optional discovery displaced the saved candidate during a resnapshot")
	}
}

func TestBeta3ContinuationRevalidatesRejectedBodyWithoutRefetchingSuffix(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	n, p, ids := beta3MockPeers(t, 2)
	for _, id := range ids {
		beta3Connect(t, n, p, id)
	}
	baseline := s.chain[beta3Knot+5]
	corrupted := types.CopyWorkObject(baseline)
	corrupted.Body().SetUncles([]*types.WorkObjectHeader{s.chain[beta3Knot].WorkObjectHeader()})
	if corrupted.Hash() != baseline.Hash() || core.VerifyPublicMiningCommitment(corrupted) != nil ||
		types.CalcUncleHash(corrupted.Uncles()) == baseline.UncleHash() {
		t.Fatal("fixture must isolate full body verification")
	}
	target := s.chain[beta3Knot+9]
	r := newFrontierRecovery(time.Now(), window.Head())
	r.candidates[target.Hash()] = &recoveryCandidate{}
	badSource := peer.ID("")
	var parentReads, invalidBodies int
	p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, q, kind any) (any, []byte, error) {
		if loc.Context() == common.ZONE_CTX && q == target.ParentHash(common.ZONE_CTX) {
			parentReads++
		}
		if loc.Context() == common.ZONE_CTX && q == baseline.Hash() {
			if badSource == "" {
				badSource = id
			}
			if id == badSource {
				invalidBodies++
				return corrupted.ConvertToBlockView(), nil, nil
			}
		}
		return s.reply(ctx, h, id, loc, q, kind)
	}
	settled := false
	attempt := func() {
		work, stop := r.work(context.Background(), time.Now, false)
		defer stop()
		if err := p.tryRecovery(work, f, r, target, unscreenedOrder, func(common.Hash) { settled = true }); err != nil {
			t.Fatal(err)
		}
	}
	attempt()
	if settled || invalidBodies != 1 || f.get(common.ZONE_CTX, baseline.Hash()) != nil {
		t.Fatal("authenticated body with invalid consensus data entered the graph")
	}
	attempt()
	if !settled || parentReads != 1 || invalidBodies != 1 || f.get(common.ZONE_CTX, target.Hash()) == nil {
		t.Fatalf("expected one targeted refetch from the alternate peer: settled=%v exact_tip_parent_reads=%d invalid_bodies=%d", settled, parentReads, invalidBodies)
	}
}
