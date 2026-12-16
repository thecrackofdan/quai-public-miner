// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/dominant-strategies/go-quai/p2p/pb"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
)

type waitingRepairHost struct {
	host.Host
	started chan peer.ID
}

func (h waitingRepairHost) Connect(ctx context.Context, info peer.AddrInfo) error {
	h.started <- info.ID
	<-ctx.Done()
	return ctx.Err()
}

func TestBeta4PeerRepairCoalescesAndCancels(t *testing.T) {
	_, p, peers := beta3MockPeers(t, 3)
	started := make(chan peer.ID, 3)
	p.host = waitingRepairHost{Host: p.host, started: started}
	p.repair = &peerRepair{seeds: []peer.AddrInfo{{ID: peers[0]}, {ID: peers[1]}, {ID: peers[2]}}}

	root, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := newFrontierRecovery(time.Now(), nil)
	r.peerRepair.root = root
	work, stop := r.work(root, time.Now, false)
	defer stop()
	p.requestPeerRepair(work, common.PRIME_CTX, true)
	select {
	case id := <-started:
		if id != peers[0] {
			t.Fatalf("first seed dialed: %s, want %s", id, peers[0])
		}
	case <-time.After(time.Second):
		t.Fatal("repair did not enter seed dial")
	}
	for axis := common.PRIME_CTX; axis <= common.ZONE_CTX; axis++ {
		p.requestPeerRepair(work, axis, true)
	}
	cancel()
	r.peerRepair.stop()
	if r.peerRepair.jobs != 1 || r.peerRepair.emptySwarm != 1 ||
		r.peerRepair.dials != 1 || r.peerRepair.canceled != 1 ||
		r.peerRepair.done != nil || len(started) != 0 {
		t.Fatalf("unexpected repair accounting: %+v", r.peerRepair)
	}
	if r.ordinaryDispatches != 0 || r.finalDispatches != 0 || r.relevant != 0 || r.unsuccessful != 0 {
		t.Fatal("repair changed witness dispatch or progress accounting")
	}
}

func TestBeta4PeerRepairPaceAndEpisodeLimit(t *testing.T) {
	_, p, peers := beta3MockPeers(t, 1)
	started := make(chan peer.ID, 2)
	p.host = waitingRepairHost{Host: p.host, started: started}
	p.repair = &peerRepair{seeds: []peer.AddrInfo{{ID: peers[0]}}, next: time.Now().Add(peerRepairInterval)}
	root := context.Background()
	r := newFrontierRecovery(time.Now(), nil)
	r.peerRepair.root = root
	work, stop := r.work(root, time.Now, false)
	defer stop()

	p.requestPeerRepair(work, common.PRIME_CTX, true)
	if r.peerRepair.done != nil {
		r.peerRepair.stop()
		t.Fatal("new episode bypassed process-wide repair pacing")
	}
	p.repair.next = time.Time{}
	r.peerRepair.jobs = peerRepairJobs
	p.requestPeerRepair(work, common.PRIME_CTX, true)
	if r.peerRepair.done != nil || r.peerRepair.jobs != peerRepairJobs {
		r.peerRepair.stop()
		t.Fatal("repair exceeded its episode budget")
	}
}

func TestBeta4PeerRepairHintsAreOneShotAndContextScoped(t *testing.T) {
	n, p, peers := beta3MockPeers(t, 3)
	for _, id := range peers[:2] {
		beta3Connect(t, n, p, id)
	}
	r := newFrontierRecovery(time.Now(), nil)
	r.peerRepair.hints[common.PRIME_CTX] = []peer.ID{peers[2], peers[1]}
	original := []peer.ID{peers[0], peers[1]}

	if got := p.repairExactSources(r, common.REGION_CTX, slices.Clone(original)); !slices.Equal(got, original) {
		t.Fatalf("Prime hints reordered Region requests: %v", got)
	}
	if got := p.repairExactSources(r, common.PRIME_CTX, slices.Clone(original)); !slices.Equal(got, []peer.ID{peers[1], peers[0]}) {
		t.Fatalf("expected connected Prime hint first and no disconnected hint: %v", got)
	}
	if err := n.DisconnectPeers(p.host.ID(), peers[1]); err != nil {
		t.Fatal(err)
	}
	if got := p.repairExactSources(r, common.PRIME_CTX, slices.Clone(original)); !slices.Equal(got, peers[:1]) {
		t.Fatalf("expected live original cohort: %v", got)
	}
	if len(r.peerRepair.hints[common.PRIME_CTX]) != 0 || r.peerRepair.sourceAdded != 4 || r.peerRepair.sourceRemoved != 1 {
		t.Fatalf("unexpected hint or cohort accounting: %+v", r.peerRepair)
	}
}

func TestBeta4PeerRepairFinalPassUsesCompletedRepair(t *testing.T) {
	stock := readBeta3Stock(t)
	f, window := stock.frontier(t)
	const height = 11479117
	head, tip := stock.chain[height-1], stock.chain[height]
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := f.followPath(ctx, head, stock.fetch); err != nil {
		t.Fatal(err)
	}
	if err := f.selectWindow(window); err != nil {
		t.Fatal(err)
	}
	n, p, peers := beta3MockPeers(t, 2)
	beta3Connect(t, n, p, peers[0])
	// A repair is already outstanding when final settlement begins.
	p.repair = &peerRepair{}
	r := newFrontierRecovery(time.Now(), head)
	r.candidates[tip.Hash()] = &recoveryCandidate{}
	r.peerRepair.root = ctx
	job, stop := context.WithCancel(ctx)
	done := make(chan peerRepairResult, 1)
	r.peerRepair.done, r.peerRepair.cancel = done, stop
	defer r.peerRepair.stop()
	firstRequest := make(chan struct{}, 1)
	connectResult := make(chan error, 1)
	go func() {
		select {
		case <-job.Done():
			connectResult <- job.Err()
			done <- peerRepairResult{canceled: true}
			return
		case <-firstRequest:
		}
		timer := time.NewTimer(100 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-job.Done():
			connectResult <- job.Err()
			done <- peerRepairResult{canceled: true}
		case <-timer.C:
			_, err := n.ConnectPeers(p.host.ID(), peers[1])
			connectResult <- err
			done <- peerRepairResult{axis: common.PRIME_CTX, hints: []peer.ID{peers[1]}}
		}
	}()
	var primePeers []peer.ID
	p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
		if loc.Context() == common.PRIME_CTX {
			primePeers = append(primePeers, id)
			if id == peers[0] {
				select {
				case firstRequest <- struct{}{}:
				default:
				}
				return nil, nil, pb.EmptyResponse
			}
		}
		return stock.reply(ctx, h, id, loc, query, kind)
	}
	backend := &miningBackend{now: time.Now, window: window}
	resolve := func(hash common.Hash) { delete(r.candidates, hash) }
	err := p.finalRecovery(ctx, f, backend, r, []*types.WorkObject{tip}, resolve, "control")
	if err != nil || len(r.candidates) != 0 || r.finalPasses != 2 || r.finalDispatches != 3 ||
		r.ordinaryDispatches != 0 || !slices.Equal(primePeers, peers) {
		t.Fatalf("final repair: passes=%d final=%d peers=%v pending=%d err=%v",
			r.finalPasses, r.finalDispatches, primePeers, len(r.candidates), err)
	}
	if err := <-connectResult; err != nil {
		t.Fatal(err)
	}
}
