package main

import (
	"bytes"
	"context"
	"errors"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/libp2p/go-libp2p/core/peer"
	"google.golang.org/protobuf/proto"
)

type retrievedZoneView struct {
	frontierObject
	source peer.ID
}

var errRecoveryRetrievalBudget = errors.New("pending observations and exact retrieval share a full wire budget")

// Continuations belong to one pending observation and only contain Zone views
// reached through its authenticated parent links. They are never graph entries.
func (w recoveryWork) exactZoneParent(ctx context.Context, fetch frontierFetch, hash common.Hash, height uint64) (*types.WorkObject, error) {
	c := w.candidate
	if c == nil {
		return getExact(ctx, fetch, common.ZONE_CTX, hash, height)
	}
	if entry, ok := c.retrieved[hash]; ok {
		// The entry was checked by getExact before retention. Recheck the
		// requested identity against the current authenticated child.
		if entry.work.Hash() == hash && entry.work.NumberU64(common.ZONE_CTX) == height {
			w.recovery.retrievalHits++
			return entry.work, nil
		}
		w.recovery.forgetRetrieved(c, hash)
	}
	c.zoneSource = ""
	reply, err := getExact(ctx, fetch, common.ZONE_CTX, hash, height)
	if err != nil {
		return nil, err
	}
	view, err := reply.ConvertToBlockView().ProtoEncode()
	if err != nil {
		return nil, err
	}
	size := proto.Size(view)
	r := w.recovery
	if size > frontierBytes-r.pendingBytes-c.retrievedBytes || len(c.retrieved) >= core.PublicMiningHistory {
		return nil, errRecoveryRetrievalBudget
	}
	r.makeRetrievalRoom(c, size)
	if size > frontierBytes-r.pendingBytes-r.retrievedBytes {
		return nil, errRecoveryRetrievalBudget
	}
	if c.retrieved == nil {
		c.retrieved = make(map[common.Hash]retrievedZoneView)
	}
	c.retrieved[hash] = retrievedZoneView{frontierObject{work: reply, bytes: size}, c.zoneSource}
	c.retrievedBytes += size
	r.retrievedBytes += size
	r.retrievedObjects++
	r.peakRetrievedBytes = max(r.peakRetrievedBytes, r.retrievedBytes)
	r.peakRetrievedObjects = max(r.peakRetrievedObjects, r.retrievedObjects)
	return reply, nil
}

// Reclaim optional material from the least recently served path under
// pressure. The pending observations themselves keep their original places.
func (r *frontierRecovery) makeRetrievalRoom(current *recoveryCandidate, size int) {
	for size > frontierBytes-r.pendingBytes-r.retrievedBytes {
		var victim *recoveryCandidate
		var victimHash common.Hash
		for hash, c := range r.candidates {
			if c == current || c.retrievedBytes == 0 {
				continue
			}
			if victim == nil || c.lastAttempt < victim.lastAttempt ||
				c.lastAttempt == victim.lastAttempt && bytes.Compare(hash[:], victimHash[:]) < 0 {
				victim, victimHash = c, hash
			}
		}
		if victim == nil {
			return
		}
		r.clearRetrieved(victim)
	}
}

func (r *frontierRecovery) forgetRetrieved(c *recoveryCandidate, hash common.Hash) {
	if entry, ok := c.retrieved[hash]; ok {
		c.retrievedBytes -= entry.bytes
		r.retrievedBytes -= entry.bytes
		r.retrievedObjects--
		delete(c.retrieved, hash)
	}
}

// Stock validation rejected this particular body. Other retained views still
// commit to the same hash, so retry this exact link through an alternate peer.
func (r *frontierRecovery) rejectRetrieved(c *recoveryCandidate, hash common.Hash) {
	entry, ok := c.retrieved[hash]
	if !ok {
		r.clearRetrieved(c)
		return
	}
	c.rejectedHash, c.rejectedSource = hash, entry.source
	r.forgetRetrieved(c, hash)
}

func (r *frontierRecovery) clearRetrieved(c *recoveryCandidate) {
	for hash := range c.retrieved {
		r.forgetRetrieved(c, hash)
	}
	c.retrieved = nil
}

// cachedSuffixReady walks only authenticated, retained parent links. Finding a
// verified endpoint makes a bounded path eligible to try, not eligible to mine.
func (c *recoveryCandidate) cachedSuffixReady(f *publicFrontier, tip *types.WorkObject) bool {
	for i := 0; i < core.PublicMiningHistory; i++ {
		parent := tip.ParentHash(common.ZONE_CTX)
		height := tip.NumberU64(common.ZONE_CTX)
		if height <= f.floor {
			return false
		}
		if verified := f.get(common.ZONE_CTX, parent); verified != nil {
			return verified.NumberU64(common.ZONE_CTX)+1 == height
		}
		entry, ok := c.retrieved[parent]
		if !ok || entry.work.Hash() != parent || entry.work.NumberU64(common.ZONE_CTX)+1 != height {
			return false
		}
		tip = entry.work
	}
	return false
}
