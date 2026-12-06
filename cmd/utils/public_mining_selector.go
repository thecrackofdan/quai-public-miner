package utils

import (
	"math/big"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
)

// PublicMiningSelector runs the released frontier cache and event selection
// with the full-node pending header workers disabled.
type PublicMiningSelector struct {
	coordinator *HierarchicalCoordinator
}

func NewPublicMiningSelector(knot *types.WorkObject, scores [3]*big.Int) *PublicMiningSelector {
	c := &HierarchicalCoordinator{pendingHeaders: NewPendingHeaders(), bestEntropy: big.NewInt(0),
		generateHeaderWorkersCount: c_maxHeaderWorkers + 1}
	base := NodeSet{nodes: make(map[string]Node)}
	loc := common.Location{0, 0}
	for ctx, score := range scores {
		axis := loc[:ctx]
		base.nodes[axis.Name()] = Node{hash: knot.Hash(), number: knot.NumberArray(), location: axis, entropy: score}
	}
	c.Add(base.Entropy(1, 1), base, c.pendingHeaders)
	return &PublicMiningSelector{coordinator: c}
}

func (s *PublicMiningSelector) CanExtend(w *types.WorkObject, order int) bool {
	c := s.coordinator
	for _, e := range c.pendingHeaders.order {
		if set, ok := c.Get(e); ok && set.Extendable(w, order) {
			return true
		}
	}
	return false
}

// Add asks the released coordinator to extend retained compatible frontiers.
func (s *PublicMiningSelector) Add(w *types.WorkObject, order int, entropy *big.Int) bool {
	c := s.coordinator
	c.BuildPendingHeaders(w, order, entropy)
	for _, e := range c.pendingHeaders.order {
		if set, ok := c.Get(e); ok && set.nodes[w.Location().Name()].hash == w.Hash() {
			return true
		}
	}
	return false
}

func (s *PublicMiningSelector) Best() (heads [3]common.Hash, entropy *big.Int) {
	c := s.coordinator
	set, _ := c.Get(c.bestEntropy)
	loc := common.Location{0, 0}
	for ctx := range heads {
		heads[ctx] = set.nodes[loc[:ctx].Name()].hash
	}
	return heads, new(big.Int).Set(c.bestEntropy)
}

// Forget removes a discarded Zone head from the selection cache. The current
// best and in-window competing heads are always pinned by the caller.
func (s *PublicMiningSelector) Forget(zoneHash common.Hash) {
	c := s.coordinator
	var discard []string
	for _, e := range c.pendingHeaders.order {
		if set, ok := c.Get(e); ok && set.nodes[common.Location{0, 0}.Name()].hash == zoneHash {
			discard = append(discard, e.String())
		}
	}
	for _, key := range discard {
		c.pendingHeaders.collection.Remove(key)
	}
}

// ContextHeads pins the dependent objects of every candidate the stock
// coordinator can still extend.
func (s *PublicMiningSelector) ContextHeads() [3]map[common.Hash]bool {
	var heads [3]map[common.Hash]bool
	loc := common.Location{0, 0}
	for ctx := range heads {
		heads[ctx] = make(map[common.Hash]bool)
	}
	c := s.coordinator
	for _, e := range c.pendingHeaders.order {
		if set, ok := c.Get(e); ok {
			for ctx := range heads {
				heads[ctx][set.nodes[loc[:ctx].Name()].hash] = true
			}
		}
	}
	return heads
}
