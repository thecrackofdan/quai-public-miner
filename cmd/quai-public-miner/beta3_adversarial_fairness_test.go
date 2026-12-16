package main

import (
	"context"
	"errors"

	"github.com/dominant-strategies/go-quai/core"
	"slices"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
)

func TestBeta3AdversarialSlowExactCandidate(t *testing.T) {
	testBeta3AdversarialSlowCandidate(t)
}

func TestBeta3AdversarialFinalWindowAfterOrdinaryExpiry(t *testing.T) {
	stock := readBeta3Stock(t)
	f, window := stock.frontier(t)
	const headHeight = 11479116
	initial, target := stock.chain[headHeight], stock.chain[headHeight+1]
	if target.ParentHash(common.ZONE_CTX) != initial.Hash() {
		t.Fatal("fixture target is not the immediate successor")
	}
	if order, err := f.order(target); err != nil || order != common.PRIME_CTX {
		t.Fatalf("fixture needs a Prime witness: order=%d err=%v", order, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := f.followPath(ctx, stock.chain[headHeight-1], stock.fetch); err != nil {
		t.Fatal(err)
	}
	if err := f.selectWindow(window); err != nil {
		t.Fatal(err)
	}
	net, p, ids := beta3MockPeers(t, 1)
	beta3Connect(t, net, p, ids[0])
	now := time.Unix(int64(target.Time()), 0)
	b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
	var ordinary, final, checkpoints, step int
	var remaining time.Duration
	p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
		work := recoveryFromContext(ctx)
		hash, _ := query.(common.Hash)
		if loc.Context() == common.PRIME_CTX && hash == target.Hash() {
			if !work.final {
				ordinary++
				return nil, nil, errors.New("ordinary witness withheld")
			}
			final++
			deadline, _ := ctx.Deadline()
			remaining = time.Until(deadline)
		}
		return stock.reply(ctx, h, id, loc, query, kind)
	}
	err := p.followFrontiers(ctx, f, b, func() error { checkpoints++; return nil }, func() error { return nil },
		func(context.Context) (*pubsub.Message, error) {
			step++
			switch step {
			case 1:
				return beta3Announcement(t, initial), nil
			case 2:
				return beta3Announcement(t, target), nil
			case 3:
				if b.ready || ordinary != 1 {
					t.Fatalf("before expiry: ready=%t ordinary=%d", b.ready, ordinary)
				}
				now = now.Add(recoveryOrdinaryTime)
				return nil, nil
			default:
				cancel()
				return nil, context.Canceled
			}
		})
	if err != nil || final != 1 || remaining <= 0 || checkpoints != 2 || window.Head().Hash() != target.Hash() || b.ready {
		t.Fatalf("expiry settlement: final=%d remaining=%s checkpoints=%d installed=%d ready=%t err=%v",
			final, remaining, checkpoints, window.Head().NumberU64(common.ZONE_CTX), b.ready, err)
	}
	t.Logf("ordinary horizon %s elapsed, final Prime dispatched with %s remaining; target checkpointed and stale issuance fenced", recoveryOrdinaryTime, remaining)
}

func testBeta3AdversarialSlowCandidate(t *testing.T) {
	t.Helper()
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	const initial = 11479125
	near := s.objects[common.ZONE_CTX][common.HexToHash("0x627e1c606c675e954c707e3791b6f503716a956ea1b800b7d5851fd2ab82c603")]
	far := s.chain[initial+17]
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := f.followPath(ctx, s.chain[initial-1], s.fetch); err != nil {
		t.Fatal(err)
	}
	if err := f.selectWindow(window); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(int64(s.chain[initial].Time()), 0)
	n, p, ids := beta3MockPeers(t, 1)
	b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
	var step, stalls int
	var firstExact common.Hash
	p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
		hash, exact := query.(common.Hash)
		if _, ranged := kind.([]*types.WorkObjectBlockView); !exact || ranged {
			return nil, nil, errors.New("fixture uses exact witnesses")
		}
		if loc.Context() == common.ZONE_CTX {
			if firstExact == (common.Hash{}) {
				firstExact = hash
			}
			if hash == near.ParentHash(common.ZONE_CTX) {
				stalls++
				<-ctx.Done()
				return nil, nil, ctx.Err()
			}
		}
		return s.reply(ctx, h, id, loc, query, kind)
	}
	err := p.followFrontiers(ctx, f, b, func() error { return nil }, func() error { return nil }, func(context.Context) (*pubsub.Message, error) {
		step++
		switch step {
		case 1:
			return beta3Announcement(t, s.chain[initial]), nil
		case 2, 3:
			loc := near
			if step == 3 {
				loc = far
			}
			now = time.Unix(int64(far.Time()), 0)
			if !core.PublicMiningHeadFresh(loc, now) {
				t.Fatal("fixture observations must be fresh together")
			}
			return beta3Announcement(t, loc), nil
		case 4:
			if b.ready || f.get(common.ZONE_CTX, near.Hash()) != nil || f.get(common.ZONE_CTX, far.Hash()) != nil {
				t.Fatal("neither observation should have settled without peers")
			}
			beta3Connect(t, n, p, ids[0])
			now = now.Add(4 * time.Second)
			return nil, nil
		default:
			cancel()
			return nil, context.Canceled
		}
	})
	if err != nil || firstExact != near.ParentHash(common.ZONE_CTX) || stalls != 1 ||
		window.Head().Hash() != far.Hash() || f.get(common.ZONE_CTX, near.Hash()) != nil || b.ready {
		t.Fatalf("slow candidate starved the other path or lost the fence: step=%d first=%s stalls=%d height=%d ready=%t err=%v",
			step, firstExact, stalls, window.Head().NumberU64(2), b.ready, err)
	}
}

func TestBeta3AdversarialSlowPeerRotation(t *testing.T) {
	s := readBeta3Stock(t)
	for _, route := range []string{"exact", "by_height"} {
		t.Run(route, func(t *testing.T) {
			n, p, ids := beta3MockPeers(t, 2)
			slices.Sort(ids)
			p.host = beta3OrderedHost{Host: p.host, network: beta3OrderedNetwork{p.host.Network()}}
			for _, id := range ids {
				beta3Connect(t, n, p, id)
			}
			var attempts []peer.ID
			p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
				attempts = append(attempts, id)
				if id == ids[0] {
					<-ctx.Done()
					return nil, nil, ctx.Err()
				}
				return s.reply(ctx, h, id, loc, query, kind)
			}
			want := s.chain[beta3Knot+1]
			probe := func() (*types.WorkObject, error) {
				ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
				defer cancel()
				if route == "exact" {
					return p.frontierFetch(ctx, common.ZONE_CTX, want.Hash(), want.NumberU64(2))
				}
				return p.pollFrontier(ctx, want.NumberU64(2))
			}
			_, first := probe()
			second, err := probe()
			if first == nil || err != nil || second.Hash() != want.Hash() || !slices.Equal(attempts, ids) {
				t.Fatalf("honest alternate starved: attempts=%v first=%v second=%v", attempts, first, err)
			}
		})
	}
}

func TestBeta3AdversarialRangeEligibilityChurn(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	n, p, ids := beta3MockPeers(t, 10)
	slices.Sort(ids)
	p.host = beta3OrderedHost{Host: p.host, network: beta3OrderedNetwork{p.host.Network()}}
	for _, id := range ids[:9] {
		beta3Connect(t, n, p, id)
	}
	honest := ids[8]
	var attempts []peer.ID
	p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
		_, ranged := kind.([]*types.WorkObjectBlockView)
		if ranged {
			attempts = append(attempts, id)
			if id != honest {
				return nil, nil, errors.New("scripted range unavailable")
			}
		}
		return s.reply(ctx, h, id, loc, query, kind)
	}
	for i := 0; i < 10; i++ {
		if i == 4 {
			if err := n.DisconnectPeers(p.host.ID(), ids[0]); err != nil {
				t.Fatal(err)
			}
			beta3Connect(t, n, p, ids[9])
			honest = ids[9]
		}
		if _, err := p.frontierRange(context.Background(), f, window.Head()); err != nil {
			t.Fatal(err)
		}
	}
	if len(attempts) != 10 || !slices.Contains(attempts, honest) || f.get(2, s.chain[beta3Knot+9].Hash()) == nil {
		t.Fatalf("eligible peer remained outside rotating range cohort: attempts=%v honest=%s", attempts, honest)
	}
}
