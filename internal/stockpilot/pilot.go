// Package stockpilot bounds a standalone miner's opt-in workshare handoff.
package stockpilot

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/dominant-strategies/go-quai/p2p/node/pubsubManager"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
)

// MaxLaneBudget caps process-lifetime attempts and deduplication state.
const MaxLaneBudget = 4

// Sustained publication has no lane budget. Limit the outstanding queue and
// keep attempted identities for the process lifetime, refusing new attempts
// at the memory bound instead of evicting an identity that could be replayed.
const maxSustainedIdentities = 65536

type Candidate struct {
	Observer   Attribution
	activityID uint64
	Lane       types.PowID
	Identity   common.Hash
	Work       *types.WorkObject
	Wire       []byte
}

type Counters struct {
	Qualified       uint64 `json:"ordinary_qualified"`
	FullBlockLocal  uint64 `json:"full_block_class_local"`
	Disabled        uint64 `json:"publication_disabled"`
	Duplicate       uint64 `json:"publication_duplicate"`
	BudgetExhausted uint64 `json:"publication_budget_exhausted"`
	QueueFull       uint64 `json:"publication_queue_full"`
	LedgerFull      uint64 `json:"publication_ledger_full"`
	Ineligible      uint64 `json:"publication_withheld"`
	Cancelled       uint64 `json:"publication_cancelled"`
	Attempts        uint64 `json:"publication_attempts"`
	Published       uint64 `json:"local_gossip_accepted"`
	PublishError    uint64 `json:"local_gossip_error"`
}

type laneState struct {
	Counters
	budget, pending uint64
}

type Pilot struct {
	activity  *activityHistory
	mu        sync.Mutex
	lanes     map[types.PowID]*laneState
	pending   map[common.Hash]bool
	attempted map[common.Hash]bool
	queue     chan Candidate
	closed    bool
	sustained bool
}

func New(budgets map[types.PowID]int) (*Pilot, error) {
	p := &Pilot{lanes: make(map[types.PowID]*laneState),
		pending: make(map[common.Hash]bool), attempted: make(map[common.Hash]bool)}
	for _, lane := range []types.PowID{types.SHA_BCH, types.Scrypt, types.Kawpow} {
		p.lanes[lane] = &laneState{}
	}
	total := 0
	for lane, budget := range budgets {
		if p.lanes[lane] == nil || budget < 0 || budget > MaxLaneBudget {
			return nil, fmt.Errorf("%s publication budget must identify a supported lane and be in [0,%d]", lane, MaxLaneBudget)
		}
		p.lanes[lane].budget = uint64(budget)
		total += budget
	}
	p.queue = make(chan Candidate, total)
	return p, nil
}

func NewSustained() *Pilot {
	p, _ := New(nil)
	p.sustained = true
	p.queue = make(chan Candidate, 3*MaxLaneBudget)
	return p
}

func (p *Pilot) Enabled() bool { return cap(p.queue) != 0 }

func (p *Pilot) BlockClass(lane types.PowID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if state := p.lanes[lane]; state != nil {
		state.FullBlockLocal++
	}
}

// Offer owns the immutable candidate after returning. All producers share
// the mutex, so a queue slot checked here cannot be used by another producer.
func (p *Pilot) Offer(c Candidate) {
	p.mu.Lock()
	defer p.mu.Unlock()
	state := p.lanes[c.Lane]
	if state == nil {
		return
	}
	state.Qualified++
	p.offerActivity(&c)
	switch {
	case !p.sustained && state.budget == 0:
		state.Disabled++
		p.finishActivity(c, "disabled")
	case p.closed:
		state.Cancelled++
		p.finishActivity(c, "cancelled")
	case p.pending[c.Identity] || p.attempted[c.Identity]:
		state.Duplicate++
		p.finishActivity(c, "duplicate")
	case !p.sustained && state.Attempts+state.pending >= state.budget:
		state.BudgetExhausted++
		p.finishActivity(c, "budget exhausted")
	case len(p.queue) == cap(p.queue):
		state.QueueFull++
		p.finishActivity(c, "queue full")
	case p.sustained && len(p.attempted)+len(p.pending) >= maxSustainedIdentities:
		state.LedgerFull++
		p.finishActivity(c, "ledger full")
		log.Printf("stock publication ledger full algorithm=%s proof=%s", c.Lane, c.Identity)
	default:
		p.pending[c.Identity] = true
		state.pending++
		p.queue <- c
	}
}

func (p *Pilot) Snapshot() map[types.PowID]Counters {
	p.mu.Lock()
	defer p.mu.Unlock()
	result := make(map[types.PowID]Counters, len(p.lanes))
	for lane, state := range p.lanes {
		result[lane] = state.Counters
	}
	return result
}

func (p *Pilot) process(ctx context.Context, c Candidate, guard func(Candidate, func() error) error, send func([]byte) error) {
	state := p.lanes[c.Lane]
	attempted := false
	err := guard(c, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		p.mu.Lock()
		p.attempted[c.Identity] = true
		state.pending--
		state.Attempts++
		p.mu.Unlock()
		attempted = true
		if p.sustained && c.Work != nil {
			log.Printf("stock workshare attempt_utc=%s algorithm=%s hash=%s proof=%s height=%d parent=%s payout=%s bytes=%d wire_base64=%s",
				time.Now().UTC().Format(time.RFC3339Nano), c.Lane, c.Work.Hash(), c.Identity,
				c.Work.NumberU64(common.ZONE_CTX), c.Work.ParentHash(common.ZONE_CTX), c.Work.PrimaryCoinbase().Hex(),
				len(c.Wire), base64.StdEncoding.EncodeToString(c.Wire))
		}
		return send(c.Wire)
	})
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.pending, c.Identity)
	if attempted {
		if err == nil {
			state.Published++
			p.finishActivity(c, "published")
		} else {
			state.PublishError++
			p.finishActivity(c, "publish error")
		}
		log.Printf("stock workshare handoff algorithm=%s proof=%s bytes=%d local_gossip_accepted=%t error=%v outcome_utc=%s",
			c.Lane, c.Identity, len(c.Wire), err == nil, err, time.Now().UTC().Format(time.RFC3339Nano))
		return
	}
	state.pending--
	if ctx.Err() != nil {
		state.Cancelled++
		p.finishActivity(c, "cancelled")
	} else {
		state.Ineligible++
		p.finishActivity(c, "withheld")
	}
	log.Printf("stock workshare withheld algorithm=%s proof=%s error=%v", c.Lane, c.Identity, err)
}

// Run is called by one worker. The guard owns final eligibility and serializes
// it with the transport handoff. The sender outcome never changes local credit.
func (p *Pilot) Run(ctx context.Context, guard func(Candidate, func() error) error, send func([]byte) error) {
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.closed = true
		for len(p.queue) > 0 {
			c := <-p.queue
			delete(p.pending, c.Identity)
			state := p.lanes[c.Lane]
			state.pending--
			state.Cancelled++
			p.finishActivity(c, "cancelled")
		}
	}()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case c := <-p.queue:
			p.process(ctx, c, guard, send)
		}
	}
}

// Start joins the stock workshare topic using the miner's existing PubSub.
// If stock local submission stalls, cancel the owning P2P session: v0.10
// PushLocal observes its lifetime, rather than the per-call context, at the
// queue write. The candidate guard is held through the local handoff.
func (p *Pilot) Start(ctx context.Context, cancelSession context.CancelFunc, ps *pubsub.PubSub,
	genesis common.Hash, loc common.Location, guard func(Candidate, func() error) error) (func(), error) {
	topic, err := pubsubManager.NewTopic(genesis, loc, &types.WorkObjectShareView{})
	if err != nil {
		return nil, err
	}
	joined, err := ps.Join(topic.String())
	if err != nil {
		return nil, err
	}
	done := make(chan struct{})
	withWatchdog := func(operation func() error) error {
		timer := time.AfterFunc(250*time.Millisecond, func() {
			log.Print("stock publication handoff stalled; cancelling the pilot P2P session")
			cancelSession()
		})
		defer timer.Stop()
		return operation()
	}
	go func() {
		defer close(done)
		p.Run(ctx, func(c Candidate, handoff func() error) error {
			if err := withWatchdog(func() error {
				if len(joined.ListPeers()) == 0 {
					return errors.New("no peer subscribed to the stock workshare topic")
				}
				return ctx.Err()
			}); err != nil {
				return err
			}
			return guard(c, handoff)
		}, func(wire []byte) error {
			return withWatchdog(func() error { return joined.Publish(ctx, wire) })
		})
	}()
	return func() {
		cancelSession()
		<-done
		_ = joined.Close()
	}, nil
}
