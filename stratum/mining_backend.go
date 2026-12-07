package stratum

import (
	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
)

// MiningBackend is the minimal backend required by
// StratumX's miner-facing server.
//
// Implementations may use a full Quai node or a
// lightweight P2P mining provider.
type MiningBackend interface {
	GetPendingHeader(
		powID types.PowID,
		coinbase common.Address,
		extraData []byte,
		lock uint8,
	) (*types.WorkObject, error)

	NodeLocation() common.Location

	ReceiveMinedHeader(
		work *types.WorkObject,
	) error
}

// MiningTemplateObservation is payout-independent scheduling metadata, not a
// mining job, proof, or permission to issue work. Revision identifies a signed
// donor template; QuaiHeight is the next Zone height.
type MiningTemplateObservation struct {
	DonorParent common.Hash
	QuaiParent  common.Hash
	QuaiHeight  uint64
	DonorHeight uint32
	Revision    common.Hash
	SignedTime  uint32
}

// MiningTemplateObserver supplies metadata without constructing mining work.
// false means the frontier or signed template is not currently available.
// A later job build and its dispatch guard remain independently authoritative.
type MiningTemplateObserver interface {
	ObserveMiningTemplate(types.PowID) (MiningTemplateObservation, bool)
}

// MiningDispatchFunc authorizes a bounded job or share handoff at use time.
// Guarded share acceptance/publication callbacks must be short and non-reentrant.
// It cannot retract bytes already sent. Callbacks must not reenter the guard.
type MiningDispatchFunc func(func() error) error

// GuardedMiningBackend optionally binds fetched work to its authorization generation.
// Successful calls must return a nonnil dispatch guard.
type GuardedMiningBackend interface {
	GetPendingHeaderForDispatch(types.PowID, common.Address, []byte, uint8) (*types.WorkObject, MiningDispatchFunc, error)
}

// MiningAttribution identifies the Stratum worker that produced a candidate.
// This metadata is observational and never establishes consensus validity.
type MiningAttribution struct {
	WorkerKey       string
	WorkerName      string
	ProofDifficulty float64
	Worker          string
	Algorithm       types.PowID
	JobID           string
}

// AttributedRegisteredMiningBackend optionally accepts worker attribution
// at submission time. Existing registered backends remain compatible.
// Returned callbacks must retain the same bounded, non-networking behavior.
type AttributedRegisteredMiningBackend interface {
	GetPendingHeaderForAttributedSubmission(
		types.PowID,
		common.Address,
		[]byte,
		uint8,
	) (*types.WorkObject, MiningDispatchFunc, func(*types.WorkObject, MiningAttribution) error, error)
}

// RegisteredMiningBackend provides an immutable per-job enqueue callback. The
// callback must only perform a bounded in-memory handoff, never network I/O or
// recursive authorization. Queueing success is not network acceptance.
type RegisteredMiningBackend interface {
	GetPendingHeaderForSubmission(types.PowID, common.Address, []byte, uint8) (*types.WorkObject, MiningDispatchFunc, func(*types.WorkObject) error, error)
}

// MiningRevisionBackend owns retry and renewal scheduling for authorized work.
// Empty means no authorized work is available. An unchanged revision suppresses
// both successful and failed builds until the backend supplies fresh evidence.
type MiningRevisionBackend interface {
	MiningWorkRevision(types.PowID, common.Address) string
}

// localShareGuardBackend optionally separates validation of an already-issued
// immutable job from authorization to dispatch a new job.
type localShareGuardBackend interface {
	LocalShareGuard(*types.WorkObject) MiningDispatchFunc
}

func (s *Server) localShareGuard(work *types.WorkObject) MiningDispatchFunc {
	if backend, ok := s.backend.(localShareGuardBackend); ok {
		return backend.LocalShareGuard(work)
	}
	return nil
}

// shareAuthority preserves the dispatch guard for legacy jobs and backends.
func shareAuthority(local, dispatch MiningDispatchFunc) MiningDispatchFunc {
	if local != nil {
		return local
	}
	return dispatch
}
