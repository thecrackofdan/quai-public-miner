package utils

import (
	"fmt"
	"math/big"
	"sort"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
)

// PublicMiningSelector uses the released frontier cache, compatibility and
// entropy primitives over the standalone bounded evidence graph.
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

// Add extends all retained compatible frontiers with the stock NodeSet
// operations. The full-node BuildPendingHeaders search only considers 21
// entropy-ranked entries, whereas our bounded evidence graph retains older
// compatible frontiers. A verified losing branch must remain extendable.
func (s *PublicMiningSelector) Add(w *types.WorkObject, order int, entropy *big.Int) error {
	c := s.coordinator
	type extension struct {
		score *big.Int
		set   NodeSet
	}
	var additions []extension
	sameHeads := func(a, b NodeSet) bool {
		for ctx := common.PRIME_CTX; ctx <= common.ZONE_CTX; ctx++ {
			name := w.Location()[:ctx].Name()
			if a.nodes[name].hash != b.nodes[name].hash {
				return false
			}
		}
		return true
	}
	found := false
	for _, e := range c.pendingHeaders.order {
		set, ok := c.Get(e)
		if !ok || !set.Extendable(w, order) {
			continue
		}
		found = true
		next := set.Copy()
		next.Update(w, entropy, order)
		score := next.Entropy(1, 1)
		// The released cache is keyed by aggregate entropy, not by hash.
		// A distinct equal-score frontier cannot be represented without
		// inventing a tie policy. Fail before changing any coordinator state.
		if existing, ok := c.Get(score); ok {
			if !sameHeads(existing, next) {
				return fmt.Errorf("distinct frontier at aggregate entropy %s", score)
			}
			continue
		}
		duplicate := false
		for _, a := range additions {
			if a.score.Cmp(score) == 0 {
				if !sameHeads(a.set, next) {
					return fmt.Errorf("distinct extensions at aggregate entropy %s", score)
				}
				duplicate = true
				break
			}
		}
		if !duplicate {
			additions = append(additions, extension{score, next})
		}
	}
	if !found {
		return fmt.Errorf("no retained compatible frontier")
	}
	// Never silently evict compatible evidence at the stock cache limit.
	if c.pendingHeaders.collection.Len()+len(additions) > c_pendingHeaderSize {
		return fmt.Errorf("stock frontier cache capacity exhausted")
	}
	for _, a := range additions {
		c.Add(a.score, a.set, c.pendingHeaders)
	}
	sort.Slice(c.pendingHeaders.order, func(i, j int) bool {
		return c.pendingHeaders.order[i].Cmp(c.pendingHeaders.order[j]) < 0
	})
	return nil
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
