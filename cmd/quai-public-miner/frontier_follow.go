package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"math/big"
	"slices"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/peer"
	"google.golang.org/protobuf/proto"
)

func (p *publicPeers) frontierBlock(ctx context.Context, source peer.ID, axis int, hash common.Hash) (*types.WorkObject, error) {
	v, err := p.ask(ctx, source, zone[:axis], hash, &types.WorkObjectBlockView{})
	if err != nil {
		return nil, err
	}
	view, ok := v.(*types.WorkObjectBlockView)
	if !ok || view == nil {
		return nil, errors.New("stock peer did not supply a block view")
	}
	return view.WorkObject, nil
}

var errFrontierWitnessUnavailable = errors.New("exact stock witness unavailable")

func (p *publicPeers) frontierFetch(ctx context.Context, axis int, hash common.Hash, height uint64) (*types.WorkObject, error) {
	defer p.timing.finish(timingExactRetrieval, p.timing.start())
	var last error
	sources := p.recoverySources(zone[:axis], requestExact)
	work := recoveryFromContext(ctx)
	dispatches := 0
	if r := work.recovery; r != nil && p.repair != nil {
		sources = p.repairExactSources(r, axis, sources)
		dispatches = r.ordinaryDispatches + r.finalDispatches
	}
	if axis == common.ZONE_CTX && work.candidate != nil && work.candidate.rejectedHash == hash {
		if i := slices.Index(sources, work.candidate.rejectedSource); i >= 0 {
			rejected := sources[i]
			copy(sources[i:], sources[i+1:])
			sources[len(sources)-1] = rejected
		}
	}
	if len(sources) == 0 {
		recoveryFromContext(ctx).noSource()
		p.timing.countRequest(requestExact, axis, requestNoSources)
		p.requestPeerRepair(ctx, axis, true)
	}
	for i, id := range sources {
		if err := ctx.Err(); err != nil {
			recoveryFromContext(ctx).skippedDispatch()
			p.timing.countRequest(requestExact, axis, pacingOutcome(err))
			last = err
			break
		}
		var received bool
		w, err := getExact(ctx, func(ctx context.Context, ax int, h common.Hash, _ uint64) (*types.WorkObject, error) {
			w, err := p.frontierBlock(ctx, id, ax, h)
			received = err == nil
			return w, err
		}, axis, hash, height)
		if err == nil {
			if axis == common.ZONE_CTX && work.candidate != nil {
				work.candidate.zoneSource = id
			}
			p.timing.countRequest(requestExact, axis, sourceSuccess(i))
			return w, nil
		}
		if received {
			recoveryFromContext(ctx).rejectedView()
			p.timing.countRequest(requestExact, axis, requestRejectedView)
		}
		last = err
	}
	if r := work.recovery; r != nil && r.ordinaryDispatches+r.finalDispatches > dispatches {
		p.requestPeerRepair(ctx, axis, false)
	}
	p.timing.countRequest(requestExact, axis, requestSourcesExhausted)
	err := fmt.Errorf("%w: context=%d hash=%s height=%d", errFrontierWitnessUnavailable, axis, hash, height)
	return nil, errors.Join(err, last)
}

func (p *publicPeers) reviewedKnot(ctx context.Context, height uint64, hash common.Hash) (*types.WorkObject, error) {
	return verifiedKnotOrigin(ctx, height, hash, p.sources(zone), p.frontierBlock, time.Now)
}

func verifiedKnotOrigin(ctx context.Context, height uint64, hash common.Hash, sources []peer.ID, fetch func(context.Context, peer.ID, int, common.Hash) (*types.WorkObject, error), now func() time.Time) (*types.WorkObject, error) {
	var first *types.WorkObject
	seen := make(map[peer.ID]bool, len(sources))
	for _, id := range sources {
		if seen[id] {
			continue
		}
		seen[id] = true
		w, err := getExact(ctx, func(ctx context.Context, axis int, h common.Hash, _ uint64) (*types.WorkObject, error) {
			return fetch(ctx, id, axis, h)
		}, 2, hash, height)
		if err != nil {
			continue
		}
		if first == nil {
			first = w
			continue
		}
		if first.SealHash() != w.SealHash() || first.UncleHash() != types.CalcUncleHash(first.Uncles()) || w.UncleHash() != types.CalcUncleHash(w.Uncles()) {
			return nil, fmt.Errorf("%w: reviewed Prime knot has inconsistent origin evidence", errFrontierEvidenceConflict)
		}
		stamp := time.Unix(int64(w.Time()), 0)
		t := now()
		if stamp.After(t.Add(15*time.Second)) || t.Sub(stamp) > 5*time.Minute {
			return nil, errors.New("reviewed Prime knot outside startup freshness window")
		}
		return first, nil
	}
	return nil, errors.New("reviewed knot not retrieved from two distinct stock peers")
}

func (p *publicPeers) observedFrontierBlock(msg *pubsub.Message, now time.Time) *types.WorkObject {
	if msg == nil {
		return nil
	}
	var wire types.ProtoWorkObjectBlockView
	var view types.WorkObjectBlockView
	if proto.Unmarshal(msg.Data, &wire) != nil || view.ProtoDecode(&wire, zone) != nil ||
		view.WorkObject == nil || view.WorkObjectHeader() == nil || view.Header() == nil ||
		!view.Location().Equal(zone) || view.WorkObjectHeader().HeaderHash() != view.Header().Hash() ||
		!core.PublicMiningHeadFresh(view.WorkObject, now) {
		return nil
	}
	return view.WorkObject
}

func sourceSuccess(index int) requestOutcome {
	if index == 0 {
		return requestFirstSource
	}
	return requestAlternateSource
}

func (p *publicPeers) pollFrontier(ctx context.Context, height uint64) (*types.WorkObject, error) {
	defer p.timing.finish(timingOptionalPoll, p.timing.start())
	sources := p.recoverySources(zone, requestByHeight)
	if len(sources) == 0 {
		recoveryFromContext(ctx).noSource()
		p.timing.countRequest(requestByHeight, common.ZONE_CTX, requestNoSources)
		p.requestPeerRepair(ctx, common.ZONE_CTX, true)
	}
	for i, id := range sources {
		if err := ctx.Err(); err != nil {
			recoveryFromContext(ctx).skippedDispatch()
			p.timing.countRequest(requestByHeight, common.ZONE_CTX, pacingOutcome(err))
			break
		}
		value, err := p.ask(ctx, id, zone, new(big.Int).SetUint64(height), &types.WorkObjectBlockView{})
		view, ok := value.(*types.WorkObjectBlockView)
		if err != nil {
			continue
		}
		if !ok || view == nil {
			recoveryFromContext(ctx).rejectedView()
			p.timing.countRequest(requestByHeight, common.ZONE_CTX, requestRejectedView)
			continue
		}
		w := view.WorkObject
		if w == nil || w.WorkObjectHeader() == nil || w.Header() == nil || !w.Location().Equal(zone) ||
			w.NumberU64(2) != height || core.VerifyPublicMiningCommitment(w) != nil || w.Hash() == (common.Hash{}) {
			recoveryFromContext(ctx).rejectedView()
			p.timing.countRequest(requestByHeight, common.ZONE_CTX, requestRejectedView)
			continue
		}
		p.timing.countRequest(requestByHeight, common.ZONE_CTX, sourceSuccess(i))
		return w, nil
	}
	p.timing.countRequest(requestByHeight, common.ZONE_CTX, requestSourcesExhausted)
	return nil, errors.New("no stock peer supplied the requested Zone successor")
}

type reviewedFrontierError struct {
	cause  error
	height uint64
	hash   common.Hash
}

func (e *reviewedFrontierError) Error() string {
	return fmt.Sprintf("reviewed frontier required: Zone height=%d hash=%s: %v", e.height, e.hash, e.cause)
}
func (e *reviewedFrontierError) Unwrap() error { return e.cause }
func frontierRecoveryRequired(w *types.WorkObject, err error) error {
	var refusal *reviewedFrontierError
	if errors.As(err, &refusal) {
		return refusal
	}
	return &reviewedFrontierError{cause: err, height: w.NumberU64(2), hash: w.Hash()}
}

func hardFrontierLimit(err error) bool {
	var refusal *reviewedFrontierError
	return errors.As(err, &refusal) || errors.Is(err, errFrontierFloor) || errors.Is(err, errFrontierCapacity) ||
		errors.Is(err, errFrontierRepresentation) || errors.Is(err, errFrontierEvidenceConflict)
}

func (p *publicPeers) frontierRange(ctx context.Context, f *publicFrontier, tip *types.WorkObject) (*types.WorkObject, error) {
	defer p.timing.finish(timingRangeRecovery, p.timing.start())
	sources := p.recoverySources(zone, requestRange)
	if len(sources) == 0 {
		recoveryFromContext(ctx).noSource()
		p.timing.countRequest(requestRange, common.ZONE_CTX, requestNoSources)
		p.requestPeerRepair(ctx, common.ZONE_CTX, true)
		return nil, nil
	}
	// Keep one dispatched range per poll to leave room for other routes.
	req, stop := context.WithTimeout(ctx, 1500*time.Millisecond)
	value, err := p.ask(req, sources[0], zone, tip.Hash(), []*types.WorkObjectBlockView{})
	stop()
	if err != nil {
		return nil, nil
	}
	if linkedSuccessors(tip, value) == nil {
		recoveryFromContext(ctx).rejectedView()
		p.timing.countRequest(requestRange, common.ZONE_CTX, requestRejectedView)
		return nil, nil
	}
	recovery := recoveryFromContext(ctx).recovery
	for _, view := range value.([]*types.WorkObjectBlockView)[1:] {
		if recovery != nil {
			if recovery.provisional >= recoveryPositionLimit || !recovery.followsLane(view.WorkObject) {
				break
			}
			if recovery.candidates[view.Hash()] != nil {
				return view.WorkObject, nil
			}
		}
		if err := f.accept(ctx, view.WorkObject, p.frontierFetch); err != nil {
			if hardFrontierLimit(err) {
				return nil, frontierRecoveryRequired(view.WorkObject, err)
			}
			return view.WorkObject, nil
		}
		if recovery != nil {
			recovery.spendPosition(view.WorkObject)
			if recovery.reachedNewBridge(f) {
				break
			}
		}
	}
	return nil, nil
}

func (f *publicFrontier) orderedObservations(observations map[common.Hash]*types.WorkObject) []*types.WorkObject {
	ordered := make([]*types.WorkObject, 0, len(observations))
	for _, candidate := range observations {
		ordered = append(ordered, candidate)
	}
	slices.SortFunc(ordered, func(a, b *types.WorkObject) int {
		aKnown := f.get(common.ZONE_CTX, a.ParentHash(common.ZONE_CTX)) != nil
		bKnown := f.get(common.ZONE_CTX, b.ParentHash(common.ZONE_CTX)) != nil
		if aKnown != bKnown {
			if aKnown {
				return -1
			}
			return 1
		}
		aHeight, bHeight := a.NumberU64(common.ZONE_CTX), b.NumberU64(common.ZONE_CTX)
		if aHeight < bHeight {
			return -1
		}
		if aHeight > bHeight {
			return 1
		}
		aHash, bHash := a.Hash(), b.Hash()
		return bytes.Compare(aHash[:], bHash[:])
	})
	return ordered
}

// resumeRecoveryOrder keeps the unserved candidate first even when optional
// retrieval changes the set. A removed candidate falls back to stock ordering.
func resumeRecoveryOrder(ordered []*types.WorkObject, resumeAt common.Hash) []*types.WorkObject {
	if i := slices.IndexFunc(ordered, func(w *types.WorkObject) bool { return w.Hash() == resumeAt }); i > 0 {
		return slices.Concat(ordered[i:], ordered[:i])
	}
	return ordered
}

// settleDepth runs two fair passes over the eligible candidates in one
// terminal window. A recovery-scoped context also carries the final dispatch
// reservation and the episode's attempt counter.
func (p *publicPeers) settleDepth(ctx context.Context, f *publicFrontier, ordered []*types.WorkObject,
	depthWait map[common.Hash]*frontierDepthError, resolve func(common.Hash)) error {
	final, stop := context.WithTimeout(ctx, frontierFinalRecoveryTime)
	defer stop()
	deadline, _ := final.Deadline()
	workState := recoveryFromContext(ctx)
	recovery := workState.recovery
	failures := make(map[common.Hash]error)
	settled := make(map[common.Hash]bool)
	// A graph hit was fully verified on another walk. Removing its pending
	// record is bookkeeping, with no transport or candidate retry.
	reconcileVerified := func() {
		if recovery == nil {
			return
		}
		for _, w := range ordered {
			hash := w.Hash()
			if candidate := recovery.candidates[hash]; !settled[hash] && candidate != nil && f.get(common.ZONE_CTX, hash) != nil {
				recovery.clearRetrieved(candidate)
				resolve(hash)
				settled[hash] = true
			}
		}
	}
	for pass := 0; pass < 2 && final.Err() == nil; pass++ {
		reconcileVerified()
		eligible := make([]*types.WorkObject, 0, len(ordered))
		for _, w := range ordered {
			hash := w.Hash()
			if settled[hash] {
				continue
			}
			if recovery != nil {
				candidate := recovery.candidates[hash]
				if candidate != nil && recovery.exactReady(f, w, candidate) {
					eligible = append(eligible, w)
				}
			} else if depth := depthWait[hash]; depth != nil && f.get(common.ZONE_CTX, depth.bridge) != nil {
				eligible = append(eligible, w)
			}
		}
		if len(eligible) == 0 {
			break
		}
		probeDeadline := time.Time{}
		probeDispatchLimit := 0
		if recovery != nil {
			recovery.finalPasses++
			if pass == 0 && len(eligible) > 1 {
				// Preserve one full-sized finishing opportunity inside the
				// shared deadline. Probe the other eligible paths briefly
				// first. Give the saved ordinary cursor the finishing turn
				// when it is eligible, otherwise use the last stable entry.
				if chosen := slices.IndexFunc(eligible, func(w *types.WorkObject) bool { return w.Hash() == recovery.resumeAt }); chosen >= 0 {
					finish := eligible[chosen]
					copy(eligible[chosen:], eligible[chosen+1:])
					eligible[len(eligible)-1] = finish
				}
				probeDeadline = time.Now().Add(time.Until(deadline) / 6)
				probeDispatchLimit = recovery.finalDispatches + (recoveryFinalDispatch-recovery.finalDispatches)/5
			}
		}
		for i, w := range eligible {
			if final.Err() != nil || workState.timeExpired() || recovery != nil && (recovery.attempts >= recoveryAttemptLimit || recovery.finalDispatches >= recoveryFinalDispatch) {
				break
			}
			budget := time.Until(deadline) / time.Duration(len(eligible)-i)
			attemptState := workState
			hash := w.Hash()
			if recovery != nil {
				attemptState.candidate = recovery.candidates[hash]
				if beforeFinisher := len(eligible) - i - 1; !probeDeadline.IsZero() && beforeFinisher > 0 {
					if recovery.finalDispatches >= probeDispatchLimit || !time.Now().Before(probeDeadline) {
						continue
					}
					budget = time.Until(probeDeadline) / time.Duration(beforeFinisher)
					attemptState.dispatchCeiling = recovery.finalDispatches + (probeDispatchLimit-recovery.finalDispatches)/beforeFinisher
					if attemptState.dispatchCeiling == recovery.finalDispatches {
						continue
					}
				}
				recovery.attempts++
				attemptState.candidate.lastAttempt = recovery.attempts
			}
			attempt, cancel := context.WithTimeout(final, budget)
			if recovery != nil {
				attempt = context.WithValue(attempt, recoveryWorkKey{}, attemptState)
			}
			err := p.followRecoveryPath(attempt, f, w, unscreenedOrder)
			cancel()
			switch {
			case err == nil:
				if recovery != nil {
					recovery.clearRetrieved(recovery.candidates[hash])
				}
				resolve(hash)
				settled[hash] = true
			case hardFrontierLimit(err):
				return frontierRecoveryRequired(w, err)
			default:
				failures[hash] = err
				if recovery != nil {
					recovery.candidates[hash].last = err
				}
			}
		}
		if pass == 0 && recovery != nil && len(settled) < len(ordered) {
			// Let a repair already in flight supply the second pass. It cannot
			// extend the shared deadline or spend the finishing half of it.
			wait, cancel := context.WithDeadline(final, deadline.Add(-frontierFinalRecoveryTime/2))
			recovery.peerRepair.wait(wait)
			cancel()
		}
	}
	if recovery != nil {
		reconcileVerified()
		return nil // The episode reports any remaining observations and diagnostics.
	}
	for _, w := range ordered {
		if depth := depthWait[w.Hash()]; depth != nil {
			if err := failures[w.Hash()]; err != nil {
				return frontierRecoveryRequired(w, err)
			}
			return frontierRecoveryRequired(w, depth)
		}
	}
	return nil
}

func (p *publicPeers) followFrontiers(ctx context.Context, f *publicFrontier, backend *miningBackend,
	checkpoint, startStratum func() error, next func(context.Context) (*pubsub.Message, error)) (err error) {
	p.timing, f.timing = backend.timing, backend.timing
	defer backend.timing.stop()
	defer func() {
		if err != nil {
			backend.setFrontierReady(false, frontierUnresolved)
		}
	}()
	loggedHistorical := false
	observations := make(map[common.Hash]*types.WorkObject)
	sizes := make(map[common.Hash]int)
	pendingBytes := 0
	var episode *frontierRecovery
	nextPoll := time.Time{}
	startup := backend.now().Add(90 * time.Second)
	started, observed, lastReady := false, false, false
	defer func() {
		if len(observations) != 0 {
			backend.setFrontierReady(false, frontierUnresolved)
		}
		if episode != nil && !episode.reported {
			episode.report(backend.now(), "unresolved stop", backend.window.Head(), len(observations))
		}
	}()
	settleSelection := func(episode *frontierRecovery) error {
		heads, _ := f.best()
		changed := heads[2] != backend.window.Head().Hash()
		if changed {
			if episode != nil && episode.checkpoints >= recoveryCheckpointLimit {
				return errors.New("recovery checkpoint allowance exhausted")
			}
			backend.setFrontierReady(false, frontierInstalling)
			if err := f.selectWindow(backend.window); err != nil {
				return err
			}
			backend.frontierPhase.Store(uint32(frontierPersisting))
		}
		if (changed || episode != nil) && started && len(observations) == 0 && core.PublicMiningHeadFresh(backend.window.Head(), backend.now()) {
			backend.lockFrontier()
			backend.localSettled = true
			backend.endSettlementLocked()
			backend.timing.transition(backend.ready, backend.localSettled)
			backend.mu.Unlock()
		}
		if !changed {
			return nil
		}
		if episode != nil {
			episode.installed++
			episode.checkpoints++
			if episode.firstInstallation.IsZero() {
				episode.firstInstallation = backend.now()
			}
		}
		save := p.timing.start()
		err := checkpoint()
		p.timing.finish(timingCheckpoint, save)
		if err != nil {
			return err
		}
		if !started {
			backend.frontierPhase.Store(uint32(frontierStartup))
			if err := startStratum(); err != nil {
				return err
			}
			started = true
			backend.timing.activate(backend.ready, backend.localSettled)
		}
		return nil
	}
	for ctx.Err() == nil {
		now := backend.now()
		if !started && episode == nil && now.After(startup) {
			return errors.New("no verified successor of the reviewed Prime frontier at startup")
		}
		if !core.PublicMiningHeadFresh(backend.window.Head(), now) {
			backend.setFrontierReady(false, frontierStale)
		}
		wait, stop := context.WithTimeout(ctx, 2*time.Second)
		var reception timingSpan
		if episode != nil {
			reception = p.timing.start()
		}
		msg, _ := next(wait)
		stop()
		if !reception.at.IsZero() {
			p.timing.finish(timingPendingSubscription, reception)
		}
		if ctx.Err() != nil {
			break
		}
		screen := p.timing.start()
		w := p.observedFrontierBlock(msg, backend.now())
		p.timing.finish(timingObservationScreen, screen)
		add := func(w *types.WorkObject) (int, error) {
			if w == nil {
				return unscreenedOrder, nil
			}
			if f.get(2, w.Hash()) != nil {
				p.timing.countDuplicateObservation(false)
				return unscreenedOrder, nil
			}
			hash := w.Hash()
			previous := observations[hash]
			var replacement *recoveryCandidate
			if previous != nil {
				p.timing.countDuplicateObservation(true)
				replacement = episode.candidates[hash]
				if !replacement.tipBodyRejected || previous.SealHash() != w.SealHash() ||
					previous.NumberU64(common.ZONE_CTX) != w.NumberU64(common.ZONE_CTX) {
					return unscreenedOrder, nil
				}
			}
			// A block strictly before the reviewed Prime coincidence cannot
			// compete in this descendant graph. A different block at the
			// coincidence height still goes through the recovery-floor gate.
			if w.NumberU64(2) < f.anchorHeight {
				if !loggedHistorical {
					log.Printf("public observation outside reviewed anchor hash=%s height=%d anchor=%d",
						w.Hash(), w.NumberU64(2), f.anchorHeight)
					loggedHistorical = true
				}
				return unscreenedOrder, nil
			}
			if err := core.VerifyPublicMiningCommitment(w); err != nil {
				return unscreenedOrder, nil
			}
			if replacement != nil {
				if err := f.verify.ScreenZoneBody(w); err != nil {
					return unscreenedOrder, nil
				}
			}
			order, err := f.order(w)
			if err != nil {
				return unscreenedOrder, nil
			}
			if w.NumberU64(2) <= f.floor {
				return unscreenedOrder, frontierRecoveryRequired(w, errFrontierFloor)
			}
			wire, err := w.ConvertToBlockView().ProtoEncode()
			if err != nil {
				return unscreenedOrder, err
			}
			size := proto.Size(wire)
			oldSize := sizes[hash]
			if replacement != nil {
				oldWire, err := previous.ConvertToBlockView().ProtoEncode()
				if err != nil {
					return unscreenedOrder, err
				}
				if proto.Equal(wire, oldWire) {
					return unscreenedOrder, nil
				}
			}
			if (replacement == nil && len(observations) >= core.PublicMiningHistory) || size-oldSize > frontierBytes-pendingBytes {
				return unscreenedOrder, frontierRecoveryRequired(w, errors.New("pending observation budget exhausted"))
			}
			if episode == nil {
				episode = newFrontierRecovery(backend.now(), backend.window.Head())
				episode.peerRepair.root = ctx
			}
			if size-oldSize > frontierBytes-pendingBytes-episode.retrievedBytes {
				// Announcements take precedence over optional retrieval
				// continuations. The observations themselves remain pending.
				for _, candidate := range episode.candidates {
					episode.clearRetrieved(candidate)
				}
			}
			if replacement == nil {
				episode.candidates[hash] = &recoveryCandidate{}
			} else {
				replacement.tipBodyRejected = false
			}
			observations[hash] = w
			sizes[hash] = size
			pendingBytes += size - oldSize
			episode.pendingBytes = pendingBytes
			episode.measure(f, len(observations), pendingBytes)
			backend.setFrontierReady(false, frontierUnresolved)
			backend.observePending(len(observations))
			return order, nil
		}
		first := episode == nil
		tipOrder, err := add(w)
		if err != nil {
			return err
		}
		before := backend.window.Head().Hash()
		// Idle look-ahead has no unresolved evidence and no recovery episode.
		// If it discovers an unresolved successor, the first recovery round
		// below starts after that observation enters the pending set.
		if episode == nil && !backend.now().Before(nextPoll) {
			work, cancel := context.WithTimeout(ctx, 12*time.Second)
			heads, _ := f.best()
			tip := f.get(common.ZONE_CTX, heads[common.ZONE_CTX])
			err := p.lookAhead(work, f, tip, !core.PublicMiningHeadFresh(tip, backend.now()), add)
			cancel()
			if err != nil {
				return err
			}
			nextPoll = backend.now().Add(4 * time.Second)
		}
		if episode != nil {
			episode.replaceTip = add
			episode.measure(f, len(observations), pendingBytes)
			resolve := func(hash common.Hash) {
				if candidate := episode.candidates[hash]; candidate != nil {
					episode.countVerifiedPrefix(candidate, observations[hash])
					episode.clearRetrieved(candidate)
				}
				delete(episode.candidates, hash)
				delete(observations, hash)
				pendingBytes -= sizes[hash]
				episode.pendingBytes = pendingBytes
				delete(sizes, hash)
				observed = true
			}
			ordered := resumeRecoveryOrder(f.orderedObservations(observations), episode.resumeAt)
			exactReady := false
			preProgress := episode.relevant
			for _, candidate := range ordered {
				state := episode.candidates[candidate.Hash()]
				if (!first || state.last != nil) && episode.exactReady(f, candidate, state) {
					exactReady = true
				}
			}
			reason := episode.exhausted(backend.now(), exactReady)
			if reason == "" && (exactReady && episode.exact < recoveryExactLimit || !backend.now().Before(episode.next)) {
				work, cancel := episode.work(ctx, backend.now, false)
				backend.frontierPhase.Store(uint32(frontierVerifying))
				beforeProgress := preProgress
				beforeForward := episode.provisional
				exactOnly := exactReady && episode.exact < recoveryExactLimit
				if exactOnly {
					episode.exact++
				} else {
					episode.optional++
				}
				var tried common.Hash
				if first && w != nil && len(observations) == 1 && observations[w.Hash()] != nil &&
					w.NumberU64(2) <= backend.window.Head().NumberU64(2)+core.PublicMiningBootstrapDepth {
					tried = w.Hash()
					exact, stop := context.WithTimeout(work, 5*time.Second)
					err := p.tryRecovery(exact, f, episode, w, tipOrder, resolve)
					stop()
					if err != nil {
						cancel()
						return err
					}
				}
				if !exactOnly && len(observations) != 0 && episode.provisional < recoveryPositionLimit {
					tip := episode.lane
					target := firstForwardObservation(observations, tip.NumberU64(2))
					tryRange := target > tip.NumberU64(2)+core.PublicMiningBootstrapDepth || !core.PublicMiningHeadFresh(tip, backend.now())
					if err := p.lookAhead(work, f, tip, tryRange, add); err != nil {
						cancel()
						return err
					}
				}
				// Resnapshot after retrieval, which may have added a competitor.
				if !exactOnly || tried != (common.Hash{}) {
					ordered = resumeRecoveryOrder(f.orderedObservations(observations), episode.resumeAt)
				}
				// Round budgets are shared among runnable observations. A
				// slow candidate leaves both its continuation and the next
				// candidate's place available across work slices.
				runnable := func(candidate *types.WorkObject) bool {
					hash := candidate.Hash()
					state := episode.candidates[hash]
					return state != nil && hash != tried && (!exactOnly && state.depth == nil || episode.exactReady(f, candidate, state))
				}
				episode.resumeAt = common.Hash{}
				if len(ordered) > 1 {
					episode.resumeAt = ordered[1].Hash()
				}
				deadline, _ := work.Deadline()
				for i, candidate := range ordered {
					if !runnable(candidate) {
						continue
					}
					if work.Err() != nil || recoveryFromContext(work).timeExpired() {
						episode.resumeAt = candidate.Hash()
						break
					}
					remaining := 1
					for _, nextCandidate := range ordered[i+1:] {
						if runnable(nextCandidate) {
							remaining++
						}
					}
					budget := time.Until(deadline) / time.Duration(remaining)
					attempt, stop := context.WithTimeout(work, budget)
					err := p.tryRecovery(attempt, f, episode, candidate, unscreenedOrder, resolve)
					stop()
					if err != nil {
						cancel()
						return err
					}
				}
				cancel()
				if !exactOnly {
					episode.next = backend.now().Add(4 * time.Second)
				}
				exactReady = false
				for hash, pending := range observations {
					state := episode.candidates[hash]
					if episode.exactReady(f, pending, state) {
						exactReady = true
					}
				}
				if episode.relevant == beforeProgress && episode.provisional == beforeForward {
					episode.unsuccessful++
				}
				reason = episode.exhausted(backend.now(), exactReady)
			}
			if reason != "" && len(observations) != 0 {
				ordered = f.orderedObservations(observations)
				if err := p.finalRecovery(ctx, f, backend, episode, ordered, resolve, reason); err != nil {
					return err
				}
			}
		}
		f.pruneRetaining(observations)
		if err := settleSelection(episode); err != nil {
			return err
		}
		if episode != nil && len(observations) == 0 {
			episode.measure(f, 0, 0)
			episode.report(backend.now(), "settled", backend.window.Head(), 0)
			nextPoll = episode.next
			episode = nil
		}
		heads, _ := f.best()
		// A received height is a retrieval hint. Stock selection and the
		// unresolved-candidate fence decide whether mining can resume.
		ready := started && observed && len(observations) == 0 && core.PublicMiningHeadFresh(backend.window.Head(), backend.now())
		phase := frontierUnresolved
		if len(observations) == 0 {
			phase = frontierStale
			if !started || !observed {
				phase = frontierStartup
			}
		} else if selected := f.get(common.ZONE_CTX, heads[common.ZONE_CTX]); selected != nil {
			for hash, candidate := range observations {
				if hash != selected.Hash() && candidate.NumberU64(common.ZONE_CTX) == selected.NumberU64(common.ZONE_CTX) {
					phase = frontierUnresolvedCompetition
					break
				}
			}
		}
		backend.observeDashboard(f, heads, len(observations))
		backend.setFrontierReady(ready, phase)
		if ready != lastReady || heads[2] != before {
			log.Printf("public mining height=%d unresolved=%d issuance_ready=%t pilot_enabled=%t",
				backend.window.Head().NumberU64(2), len(observations), ready, backend.pilot != nil && backend.pilot.Enabled())
			lastReady = ready
		}
	}
	return nil
}
