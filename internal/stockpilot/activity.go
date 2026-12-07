// SPDX-License-Identifier: GPL-3.0-only

package stockpilot

import (
	"log"
	"math"
	"time"

	"github.com/dominant-strategies/go-quai/common"
)

const activityLimit = 128
const workerCounterLimit = 256

// Attribution is observational metadata attached to an already-verified proof.
type Attribution struct {
	WorkerKey, WorkerName string
	Difficulty            float64
	Hash                  common.Hash
	Payout                common.AddressBytes // Exact verified workshare payout bytes.
}

type Activity struct {
	Time       time.Time `json:"time"`
	Worker     string    `json:"worker"`
	Algorithm  string    `json:"algorithm"`
	Payout     string    `json:"payout_address,omitempty"`
	Ledger     string    `json:"payout_ledger,omitempty"`
	Difficulty float64   `json:"proof_difficulty,omitempty"`
	Workshare  string    `json:"workshare"`
	Proof      string    `json:"proof"`
	Outcome    string    `json:"outcome"`
	Inclusion  string    `json:"inclusion"`
	Reward     string    `json:"reward"`
}

type WorkerWorkshares struct {
	Qualified uint64
	Published uint64
	last      uint64
}

type activityHistory struct {
	seq       uint64
	entries   [activityLimit]Activity
	workers   map[string]WorkerWorkshares
	active    map[string]bool
	evictions uint64
}

// EnableActivity runs before producers or the publication worker start.
func (p *Pilot) EnableActivity() {
	p.activity = &activityHistory{workers: make(map[string]WorkerWorkshares)}
}

// offerActivity and finishActivity run under the existing Pilot.mu.
func (p *Pilot) offerActivity(c *Candidate) {
	h := p.activity
	if h == nil {
		return
	}
	h.seq++
	c.activityID = h.seq
	name, diff := c.Observer.WorkerName, c.Observer.Difficulty
	if len(name) > 96 {
		name = name[:96]
	}
	if math.IsNaN(diff) || math.IsInf(diff, 0) || diff < 0 {
		diff = 0
	}
	if name == "" {
		name = "Unknown worker"
	}
	var payout, ledger string
	if c.Observer.Payout != (common.AddressBytes{}) {
		payout = c.Observer.Payout.Hex()
		ledger = "QUAI"
		if c.Observer.Payout.IsInQiLedgerScope() {
			ledger = "Qi"
		}
	}
	h.entries[(h.seq-1)%activityLimit] = Activity{Time: time.Now().UTC(), Worker: name, Algorithm: c.Lane.String(),
		Difficulty: diff, Payout: payout, Ledger: ledger, Workshare: c.Observer.Hash.Hex(), Proof: c.Identity.Hex(), Outcome: "locally qualified", Inclusion: "unverified", Reward: "unverified"}
	h.count(c.Observer.WorkerKey, false)
	log.Printf("dashboard workshare activity proof=%s worker=%q algorithm=%s difficulty=%g outcome=qualified", c.Identity, name, c.Lane, diff)
}

func (h *activityHistory) count(key string, published bool) {
	if key == "" {
		return
	}
	row, exists := h.workers[key]
	if published && (!exists || row.Published >= row.Qualified) {
		return
	}
	if !exists && len(h.workers) == workerCounterLimit {
		var oldest string
		var ordinal uint64
		for k, v := range h.workers {
			if h.active[k] {
				continue
			}
			if oldest == "" || v.last < ordinal {
				oldest, ordinal = k, v.last
			}
		}
		if oldest == "" {
			return
		}
		delete(h.workers, oldest)
		h.evictions++
	}
	if published {
		row.Published++
	} else {
		row.Qualified++
	}
	row.last = h.seq
	h.workers[key] = row
}

func (p *Pilot) finishActivity(c Candidate, result string) {
	h := p.activity
	if h == nil || c.activityID == 0 {
		return
	}
	if result == "published" {
		h.count(c.Observer.WorkerKey, true)
	}
	if h.seq-c.activityID < activityLimit {
		h.entries[(c.activityID-1)%activityLimit].Outcome = result
	}
	log.Printf("dashboard workshare activity proof=%s algorithm=%s outcome=%s", c.Identity, c.Lane, result)
}

// DashboardSnapshot joins the bounded activity and worker attribution to the
// same lane counters under the existing short accounting lock.
func (p *Pilot) DashboardSnapshot(keys []string, historical ...[]string) (map[string]Counters, []Activity, map[string]WorkerWorkshares, uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	lanes := make(map[string]Counters, len(p.lanes))
	for lane, state := range p.lanes {
		lanes[lane.String()] = state.Counters
	}
	workers := make(map[string]WorkerWorkshares, len(keys))
	h := p.activity
	if h == nil {
		return lanes, nil, workers, 0
	}
	h.active = make(map[string]bool, len(keys))
	for _, key := range keys {
		h.active[key] = true
		workers[key] = h.workers[key]
	}
	for _, keys := range historical {
		for _, key := range keys {
			workers[key] = h.workers[key]
		}
	}
	entries := make([]Activity, 0, min(h.seq, activityLimit))
	for i := uint64(0); i < min(h.seq, activityLimit); i++ {
		entries = append(entries, h.entries[(h.seq-i-1)%activityLimit])
	}
	return lanes, entries, workers, h.evictions
}
