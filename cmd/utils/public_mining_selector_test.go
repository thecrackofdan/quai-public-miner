// SPDX-License-Identifier: GPL-3.0-only

package utils

import (
	"math/big"
	"testing"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
)

// Selector-only fixtures model a previously verified bounded graph. They do not
// bypass consensus checks in the follower or represent valid network blocks.
func selectorWork(number int64, parent common.Hash, nonce uint64) *types.WorkObject {
	w := types.EmptyZoneWorkObject()
	w.SetNumber(big.NewInt(number), common.ZONE_CTX)
	w.SetParentHash(parent, common.ZONE_CTX)
	w.WorkObjectHeader().SetNonce(types.EncodeNonce(nonce))
	return w
}

func TestPublicSelectorRetainedParent(t *testing.T) {
	knot := selectorWork(100, common.Hash{}, 1)
	s := NewPublicMiningSelector(knot, [3]*big.Int{big.NewInt(100), big.NewInt(100), big.NewInt(100)})
	parent := knot
	var old *types.WorkObject
	for i := int64(1); i <= 31; i++ {
		w := selectorWork(100+i, parent.Hash(), uint64(i+1))
		if err := s.Add(w, common.ZONE_CTX, big.NewInt(100+2*i)); err != nil {
			t.Fatalf("linear admission %d failed", i)
		}
		parent = w
		if i == 8 {
			old = w
		}
	}
	if got := len(s.coordinator.pendingHeaders.order); got != 32 {
		t.Fatalf("retained frontier count=%d", got)
	}
	// The old parent is still in the bounded graph, but below the stock
	// full-node coordinator's newest 21 entropy-ranked entries.
	contender := selectorWork(109, old.Hash(), 1000)
	if !s.CanExtend(contender, common.ZONE_CTX) {
		t.Fatal("retained parent missing")
	}
	if err := s.Add(contender, common.ZONE_CTX, big.NewInt(119)); err != nil {
		t.Fatal("compatible retained parent could not be represented")
	}
	heads, _ := s.Best()
	if heads[2] != parent.Hash() {
		t.Fatal("lower entropy contender displaced incumbent")
	}
	if !s.ContextHeads()[2][contender.Hash()] {
		t.Fatal("losing verified contender discarded")
	}
	child := selectorWork(110, contender.Hash(), 1001)
	if err := s.Add(child, common.ZONE_CTX, big.NewInt(163)); err != nil {
		t.Fatal("retained contender successor not admitted")
	}
	heads, _ = s.Best()
	if heads[2] != child.Hash() {
		t.Fatal("higher entropy continuation did not win")
	}
}

func TestPublicSelectorEntropyCollisionPreservesIncumbent(t *testing.T) {
	knot := selectorWork(100, common.Hash{}, 1)
	s := NewPublicMiningSelector(knot, [3]*big.Int{big.NewInt(100), big.NewInt(100), big.NewInt(100)})
	first := selectorWork(101, knot.Hash(), 2)
	second := selectorWork(101, knot.Hash(), 3)
	if err := s.Add(first, common.ZONE_CTX, big.NewInt(101)); err != nil {
		t.Fatal("first admission failed")
	}
	if err := s.Add(first, common.ZONE_CTX, big.NewInt(101)); err != nil || len(s.coordinator.pendingHeaders.order) != 2 {
		t.Fatal("same-head admission is not idempotent")
	}
	if err := s.Add(second, common.ZONE_CTX, big.NewInt(101)); err == nil {
		t.Fatal("distinct equal-entropy set was reported as represented")
	}
	heads, score := s.Best()
	if heads[2] != first.Hash() || score.Cmp(big.NewInt(301)) != 0 {
		t.Fatal("collision changed incumbent")
	}
}

func TestPublicSelectorCapacityDoesNotEvict(t *testing.T) {
	knot := selectorWork(100, common.Hash{}, 1)
	s := NewPublicMiningSelector(knot, [3]*big.Int{big.NewInt(100), big.NewInt(100), big.NewInt(100)})
	c := s.coordinator
	base, _ := c.Get(big.NewInt(300))
	// Model the stock cache at capacity; this cannot occur merely from the
	// normal bounded 256-object standalone window. No extra entries allowed.
	for i := 1; i < c_pendingHeaderSize; i++ {
		w := selectorWork(101, knot.Hash(), uint64(i+1))
		set := base.Copy()
		set.Update(w, big.NewInt(int64(1000+i)), common.ZONE_CTX)
		c.Add(set.Entropy(1, 1), set, c.pendingHeaders)
	}
	before, score := s.Best()
	candidate := selectorWork(101, knot.Hash(), uint64(c_pendingHeaderSize+2))
	if err := s.Add(candidate, common.ZONE_CTX, big.NewInt(101)); err == nil {
		t.Fatal("capacity was silently exceeded")
	}
	after, afterScore := s.Best()
	if before != after || score.Cmp(afterScore) != 0 || c.pendingHeaders.collection.Len() != c_pendingHeaderSize || !s.ContextHeads()[2][knot.Hash()] {
		t.Fatal("capacity refusal evicted retained evidence or changed selection")
	}
}
