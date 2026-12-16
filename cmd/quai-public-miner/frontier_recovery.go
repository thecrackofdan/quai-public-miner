package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/libp2p/go-libp2p/core/peer"
)

const (
	recoveryOptionalLimit     = 44
	recoveryExactLimit        = 2
	recoveryPositionLimit     = 32
	recoveryUnsuccessfulLimit = 12
	recoveryOrdinaryTime      = 332 * time.Second
	frontierFinalRecoveryTime = 12 * time.Second
	recoveryOrdinaryDispatch  = 512
	recoveryFinalDispatch     = 80
	recoveryAttemptLimit      = (recoveryOptionalLimit + recoveryExactLimit + 2) * core.PublicMiningHistory
	recoveryCheckpointLimit   = recoveryOptionalLimit + recoveryExactLimit + 1
)

var errRecoveryDispatchLimit = errors.New("recovery dispatch allowance exhausted")
var errFrontierPendingBody = errors.New("stock Zone body rejected and no distinct valid replacement received")

type frontierRecovery struct {
	start, next                                                                  time.Time
	lane                                                                         *types.WorkObject
	optional, exact, unsuccessful, provisional, attempts, checkpoints, installed int
	ordinaryDispatches, finalDispatches, failures, replies, admissions, relevant int
	noSources, rejected, preDispatch                                             int
	firstAdmission, firstInstallation                                            time.Time
	reported                                                                     bool
	peakPending, peakPendingBytes, peakGraph, peakGraphBytes                     int
	finalReason                                                                  string
	finalPasses                                                                  int
	pendingBytes, retrievedBytes, retrievedObjects, retrievalHits                int
	peakRetrievedBytes, peakRetrievedObjects                                     int
	resumeAt                                                                     common.Hash
	candidates                                                                   map[common.Hash]*recoveryCandidate
	replaceTip                                                                   func(*types.WorkObject) (int, error)
	peerRepair                                                                   recoveryPeerRepair
}

type recoveryCandidate struct {
	depth           *frontierDepthError
	tipBodyRejected bool
	last            error
	bridgeCounted   bool
	verifiedHeight  uint64
	retrieved       map[common.Hash]retrievedZoneView
	zoneSource      peer.ID
	rejectedHash    common.Hash
	rejectedSource  peer.ID
	retrievalFloor  uint64
	retrievedBytes  int
	lastAttempt     int
}

func newFrontierRecovery(now time.Time, head *types.WorkObject) *frontierRecovery {
	return &frontierRecovery{start: now, next: now, lane: head, candidates: make(map[common.Hash]*recoveryCandidate)}
}

func (r *frontierRecovery) measure(f *publicFrontier, pending, pendingBytes int) {
	r.peakPending = max(r.peakPending, pending)
	r.peakPendingBytes = max(r.peakPendingBytes, pendingBytes)
	r.peakGraph = max(r.peakGraph, len(f.objects))
	r.peakGraphBytes = max(r.peakGraphBytes, f.bytes)
}

func (r *frontierRecovery) exhausted(now time.Time, exactReady bool) string {
	switch {
	case !now.Before(r.start.Add(recoveryOrdinaryTime)):
		return "ordinary time allowance"
	case r.ordinaryDispatches >= recoveryOrdinaryDispatch:
		return "ordinary dispatch allowance"
	case r.unsuccessful > recoveryUnsuccessfulLimit:
		return "unsuccessful opportunity allowance"
	case r.optional >= recoveryOptionalLimit && (r.exact >= recoveryExactLimit || !exactReady):
		return "ordinary round allowance"
	case r.provisional >= recoveryPositionLimit && (r.exact >= recoveryExactLimit || !exactReady):
		return "provisional forward position allowance"
	default:
		return ""
	}
}

func (w recoveryWork) noSource() {
	if w.recovery != nil {
		w.recovery.noSources++
	}
}

func (w recoveryWork) skippedDispatch() {
	if w.recovery != nil {
		w.recovery.preDispatch++
	}
}

func (w recoveryWork) rejectedView() {
	if w.recovery != nil {
		w.recovery.rejected++
	}
}

func (r *frontierRecovery) observeBridge(f *publicFrontier, candidate *recoveryCandidate) bool {
	if candidate.depth == nil {
		return false
	}
	bridge := f.get(common.ZONE_CTX, candidate.depth.bridge)
	if bridge == nil || bridge.NumberU64(common.ZONE_CTX) != candidate.depth.height {
		return false
	}
	if !candidate.bridgeCounted {
		candidate.bridgeCounted = true
		r.relevant++
	}
	return true
}

func (r *frontierRecovery) reachedNewBridge(f *publicFrontier) bool {
	before := r.relevant
	for _, candidate := range r.candidates {
		r.observeBridge(f, candidate)
	}
	return r.relevant > before
}

func (r *frontierRecovery) countVerifiedPrefix(candidate *recoveryCandidate, w *types.WorkObject) {
	height := w.NumberU64(common.ZONE_CTX)
	if height > candidate.verifiedHeight {
		candidate.verifiedHeight = height
		r.relevant++
	}
}

// Provisional positions are a serial lane rooted at the head of the episode.
// They spend resources without claiming that the lane is on a candidate's path.
func (r *frontierRecovery) followsLane(w *types.WorkObject) bool {
	return w.ParentHash(common.ZONE_CTX) == r.lane.Hash() &&
		w.NumberU64(common.ZONE_CTX) == r.lane.NumberU64(common.ZONE_CTX)+1
}

func (r *frontierRecovery) spendPosition(w *types.WorkObject) {
	r.lane = w
	r.provisional++
}

type recoveryWorkKey struct{}

type recoveryWork struct {
	recovery        *frontierRecovery
	final           bool
	now             func() time.Time
	candidate       *recoveryCandidate
	dispatchCeiling int // Optional absolute suballocation within the final allowance.
}

func (r *frontierRecovery) work(ctx context.Context, now func() time.Time, final bool) (context.Context, context.CancelFunc) {
	work, cancel := context.WithTimeout(ctx, min(12*time.Second, r.networkDeadline(final).Sub(now())))
	return context.WithValue(work, recoveryWorkKey{}, recoveryWork{recovery: r, final: final, now: now}), cancel
}

func recoveryFromContext(ctx context.Context) recoveryWork {
	work, _ := ctx.Value(recoveryWorkKey{}).(recoveryWork)
	return work
}

func recoveryCandidateContext(ctx context.Context, candidate *recoveryCandidate) context.Context {
	work := recoveryFromContext(ctx)
	work.candidate = candidate
	return context.WithValue(ctx, recoveryWorkKey{}, work)
}

func (r *frontierRecovery) networkDeadline(final bool) time.Time {
	deadline := r.start.Add(recoveryOrdinaryTime)
	if final {
		return deadline.Add(frontierFinalRecoveryTime)
	}
	return deadline
}

func (w recoveryWork) timeExpired() bool {
	return w.recovery != nil && !w.now().Before(w.recovery.networkDeadline(w.final))
}

// beforeDispatch is called only after pacing and cancellation checks, at the
// serial stock transport boundary shared by every recovery retrieval route.
func (w recoveryWork) beforeDispatch() error {
	if w.recovery == nil {
		return nil
	}
	r := w.recovery
	count, limit := &r.ordinaryDispatches, recoveryOrdinaryDispatch
	if w.final {
		count, limit = &r.finalDispatches, recoveryFinalDispatch
		if w.dispatchCeiling > 0 {
			limit = min(limit, w.dispatchCeiling)
		}
	}
	if w.timeExpired() {
		r.preDispatch++
		return context.DeadlineExceeded
	}
	if *count >= limit {
		r.preDispatch++
		return errRecoveryDispatchLimit
	}
	(*count)++
	return nil
}

func (r *frontierRecovery) report(now time.Time, reason string, head *types.WorkObject, pending int) {
	r.reported = true
	r.peerRepair.report()
	elapsed := func(at time.Time) string {
		if at.IsZero() {
			return "unreached"
		}
		return at.Sub(r.start).String()
	}
	log.Printf("frontier recovery reason=%q elapsed=%s optional_rounds=%d exact_rounds=%d unsuccessful=%d provisional=%d ordinary_dispatch=%d final_dispatch=%d final_passes=%d final_trigger=%q failed=%d decoded=%d no_sources=%d rejected=%d pre_dispatch=%d admitted=%d relevant=%d installed=%d first_admission=%s first_installation=%s attempts=%d checkpoints=%d pending=%d retained_exact=%d retained_exact_bytes=%d peak_retained_exact=%d peak_retained_exact_bytes=%d retained_exact_hits=%d peak_pending=%d peak_pending_bytes=%d peak_graph=%d peak_graph_wire_bytes=%d installed_height=%d installed_hash=%s",
		reason, now.Sub(r.start), r.optional, r.exact, r.unsuccessful, r.provisional, r.ordinaryDispatches, r.finalDispatches, r.finalPasses, r.finalReason, r.failures, r.replies, r.noSources, r.rejected, r.preDispatch, r.admissions, r.relevant, r.installed, elapsed(r.firstAdmission), elapsed(r.firstInstallation), r.attempts, r.checkpoints, pending, r.retrievedObjects, r.retrievedBytes, r.peakRetrievedObjects, r.peakRetrievedBytes, r.retrievalHits, r.peakPending, r.peakPendingBytes, r.peakGraph, r.peakGraphBytes, head.NumberU64(common.ZONE_CTX), head.Hash())
}

func (r *frontierRecovery) refusal(w *types.WorkObject, reason string, head *types.WorkObject) error {
	candidate := r.candidates[w.Hash()]
	cause := candidate.last
	if cause == nil {
		cause = errFrontierWitnessUnavailable
	}
	dependency := fmt.Sprintf(" exact_parent=%s parent_height=%d", w.ParentHash(common.ZONE_CTX), w.NumberU64(common.ZONE_CTX)-1)
	if candidate.depth != nil {
		dependency = fmt.Sprintf(" exact_bridge=%s bridge_height=%d", candidate.depth.bridge, candidate.depth.height)
	}
	return frontierRecoveryRequired(w, fmt.Errorf("%s exhausted installed_height=%d installed_hash=%s ordinary_dispatch=%d final_dispatch=%d failed=%d decoded=%d no_sources=%d rejected=%d pre_dispatch=%d%s: %w",
		reason, head.NumberU64(common.ZONE_CTX), head.Hash(), r.ordinaryDispatches, r.finalDispatches, r.failures, r.replies, r.noSources, r.rejected, r.preDispatch, dependency, cause))
}

// exactReady checks a retained dependency by authenticated hash and height.
func (r *frontierRecovery) exactReady(f *publicFrontier, w *types.WorkObject, candidate *recoveryCandidate) bool {
	if f.get(common.ZONE_CTX, w.Hash()) != nil {
		return true
	}
	return r.observeBridge(f, candidate) || candidate.cachedSuffixReady(f, w)
}

// A rejected tip can be refreshed through the same authenticated exact route
// as its parents. The request shares the candidate attempt and network limits.
func (p *publicPeers) followRecoveryPath(ctx context.Context, f *publicFrontier, w *types.WorkObject, order int) error {
	work := recoveryFromContext(ctx)
	state := work.candidate
	if state != nil && state.tipBodyRejected && f.get(common.ZONE_CTX, w.Hash()) == nil {
		if work.recovery.replaceTip == nil {
			return state.last
		}
		fresh, err := getExact(ctx, p.frontierFetch, common.ZONE_CTX, w.Hash(), w.NumberU64(common.ZONE_CTX))
		if err != nil {
			return err
		}
		order, err = work.recovery.replaceTip(fresh)
		if err != nil {
			return frontierRecoveryRequired(fresh, err)
		}
		if state.tipBodyRejected {
			return errFrontierPendingBody
		}
		w = fresh
	}
	return f.followScreenedPath(ctx, w, p.frontierFetch, order)
}

func (p *publicPeers) tryRecovery(ctx context.Context, f *publicFrontier, r *frontierRecovery, w *types.WorkObject, order int, resolve func(common.Hash)) error {
	state := r.candidates[w.Hash()]
	if state == nil || r.attempts >= recoveryAttemptLimit {
		return nil
	}
	r.attempts++
	state.lastAttempt = r.attempts
	err := p.followRecoveryPath(recoveryCandidateContext(ctx, state), f, w, order)
	if hardFrontierLimit(err) {
		return frontierRecoveryRequired(w, err)
	}
	if err == nil {
		r.clearRetrieved(state)
		resolve(w.Hash())
		return nil
	}
	state.last = err
	var depth *frontierDepthError
	if errors.As(err, &depth) {
		state.depth = depth
		r.observeBridge(f, state)
	}
	return nil
}

func (p *publicPeers) finalRecovery(ctx context.Context, f *publicFrontier, backend *miningBackend, r *frontierRecovery,
	ordered []*types.WorkObject, resolve func(common.Hash), reason string) error {
	r.finalReason = reason
	final, cancel := r.work(ctx, backend.now, true)
	defer cancel()
	err := p.settleDepth(final, f, ordered, nil, resolve)
	if err != nil {
		r.report(backend.now(), reason, backend.window.Head(), len(r.candidates))
		return err
	}
	for _, w := range ordered {
		if r.candidates[w.Hash()] != nil {
			r.report(backend.now(), reason, backend.window.Head(), len(r.candidates))
			return r.refusal(w, reason, backend.window.Head())
		}
	}
	return nil
}

func (p *publicPeers) lookAhead(work context.Context, f *publicFrontier, tip *types.WorkObject, tryRange bool,
	add func(*types.WorkObject) (int, error)) error {
	deadline, _ := work.Deadline()
	recovery := recoveryFromContext(work).recovery
	if tryRange {
		bridges := 0
		if recovery != nil {
			bridges = recovery.relevant
		}
		rangeWork, stop := context.WithDeadline(work, deadline.Add(-10*time.Second))
		candidate, err := p.frontierRange(rangeWork, f, tip)
		stop()
		if err != nil {
			return err
		}
		if _, err := add(candidate); err != nil {
			return err
		}
		if recovery == nil && candidate != nil {
			return nil // Admission may have started an episode; stop idle I/O.
		}
		if recovery != nil && recovery.relevant > bridges {
			return nil // Leave the remaining interval for the newly eligible exact walk.
		}
	}
	if recovery != nil {
		if recovery.provisional >= recoveryPositionLimit {
			return nil
		}
		tip = recovery.lane
	} else {
		heads, _ := f.best()
		tip = f.get(common.ZONE_CTX, heads[common.ZONE_CTX])
	}
	pollWork, stop := context.WithDeadline(work, deadline.Add(-6*time.Second))
	defer stop()
	successor, err := p.pollFrontier(pollWork, tip.NumberU64(2)+1)
	if err != nil {
		return nil
	}
	if recovery != nil && recovery.followsLane(successor) {
		// An already pending authenticated candidate still goes through its
		// own walk. Ordinary successors spend exactly one provisional position.
		if recovery.candidates[successor.Hash()] == nil {
			err := f.accept(pollWork, successor, p.frontierFetch)
			if hardFrontierLimit(err) {
				return frontierRecoveryRequired(successor, err)
			}
			if err == nil {
				recovery.spendPosition(successor)
				return nil
			}
		}
	}
	_, err = add(successor)
	return err
}
