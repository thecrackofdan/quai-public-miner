package main

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
)

type beta3OrderedHost struct {
	host.Host
	network network.Network
}

func (h beta3OrderedHost) Network() network.Network { return h.network }

type beta3OrderedNetwork struct {
	network.Network
}

func (n beta3OrderedNetwork) Peers() []peer.ID {
	ids := n.Network.Peers()
	slices.Sort(ids)
	return ids
}

func TestBeta3CandidateRotatesRangeSources(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	n, p, ids := beta3MockPeers(t, 2)
	f.timing = p.timing
	p.host = beta3OrderedHost{Host: p.host, network: beta3OrderedNetwork{p.host.Network()}}
	ctx := context.Background()
	tip := window.Head()
	var attempts []peer.ID
	p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
		if _, isRange := kind.([]*types.WorkObjectBlockView); isRange {
			attempts = append(attempts, id)
			if id == attempts[0] {
				return nil, nil, errors.New("first source has no range")
			}
		}
		return s.reply(ctx, h, id, loc, query, kind)
	}
	if _, err := p.frontierRange(ctx, f, tip); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		beta3Connect(t, n, p, id)
	}
	if _, err := p.frontierRange(ctx, f, tip); err != nil {
		t.Fatal(err)
	}
	if len(attempts) != 1 || f.get(2, s.chain[beta3Knot+1].Hash()) != nil {
		t.Fatalf("failed range should leave time for fallback: attempts=%v", attempts)
	}
	expired, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := p.frontierRange(expired, f, tip); err != nil {
		t.Fatal(err)
	}
	if _, err := p.frontierRange(ctx, f, tip); err != nil {
		t.Fatal(err)
	}
	next := s.chain[beta3Knot+9]
	if len(attempts) != 2 || attempts[0] == attempts[1] || f.get(2, next.Hash()) == nil || window.Head().Hash() != tip.Hash() {
		t.Fatalf("next eligible range must verify nine successors via the alternate without installing them: attempts=%v", attempts)
	}
	snapshot := p.timing.snapshot()
	if snapshot.Operations["range_recovery"].Count != 4 ||
		snapshot.RequestOutcomes["range.zone.no_sources"] != 1 ||
		snapshot.RequestOutcomes["range.zone.pre_dispatch_cancelled"] != 1 ||
		snapshot.RequestOutcomes["range.zone.dispatched"] != 2 ||
		snapshot.RequestOutcomes["range.zone.io_error"] != 1 ||
		snapshot.RequestOutcomes["range.zone.decoded_reply"] != 1 ||
		snapshot.Operations["verified_admission"].Count != 9 ||
		snapshot.Operations["frontier_installed"].Count != 0 {
		t.Fatalf("range attempts, admissions, and installations must be independent: outcomes=%v operations=%v", snapshot.RequestOutcomes, snapshot.Operations)
	}
	if err := f.selectWindow(window); err != nil || window.Head().Hash() != next.Hash() ||
		p.timing.snapshot().Operations["frontier_installed"].Count != 1 {
		t.Fatalf("expected one selected installation after separate verification: %v", err)
	}
}
