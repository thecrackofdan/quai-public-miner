// Package miningmetrics records diagnostic commitments. Its fingerprints must
// never be used to authorize mining, normalize accepted work, or extend tokens.
package miningmetrics

import (
	"encoding/json"
	"fmt"
	"math/big"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
)

// Snapshot contains bounded scalar fields, independent of full pending bodies.
// HeaderHash catches body/state/entropy changes not individually listed here.
type Snapshot struct {
	Present          bool        `json:"present"`
	Parent           common.Hash `json:"parent"`
	Height           uint64      `json:"height"`
	Time             uint64      `json:"time"`
	Seal             common.Hash `json:"seal"`
	TimeZeroSeal     common.Hash `json:"time_zero_seal"`
	HeaderHash       common.Hash `json:"header_hash"`
	TxHash           common.Hash `json:"tx_hash"`
	UncleHash        common.Hash `json:"uncle_hash"`
	Entropy          string      `json:"zone_entropy"`
	Difficulty       string      `json:"difficulty"`
	SHA              string      `json:"sha_diff_count_uncled"`
	Scrypt           string      `json:"scrypt_diff_count_uncled"`
	ShareTargets     string      `json:"sha_scrypt_targets"`
	KawpowDifficulty string      `json:"kawpow_difficulty"`
	DonorParent      common.Hash `json:"donor_parent"`
	DonorRoot        common.Hash `json:"donor_merkle_root"`
	DonorTime        uint32      `json:"donor_time"`
	DonorBits        uint32      `json:"donor_bits"`
	AuxPow2          string      `json:"auxpow2"`
}

func number(v *big.Int) string {
	if v == nil {
		return "missing"
	}
	return v.String()
}
func shares(v *types.PowShareDiffAndCount) string {
	if v == nil {
		return "missing"
	}
	return number(v.Difficulty()) + "/" + number(v.Count()) + "/" + number(v.Uncled())
}
func Capture(w *types.WorkObject) Snapshot {
	if w == nil || w.WorkObjectHeader() == nil || w.Header() == nil {
		return Snapshot{}
	}
	wh := w.WorkObjectHeader()
	normalized := types.CopyWorkObjectHeader(wh)
	normalized.SetTime(0)
	s := Snapshot{Present: true, Parent: w.ParentHash(common.ZONE_CTX), Height: w.NumberU64(common.ZONE_CTX), Time: w.Time(), Seal: w.SealHash(), TimeZeroSeal: normalized.SealHash(), HeaderHash: w.Header().Hash(), TxHash: w.TxHash(), UncleHash: w.UncleHash(),
		Entropy:    number(w.ParentEntropy(common.ZONE_CTX)) + "/" + number(w.ParentDeltaEntropy(common.ZONE_CTX)) + "/" + number(w.ParentUncledDeltaEntropy(common.ZONE_CTX)) + "/" + number(w.UncledEntropy()),
		Difficulty: number(w.Difficulty()), SHA: shares(wh.ShaDiffAndCount()), Scrypt: shares(wh.ScryptDiffAndCount()), ShareTargets: number(wh.ShaShareTarget()) + "/" + number(wh.ScryptShareTarget()), KawpowDifficulty: number(wh.KawpowDifficulty())}
	if aux := w.AuxPow(); aux != nil && aux.Header() != nil {
		h := aux.Header()
		s.DonorParent = common.Hash(h.PrevBlock())
		s.DonorRoot = common.Hash(h.MerkleRoot())
		s.DonorTime, s.DonorBits = h.Timestamp(), h.Bits()
		// Scrypt's second commitment is bounded to 32 bytes in accepted mining work.
		if len(aux.AuxPow2()) <= common.HashLength {
			s.AuxPow2 = fmt.Sprintf("%x", aux.AuxPow2())
		} else {
			s.AuxPow2 = "oversize"
		}
	}
	return s
}

// Change classifies observations, never protocol validity. In particular a new
// timestamp is an exact new seal and still replaces client lease authority.
// Signed donor material is not fully fingerprinted; listed donor fields only.
func Change(before, after Snapshot) string {
	if !after.Present {
		return "unavailable"
	}
	if !before.Present {
		return "initial"
	}
	if before.Parent != after.Parent || before.Height != after.Height {
		return "parent_changed"
	}
	if before == after {
		return "unchanged"
	}
	b, a := before, after
	b.Time, a.Time = 0, 0
	b.Seal, a.Seal = common.Hash{}, common.Hash{}
	if b == a {
		return "time_only"
	}
	return "same_parent_commitment"
}
func (s Snapshot) JSON() string { raw, _ := json.Marshal(s); return string(raw) }
