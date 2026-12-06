package core

import (
	"errors"
	"fmt"
	"math/big"
	"sync"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/consensus"
	"github.com/dominant-strategies/go-quai/consensus/kawpow"
	"github.com/dominant-strategies/go-quai/core/rawdb"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/dominant-strategies/go-quai/ethdb"
	"github.com/dominant-strategies/go-quai/log"
	"github.com/dominant-strategies/go-quai/params"
	lru "github.com/hashicorp/golang-lru/v2"
	"google.golang.org/protobuf/proto"
)

const (
	PublicMiningHistory        = 32
	PublicMiningBootstrapDepth = 8
)

type publicZoneDB struct{ ethdb.Database }

func (publicZoneDB) Location() common.Location { return common.Location{0, 0} }

// PublicMiningWindow holds verified Zone context for a bounded, explicitly
// anchored mining view. It never elects the global canonical chain.
type PublicMiningWindow struct {
	mu      sync.Mutex
	hc      *HeaderChain
	history []*types.WorkObject
	prime   map[common.Hash]*types.WorkObject
}

func NewPublicMiningWindow() *PublicMiningWindow {
	loc := common.Location{0, 0}
	pow := params.PowConfig{
		PowMode: params.ModeNormal, NodeLocation: loc,
		DurationLimit: params.DurationLimit, GasCeil: params.ColosseumGasCeil,
		MinDifficulty:      new(big.Int).Div(DefaultColosseumGenesisBlock("progpow", 0, nil).Difficulty, common.Big2),
		WorkShareThreshold: params.WorkSharesThresholdDiff, CachesInMem: 3,
	}
	engine := kawpow.New(pow, nil, false, log.Global)
	db := publicZoneDB{rawdb.NewMemoryDatabase(log.Global)}
	body := NewTestBodyDb(db)
	cfg := &params.ChainConfig{Location: loc}
	body.chainConfig, body.logger = cfg, log.Global
	headers, _ := lru.New[common.Hash, types.WorkObject](PublicMiningHistory + 2)
	numbers, _ := lru.New[common.Hash, uint64](PublicMiningHistory + 2)
	order, _ := lru.New[common.Hash, calcOrderResponse](128)
	hashes, _ := lru.New[common.Hash, common.Hash](128)
	w := &PublicMiningWindow{
		hc: &HeaderChain{config: cfg, powConfig: pow, headerDb: db, bc: body, logger: log.Global,
			engine: []consensus.Engine{engine, engine}, headerCache: headers, numberCache: numbers,
			powHashCache: hashes, calcOrderCache: order},
		prime: make(map[common.Hash]*types.WorkObject),
	}
	w.hc.fetchPrimeBlock = func(hash common.Hash) *types.WorkObject { return w.prime[hash] }
	return w
}

func (w *PublicMiningWindow) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.hc.headerDb.Close()
}

// PublicHeaderSeal checks a stock HeaderView's commitments and post-fork seal.
func (w *PublicMiningWindow) PublicHeaderSeal(h *types.WorkObject) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seal(h)
}

func (w *PublicMiningWindow) seal(h *types.WorkObject) (int, error) {
	if h == nil || h.WorkObjectHeader() == nil || h.Body() == nil || h.Header() == nil ||
		h.UncleHash() != types.CalcUncleHash(h.Uncles()) {
		return 0, errors.New("missing or unbound header context")
	}
	a := h.AuxPow()
	if a == nil || a.PowID() != types.Kawpow || !h.WorkObjectHeader().KawpowActivationHappened() ||
		h.WorkObjectHeader().IsTransitionProgPowBlock() || !a.ConvertToTemplate().VerifySignature() {
		return 0, errors.New("unsupported or unsigned header seal")
	}
	if _, err := w.hc.VerifySeal(h.WorkObjectHeader()); err != nil {
		return 0, err
	}
	_, order, err := w.hc.CalcOrder(h)
	return order, err
}

func (w *PublicMiningWindow) install(h *types.WorkObject) {
	hash, n := h.Hash(), h.NumberU64(common.ZONE_CTX)
	w.hc.headerCache.Add(hash, *h)
	w.hc.numberCache.Add(hash, n)
	w.hc.bc.blockCache.Add(hash, *h)
	rawdb.WriteTermini(w.hc.headerDb, hash, types.EmptyTermini())
	rawdb.WriteWorkObject(w.hc.headerDb, hash, h, types.BlockObject, common.ZONE_CTX)
	rawdb.WriteHeaderNumber(w.hc.headerDb, hash, n)
}

func (w *PublicMiningWindow) remove(h *types.WorkObject) {
	hash := h.Hash()
	w.hc.headerCache.Remove(hash)
	w.hc.bc.blockCache.Remove(hash)
	w.hc.numberCache.Remove(hash)
	rawdb.DeleteTermini(w.hc.headerDb, hash)
	rawdb.DeleteWorkObject(w.hc.headerDb, hash, h.NumberU64(common.ZONE_CTX), types.BlockObject)
}

func (w *PublicMiningWindow) Bootstrap(history []*types.WorkObject, anchor common.Hash) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.history) != 0 || len(history) != PublicMiningBootstrapDepth+1 ||
		history[len(history)-1] == nil || history[len(history)-1].WorkObjectHeader() == nil ||
		history[len(history)-1].Hash() != anchor {
		return errors.New("expected exact approved anchor and bounded predecessor context")
	}
	for i, h := range history {
		if h == nil || h.WorkObjectHeader() == nil || !h.Location().Equal(w.hc.NodeLocation()) {
			return errors.New("wrong Zone")
		}
		if _, err := w.seal(h); err != nil {
			return err
		}
		if i > 0 && (h.ParentHash(common.ZONE_CTX) != history[i-1].Hash() ||
			h.NumberU64(common.ZONE_CTX) != history[i-1].NumberU64(common.ZONE_CTX)+1) {
			return errors.New("unlinked bootstrapping history")
		}
	}
	w.history = append([]*types.WorkObject(nil), history...)
	for _, h := range history {
		w.install(h)
	}
	return nil
}

func (w *PublicMiningWindow) Head() *types.WorkObject {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.history) == 0 {
		return nil
	}
	return w.history[len(w.history)-1]
}

// Headers returns a copy of the bounded list of immutable verified headers.
func (w *PublicMiningWindow) Headers() []*types.WorkObject {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]*types.WorkObject(nil), w.history...)
}

func (w *PublicMiningWindow) Known(hash common.Hash) *types.WorkObject {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, h := range w.history {
		if h.Hash() == hash {
			return h
		}
	}
	return nil
}

// PrimeContext identifies the exact Prime object needed by stock expansion
// verification. The caller should check Known before fetching that hash.
func (w *PublicMiningWindow) PrimeContext(parent *types.WorkObject) (common.Hash, uint64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, order, err := w.hc.CalcOrder(parent)
	if err != nil {
		return common.Hash{}, 0, err
	}
	if order == common.PRIME_CTX {
		return parent.Hash(), parent.NumberU64(common.PRIME_CTX), nil
	}
	return parent.PrimeTerminusHash(), parent.PrimeTerminusNumber().Uint64(), nil
}

// Advance accepts one forward header or a same-height competitor which
// independently verifies and has a strictly greater comparable stock score.
// Missing ancestry or incomparable order is returned as unresolved.
func (w *PublicMiningWindow) Advance(child *types.WorkObject, primeContext []*types.WorkObject) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.history) < PublicMiningBootstrapDepth+1 || child == nil || child.WorkObjectHeader() == nil ||
		!child.Location().Equal(w.hc.NodeLocation()) || len(primeContext) > 2 {
		return errors.New("missing or out-of-budget branch context")
	}
	tip := w.history[len(w.history)-1]
	if child.Hash() == tip.Hash() {
		if child.SealHash() != tip.SealHash() {
			return errors.New("same proof hash with a different sealed header")
		}
		_, err := w.seal(child)
		return err
	}
	prev := tip
	sibling := child.NumberU64(common.ZONE_CTX) == tip.NumberU64(common.ZONE_CTX)
	if sibling {
		if len(w.history) == PublicMiningBootstrapDepth+1 {
			return errors.New("same-height branch would replace the explicitly reviewed anchor")
		}
		prev = w.history[len(w.history)-2]
	}
	if child.ParentHash(common.ZONE_CTX) != prev.Hash() || child.NumberU64(common.ZONE_CTX) != prev.NumberU64(common.ZONE_CTX)+1 {
		return errors.New("unresolved branch outside forward or same-height window")
	}
	ord, err := w.seal(child)
	if err != nil {
		return err
	}
	_, parentOrder, err := w.hc.CalcOrder(prev)
	if err != nil {
		return err
	}
	termHash, termHeight := prev.PrimeTerminusHash(), prev.PrimeTerminusNumber().Uint64()
	if parentOrder == common.PRIME_CTX {
		termHash, termHeight = prev.Hash(), prev.NumberU64(common.PRIME_CTX)
	}
	if termHeight < 2 || termHash == (common.Hash{}) {
		return errors.New("missing Prime terminus identity")
	}
	resolve := func(hash common.Hash, height uint64) (*types.WorkObject, error) {
		for _, set := range [][]*types.WorkObject{w.history, primeContext} {
			for _, h := range set {
				if h.Hash() != hash {
					continue
				}
				order, err := w.seal(h)
				if err != nil || order != common.PRIME_CTX || h.NumberU64(common.PRIME_CTX) != height {
					return nil, fmt.Errorf("incorrect Prime context for %s: order=%d error=%v", hash, order, err)
				}
				return h, nil
			}
		}
		return nil, fmt.Errorf("missing Prime context %s at %d", hash, height)
	}
	term, err := resolve(termHash, termHeight)
	if err != nil {
		return err
	}
	primeParent, err := resolve(term.ParentHash(common.PRIME_CTX), termHeight-1)
	if err != nil {
		return err
	}
	w.prime[primeParent.Hash()] = primeParent
	defer clear(w.prime)
	if w.hc.GetBlockByHash(termHash) == nil {
		w.install(term)
		defer w.remove(term)
	}
	if err := w.hc.VerifyHeader(child); err != nil {
		return fmt.Errorf("stock VerifyHeader: %w", err)
	}
	if err := w.hc.VerifyUncles(child); err != nil {
		return fmt.Errorf("stock VerifyUncles: %w", err)
	}
	score := w.hc.TotalLogEntropy(child)
	if score.Sign() <= 0 {
		return errors.New("unresolved released PoEM score")
	}
	if sibling {
		_, tipOrder, err := w.hc.CalcOrder(tip)
		if err != nil || tipOrder != ord {
			return errors.New("same-height orders are not comparable in the bounded Zone view")
		}
		cmp := score.Cmp(w.hc.TotalLogEntropy(tip))
		if cmp == 0 {
			return errors.New("unresolved equal-score branches")
		}
		if cmp < 0 {
			return nil
		}
		w.remove(tip)
		w.history = w.history[:len(w.history)-1]
	}
	w.install(child)
	w.history = append(w.history, child)
	if len(w.history) > PublicMiningHistory {
		w.remove(w.history[0])
		w.history = append([]*types.WorkObject(nil), w.history[1:]...)
	}
	return nil
}

// PublicMiningHeadFresh bounds both new issuance and retained job use.
func PublicMiningHeadFresh(tip *types.WorkObject, now time.Time) bool {
	if tip == nil {
		return false
	}
	at := time.Unix(int64(tip.Time()), 0)
	return !at.After(now.Add(15*time.Second)) && now.Sub(at) <= 2*time.Minute
}

// PublicAuxTemplateFresh gates new locally issued jobs only. The stock
// signature time is in seconds; the consensus inclusion rule is separate.
func PublicAuxTemplateFresh(template *types.AuxTemplate, now time.Time) bool {
	if template == nil || !template.VerifySignature() {
		return false
	}
	at := time.Unix(int64(template.SignatureTime()), 0)
	return !at.After(now) && now.Sub(at) <= time.Duration(params.AuxTemplateLivenessTime)*time.Second
}

func (w *PublicMiningWindow) BuildWork(template *types.AuxTemplate, payout common.Address, lock uint8, extra []byte, now time.Time) (*types.WorkObject, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.history) < PublicMiningBootstrapDepth+2 || !PublicAuxTemplateFresh(template, now) {
		return nil, errors.New("no verified head or fresh signed template")
	}
	tip := w.history[len(w.history)-1]
	if !PublicMiningHeadFresh(tip, now) {
		return nil, errors.New("verified head is stale")
	}
	if _, err := payout.InternalAddress(); err != nil || payout.Equal(common.Zero) || lock >= uint8(len(params.LockupByteToBlockDepth)) || len(extra) > 30 {
		return nil, errors.New("invalid payout, lock or extra data")
	}
	pow := template.PowID()
	if pow != types.SHA_BCH && pow != types.Scrypt && pow != types.Kawpow {
		return nil, errors.New("unsupported donor algorithm")
	}
	_, order, err := w.hc.CalcOrder(tip)
	if err != nil {
		return nil, err
	}
	next := types.EmptyWorkObject(common.ZONE_CTX)
	h := next.WorkObjectHeader()
	h.SetLocation(w.hc.NodeLocation())
	h.SetParentHash(tip.Hash())
	h.SetNumber(new(big.Int).Add(tip.Number(common.ZONE_CTX), common.Big1))
	h.SetTime(max(tip.Time()+1, uint64(now.Unix())))
	h.SetLock(lock)
	h.SetData([]byte{lock})
	h.SetPrimaryCoinbase(payout)
	h.SetTxHash(types.EmptyRootHash)
	h.SetPrimeTerminusNumber(tip.PrimeTerminusNumber())
	if order == common.PRIME_CTX {
		h.SetPrimeTerminusNumber(tip.Number(common.PRIME_CTX))
	}
	if h.PrimeTerminusNumber().Uint64() < params.KawPowForkBlock ||
		(h.PrimeTerminusNumber().Uint64() < params.ControllerKickInBlock && payout.IsInQiLedgerScope()) ||
		(h.NumberU64() < 2*params.BlocksPerMonth && lock != 0) {
		return nil, errors.New("unsupported fork or lockup regime")
	}
	h.SetHeaderHash(next.Header().Hash())
	if err := w.hc.Prepare(next, tip); err != nil {
		return nil, err
	}
	sha, shaCount, shaUncled := w.hc.CalculatePowDiffAndCount(tip, h, types.SHA_BTC)
	scrypt, scryptCount, scryptUncled := w.hc.CalculatePowDiffAndCount(tip, h, types.Scrypt)
	h.SetShaDiffAndCount(types.NewPowShareDiffAndCount(sha, shaCount, shaUncled))
	h.SetScryptDiffAndCount(types.NewPowShareDiffAndCount(scrypt, scryptCount, scryptUncled))
	h.SetKawpowDifficulty(w.hc.CalculateKawpowDifficulty(tip, next))
	target := w.hc.CalculateShareTarget(tip, next)
	h.SetShaShareTarget(target)
	h.SetScryptShareTarget(target)

	root := h.SealHash()
	if pow == types.Scrypt {
		if len(template.AuxPow2()) != common.HashLength {
			return nil, errors.New("invalid signed Scrypt AuxPow2")
		}
		root = types.CreateAuxMerkleRoot(common.Hash(template.AuxPow2()), root)
	}
	coinbase := types.NewAuxPowCoinbaseTx(pow, template.Height(), template.CoinbaseOut(), root, template.SignatureTime())
	if len(extra) != 0 {
		part1, part2, err := types.ExtractCoinb1AndCoinb2FromAuxPowTx(coinbase)
		if err != nil || len(part2) < len(extra) {
			return nil, errors.New("cannot place coinbase extra data")
		}
		copy(part2, extra)
		coinbase = append(append(part1, make([]byte, 12)...), part2...)
	}
	merkle := types.CalculateMerkleRoot(pow, coinbase, template.MerkleBranch())
	donor := types.NewBlockHeader(pow, int32(template.Version()), template.PrevHash(), merkle, template.SignatureTime(), template.Bits(), 0, template.Height())
	h.SetAuxPow(types.NewAuxPow(pow, donor, template.AuxPow2(), template.Sigs(), template.MerkleBranch(), coinbase))
	return next, nil
}

// MiningAncestor recognizes only parents in this verified window. It carries
// no network submission permission.
func (w *PublicMiningWindow) MiningAncestor(parent common.Hash, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.history) < PublicMiningBootstrapDepth+2 {
		return false
	}
	tip := w.history[len(w.history)-1]
	if !PublicMiningHeadFresh(tip, now) {
		return false
	}
	depth := params.WorkSharesInclusionDepth
	if tip.PrimeTerminusNumber().Uint64() >= params.InclusionDepthChangeBlock {
		depth = params.NewWorkSharesInclusionDepth
	}
	for i := len(w.history) - 1; i >= len(w.history)-depth; i-- {
		if w.history[i].Hash() == parent {
			return true
		}
	}
	return false
}

// WorkshareWire returns the released protobuf payload for an ordinary share.
// A block-class proof is classified separately and never serialized here.
func (w *PublicMiningWindow) WorkshareWire(work *types.WorkObject) (types.WorkShareValidity, []byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.history) < params.NewWorkSharesInclusionDepth+1 || work == nil || work.WorkObjectHeader() == nil ||
		work.AuxPow() == nil || !work.AuxPow().ConvertToTemplate().VerifySignature() {
		return types.Invalid, nil, errors.New("missing verified workshare evidence")
	}
	h := work.WorkObjectHeader()
	if err := verifyAuxPowBinding(h); err != nil {
		return types.Invalid, nil, err
	}
	if err := w.hc.CheckPowIdValidityForWorkshare(h); err != nil {
		return types.Invalid, nil, err
	}
	class := w.hc.UncleWorkShareClassification(h)
	if class != types.Valid {
		return class, nil, nil
	}
	if h.AuxPow().PowID() == types.Kawpow && !w.hc.CheckWorkThreshold(h, params.WorkShareP2PThresholdDiff) {
		return class, nil, errors.New("ordinary proof below stock gossip threshold")
	}
	tip := w.history[len(w.history)-1]
	inclusion := types.EmptyWorkObject(common.ZONE_CTX)
	inclusion.WorkObjectHeader().SetLocation(w.hc.NodeLocation())
	inclusion.WorkObjectHeader().SetParentHash(tip.Hash())
	inclusion.WorkObjectHeader().SetNumber(new(big.Int).Add(tip.Number(common.ZONE_CTX), common.Big1))
	prime := tip.PrimeTerminusNumber()
	if _, order, err := w.hc.CalcOrder(tip); err != nil {
		return class, nil, err
	} else if order == common.PRIME_CTX {
		prime = tip.Number(common.PRIME_CTX)
	}
	inclusion.WorkObjectHeader().SetPrimeTerminusNumber(prime)
	inclusion.Body().SetUncles([]*types.WorkObjectHeader{h})
	if err := w.hc.VerifyUncles(inclusion); err != nil {
		return class, nil, fmt.Errorf("stock inclusion precheck: %w", err)
	}
	view := types.NewWorkObject(h, nil, nil).ConvertToWorkObjectShareView(nil)
	pb, err := view.ProtoEncode()
	if err != nil {
		return class, nil, err
	}
	wire, err := proto.Marshal(pb)
	return class, wire, err
}
