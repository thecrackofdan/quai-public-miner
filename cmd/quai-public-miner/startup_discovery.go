// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
)

const startingKnotAge = 4 * time.Minute // leave headroom within the miner's five minutes

type startHint struct {
	hash        common.Hash
	primeHeight uint64
	zoneHeight  uint64 // known for an originating Prime announcement
}

func knotHint(w *types.WorkObject, order int) startHint {
	if order == common.PRIME_CTX {
		return startHint{w.Hash(), w.NumberU64(common.PRIME_CTX), w.NumberU64(common.ZONE_CTX)}
	}
	return startHint{w.PrimeTerminusHash(), w.PrimeTerminusNumber().Uint64(), 0}
}

func compareHint(a, b startHint) int {
	if a.primeHeight > b.primeHeight {
		return -1
	}
	if a.primeHeight < b.primeHeight {
		return 1
	}
	return 0
}

func freshStartKnot(knot *types.WorkObject, now time.Time) bool {
	stamp := time.Unix(int64(knot.Time()), 0)
	return !stamp.After(now.Add(15*time.Second)) && now.Sub(stamp) <= startingKnotAge
}

func startProposal(ctx context.Context, p *publicPeers, w *core.PublicMiningWindow, hint startHint, dir string) (*types.WorkObject, error) {
	zoneHeight := hint.zoneHeight
	if zoneHeight == 0 {
		// Resolve the exact Prime hash in Prime context to learn the
		// originating Zone index. That response is only a retrieval hint.
		upper, err := p.frontierFetch(ctx, common.PRIME_CTX, hint.hash, hint.primeHeight)
		if err != nil {
			return nil, err
		}
		zoneHeight = upper.NumberU64(common.ZONE_CTX)
	}
	knot, err := p.reviewedKnot(ctx, zoneHeight, hint.hash)
	if err != nil {
		return nil, err
	}
	if knot.NumberU64(common.PRIME_CTX) != hint.primeHeight || !freshStartKnot(knot, time.Now()) {
		return nil, errors.New("Prime identity mismatch or insufficient startup freshness headroom")
	}
	frontier := newPublicFrontier(w)
	defer frontier.verify.Close()
	if err := frontier.bootstrap(ctx, knot, p.frontierFetch); err != nil {
		return nil, err
	}
	if err := frontier.selectWindow(w); err != nil {
		return nil, err
	}
	if err := saveFrontierCheckpoint(dir, knot.Hash(), zoneHeight, w.Headers(), frontier); err != nil {
		return nil, err
	}
	if !freshStartKnot(knot, time.Now()) {
		return nil, errors.New("Prime proposal aged during verification")
	}
	return knot, nil
}

func discoverAnchor(parent context.Context, dir string, configs ...peerStartupConfig) error {
	owner, ownedPath, err := ownCheckpointDirectory(dir)
	if err != nil {
		return fmt.Errorf("discovery output directory must exist and be private and unowned: %w", err)
	}
	defer owner.Close()
	dir = ownedPath
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		return errors.New("discovery output directory must be empty")
	}
	cfg := peerStartupConfig{}
	if len(configs) > 0 {
		cfg = configs[0]
	}
	p, err := openPublicPeers(parent, cfg)
	if err != nil {
		return err
	}
	defer p.close()
	ctx, cancel := context.WithTimeout(parent, 75*time.Second)
	defer cancel()

	w := core.NewPublicMiningWindow()
	defer w.Close()
	hints, _, err := collectStartHints(ctx, p, w, true)
	if err != nil {
		return err
	}
	// Height ranks proposals for review by recency. It does not elect a branch.
	slices.SortStableFunc(hints, compareHint)
	for _, hint := range hints[:min(3, len(hints))] {
		try, done := context.WithTimeout(ctx, 18*time.Second)
		knot, err := startProposal(try, p, w, hint, dir)
		done()
		if err != nil {
			log.Printf("proposal Prime=%d hash=%s: %v", hint.primeHeight, hint.hash, err)
			continue
		}
		tuple := fmt.Sprintf("%d %s\n", knot.NumberU64(common.ZONE_CTX), knot.Hash())
		file, err := os.OpenFile(filepath.Join(dir, proposalFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, err = file.WriteString(tuple)
		if err := errors.Join(err, file.Close()); err != nil {
			return err
		}
		log.Printf("review_required Prime=%d Region=%d Zone=%d hash=%s age=%s two_peer_origin=verified",
			knot.NumberU64(0), knot.NumberU64(1), knot.NumberU64(2), knot.Hash(),
			time.Since(time.Unix(int64(knot.Time()), 0)).Truncate(time.Second))
		fmt.Print(tuple)
		return nil
	}
	return fmt.Errorf("no suitable compatible Prime coincidence with freshness headroom (%d distinct hints)", len(hints))
}

// collectStartHints screens proof-bearing observations, not peer height claims.
func collectStartHints(ctx context.Context, p *publicPeers, w *core.PublicMiningWindow, shortReview bool) ([]startHint, []*pubsub.Message, error) {
	listen, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	var hints []startHint
	var retained []*pubsub.Message
	bytes := 0
	seen := make(map[common.Hash]int)
	for messages := 0; messages < 16; messages++ {
		msg, err := p.blocks.Next(listen)
		if err != nil {
			break
		}
		h := p.observedFrontierBlock(msg, time.Now())
		if h == nil || h.ExpansionNumber() != 0 {
			continue
		}
		order, err := w.PublicHeaderSeal(h)
		if err != nil {
			continue
		}
		if !shortReview {
			bytes += len(msg.Data)
			if bytes > frontierBytes {
				return nil, nil, errors.New("automatic anchor observation budget exhausted; manual review required")
			}
			retained = append(retained, msg)
		}
		hint := knotHint(h, order)
		if hint.hash == (common.Hash{}) || hint.primeHeight < 2 {
			continue
		}
		if i, ok := seen[hint.hash]; ok {
			if !shortReview && (hints[i].primeHeight != hint.primeHeight || hints[i].zoneHeight != 0 && hint.zoneHeight != 0 && hints[i].zoneHeight != hint.zoneHeight) {
				return nil, nil, fmt.Errorf("%w: automatic anchor has inconsistent identity hints for exact Prime hash", errFrontierEvidenceConflict)
			}
			if hint.zoneHeight != 0 {
				hints[i] = hint
			}
			continue
		}
		seen[hint.hash] = len(hints)
		hints = append(hints, hint)
		if shortReview && len(hints) == 1 {
			// A short observation window can include a newer Prime knot
			// without leaving a valid first candidate waiting four minutes.
			stop()
			listen, stop = context.WithTimeout(ctx, 3*time.Second)
			defer stop()
		}
	}
	return hints, retained, nil
}
