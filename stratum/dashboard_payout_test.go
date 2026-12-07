// SPDX-License-Identifier: GPL-3.0-only

package stratum

import (
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/log"
)

func TestDashboardPayoutIdentityAndInactiveHistory(t *testing.T) {
	const quai = "0x00000000000000000000000000000000000000a1"
	const qi = "0x00800000000000000000000000000000000000b2"
	s := &Server{config: StratumConfig{DashboardAccounting: true}, stats: NewPoolStats(log.Global),
		sessionsSHA: make(map[*session]struct{}), sessionsScrypt: make(map[*session]struct{}), sessionsKawpow: make(map[*session]struct{})}
	connect := func(id uint64, address, chain string) *session {
		m := &session{id: id, user: address, workerName: "same", chain: chain, lastSentDifficulty: 42}
		s.stats.WorkerConnected(address, m.workerName, chain)
		s.registerSession(m)
		return m
	}
	first := connect(1, quai, "scrypt")
	second := connect(2, qi, "scrypt")
	third := connect(3, quai, "sha256")
	s.stats.recordShareDecision(first.user, first.workerName, first.chain, shareDecision{})
	s.stats.recordShareDecision(second.user, second.workerName, second.chain, shareDecision{reason: rejectAuthorization})
	s.stats.recordShareDecision(third.user, third.workerName, third.chain, shareDecision{})
	_, active, history := s.DashboardAccountingWithHistory(time.Now())
	if len(active) != 3 || len(history) != 0 {
		t.Fatalf("mixed payout or lane identities conflated: %+v, %+v", active, history)
	}
	for _, worker := range active {
		wantAddress, ledger := common.HexToAddressBytes(quai).Hex(), "QUAI"
		if worker.Key == workerAccountingKey(qi, "same", "scrypt") {
			wantAddress, ledger = common.HexToAddressBytes(qi).Hex(), "Qi"
		}
		if worker.Payout != wantAddress || worker.Ledger != ledger {
			t.Fatalf("incorrect payout identity: %+v", worker)
		}
	}
	// Reauthorize the same connection for an address not previously connected.
	s.stats.WorkerDisconnected(first.user, first.workerName, first.chain)
	first.user = "0x00800000000000000000000000000000000000c3"
	s.registerSession(first)
	s.stats.WorkerConnected(first.user, first.workerName, first.chain)
	totals, active, history := s.DashboardAccountingWithHistory(time.Now())
	if len(active) != 3 || len(history) != 1 || history[0].Payout != common.HexToAddressBytes(quai).Hex() ||
		history[0].Ledger != "QUAI" || history[0].ConnectionStatus != "disconnected" || history[0].Sessions != 0 ||
		history[0].Shares.Accepted != 1 || history[0].Algorithm != "scrypt" {
		t.Fatalf("reauthorization lost or reassigned historical credit: %+v, %+v", active, history)
	}
	for _, w := range active {
		if w.Key == workerAccountingKey(first.user, first.workerName, first.chain) && (w.Shares.Submitted != 0 || w.Difficulty != 0) {
			t.Fatalf("new payout inherited old payout shares or issued difficulty: %+v", w)
		}
	}
	if totals["scrypt"].Accepted != 1 || totals["scrypt"].Rejected != 1 {
		t.Fatal("aggregate decisions changed")
	}
}
