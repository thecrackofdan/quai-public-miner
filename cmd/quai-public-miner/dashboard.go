// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"fmt"
	"os"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/dominant-strategies/go-quai/internal/dashboard"

	"github.com/dominant-strategies/go-quai/stratum"
)

type liveFrontier struct {
	dashboard.Frontier
	pending int
}

func (b *miningBackend) observeDashboard(f *publicFrontier, heads [3]common.Hash, pending int) {
	if b.dashboard == nil {
		return
	}
	var state liveFrontier
	state.pending = pending
	if block := f.get(0, heads[0]); block != nil {
		state.Prime = block.NumberU64(0)
	}
	if block := f.get(1, heads[1]); block != nil {
		state.Region = block.NumberU64(1)
	}
	if block := f.get(2, heads[2]); block != nil {
		state.Zone = block.NumberU64(2)
	}
	if previous := b.dashboard.Load(); previous == nil || *previous != state {
		b.dashboard.Store(&state)
	}
}

func (b *miningBackend) observePending(pending int) {
	if b.dashboard != nil {
		if previous := b.dashboard.Load(); previous != nil && previous.pending != pending {
			state := *previous
			state.pending = pending
			b.dashboard.Store(&state)
		}
	}
}

func dashboardSampler(b *miningBackend, p *publicPeers, s *stratum.Server, started time.Time, mode string, endpoints [3]string) func() dashboard.Snapshot {
	var previous time.Time
	var previousCPU time.Duration
	return func() dashboard.Snapshot {
		now := time.Now()
		b.mu.RLock()
		fresh := core.PublicMiningHeadFresh(b.window.Head(), now)
		ready, local := b.ready && fresh, (b.ready || b.localSettled) && fresh
		phase := frontierPhase(b.frontierPhase.Load()).String()
		view := b.dashboard.Load()
		b.mu.RUnlock()
		if ready {
			phase = "ready"
		} else if phase == "inactive" {
			phase = "waiting_for_verified_successor"
		}
		totals, workers, historical := s.DashboardAccountingWithHistory(now)
		data := dashboard.Snapshot{Version: version, ProcessID: os.Getpid(), UptimeSeconds: int64(now.Sub(started).Seconds()),
			PeerCount: len(p.host.Network().Peers()), IssuanceReady: ready, LocalReady: local,
			Status: phase, Publication: mode, Totals: totals, Workers: workers,
			Endpoints: endpoints, HistoricalWorkers: historical}
		// Observation only; independent mining authority remains in the full
		// verified payout-specific job builder and dispatch guards.
		for i, lane := range []types.PowID{types.SHA_BCH, types.Scrypt, types.Kawpow} {
			if ready && endpoints[i] != "" {
				_, data.TemplateReady[i] = b.ObserveMiningTemplate(lane)
			}
		}
		if view != nil {
			data.Frontier, data.Unresolved = &view.Frontier, view.pending
		}
		keys := make([]string, 0, len(workers))
		for _, w := range workers {
			keys = append(keys, w.Key)
		}
		historicalKeys := make([]string, 0, len(historical))
		for _, w := range historical {
			historicalKeys = append(historicalKeys, w.Key)
		}
		lanes, activity, attribution, evictions := b.pilot.DashboardSnapshot(keys, historicalKeys)
		data.Outcomes, data.Activity, data.WorkerHistoryEvictions = lanes, activity, evictions
		for i := range workers {
			counts := attribution[workers[i].Key]
			workers[i].Qualified, workers[i].Published = counts.Qualified, counts.Published
		}
		for i := range historical {
			counts := attribution[historical[i].Key]
			historical[i].Qualified, historical[i].Published = counts.Qualified, counts.Published
		}
		if raw, err := os.ReadFile("/proc/self/statm"); err == nil {
			var virtual, resident uint64
			if _, err := fmt.Sscan(string(raw), &virtual, &resident); err == nil {
				data.RSSBytes = resident * uint64(os.Getpagesize())
			}
		}
		var usage syscall.Rusage
		if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) == nil {
			cpu := time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
			if !previous.IsZero() {
				data.CPUPercent = 100 * float64(cpu-previousCPU) / float64(now.Sub(previous))
			}
			previous, previousCPU = now, cpu
		}
		return data
	}
}

func (b *miningBackend) enableDashboard() {
	b.dashboard = new(atomic.Pointer[liveFrontier])
}
