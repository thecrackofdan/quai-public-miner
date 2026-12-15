package core

import (
	"errors"
	"fmt"
	"math/big"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/rawdb"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/dominant-strategies/go-quai/ethdb"
	"github.com/dominant-strategies/go-quai/log"
	"github.com/dominant-strategies/go-quai/params"
	lru "github.com/hashicorp/golang-lru/v2"
)

type frontierContextDB struct {
	ethdb.Database
	location common.Location
}

func (db frontierContextDB) Location() common.Location { return db.location }

// PublicFrontierVerifier verifies an expansion-zero public mining view. Only
// the main follower owns this graph; the Stratum window is a separate view.

type PublicFrontierVerifier struct {
	chains [3]*HeaderChain
	prime  map[common.Hash]*types.WorkObject
}

func NewPublicFrontierVerifier(window *PublicMiningWindow, genesis common.Hash) *PublicFrontierVerifier {
	v := &PublicFrontierVerifier{prime: make(map[common.Hash]*types.WorkObject)}
	zone := common.Location{0, 0}
	pow := window.hc.powConfig
	for ctx := range v.chains {
		loc := zone[:ctx]
		cfg := &params.ChainConfig{Location: loc}
		db := frontierContextDB{rawdb.NewMemoryDatabase(log.Global), loc}
		rawdb.WriteGenesisHashes(db, common.Hashes{genesis})
		body := NewTestBodyDb(db)
		body.chainConfig, body.logger = cfg, log.Global
		headers, _ := lru.New[common.Hash, types.WorkObject](144)
		numbers, _ := lru.New[common.Hash, uint64](144)
		orders, _ := lru.New[common.Hash, calcOrderResponse](256)
		proofs, _ := lru.New[common.Hash, common.Hash](256)
		contextPow := pow
		contextPow.NodeLocation = loc
		v.chains[ctx] = &HeaderChain{config: cfg, powConfig: contextPow, headerDb: db, bc: body, logger: log.Global,
			engine: window.hc.engine, headerCache: headers, numberCache: numbers,
			calcOrderCache: orders, powHashCache: proofs,
			fetchPrimeBlock: func(hash common.Hash) *types.WorkObject { return v.prime[hash] }}
	}
	return v
}

func (v *PublicFrontierVerifier) Close() {
	for _, hc := range v.chains {
		_ = hc.headerDb.Close()
	}
}

// VerifyPublicMiningCommitment authenticates a work object's header and parent
// commitment without admitting the object or verifying its consensus ancestry.
func VerifyPublicMiningCommitment(w *types.WorkObject) error {
	if w == nil || w.WorkObjectHeader() == nil || w.Header() == nil {
		return errors.New("missing public work object header")
	}
	h := w.WorkObjectHeader()
	if h.KawpowActivationHappened() && !h.IsTransitionProgPowBlock() && h.AuxPow() == nil {
		return errors.New("missing public work object AuxPow")
	}
	if h.HeaderHash() != w.Header().Hash() {
		return ErrHeaderHashMismatch
	}
	return verifyAuxPowBinding(h)
}

// ScreenZoneBody checks stock wire-body commitments without admitting a block.
func (v *PublicFrontierVerifier) ScreenZoneBody(w *types.WorkObject) error {
	hc := v.chains[common.ZONE_CTX]
	return (&BlockValidator{config: hc.config, hc: hc}).SanityCheckWorkObjectBlockViewBody(w)
}

// PublicFrontierBodyError identifies the context whose full body checks failed.
type PublicFrontierBodyError struct {
	Context int
	Err     error
}

func (e *PublicFrontierBodyError) Error() string {
	return fmt.Sprintf("stock ValidateBody context %d: %v", e.Context, e.Err)
}

func (e *PublicFrontierBodyError) Unwrap() error { return e.Err }

func (v *PublicFrontierVerifier) Order(w *types.WorkObject) (int, error) {
	if w == nil || w.WorkObjectHeader() == nil || w.Header() == nil ||
		w.UncleHash() != types.CalcUncleHash(w.Uncles()) ||
		w.ExpansionNumber() != 0 || !w.Location().Equal(common.Location{0, 0}) {
		return 0, errors.New("missing origin commitments or unsupported expansion")
	}
	aux := w.AuxPow()
	if aux == nil || aux.PowID() != types.Kawpow || !aux.ConvertToTemplate().VerifySignature() ||
		!w.WorkObjectHeader().KawpowActivationHappened() || w.WorkObjectHeader().IsTransitionProgPowBlock() {
		return 0, errors.New("unsupported or unsigned mainnet block seal")
	}
	if _, err := v.chains[2].VerifySeal(w.WorkObjectHeader()); err != nil {
		return 0, err
	}
	_, order, err := v.chains[2].CalcOrder(w)
	return order, err
}

// installContext makes previously reviewed objects available as
// parent witnesses. It is also used after all candidate checks succeed.
func (v *PublicFrontierVerifier) installContext(w *types.WorkObject, ctx int) {
	hc := v.chains[ctx]
	hash, height := w.Hash(), w.NumberU64(ctx)
	hc.headerCache.Add(hash, *w)
	hc.numberCache.Add(hash, height)
	hc.bc.blockCache.Add(hash, *w)
	// Stock HeaderChain presence marker in this scratch store. Real Termini
	// live in FrontierOracleFixture and are never derived from this marker.
	rawdb.WriteTermini(hc.headerDb, hash, types.EmptyTermini())
	rawdb.WriteWorkObject(hc.headerDb, hash, w, types.BlockObject, ctx)
	rawdb.WriteHeaderNumber(hc.headerDb, hash, height)
	if ctx == common.PRIME_CTX {
		v.prime[hash] = w
	}
}

func (v *PublicFrontierVerifier) verify(w *types.WorkObject, ctx int, afterKnot bool) error {
	hc := v.chains[ctx]
	if hc.GetHeaderByHash(w.Hash()) != nil {
		return errors.New("candidate already present in verification context")
	}
	if afterKnot {
		if err := hc.AppendHeader(w); err != nil {
			return fmt.Errorf("stock AppendHeader context %d: %w", ctx, err)
		}
	} else if err := hc.VerifyHeader(w); err != nil {
		return fmt.Errorf("stock VerifyHeader context %d: %w", ctx, err)
	}
	if err := (&BlockValidator{config: hc.config, hc: hc}).ValidateBody(w); err != nil {
		return &PublicFrontierBodyError{Context: ctx, Err: err}
	}
	return nil
}

// installDerived derives the forward manifest and interlink state with stock
// routines. At the reviewed Prime knot, its validated block body supplies the
// list committed by the knot for its Prime parent.
func (v *PublicFrontierVerifier) installDerived(w *types.WorkObject, ctx int, knot bool) error {
	hc := v.chains[ctx]
	v.installContext(w, ctx)
	hc.CalculateManifest(w)
	if ctx == common.PRIME_CTX {
		if knot {
			rawdb.WriteInterlinkHashes(hc.headerDb, w.ParentHash(ctx), w.InterlinkHashes())
		}
		if _, err := hc.CalculateInterlink(w); err != nil {
			return fmt.Errorf("derive Prime interlinks at %s: %w", w.Hash(), err)
		}
	}
	return nil
}

func (v *PublicFrontierVerifier) Entropy(w *types.WorkObject, ctx int) *big.Int {
	return v.chains[ctx].TotalLogEntropy(w)
}

// AddWitness installs only context supplied by the caller's exact pre-knot
// dependency walk. It does not add an eligible frontier.
func (v *PublicFrontierVerifier) AddWitness(ctx int, w *types.WorkObject) {
	v.installContext(w, ctx)
}

func (v *PublicFrontierVerifier) Object(ctx int, hash common.Hash) *types.WorkObject {
	return v.chains[ctx].GetBlockByHash(hash)
}

func (v *PublicFrontierVerifier) VerifyCoincidence(views [3]*types.WorkObject, order int, reviewed bool) (*big.Int, error) {
	if order < common.PRIME_CTX || order > common.ZONE_CTX || views[common.ZONE_CTX] == nil ||
		(reviewed && order != common.PRIME_CTX) {
		return nil, errors.New("invalid frontier verification input")
	}
	var parentTerminus common.Hash
	var terms [3]types.Termini
	for ctx := order; ctx <= common.ZONE_CTX; ctx++ {
		view := views[ctx]
		if view == nil || view.SealHash() != views[common.ZONE_CTX].SealHash() ||
			view.Hash() != views[common.ZONE_CTX].Hash() {
			return nil, fmt.Errorf("missing exact %d context body", ctx)
		}
		if err := v.verify(view, ctx, !reviewed); err != nil {
			return nil, err
		}
		hc := v.chains[ctx]
		if reviewed {
			state := types.EmptyTermini()
			state.SetDomTerminiAtIndex(view.Hash(), 0)
			if ctx != common.ZONE_CTX {
				state.SetSubTerminiAtIndex(view.Hash(), 0)
			}
			terms[ctx] = state
			continue
		}
		sl := &Slice{hc: hc, logger: log.Global}
		prior, state, err := sl.pcrc(hc.headerDb.NewBatch(), view, parentTerminus, ctx > order)
		if err != nil {
			return nil, fmt.Errorf("coincidence context %d: %w", ctx, err)
		}
		parentTerminus, terms[ctx] = prior, state
	}
	score := v.Entropy(views[order], order)
	if score.Sign() <= 0 {
		return nil, errors.New("unknown native event entropy")
	}
	for ctx := order; ctx <= common.ZONE_CTX; ctx++ {
		if err := v.installDerived(views[ctx], ctx, reviewed); err != nil {
			for installed := order; installed <= ctx; installed++ {
				v.Forget(installed, views[installed].Hash())
			}
			return nil, err
		}
		rawdb.WriteTermini(v.chains[ctx].headerDb, views[ctx].Hash(), terms[ctx])
	}
	return score, nil
}

// SelectZone installs a bounded suffix from objects verified above. It never
// changes the underlying frontier graph or its competing paths.
func (v *PublicFrontierVerifier) SelectZone(w *PublicMiningWindow, hash common.Hash, observeLock func() func()) error {
	history := make([]*types.WorkObject, 0, PublicMiningHistory)
	head := v.Object(common.ZONE_CTX, hash)
	for h := head; h != nil && len(history) < PublicMiningHistory; h = v.Object(common.ZONE_CTX, h.ParentHash(common.ZONE_CTX)) {
		history = append(history, h)
	}
	if len(history) < PublicMiningBootstrapDepth+1 {
		return errors.New("selected frontier lacks verified Zone suffix")
	}
	var locked func()
	if observeLock != nil {
		locked = observeLock()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if locked != nil {
		locked()
	}
	retained := make(map[common.Hash]bool, len(history))
	for _, h := range history {
		retained[h.Hash()] = true
	}
	previous := make(map[common.Hash]bool, len(w.history))
	for _, h := range w.history {
		previous[h.Hash()] = true
		if !retained[h.Hash()] {
			w.remove(h)
		}
	}
	w.history = w.history[:0]
	for i := len(history) - 1; i >= 0; i-- {
		h := history[i]
		if !previous[h.Hash()] {
			w.install(h)
		}
		w.history = append(w.history, h)
	}
	return nil
}

func (v *PublicFrontierVerifier) Forget(ctx int, hash common.Hash) {
	hc := v.chains[ctx]
	w := v.Object(ctx, hash)
	if w == nil {
		return
	}
	hc.headerCache.Remove(hash)
	hc.numberCache.Remove(hash)
	hc.bc.blockCache.Remove(hash)
	hc.calcOrderCache.Remove(hash)
	hc.powHashCache.Remove(hash)
	rawdb.DeleteManifest(hc.headerDb, hash)
	rawdb.DeleteInterlinkHashes(hc.headerDb, hash)
	rawdb.DeleteTermini(hc.headerDb, hash)
	rawdb.DeleteWorkObject(hc.headerDb, hash, w.NumberU64(ctx), types.BlockObject)
	rawdb.DeleteHeaderNumber(hc.headerDb, hash)
	if ctx == common.PRIME_CTX {
		delete(v.prime, hash)
	}
}
