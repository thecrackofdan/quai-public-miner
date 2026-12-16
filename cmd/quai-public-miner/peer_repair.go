// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"context"
	"log"
	"slices"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/dominant-strategies/go-quai/p2p/node/pubsubManager"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"
)

// Repair has its own network budget. It never changes a witness dispatch or
// recovery allowance. Its five-second cadence matches startup's retry delay.
const (
	peerRepairInterval     = 5 * time.Second
	peerRepairJobTime      = 5 * time.Second
	peerRepairDialTime     = 2 * time.Second
	peerRepairJobs         = 8
	peerRepairDials        = 2
	peerRepairProviders    = 4
	peerRepairAddressLimit = 4
)

type peerRepair struct {
	seeds []peer.AddrInfo
	// Only the frontier follower updates the cursor and the process-wide pace.
	next       time.Time
	seedCursor int
}

type peerRepairResult struct {
	axis                         int
	hints                        []peer.ID
	lookups, providers           int
	dials, connected, dialFailed int
	canceled, timedOut           bool
}

// All fields belong to the follower. A repair goroutine receives only a job
// context and immutable input and delivers its result through a buffered channel.
type recoveryPeerRepair struct {
	root   context.Context
	cancel context.CancelFunc
	done   <-chan peerRepairResult
	hints  [common.ZONE_CTX + 1][]peer.ID
	cohort [common.ZONE_CTX + 1][]peer.ID

	jobs, emptySwarm, lookups, providers, dials, connected, dialFailed        int
	canceled, timedOut, emptyLookups, usableHints, sourceAdded, sourceRemoved int
}

func (r *recoveryPeerRepair) consume(result peerRepairResult) {
	r.cancel()
	r.cancel, r.done = nil, nil
	r.lookups += result.lookups
	r.providers += result.providers
	if result.lookups != 0 && result.providers == 0 {
		r.emptyLookups++
	}
	r.usableHints += len(result.hints)
	r.dials += result.dials
	r.connected += result.connected
	r.dialFailed += result.dialFailed
	if result.canceled {
		r.canceled++
	}
	if result.timedOut {
		r.timedOut++
	}
	if len(result.hints) != 0 {
		r.hints[result.axis] = result.hints
	}
}

func (r *recoveryPeerRepair) collect() {
	select {
	case result := <-r.done:
		r.consume(result)
	default:
	}
}

func (r *recoveryPeerRepair) stop() {
	if r.done != nil {
		r.cancel()
		r.consume(<-r.done)
	}
}

func (r *recoveryPeerRepair) wait(ctx context.Context) {
	if r.done == nil {
		return
	}
	select {
	case result := <-r.done:
		r.consume(result)
	case <-ctx.Done():
	}
}

func (r *recoveryPeerRepair) prioritize(axis int, sources []peer.ID) []peer.ID {
	r.collect()
	if hints := r.hints[axis]; len(hints) != 0 {
		r.hints[axis] = nil
		// Include newly discovered connected providers even when they would fall
		// outside the rotating cohort. A hint only changes one request order.
		next := slices.Clone(hints)
		for _, id := range sources {
			if !slices.Contains(next, id) {
				next = append(next, id)
			}
		}
		return next
	}
	return sources
}

// Recheck live connections at use time. A provider response is only a hint.
func (p *publicPeers) repairExactSources(r *frontierRecovery, axis int, sources []peer.ID) []peer.ID {
	repair := &r.peerRepair
	order := repair.prioritize(axis, sources)
	connected := p.host.Network().Peers()
	order = slices.DeleteFunc(order, func(id peer.ID) bool { return !slices.Contains(connected, id) })
	order = order[:min(8, len(order))]
	repair.observe(axis, order)
	return order
}

func (r *recoveryPeerRepair) observe(axis int, sources []peer.ID) {
	for _, id := range sources {
		if !slices.Contains(r.cohort[axis], id) {
			r.sourceAdded++
		}
	}
	for _, id := range r.cohort[axis] {
		if !slices.Contains(sources, id) {
			r.sourceRemoved++
		}
	}
	r.cohort[axis] = slices.Clone(sources)
}

func (p *publicPeers) requestPeerRepair(ctx context.Context, axis int, empty bool) {
	work := recoveryFromContext(ctx)
	if p.repair == nil || work.recovery == nil || work.final && work.recovery.finalPasses >= 2 {
		return
	}
	r := &work.recovery.peerRepair
	r.collect()
	if r.root == nil || r.root.Err() != nil || r.done != nil || r.jobs >= peerRepairJobs {
		return
	}
	now := time.Now()
	if now.Before(p.repair.next) {
		return
	}
	available := work.recovery.networkDeadline(work.final).Sub(work.now())
	if available <= 0 || empty && len(p.repair.seeds) == 0 {
		return
	}
	var seeds []peer.AddrInfo
	if empty {
		count := len(p.repair.seeds)
		for i := 0; i < min(peerRepairDials, count); i++ {
			seeds = append(seeds, p.repair.seeds[(p.repair.seedCursor+i)%count])
		}
		p.repair.seedCursor = (p.repair.seedCursor + len(seeds)) % count
		r.emptySwarm++
	}
	p.repair.next = now.Add(peerRepairInterval)
	r.jobs++
	job, cancel := context.WithTimeout(r.root, min(peerRepairJobTime, available))
	done := make(chan peerRepairResult, 1)
	r.done, r.cancel = done, cancel
	go func() {
		result := p.repairSources(job, axis, seeds)
		result.canceled = job.Err() == context.Canceled
		result.timedOut = job.Err() == context.DeadlineExceeded
		done <- result
	}()
}

func (p *publicPeers) repairSources(ctx context.Context, axis int, seeds []peer.AddrInfo) peerRepairResult {
	result := peerRepairResult{axis: axis}
	if len(seeds) != 0 {
		for _, seed := range seeds {
			if len(p.host.Network().Peers()) != 0 || ctx.Err() != nil {
				break
			}
			if p.repairDial(ctx, seed, &result) {
				break
			}
		}
		return result
	}
	topic, err := pubsubManager.NewTopic(genesis, zone[:axis], &types.WorkObjectBlockView{})
	if err != nil || ctx.Err() != nil {
		return result
	}
	result.lookups++
	found := p.dht.FindProvidersAsync(ctx, pubsubManager.TopicToCid(topic), peerRepairProviders)
	seen := make(map[peer.ID]bool, peerRepairProviders)
	for info := range found {
		if ctx.Err() != nil || info.ID == p.host.ID() || seen[info.ID] {
			continue
		}
		seen[info.ID] = true
		result.providers++
		if !slices.Contains(p.host.Network().Peers(), info.ID) {
			info.Addrs = publicPeerAddresses(info.Addrs, peerRepairAddressLimit)
			if result.dials >= peerRepairDials || len(info.Addrs) == 0 || !p.repairDial(ctx, info, &result) {
				continue
			}
		}
		result.hints = append(result.hints, info.ID)
	}
	return result
}

func (p *publicPeers) repairDial(ctx context.Context, info peer.AddrInfo, result *peerRepairResult) bool {
	if ctx.Err() != nil || info.ID == p.host.ID() {
		return false
	}
	dial, cancel := context.WithTimeout(ctx, peerRepairDialTime)
	defer cancel()
	result.dials++
	if err := p.host.Connect(dial, info); err != nil {
		result.dialFailed++
		return false
	}
	result.connected++
	return true
}

// Use the same endpoint policy for startup and runtime provider hints.
func publicPeerAddresses(addrs []ma.Multiaddr, limit int) []ma.Multiaddr {
	var direct []ma.Multiaddr
	for _, addr := range addrs {
		if _, err := addr.ValueForProtocol(ma.P_CIRCUIT); err == nil {
			continue
		}
		if _, err := manet.ToIP(addr); err == nil && manet.IsPublicAddr(addr) {
			direct = append(direct, addr)
			if len(direct) == limit {
				break
			}
		}
	}
	return direct
}

func (r *recoveryPeerRepair) report() {
	r.stop()
	if r.jobs != 0 {
		log.Printf("frontier peer repair jobs=%d empty_swarm=%d provider_lookups=%d empty_lookups=%d providers=%d connected_hints=%d dials=%d connected=%d dial_failed=%d canceled=%d timed_out=%d exact_cohort_added=%d exact_cohort_removed=%d",
			r.jobs, r.emptySwarm, r.lookups, r.emptyLookups, r.providers, r.usableHints, r.dials, r.connected, r.dialFailed,
			r.canceled, r.timedOut, r.sourceAdded, r.sourceRemoved)
	}
}
