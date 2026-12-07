package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/big"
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

func (p *publicPeers) frontierFetch(ctx context.Context, axis int, hash common.Hash, height uint64) (*types.WorkObject, error) {
	defer p.timing.finish(timingExactRetrieval, p.timing.start())
	var last error
	for i, id := range p.sources(zone[:axis]) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		w, err := getExact(ctx, func(ctx context.Context, ax int, h common.Hash, _ uint64) (*types.WorkObject, error) {
			return p.frontierBlock(ctx, id, ax, h)
		}, axis, hash, height)
		if err == nil {
			p.timing.countRequest(requestExact, axis, sourceSuccess(i))
			return w, nil
		}
		last = err
	}
	p.timing.countRequest(requestExact, axis, requestSourcesExhausted)
	return nil, fmt.Errorf("missing stock block context=%d hash=%s height=%d: %v", axis, hash, height, last)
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
			return nil, errors.New("reviewed Prime knot has inconsistent origin evidence")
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
	for i, id := range p.sources(zone) {
		if ctx.Err() != nil {
			break
		}
		value, err := p.ask(ctx, id, zone, new(big.Int).SetUint64(height), &types.WorkObjectBlockView{})
		view, ok := value.(*types.WorkObjectBlockView)
		if err != nil {
			continue
		}
		if !ok || view == nil {
			p.timing.countRequest(requestByHeight, common.ZONE_CTX, requestRejectedView)
			continue
		}
		w := view.WorkObject
		if w == nil || w.WorkObjectHeader() == nil || w.Header() == nil || !w.Location().Equal(zone) ||
			w.Hash() == (common.Hash{}) || w.NumberU64(2) != height || w.Header().Hash() != w.WorkObjectHeader().HeaderHash() {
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
	return &reviewedFrontierError{cause: err, height: w.NumberU64(2), hash: w.Hash()}
}

func hardFrontierLimit(err error) bool {
	return errors.Is(err, errFrontierFloor) || errors.Is(err, errFrontierCapacity) || errors.Is(err, errFrontierRepresentation)
}

func (p *publicPeers) frontierRange(ctx context.Context, f *publicFrontier, tip *types.WorkObject) (*types.WorkObject, error) {
	defer p.timing.finish(timingRangeRecovery, p.timing.start())
	for _, id := range p.sources(zone) {
		req, stop := context.WithTimeout(ctx, 1500*time.Millisecond)
		value, err := p.ask(req, id, zone, tip.Hash(), []*types.WorkObjectBlockView{})
		stop()
		if err == nil && linkedSuccessors(tip, value) != nil {
			for _, view := range value.([]*types.WorkObjectBlockView)[1:] {
				if err := f.accept(ctx, view.WorkObject, p.frontierFetch); err != nil {
					if hardFrontierLimit(err) {
						return nil, frontierRecoveryRequired(view.WorkObject, err)
					}
					return view.WorkObject, nil
				}
			}
		}
		// Leave time for the exact-by-hash fallback.
		return nil, nil
	}
	return nil, nil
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
	nextPoll := time.Time{}
	startup := backend.now().Add(90 * time.Second)
	started, observed, lastReady := false, false, false
	for ctx.Err() == nil {
		now := backend.now()
		if !started && now.After(startup) {
			return errors.New("no verified successor of the reviewed Prime frontier at startup")
		}
		if !core.PublicMiningHeadFresh(backend.window.Head(), now) {
			backend.setFrontierReady(false, frontierStale)
		}
		wait, stop := context.WithTimeout(ctx, 2*time.Second)
		var reception timingSpan
		if len(observations) != 0 {
			reception = p.timing.start()
		}
		msg, _ := next(wait)
		stop()
		if !reception.at.IsZero() {
			p.timing.finish(timingPendingSubscription, reception)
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
			if observations[w.Hash()] != nil {
				p.timing.countDuplicateObservation(true)
				return unscreenedOrder, nil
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
			if len(observations) >= core.PublicMiningHistory || size > frontierBytes-pendingBytes {
				return unscreenedOrder, frontierRecoveryRequired(w, errors.New("pending observation budget exhausted"))
			}
			observations[w.Hash()] = w
			sizes[w.Hash()] = size
			pendingBytes += size
			backend.setFrontierReady(false, frontierUnresolved)
			backend.observePending(len(observations))
			return order, nil
		}
		tipOrder, err := add(w)
		if err != nil {
			return err
		}
		previous := backend.window.Head()
		before := previous.Hash()
		settleSelection := func(resolved bool) error {
			heads, _ := f.best()
			head := backend.window.Head()
			changed := heads[2] != head.Hash()
			if changed {
				backend.setFrontierReady(false, frontierInstalling)
				if err := f.selectWindow(backend.window); err != nil {
					return err
				}
				head = backend.window.Head()
				backend.frontierPhase.Store(uint32(frontierPersisting))
			}
			// Settle the verified suffix when observations resolve, even when
			// the installed winner stays the same. Local credit is independent
			// of issuance readiness and the optional look-ahead.
			if (changed || resolved) && started && len(observations) == 0 && core.PublicMiningHeadFresh(head, backend.now()) {
				backend.lockFrontier()
				backend.localSettled = true
				backend.endSettlementLocked()
				backend.timing.transition(backend.ready, backend.localSettled)
				backend.mu.Unlock()
			}
			if !changed {
				return nil
			}
			save := p.timing.start()
			err := checkpoint()
			p.timing.finish(timingCheckpoint, save)
			if err != nil {
				backend.setReady(false)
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
		work, cancel := context.WithTimeout(ctx, 12*time.Second)
		backend.frontierPhase.Store(uint32(frontierVerifying))
		resolved := false
		var tried common.Hash
		if w != nil && observations[w.Hash()] != nil &&
			w.NumberU64(2) <= previous.NumberU64(2)+core.PublicMiningBootstrapDepth {
			tried = w.Hash()
			exact, stop := context.WithTimeout(work, 5*time.Second)
			err := f.followScreenedPath(exact, w, p.frontierFetch, tipOrder)
			stop()
			if err != nil {
				log.Printf("public branch pending hash=%s height=%d: %v", w.Hash(), w.NumberU64(2), err)
				if hardFrontierLimit(err) {
					cancel()
					return frontierRecoveryRequired(w, err)
				}
			} else {
				delete(observations, w.Hash())
				pendingBytes -= sizes[w.Hash()]
				delete(sizes, w.Hash())
				observed, resolved = true, true
			}
		}
		// Install a completely resolved observed frontier before unrelated
		// look-ahead. Notification and publication still wait for readiness.
		if started && len(observations) == 0 {
			if err := settleSelection(resolved); err != nil {
				cancel()
				return err
			}
		}
		// A fresh, fully resolved observation already settled the stock
		// selection. Reach the existing readiness decision before optional
		// I/O, even if selection kept the incumbent or replaced its height.
		// The poll stays due for the next quiet or unresolved iteration.
		settledObservation := started && resolved && len(observations) == 0 &&
			core.PublicMiningHeadFresh(backend.window.Head(), backend.now())
		if !settledObservation && !backend.now().Before(nextPoll) {
			heads, _ := f.best()
			tip := f.get(2, heads[2])
			target := firstForwardObservation(observations, tip.NumberU64(2))
			if target > tip.NumberU64(2)+core.PublicMiningBootstrapDepth || !core.PublicMiningHeadFresh(tip, backend.now()) {
				candidate, err := p.frontierRange(work, f, tip)
				if err != nil {
					cancel()
					return err
				}
				if _, err := add(candidate); err != nil {
					cancel()
					return err
				}
			}
			heads, _ = f.best()
			tip = f.get(2, heads[2])
			if successor, err := p.pollFrontier(work, tip.NumberU64(2)+1); err == nil {
				if _, err := add(successor); err != nil {
					cancel()
					return err
				}
			}
			nextPoll = backend.now().Add(4 * time.Second)
		}
		backend.frontierPhase.Store(uint32(frontierVerifying))
		for hash, candidate := range observations {
			if work.Err() != nil {
				break
			}
			if hash == tried {
				p.timing.countPathRetry()
			}
			err := f.followPath(work, candidate, p.frontierFetch)
			if hardFrontierLimit(err) {
				cancel()
				return frontierRecoveryRequired(candidate, err)
			}
			if errors.Is(err, errFrontierDepth) {
				heads, _ := f.best()
				advanced := f.get(2, heads[2]).NumberU64(2)
				if advanced <= previous.NumberU64(2) || candidate.NumberU64(2) <= advanced {
					cancel()
					return frontierRecoveryRequired(candidate, err)
				}
				// A bounded range or verified successor made forward progress.
				// Give that existing recovery path another iteration.
			}
			if err == nil {
				delete(observations, hash)
				pendingBytes -= sizes[hash]
				delete(sizes, hash)
				observed = true
			}
		}
		cancel()
		if len(observations) != 0 {
			backend.frontierPhase.Store(uint32(frontierUnresolved))
		}
		prune := p.timing.start()
		f.pruneRetaining(observations)
		p.timing.finish(timingPrune, prune)
		heads, _ := f.best()
		if err := settleSelection(false); err != nil {
			return err
		}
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
