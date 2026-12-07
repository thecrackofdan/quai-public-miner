// SPDX-License-Identifier: GPL-3.0-only
package dashboard

import (
	"fmt"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/internal/stockpilot"
	"github.com/dominant-strategies/go-quai/stratum"
)

// Synthetic maximum retained rows, not a claim about live miner RSS or CPU.
func BenchmarkDashboardBoundedSnapshot(b *testing.B) {
	data := Snapshot{ProcessID: 42, Workers: make([]stratum.DashboardWorker, 16), HistoricalWorkers: make([]stratum.DashboardWorker, 128), Activity: make([]stockpilot.Activity, 128)}
	for i := range data.Workers {
		data.Workers[i] = stratum.DashboardWorker{Name: fmt.Sprintf("worker-%d", i), Algorithm: "scrypt", Payout: fmt.Sprintf("0x%040x", i+1), Ledger: "QUAI", ConnectionStatus: "connected", Sessions: 1}
	}
	for i := range data.HistoricalWorkers {
		data.HistoricalWorkers[i] = stratum.DashboardWorker{Name: fmt.Sprintf("old-%d", i), Algorithm: "scrypt", Payout: fmt.Sprintf("0x%040x", i+100), Ledger: "QUAI", ConnectionStatus: "disconnected"}
	}
	for i := range data.Activity {
		data.Activity[i] = stockpilot.Activity{Worker: "fixture", Algorithm: "Scrypt", Payout: "0x0000000000000000000000000000000000000001", Ledger: "QUAI", Workshare: fmt.Sprintf("0x%064x", i), Proof: fmt.Sprintf("0x%064x", i+100), Outcome: "published"}
	}
	d := &dashboard{}
	fixed := time.Unix(0, 0)
	for i := 0; i < HistoryLimit; i++ {
		d.sample(data, fixed)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		d.sample(data, fixed)
	}
	b.StopTimer()
	b.ReportMetric(float64(len(*d.body.Load())), "snapshot-B")
}
