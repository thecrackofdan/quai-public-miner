package main

import (
	"context"
	"errors"
	"math/big"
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
	testBeta3AdversarialSlowCandidate(t, false)
}

func TestBeta3AdversarialFinalWindowAfterOrdinaryExpiry(t *testing.T) {
	testBeta3AdversarialSlowCandidate(t, true)
}

func testBeta3AdversarialSlowCandidate(t *testing.T, expireRecovery bool) {
	t.Helper()
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	const initial = 11479121
	if err := f.followPath(context.Background(), s.chain[initial-1], s.fetch); err != nil {
		t.Fatal(err)
	}
	if err := f.selectWindow(window); err != nil {
		t.Fatal(err)
	}
	far := s.chain[initial+41]
	near := s.objects[2][common.HexToHash("0x627e1c606c675e954c707e3791b6f503716a956ea1b800b7d5851fd2ab82c603")]
	now := time.Unix(int64(s.chain[initial].Time()), 0)
	n, p, ids := beta3MockPeers(t, 1)
	beta3Connect(t, n, p, ids[0])
	b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	var step, stalls int
	p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
		_, ranged := kind.([]*types.WorkObjectBlockView)
		_, byHeight := query.(*big.Int)
		if (ranged || byHeight) && step != 3 {
			return nil, nil, errors.New("scripted optional request unavailable")
		}
		if height, ok := query.(*big.Int); ok && height.Uint64() == near.NumberU64(2) {
			if expireRecovery {
				now = now.Add(86 * time.Second)
			}
			return near.ConvertToBlockView(), nil, nil
		}
		if hash, ok := query.(common.Hash); ok && !ranged && loc.Context() == common.ZONE_CTX && hash == near.ParentHash(2) {
			stalls++
			<-ctx.Done()
			return nil, nil, ctx.Err()
		}
		return s.reply(ctx, h, id, loc, query, kind)
	}
	err := p.followFrontiers(ctx, f, b, func() error { return nil }, func() error { return nil }, func(context.Context) (*pubsub.Message, error) {
		step++
		switch step {
		case 1:
			return beta3Announcement(t, s.chain[initial]), nil
		case 2:
			now = time.Unix(int64(far.Time()), 0).Add(-15 * time.Second)
			return beta3Announcement(t, far), nil
		case 3:
			now = now.Add(4 * time.Second)
			return nil, nil
		case 4:
			if f.get(2, s.chain[initial+9].Hash()) == nil || b.ready {
				t.Fatal("expected an admitted exact bridge with a still-closed fence")
			}
			if expireRecovery {
				if f.get(2, far.Hash()) == nil || stalls != 1 {
					t.Fatalf("fresh final window did not settle the eligible path after ordinary expiry: stalls=%d", stalls)
				}
				cancel()
			}
			return nil, nil
		default:
			cancel()
			return nil, context.Canceled
		}
	})
	if err != nil || stalls == 0 || f.get(2, far.Hash()) == nil || window.Head().Hash() != far.Hash() ||
		f.get(2, near.Hash()) != nil || b.ready {
		t.Fatalf("eligible later candidate starved or unresolved fence failed: step=%d stalls=%d installed=%d ready=%t err=%v",
			step, stalls, window.Head().NumberU64(2), b.ready, err)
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
