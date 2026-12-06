// SPDX-License-Identifier: GPL-3.0-only

package stratum

import (
	"fmt"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/log"
)

func TestDashboardAccountingDuringLocalDecisions(t *testing.T) {
	for _, lane := range []string{"sha256", "scrypt", "kawpow"} {
		t.Run(lane, func(t *testing.T) {
			s := &Server{config: StratumConfig{DashboardAccounting: true},
				stats: NewPoolStats(log.Global), sessionsSHA: make(map[*session]struct{}),
				sessionsScrypt: make(map[*session]struct{}), sessionsKawpow: make(map[*session]struct{})}
			diff := float64(42)
			miner := &session{id: 1, user: "fixture", workerName: "active", chain: lane,
				minerDifficulty: &diff, lastSentDifficulty: diff, lastSentTarget: fmt.Sprintf("%x", KawpowDiff1)}
			s.stats.WorkerConnected(miner.user, miner.workerName, lane)
			s.registerSession(miner)
			for i := 0; i < 100; i++ {
				name := fmt.Sprint(i)
				s.stats.WorkerConnected("fixture", name, lane)
				s.stats.WorkerDisconnected("fixture", name, lane)
			}
			start := make(chan struct{})
			done := make(chan struct{})
			go func() {
				defer close(done)
				<-start
				for i := 0; i < 500; i++ {
					s.stats.recordShareDecision(miner.user, miner.workerName, lane, shareDecision{})
					s.stats.recordShareDecision(miner.user, miner.workerName, lane, shareDecision{reason: rejectAuthorization})
				}
			}()
			close(start)
			for i := 0; i < 500; i++ {
				totals, workers := s.DashboardAccounting(time.Now())
				if len(workers) != 1 || workers[0].Name != "active" || workers[0].Mode != "fixed" ||
					workers[0].Difficulty <= 0 || totals[lane].Accepted != workers[0].Shares.Accepted ||
					totals[lane].Rejected != workers[0].Shares.Rejected {
					t.Fatalf("inconsistent telemetry: %+v %+v", totals, workers)
				}
			}
			<-done
			totals, workers := s.DashboardAccounting(time.Now())
			if totals[lane].Submitted != 1000 || totals[lane].Accepted != 500 || workers[0].Shares.Reasons["authorization_stale"] != 500 {
				t.Fatalf("decisions were lost: %+v %+v", totals, workers)
			}
		})
	}
}
