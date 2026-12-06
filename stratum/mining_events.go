package stratum

import (
	"errors"
	"fmt"
	"github.com/dominant-strategies/go-quai/common"

	"github.com/dominant-strategies/go-quai/core/types"
)

// MiningDispatchResult describes an event enqueue, not consensus acceptance.
type MiningDispatchResult struct{ Sessions, Queued, Duplicates int }

// DispatchMiningWork wakes the existing job workers for one staged revision.
// Work is constructed separately for each session's payout and reauthorized by
// its backend at notification time. Session/source locks never span TCP writes.
func (s *Server) DispatchMiningWork(pow types.PowID, revision string) (MiningDispatchResult, error) {
	var result MiningDispatchResult
	if revision == "" {
		return result, errors.New("missing mining work revision")
	}
	var sessions []*session
	s.sessionsMu.RLock()
	var registered map[*session]struct{}
	switch pow {
	case types.SHA_BCH:
		registered = s.sessionsSHA
	case types.Scrypt:
		registered = s.sessionsScrypt
	case types.Kawpow:
		registered = s.sessionsKawpow
	default:
		s.sessionsMu.RUnlock()
		return result, errors.New("unsupported mining algorithm")
	}
	for sess := range registered {
		sessions = append(sessions, sess)
	}
	s.sessionsMu.RUnlock()
	result.Sessions = len(sessions)
	for _, sess := range sessions {
		sessionRevision := revision
		if backend, managed := s.backend.(MiningRevisionBackend); managed {
			sessionRevision = backend.MiningWorkRevision(pow, common.HexToAddress(sess.user, s.backend.NodeLocation()))
			if sessionRevision == "" {
				result.Duplicates++
				continue
			}
		}
		sess.eventMu.Lock()
		if sess.eventRevision == sessionRevision {
			result.Duplicates++
			sess.eventMu.Unlock()
			continue
		}
		if s.jobPool.submitTask(jobTask{sess: sess, clean: true, revision: sessionRevision}) {
			sess.eventRevision = sessionRevision
			result.Queued++
		}
		sess.eventMu.Unlock()
	}
	if result.Queued+result.Duplicates < result.Sessions {
		return result, fmt.Errorf("mining dispatch queue unavailable: queued=%d sessions=%d", result.Queued, result.Sessions)
	}
	return result, nil
}
