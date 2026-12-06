// SPDX-License-Identifier: GPL-3.0-only

package stratum

import (
	"math/big"
	"sort"
	"time"
)

// DashboardWorker contains only operator-facing accounting for an active worker.
type DashboardWorker struct {
	ConnectionStatus string                  `json:"connection_status"`
	RewardStatus     string                  `json:"reward_status"`
	Key              string                  `json:"-"`
	LastAccepted     *time.Time              `json:"last_accepted,omitempty"`
	Qualified        uint64                  `json:"ordinary_qualified"`
	Published        uint64                  `json:"published"`
	Name             string                  `json:"name"`
	Algorithm        string                  `json:"algorithm"`
	Mode             string                  `json:"mode"`
	Sessions         int                     `json:"sessions"`
	Difficulty       float64                 `json:"difficulty,omitempty"`
	Estimated        float64                 `json:"estimated_hashes_per_second,omitempty"`
	Shares           ShareAccountingSnapshot `json:"shares"`
}

type dashboardSession struct {
	key, mode, name, algorithm string
}

// DashboardAccounting snapshots totals and active workers without scanning
// disconnected history or reading mutable authorization fields.
func (s *Server) DashboardAccounting(now time.Time) (map[string]ShareAccountingSnapshot, []DashboardWorker) {
	type active struct {
		*session
		dashboardSession
	}
	s.sessionsMu.RLock()
	var sessions []active
	for _, lane := range []map[*session]struct{}{s.sessionsSHA, s.sessionsScrypt, s.sessionsKawpow} {
		for sess := range lane {
			if id := sess.dashboard; id.key != "" {
				sessions = append(sessions, active{sess, id})
			}
		}
	}
	s.sessionsMu.RUnlock()

	s.stats.mu.RLock()
	counts := s.stats.shareDecisions
	stats := make(map[string]WorkerStats, len(sessions))
	for _, sess := range sessions {
		if worker := s.stats.workers[sess.key]; worker != nil {
			stats[sess.key] = *worker
		}
	}
	s.stats.mu.RUnlock()

	sort.Slice(sessions, func(i, j int) bool { return sessions[i].id > sessions[j].id })
	totals := make(map[string]ShareAccountingSnapshot, len(counts))
	for i, name := range shareAccountingAlgorithms {
		totals[name] = counts[i].snapshot()
	}
	indices := make(map[string]int, len(sessions))
	workers := make([]DashboardWorker, 0, len(sessions))
	for _, sess := range sessions {
		if index, ok := indices[sess.key]; ok {
			workers[index].Sessions++
			if workers[index].Mode != sess.mode {
				workers[index].Mode = "mixed"
			}
			continue
		}
		indices[sess.key] = len(workers)
		w := stats[sess.key]
		if w.Algorithm != sess.algorithm {
			w = WorkerStats{}
		}
		sess.mu.Lock()
		difficulty, target := sess.lastSentDifficulty, sess.lastSentTarget
		sess.mu.Unlock()
		if sess.algorithm == "kawpow" {
			difficulty = 0
			if integer, ok := new(big.Int).SetString(target, 16); ok && integer.Sign() > 0 {
				difficulty, _ = new(big.Rat).SetFrac(KawpowDiff1, integer).Float64()
			}
		}
		var estimate float64
		if elapsed := now.Sub(w.ConnectedAt).Seconds(); elapsed >= 1 && w.CumulativeWork > 0 {
			scale := float64(1 << 32)
			if sess.algorithm == "scrypt" {
				scale = 1 << 16
			}
			estimate = w.CumulativeWork * scale / elapsed
		}
		var lastAccepted *time.Time
		if !w.LastAcceptedAt.IsZero() {
			at := w.LastAcceptedAt
			lastAccepted = &at
		}
		workers = append(workers, DashboardWorker{ConnectionStatus: "connected", RewardStatus: "unverified", Key: sess.key, LastAccepted: lastAccepted, Name: sess.name, Algorithm: sess.algorithm,
			Mode: sess.mode, Difficulty: difficulty, Estimated: estimate, Sessions: 1, Shares: w.ShareAccounting()})
	}
	sort.SliceStable(workers, func(i, j int) bool { return workers[i].Name < workers[j].Name })
	return totals, workers
}
