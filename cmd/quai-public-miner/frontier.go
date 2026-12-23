package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/big"
	"time"

	"github.com/dominant-strategies/go-quai/cmd/utils"
	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	"google.golang.org/protobuf/proto"
)

const frontierObjects = 256
const frontierBytes = 20 << 20

var (
	errFrontierFloor          = errors.New("missing in-budget common Zone ancestry")
	errFrontierDepth          = errors.New("exact Zone path exceeds the recovery depth")
	errFrontierCapacity       = errors.New("public frontier evidence budget exhausted")
	errFrontierRepresentation = errors.New("stock frontier cache could not represent candidate")
)

type frontierKey struct {
	ctx  int
	hash common.Hash
}

type frontierObject struct {
	work  *types.WorkObject
	bytes int
}

// publicFrontier owns the bounded by-hash graph and selects the Stratum
// window through the released coordinator. Pending announcements are owned
// by the follower and always fence issuance until verified and compared.
type publicFrontier struct {
	verify       *core.PublicFrontierVerifier
	selector     *utils.PublicMiningSelector
	objects      map[frontierKey]frontierObject
	bytes        int
	floor        uint64
	anchorHeight uint64
	timing       *frontierTiming
}

type frontierFetch func(context.Context, int, common.Hash, uint64) (*types.WorkObject, error)

func newPublicFrontier(window *core.PublicMiningWindow) *publicFrontier {
	return &publicFrontier{verify: core.NewPublicFrontierVerifier(window, genesis), objects: make(map[frontierKey]frontierObject)}
}

func (f *publicFrontier) get(ctx int, hash common.Hash) *types.WorkObject {
	return f.objects[frontierKey{ctx, hash}].work
}

func (f *publicFrontier) keep(ctx int, w *types.WorkObject) error {
	key := frontierKey{ctx, w.Hash()}
	if stored := f.objects[key].work; stored != nil {
		if w.SealHash() != stored.SealHash() {
			return fmt.Errorf("%w: inconsistent sealed object at exact hash", errFrontierEvidenceConflict)
		}
		return nil
	}
	wire, err := w.ConvertToBlockView().ProtoEncode()
	if err != nil {
		return err
	}
	size := proto.Size(wire)
	if len(f.objects) == frontierObjects || size > frontierBytes-f.bytes {
		return errFrontierCapacity
	}
	f.objects[key] = frontierObject{w, size}
	f.bytes += size
	return nil
}

func getExact(ctx context.Context, fetch frontierFetch, axis int, hash common.Hash, height uint64) (*types.WorkObject, error) {
	if hash == (common.Hash{}) || height == 0 {
		return nil, errors.New("missing public context request identity")
	}
	w, err := fetch(ctx, axis, hash, height)
	if err != nil {
		return nil, err
	}
	if w == nil || w.WorkObjectHeader() == nil || w.Header() == nil || !w.Location().Equal(zone) ||
		w.NumberU64(axis) != height {
		return nil, errors.New("context reply does not match exact hash, height and block binding")
	}
	if err := core.VerifyPublicMiningCommitment(w); err != nil {
		return nil, fmt.Errorf("exact context reply commitment: %w", err)
	}
	if w.Hash() != hash {
		return nil, errors.New("context reply does not match exact hash, height and block binding")
	}
	return w, nil
}

func (f *publicFrontier) bootstrap(ctx context.Context, knot *types.WorkObject, fetch frontierFetch) error {
	if f.selector != nil || knot.NumberU64(2) < core.PublicMiningBootstrapDepth+16 {
		return errors.New("invalid reviewed Prime coincidence")
	}
	if order, err := f.verify.Order(knot); err != nil || order != common.PRIME_CTX {
		return fmt.Errorf("reviewed coincidence is not verified Prime order: %v", err)
	}
	f.anchorHeight = knot.NumberU64(2)
	f.floor = f.anchorHeight
	var views [3]*types.WorkObject
	views[2] = knot
	h := knot
	witness := func(axis int, w *types.WorkObject) error {
		if err := f.keep(axis, w); err != nil {
			return err
		}
		f.verify.AddWitness(axis, w)
		return nil
	}
	for i := 0; i < core.PublicMiningBootstrapDepth; i++ {
		p, err := getExact(ctx, fetch, 2, h.ParentHash(2), h.NumberU64(2)-1)
		if err != nil {
			return err
		}
		if _, err := f.verify.Order(p); err != nil {
			return err
		}
		if err := witness(2, p); err != nil {
			return err
		}
		h = p
	}
	for axis := 0; axis < 2; axis++ {
		prev, err := getExact(ctx, fetch, axis, knot.ParentHash(axis), knot.NumberU64(axis)-1)
		if err != nil {
			return err
		}
		if err := witness(axis, prev); err != nil {
			return err
		}
		var errBody error
		views[axis], errBody = getExact(ctx, fetch, axis, knot.Hash(), knot.NumberU64(axis))
		if errBody != nil {
			return errBody
		}
		if axis == 0 && f.get(2, prev.Hash()) == nil {
			origin, err := getExact(ctx, fetch, 2, prev.Hash(), prev.NumberU64(2))
			if err != nil {
				return err
			}
			if order, err := f.verify.Order(origin); err != nil || order != 0 || origin.SealHash() != prev.SealHash() {
				return errors.New("required originating Prime parent is invalid")
			}
			if err := witness(2, origin); err != nil {
				return err
			}
		}
	}
	// Zone VerifyHeader derives the expansion state from the previous
	// Zone parent's Prime terminus and that terminus's own Prime parent.
	previous := f.get(2, knot.ParentHash(2))
	termHash, termHeight := previous.PrimeTerminusHash(), previous.PrimeTerminusNumber().Uint64()
	if order, err := f.verify.Order(previous); err == nil && order == 0 {
		termHash, termHeight = previous.Hash(), previous.NumberU64(0)
	}
	term := f.get(2, termHash)
	if term == nil {
		upper, err := getExact(ctx, fetch, 0, termHash, termHeight)
		if err != nil {
			return err
		}
		term, err = getExact(ctx, fetch, 2, termHash, upper.NumberU64(2))
		if err != nil {
			return err
		}
		if order, err := f.verify.Order(term); err != nil || order != 0 || term.SealHash() != upper.SealHash() {
			return errors.New("invalid pre-knot Prime terminus")
		}
		if err := witness(2, term); err != nil {
			return err
		}
	}
	if f.get(0, term.ParentHash(0)) == nil && term.NumberU64(0) > 1 {
		parent, err := getExact(ctx, fetch, 0, term.ParentHash(0), term.NumberU64(0)-1)
		if err != nil {
			return err
		}
		if err := witness(0, parent); err != nil {
			return err
		}
	}
	if _, err := f.verify.VerifyCoincidence(views, 0, true); err != nil {
		return err
	}
	var scores [3]*big.Int
	for axis, view := range views {
		if err := f.keep(axis, view); err != nil {
			return err
		}
		scores[axis] = f.verify.Entropy(view, axis)
		if scores[axis].Sign() <= 0 {
			return errors.New("unknown reviewed frontier entropy")
		}
	}
	f.selector = utils.NewPublicMiningSelector(knot, scores)
	return nil
}

func (f *publicFrontier) order(w *types.WorkObject) (int, error) {
	defer f.timing.finish(timingOrder, f.timing.start())
	return f.verify.Order(w)
}

func (f *publicFrontier) best() ([3]common.Hash, *big.Int) {
	defer f.timing.finish(timingSelection, f.timing.start())
	return f.selector.Best()
}

const unscreenedOrder = -1

func (f *publicFrontier) accept(ctx context.Context, w *types.WorkObject, fetch frontierFetch) error {
	return f.acceptScreened(ctx, w, fetch, unscreenedOrder)
}

// screenedOrder is reusable only for the identical, locally screened object.
// The context bodies and the full stock coincidence checks are still required.
func (f *publicFrontier) acceptScreened(ctx context.Context, w *types.WorkObject, fetch frontierFetch, screenedOrder int) error {
	if f.get(2, w.Hash()) != nil {
		return nil
	}
	if w.NumberU64(2) <= f.floor {
		return errFrontierFloor
	}
	order := screenedOrder
	var err error
	if order == unscreenedOrder {
		order, err = f.order(w)
		if err != nil {
			return err
		}
	}
	selectParent := f.timing.start()
	extendable := f.selector.CanExtend(w, order)
	f.timing.finish(timingSelection, selectParent)
	if !extendable {
		return errors.New("no stock-compatible parent frontier")
	}
	// The number of context views is known before fetching their bodies.
	if len(f.objects)+common.ZONE_CTX-order+1 > frontierObjects {
		return errFrontierCapacity
	}
	var views [3]*types.WorkObject
	views[2] = w
	for axis := order; axis < 2; axis++ {
		views[axis], err = getExact(ctx, fetch, axis, w.Hash(), w.NumberU64(axis))
		if err != nil {
			return err
		}
	}
	// Refuse oversize input before advancing the verifier or coordinator.
	bytes := f.bytes
	for axis := order; axis <= 2; axis++ {
		wire, err := views[axis].ConvertToBlockView().ProtoEncode()
		if err != nil {
			return err
		}
		bytes += proto.Size(wire)
	}
	if bytes > frontierBytes {
		return errFrontierCapacity
	}
	verify := f.timing.start()
	score, err := f.verify.VerifyCoincidence(views, order, false)
	f.timing.finish(timingCoincidence, verify)
	if err != nil {
		return err
	}
	selectCandidate := f.timing.start()
	admissionErr := f.selector.Add(w, order, score)
	f.timing.finish(timingSelection, selectCandidate)
	if admissionErr != nil {
		for axis := order; axis <= 2; axis++ {
			f.verify.Forget(axis, w.Hash())
		}
		return fmt.Errorf("%w: verified hash=%s height=%d parent=%s order=%d entropy=%s: %v", errFrontierRepresentation, w.Hash(), w.NumberU64(2), w.ParentHash(2), order, score, admissionErr)
	}
	for axis := order; axis <= 2; axis++ {
		if err := f.keep(axis, views[axis]); err != nil {
			return err
		}
	}
	f.timing.finish(timingVerifiedAdmission, verify)
	if work := recoveryFromContext(ctx); work.recovery != nil {
		work.recovery.admissions++
		work.recovery.peakGraph = max(work.recovery.peakGraph, len(f.objects))
		work.recovery.peakGraphBytes = max(work.recovery.peakGraphBytes, f.bytes)
		if work.recovery.firstAdmission.IsZero() {
			work.recovery.firstAdmission = work.now()
		}
	}
	return nil
}

// frontierDepthError names the exact bridge at the end of the bounded walk.
type frontierDepthError struct {
	bridge common.Hash
	height uint64
}

func (e *frontierDepthError) Error() string { return errFrontierDepth.Error() }

func (e *frontierDepthError) Unwrap() error { return errFrontierDepth }

func (f *publicFrontier) followPath(ctx context.Context, tip *types.WorkObject, fetch frontierFetch) error {
	return f.followScreenedPath(ctx, tip, fetch, unscreenedOrder)
}

func (f *publicFrontier) followScreenedPath(ctx context.Context, tip *types.WorkObject, fetch frontierFetch, tipOrder int) error {
	if err := core.VerifyPublicMiningCommitment(tip); err != nil {
		return err
	}
	work := recoveryFromContext(ctx)
	if work.candidate != nil && work.candidate.retrievalFloor != f.floor {
		work.recovery.clearRetrieved(work.candidate)
		work.candidate.retrievalFloor = f.floor
	}
	var backwards []*types.WorkObject
	h := tip
	for f.get(2, h.Hash()) == nil {
		if h.NumberU64(2) <= f.floor {
			return errFrontierFloor
		}
		if len(backwards) == core.PublicMiningHistory {
			if work.candidate != nil {
				// The extra reply authenticates the bridge identity only.
				work.recovery.forgetRetrieved(work.candidate, h.Hash())
			}
			return &frontierDepthError{bridge: h.Hash(), height: h.NumberU64(common.ZONE_CTX)}
		}
		backwards = append(backwards, h)
		if f.get(2, h.ParentHash(2)) != nil {
			break
		}
		p, err := work.exactZoneParent(ctx, fetch, h.ParentHash(2), h.NumberU64(2)-1)
		if err != nil {
			return err
		}
		h = p
	}
	for i := len(backwards) - 1; i >= 0; i-- {
		order := unscreenedOrder
		if i == 0 {
			order = tipOrder
		}
		if err := f.acceptScreened(ctx, backwards[i], fetch, order); err != nil {
			if work.candidate != nil && !errors.Is(err, errFrontierWitnessUnavailable) &&
				!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				var body *core.PublicFrontierBodyError
				if i == 0 && errors.As(err, &body) && body.Context == common.ZONE_CTX {
					work.candidate.tipBodyRejected = true
				} else {
					work.recovery.rejectRetrieved(work.candidate, backwards[i].Hash())
				}
			}
			return err
		}
		if work.candidate != nil {
			work.recovery.forgetRetrieved(work.candidate, backwards[i].Hash())
			work.recovery.countVerifiedPrefix(work.candidate, backwards[i])
		}
	}
	return nil
}

func (f *publicFrontier) prune() {
	f.pruneRetaining(nil)
}

// Pending branches keep the existing floor and all coordinator candidates.
// Reclaim only older objects outside that fixed window and its dependency pins.
func (f *publicFrontier) pruneRetaining(pending map[common.Hash]*types.WorkObject) {
	if len(pending) == 0 {
		heads, _ := f.best()
		tip := f.get(2, heads[2])
		if tip == nil || tip.NumberU64(2) <= f.floor+core.PublicMiningHistory {
			return
		}
		f.floor = tip.NumberU64(2) - core.PublicMiningHistory
		for key, entry := range f.objects {
			if key.ctx == 2 && entry.work.NumberU64(2) < f.floor {
				f.selector.Forget(key.hash)
			}
		}
	}
	minimum := f.floor - core.PublicMiningBootstrapDepth
	pins := f.selector.ContextHeads()
	for _, candidate := range pending {
		for axis := range pins {
			pins[axis][candidate.ParentHash(axis)] = true
		}
		prime := candidate.PrimeTerminusHash()
		pins[0][prime], pins[2][prime] = true, true
	}
	for key, entry := range f.objects {
		if entry.work.NumberU64(2) < minimum {
			continue
		}
		if key.ctx == 2 {
			prime := entry.work.PrimeTerminusHash()
			pins[0][prime], pins[2][prime] = true, true
		}
	}
	var primeParents []common.Hash
	for prime := range pins[0] {
		if w := f.get(0, prime); w != nil {
			primeParents = append(primeParents, w.ParentHash(0))
			pins[2][prime] = true
		}
	}
	for _, parent := range primeParents {
		pins[0][parent] = true
	}
	for key, entry := range f.objects {
		if entry.work.NumberU64(2) < minimum && !pins[key.ctx][key.hash] {
			f.verify.Forget(key.ctx, key.hash)
			f.bytes -= entry.bytes
			delete(f.objects, key)
		}
	}
}

func (f *publicFrontier) selectWindow(w *core.PublicMiningWindow) error {
	heads, score := f.best()
	if old := w.Head(); old != nil && old.Hash() == heads[2] {
		return nil
	}
	t0 := time.Now()
	install := f.timing.start()
	defer f.timing.finish(timingInstallation, install)
	if err := f.verify.SelectZone(w, heads[2], f.timing.beginWindowLock); err != nil {
		return err
	}
	f.timing.finish(timingFrontierInstalled, install)
	log.Printf("selected public frontier prime=%s region=%s zone=%s aggregate=%s objects=%d wire_bytes=%d install_ms=%d",
		heads[0], heads[1], heads[2], score, len(f.objects), f.bytes, time.Since(t0).Milliseconds())
	return nil
}
