package main

import (
	"context"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/common"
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
	// One newly verified bridge position makes the stock suffix reachable.
	// The bounded-envelope table separately exercises longer range batches.
	head, target := s.chain[initial], s.chain[initial+33]
	now := time.Unix(int64(head.Time()), 0)
	b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var ranges, step int
	p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
		if _, rangeRequest := kind.([]*types.WorkObjectBlockView); rangeRequest {
			ranges++
			if step < 4 {
				return nil, nil, errors.New("first range unavailable")
			}
		}
		if _, byHeight := query.(*big.Int); byHeight {
			return nil, nil, errors.New("fixture uses range and exact witnesses")
		}
		return s.reply(ctx, h, id, loc, query, kind)
	}
	err := p.followFrontiers(ctx, f, b, func() error { return nil }, func() error { return nil }, func(context.Context) (*pubsub.Message, error) {
		step++
		switch step {
		case 1:
			return beta3Announcement(t, head), nil
		case 2:
			if !b.ready || window.Head().Hash() != head.Hash() {
				t.Fatal("initial successor did not settle")
			}
			now = time.Unix(int64(target.Time()), 0)
			return beta3Announcement(t, target), nil
		case 3, 4:
			if b.ready || window.Head().Hash() != head.Hash() || ranges != 1 {
				t.Fatalf("step %d: premature settlement or optional poll, ranges=%d ready=%t", step, ranges, b.ready)
			}
			fire := func() error { t.Fatal("work advanced while fenced"); return nil }
			c := stockpilot.Candidate{Work: head, Lane: head.AuxPow().PowID(), Identity: head.WorkObjectHeader().PowIdentity()}
			if b.issuedJobGuard(head.Hash(), initial, now, false)(fire) == nil || b.authorizePublication(c, fire) == nil {
				t.Fatal("issuance or publication bypassed the unresolved gate")
			}
			if step == 3 {
				now = now.Add(time.Second)
			} else {
				now = now.Add(3 * time.Second)
			}
			return nil, nil
		default:
			cancel()
			return nil, context.Canceled
		}
	})
	if err != nil || ranges != 2 || !b.ready || window.Head().Hash() != target.Hash() {
		t.Fatalf("bounded next-poll recovery did not settle: ranges=%d ready=%t head=%d err=%v",
			ranges, b.ready, window.Head().NumberU64(common.ZONE_CTX), err)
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
	var episode *frontierRecovery
	p.request = func(ctx context.Context, host host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
		if _, isRange := kind.([]*types.WorkObjectBlockView); isRange {
			return nil, nil, errors.New("range unavailable")
		}
		switch query := query.(type) {
		case *big.Int:
			if step > 1 {
				episode = recoveryFromContext(ctx).recovery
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
	// Two verified positions advance the provisional lane but neither is on
	// the unresolved target's path. They consume rounds without consuming the
	// unsuccessful opportunity allowance.
	if episode == nil || episode.provisional != 2 || episode.relevant != 0 ||
		episode.unsuccessful != recoveryUnsuccessfulLimit+1 ||
		recoveryPolls != episode.unsuccessful+episode.provisional ||
		targetWalks != 1 || b.ready || window.Head().Hash() != competing.Hash() ||
		f.get(common.ZONE_CTX, target.Hash()) != nil {
		t.Fatalf("walks=%d recovery polls=%d ready=%t final head=%s", targetWalks, recoveryPolls, b.ready, window.Head().Hash())
	}
	if err := checkAutomaticRecovery(dir); err == nil {
		t.Fatal("unresolved recovery lost its durable restart refusal")
	}
}
