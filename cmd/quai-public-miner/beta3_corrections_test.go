package main

import (
	"context"
	"errors"
	"math/big"
	"slices"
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

func TestBeta3CandidateSettlesAfterNextPoll(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	n, p, ids := beta3MockPeers(t, 1)
	beta3Connect(t, n, p, ids[0])
	const initial = beta3Knot + 1
	target := s.chain[initial+82]
	initialTime := time.Unix(int64(s.chain[initial].Time()), 0)
	now := initialTime
	b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var ranges, step int
	var installed []uint64
	p.request = func(ctx context.Context, host host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
		if _, rangeRequest := kind.([]*types.WorkObjectBlockView); rangeRequest {
			ranges++
		}
		if _, byHeight := query.(*big.Int); step == 1 && byHeight {
			return nil, nil, errors.New("initial poll unavailable")
		}
		return s.reply(ctx, host, id, loc, query, kind)
	}
	save := func() error {
		installed = append(installed, window.Head().NumberU64(2))
		return nil
	}
	err := p.followFrontiers(ctx, f, b, save, func() error { return nil }, func(context.Context) (*pubsub.Message, error) {
		step++
		switch step {
		case 1:
			return beta3Announcement(t, s.chain[initial]), nil
		case 2:
			if !b.ready || window.Head().NumberU64(2) != initial {
				t.Fatal("initial successor did not settle")
			}
			now = time.Unix(int64(target.Time()), 0)
			if due := initialTime.Add(4 * time.Second); now.Before(due) {
				now = due
			}
			return beta3Announcement(t, target), nil
		case 3, 4, 5, 6, 7:
			height := initial + uint64(min(step-2, 4))*10
			if b.ready || window.Head().NumberU64(2) != height {
				t.Fatalf("step %d: recovery fence=%t height=%d, want fenced at %d", step, !b.ready, window.Head().NumberU64(2), height)
			}
			work := window.Head()
			c := stockpilot.Candidate{Work: work, Lane: work.AuxPow().PowID(), Identity: work.WorkObjectHeader().PowIdentity()}
			guard := b.issuedJobGuard(work.Hash(), height, now, false)
			if err := guard(func() error { t.Fatal("dispatch while unsettled"); return nil }); err == nil {
				t.Fatal("missing issuance fence")
			}
			if err := b.authorizePublication(c, func() error { t.Fatal("publication while unsettled"); return nil }); err == nil {
				t.Fatal("missing publication fence")
			}
			switch step {
			case 6:
				now = now.Add(time.Second)
			case 7:
				if ranges != 4 {
					t.Fatalf("between polls, got %d range invocations, want 4", ranges)
				}
				now = now.Add(3 * time.Second)
			default:
				now = now.Add(4 * time.Second)
			}
			return nil, nil
		default:
			cancel()
			return nil, context.Canceled
		}
	})
	want := []uint64{initial, initial + 10, initial + 20, initial + 30, initial + 40, initial + 82}
	if err != nil || !slices.Equal(installed, want) || ranges != 5 || !b.ready || window.Head().Hash() != target.Hash() {
		t.Fatalf("bounded recovery did not settle: installed=%v ranges=%d ready=%t err=%v", installed, ranges, b.ready, err)
	}
}

func TestBeta3CandidateOrdersPendingBridges(t *testing.T) {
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

func TestBeta3CandidateExhaustsUnrelatedRecovery(t *testing.T) {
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
	if targetWalks != 1 || recoveryPolls != 13 || b.ready || window.Head().Hash() != competing.Hash() {
		t.Fatalf("walks=%d recovery polls=%d ready=%t final head=%s", targetWalks, recoveryPolls, b.ready, window.Head().Hash())
	}
	if err := checkAutomaticRecovery(dir); err == nil {
		t.Fatal("unresolved recovery lost its durable restart refusal")
	}
}
