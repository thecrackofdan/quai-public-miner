// SPDX-License-Identifier: GPL-3.0-only

package stratum

import (
	"math/big"
	"sort"
	"time"

	"github.com/dominant-strategies/go-quai/common"
)

// DashboardWorker contains operator-facing accounting for one authorized
// payout + worker alias + algorithm. Disconnected rows are explicitly labelled.
type DashboardWorker struct {
	ConnectionStatus string                  `json:"connection_status"`
	RewardStatus     string                  `json:"reward_status"`
	Key              string                  `json:"-"`
	LastAccepted     *time.Time              `json:"last_accepted,omitempty"`
	Qualified        uint64                  `json:"ordinary_qualified"`
	Published        uint64                  `json:"published"`
	Name             string                  `json:"name"`
	Algorithm        string                  `json:"algorithm"`
	Payout           string                  `json:"payout_address,omitempty"`
	Ledger           string                  `json:"payout_ledger,omitempty"`
	Mode             string                  `json:"mode"`
	Sessions         int                     `json:"sessions"`
	Difficulty       float64                 `json:"difficulty,omitempty"`
	Estimated        float64                 `json:"estimated_hashes_per_second,omitempty"`
	Shares           ShareAccountingSnapshot `json:"shares"`
}

type dashboardSession struct {
	key, mode, name, algorithm string
	payout, ledger             string
}

// The underlying session/worker address has already passed authorization.
// Be conservative about invalid legacy metadata; never invent an address.
func dashboardPayout(address string) (string, string) {
	if !common.IsHexAddress(address) {
		return "", ""
	}
	a := common.HexToAddressBytes(address)
	if a == (common.AddressBytes{}) {
		return "", ""
	}
	if a.IsInQiLedgerScope() {
		return a.Hex(), "Qi"
	}
	return a.Hex(), "QUAI"
}

// DashboardAccounting preserves the active-only telemetry contract.
func (s *Server) DashboardAccounting(now time.Time) (map[string]ShareAccountingSnapshot, []DashboardWorker) {
	totals, active, _ := s.dashboardAccounting(now, false)
	return totals, active
}

// DashboardAccountingWithHistory includes the bounded inactive payout history
// already retained by PoolStats. It does not introduce another history cache.
func (s *Server) DashboardAccountingWithHistory(now time.Time) (map[string]ShareAccountingSnapshot, []DashboardWorker, []DashboardWorker) {
	return s.dashboardAccounting(now, true)
}

func (s *Server) dashboardAccounting(now time.Time, includeHistory bool) (map[string]ShareAccountingSnapshot, []DashboardWorker, []DashboardWorker) {
	type active struct {
		id uint64
		dashboardSession
		difficulty float64
		target     string
	}
	s.sessionsMu.RLock()
	var sessions []active
	activeKeys := make(map[string]bool)
	for _, lane := range []map[*session]struct{}{s.sessionsSHA, s.sessionsScrypt, s.sessionsKawpow} {
		for sess := range lane {
			identity := sess.dashboard
			if identity.key == "" {
				continue
			}
			// The payout labels and issued difficulty must represent the same
			// session identity even when reauthorization is in progress.
			sess.mu.Lock()
			if identity.key == workerAccountingKey(sess.user, sess.workerName, sess.chain) {
				difficulty, target := sess.lastSentDifficulty, sess.lastSentTarget
				if sess.dashboardAwaitingNotify {
					difficulty, target = 0, ""
				}
				sessions = append(sessions, active{sess.id, identity, difficulty, target})
				activeKeys[identity.key] = true
			}
			sess.mu.Unlock()
		}
	}

	s.stats.mu.RLock()
	counts := s.stats.shareDecisions
	stats := make(map[string]WorkerStats, len(sessions))
	for _, sess := range sessions {
		if worker := s.stats.workers[sess.key]; worker != nil {
			stats[sess.key] = *worker
		}
	}
	if includeHistory {
		for key, worker := range s.stats.workers {
			if !activeKeys[key] {
				stats[key] = *worker
			}
		}
	}
	s.stats.mu.RUnlock()
	s.sessionsMu.RUnlock()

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
		difficulty := sess.difficulty
		if sess.algorithm == "kawpow" {
			difficulty = 0
			if integer, ok := new(big.Int).SetString(sess.target, 16); ok && integer.Sign() > 0 {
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
		workers = append(workers, DashboardWorker{ConnectionStatus: "connected", RewardStatus: "unverified", Key: sess.key,
			LastAccepted: dashboardLastAccepted(w), Name: sess.name, Algorithm: sess.algorithm, Payout: sess.payout, Ledger: sess.ledger,
			Mode: sess.mode, Difficulty: difficulty, Estimated: estimate, Sessions: 1, Shares: w.ShareAccounting()})
	}
	// No historical estimate, current difficulty, mode or active session count
	// is inferred from a previous identity. Its retained decision totals remain
	// associated with the original payout bytes and lane only.
	var history []DashboardWorker
	if includeHistory {
		for key, w := range stats {
			if activeKeys[key] {
				continue
			}
			payout, ledger := dashboardPayout(w.Address)
			name := w.WorkerName
			if len(name) > 96 {
				name = name[:96]
			}
			history = append(history, DashboardWorker{ConnectionStatus: "disconnected", RewardStatus: "unverified",
				Key: key, LastAccepted: dashboardLastAccepted(w), Name: name, Algorithm: w.Algorithm, Payout: payout, Ledger: ledger,
				Shares: w.ShareAccounting()})
		}
	}
	order := func(rows []DashboardWorker) {
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].Name != rows[j].Name {
				return rows[i].Name < rows[j].Name
			}
			return rows[i].Key < rows[j].Key
		})
	}
	order(workers)
	order(history)
	return totals, workers, history
}

func dashboardLastAccepted(w WorkerStats) *time.Time {
	if w.LastAcceptedAt.IsZero() {
		return nil
	}
	at := w.LastAcceptedAt
	return &at
}
