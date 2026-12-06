package stratum

import (
	"fmt"
	"math/big"
	"sync/atomic"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
)

type issuedShareBackend interface {
	IssuedShareCheck(*types.WorkObject) func() error
}

// Metadata of the exact session notification, with no body or remote lease.
type issuedShare struct {
	check      func() error
	target     *big.Int
	difficulty float64
	worker     string
	payout     common.Address
}

func (s *Server) issuedShareForWork(work *types.WorkObject) *issuedShare {
	backend, ok := s.backend.(issuedShareBackend)
	if !ok {
		return nil
	}
	return &issuedShare{check: backend.IssuedShareCheck(work), payout: work.PrimaryCoinbase()}
}

// Like the December 2 issued-job route, wait for a possibly in-flight
// notification to finish before reading immutable as-issued state.
func (s *Server) checkIssuedShare(sess *session, owner uint64, notified *atomic.Int64, issued *issuedShare, final MiningDispatchFunc) error {
	if owner != sess.id {
		return fmt.Errorf("issued job belongs to another session")
	}
	if notified.Load() == 0 {
		sess.jobSendMu.Lock()
		defer sess.jobSendMu.Unlock()
	}
	if notified.Load() == 0 || final == nil || issued.check == nil || issued.target == nil || issued.target.Sign() <= 0 || issued.difficulty <= 0 {
		return fmt.Errorf("job was not successfully issued with a valid target")
	}
	if issued.worker != sess.user+"."+sess.workerName ||
		!common.HexToAddress(sess.user, s.backend.NodeLocation()).Equal(issued.payout) {
		return fmt.Errorf("issued job worker or payout mismatch")
	}
	return issued.check()
}

func experimentalSHATarget(difficulty float64, pow types.PowID) string {
	if difficulty <= 0 {
		return ""
	}
	units := int64(1 << 32)
	if pow == types.Scrypt {
		units = 1 << 16
	}
	exact := new(big.Rat).SetFloat64(difficulty)
	if exact == nil {
		return ""
	}
	exact.Mul(exact, new(big.Rat).SetInt64(units))
	target := new(big.Int).Mul(common.Big2e256, exact.Denom())
	target.Div(target, exact.Num())
	if target.BitLen() > 256 {
		target.Sub(common.Big2e256, big.NewInt(1))
	}
	return fmt.Sprintf("%064x", target)
}
