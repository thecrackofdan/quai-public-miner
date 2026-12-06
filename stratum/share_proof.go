package stratum

import (
	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/consensus/kawpow"
	"github.com/dominant-strategies/go-quai/core/types"
)

// shareProofVerifier isolates expensive proof computation from authorization
// and acceptance. Production always uses the existing consensus implementations.
type shareProofVerifier interface {
	VerifyAuxPoW(*types.AuxPowHeader) common.Hash
	VerifyKawpowShare(common.Hash, uint64, uint64) (common.Hash, common.Hash, error)
}
type nativeShareProofVerifier struct{ *kawpow.Kawpow }

func (nativeShareProofVerifier) VerifyAuxPoW(h *types.AuxPowHeader) common.Hash { return h.PowHash() }
