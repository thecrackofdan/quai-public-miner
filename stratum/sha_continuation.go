package stratum

import (
	"fmt"
	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/dominant-strategies/go-quai/workshare/miningdiag"
)

// SHAContinuation is immutable issued-work evidence.
// CanRetain runs only inside the new job's dispatch guard. It must be
// bounded, perform no I/O, and must not recursively enter an authorization guard.
// Unknown implementations or incomplete evidence must return false.
type SHAContinuation interface{ CanRetain(SHAContinuation) bool }

// SHAContinuationBackend returns the exact normal registration and a separate
// continuation capability. Other algorithms retain their existing fetch paths.
type SHAContinuationBackend interface {
	GetPendingHeaderForSHAContinuation(types.PowID, common.Address, []byte, uint8) (*types.WorkObject, MiningDispatchFunc, func(*types.WorkObject, MiningAttribution) error, miningdiag.Event, SHAContinuation, error)
}

// shaContinuationWorkBackend supplies continuation evidence for normally
// constructed work without changing the existing submission callback.
type shaContinuationWorkBackend interface {
	SHAContinuationForWork(*types.WorkObject) SHAContinuation
}

type shaMinerSettings struct {
	difficulty float64
	extranonce string
	rolling    bool
	mask       uint32
}

func (s *Server) pendingForSHAJob(pow types.PowID, address common.Address, extra []byte, lock uint8) (*types.WorkObject, MiningDispatchFunc, func(*types.WorkObject) error, func(*types.WorkObject, MiningAttribution) error, miningdiag.Event, SHAContinuation, error) {
	if pow == types.SHA_BCH || pow == types.Scrypt {
		if backend, ok := s.backend.(SHAContinuationBackend); ok {
			w, g, submit, timing, authority, err := backend.GetPendingHeaderForSHAContinuation(pow, address, extra, lock)
			if err == nil && (g == nil || submit == nil) {
				return nil, nil, nil, nil, miningdiag.Event{}, nil, fmt.Errorf("registered backend returned missing authority")
			}
			return w, g, nil, submit, timing, authority, err
		}
	}
	w, g, submit, attributed, timing, err := s.pendingForTimedSubmission(pow, address, extra, lock)
	var continuation SHAContinuation
	if err == nil && w != nil && g != nil && (pow == types.SHA_BCH || pow == types.Scrypt) {
		if backend, ok := s.backend.(shaContinuationWorkBackend); ok {
			continuation = backend.SHAContinuationForWork(w)
		}
	}
	return w, g, submit, attributed, timing, continuation, err
}

// Called under the new job's dispatch guard and jobSendMu. The backend checks
// its immutable continuation evidence; these checks bind it to retained
// session work and an unchanged miner interpretation of the donor header.
func (s *Server) canRetainSHA(sess *session, old, next *job, difficultyChanged bool) bool {
	if old == nil || next == nil || old.continuation == nil || next.continuation == nil || old.dispatch == nil || difficultyChanged || old.minerSettings != next.minerSettings {
		return false
	}
	sess.mu.Lock()
	currentSettings := shaMinerSettings{sess.lastSentDifficulty, string(sess.xnonce1), sess.versionRolling, sess.versionMask}
	sess.mu.Unlock()
	if currentSettings != next.minerSettings {
		return false
	}
	retained, ok := sess.jobs.Peek(old.id)
	if !ok || retained != old || old.version != next.version || old.prevHashLE != next.prevHashLE || old.nBits != next.nBits {
		return false
	}
	if old.pending == nil || next.pending == nil || old.pending.ParentHash(common.ZONE_CTX) != next.pending.ParentHash(common.ZONE_CTX) || old.pending.NumberU64(common.ZONE_CTX) != next.pending.NumberU64(common.ZONE_CTX) {
		return false
	}
	return next.continuation.CanRetain(old.continuation)
}
