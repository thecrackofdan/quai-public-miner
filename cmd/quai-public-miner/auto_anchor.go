// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
)

const reviewRequiredFile = "review-required"

// Heights determine verification order only, never a winning frontier.
// Without a unique oldest candidate we cannot establish a common anchor
// from the observations; refuse rather than arbitrarily choose one.
func orderedAutomaticHints(hints []startHint) ([]startHint, error) {
	if len(hints) == 0 || len(hints) > 16 {
		return nil, errors.New("automatic anchor: missing or excessive screened Prime hints")
	}
	ordered := slices.Clone(hints)
	seen := make(map[common.Hash]bool, len(hints))
	for _, h := range ordered {
		if h.hash == (common.Hash{}) || h.primeHeight < 2 || seen[h.hash] {
			return nil, errors.New("automatic anchor: invalid or duplicate hint")
		}
		seen[h.hash] = true
	}
	slices.SortFunc(ordered, func(a, b startHint) int { return -compareHint(a, b) })
	for i := 1; i < len(ordered); i++ {
		if ordered[i-1].primeHeight == ordered[i].primeHeight {
			return nil, fmt.Errorf("%w: automatic anchor has different Prime identities at equal height; manual review required", errFrontierEvidenceConflict)
		}
	}
	return ordered, nil
}

func checkAutomaticRecovery(dir string) error {
	if dir == "" {
		return errors.New("automatic anchor requires a private checkpoint directory")
	}
	_, err := os.Lstat(filepath.Join(dir, reviewRequiredFile))
	if err == nil {
		return errors.New("reviewed frontier required: previous run did not settle cleanly; preserve evidence and use explicit manual anchor")
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// A durable refusal marker is installed before following the anchor. An
// unclean exit or terminal competition must not become an automatic re-anchor.
func recordReviewRequired(dir string) error {
	if dir == "" {
		return nil
	}
	f, err := os.CreateTemp(dir, ".review-required-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString("Explicit reviewed frontier required after unresolved or unclean shutdown.\n")
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, reviewRequiredFile)); err != nil {
		return err
	}
	return syncAnchorDir(dir)
}
func syncAnchorDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
func clearReviewRequired(dir string) error {
	if dir == "" {
		return nil
	}
	err := os.Remove(filepath.Join(dir, reviewRequiredFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncAnchorDir(dir)
}

// The old checkpoint is refusal-only evidence. It is never installed as a
// trusted frontier or used to authorize mining.
func automaticFloor(dir string) (uint64, error) {
	path := filepath.Join(dir, checkpointFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > checkpointLimit {
		return 0, errors.New("automatic anchor: unsafe checkpoint; manual review required")
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, checkpointLimit+1))
	if err != nil {
		return 0, err
	}
	var state struct {
		Genesis common.Hash `json:"genesis"`
		Anchor  common.Hash `json:"reviewed_anchor"`
		Height  uint64      `json:"reviewed_anchor_height"`
		Floor   uint64      `json:"frontier_recovery_floor"`
	}
	if len(raw) > checkpointLimit || json.Unmarshal(raw, &state) != nil || state.Genesis != genesis || state.Anchor == (common.Hash{}) || state.Height < 16 || state.Height > 1<<53 || state.Floor > 1<<53 {
		return 0, errors.New("automatic anchor: invalid checkpoint metadata; manual review required")
	}
	return max(state.Height, state.Floor), nil
}

// Automatic selection is a bounded network bootstrap, not external
// checkpoint authentication. Multiple hints are acceptable only after
// their origins and sequential relationship are independently verified.
func automaticKnot(ctx context.Context, p *publicPeers, w *core.PublicMiningWindow, f *publicFrontier, floor uint64) (*types.WorkObject, error) {
	hints, observed, err := collectStartHints(ctx, p, w, false)
	if err != nil {
		return nil, err
	}
	var candidates []*types.WorkObject
	for _, msg := range observed {
		candidate := p.observedFrontierBlock(msg, time.Now())
		if candidate == nil {
			return nil, errors.New("automatic anchor observation aged during selection")
		}
		candidates = append(candidates, candidate)
	}
	knot, err := verifyAutomaticAnchors(ctx, hints, candidates, f, floor, p.frontierFetch, p.reviewedKnot, time.Now)
	if err != nil {
		for _, h := range hints {
			log.Printf("automatic anchor unresolved hint Prime=%d Zone=%d hash=%s", h.primeHeight, h.zoneHeight, h.hash)
		}
	}
	return knot, err
}

type automaticOrigin func(context.Context, uint64, common.Hash) (*types.WorkObject, error)

func resolveAutomaticKnot(ctx context.Context, hint startHint, fetch frontierFetch, review automaticOrigin, now func() time.Time) (*types.WorkObject, error) {
	height := hint.zoneHeight
	if height == 0 {
		// A non-Prime announcement provides a terminus reference, not its
		// originating Zone height. Exact Prime retrieval is only a hint;
		// origin must still be corroborated independently by two Zone peers.
		upper, err := getExact(ctx, fetch, common.PRIME_CTX, hint.hash, hint.primeHeight)
		if err != nil {
			return nil, err
		}
		height = upper.NumberU64(common.ZONE_CTX)
	}
	if height == 0 {
		return nil, errors.New("automatic anchor: missing originating Zone height")
	}
	knot, err := review(ctx, height, hint.hash)
	if err != nil {
		return nil, err
	}
	if knot == nil || knot.WorkObjectHeader() == nil || knot.Header() == nil || knot.Hash() != hint.hash || knot.NumberU64(common.ZONE_CTX) != height || knot.NumberU64(common.PRIME_CTX) != hint.primeHeight || !freshStartKnot(knot, now()) {
		return nil, errors.New("automatic anchor identity or freshness headroom invalid")
	}
	return knot, nil
}

// Both endpoints and every intermediate object must already belong to the
// verified graph. The parent walk is bounded and checks exact heights.
func verifiedAncestor(f *publicFrontier, axis int, ancestor, descendant *types.WorkObject) bool {
	if ancestor == nil || descendant == nil || ancestor.NumberU64(axis) > descendant.NumberU64(axis) {
		return false
	}
	for i := 0; i < frontierObjects; i++ {
		current := f.get(axis, descendant.Hash())
		if current == nil || current.NumberU64(axis) != descendant.NumberU64(axis) {
			return false
		}
		if current.NumberU64(axis) == ancestor.NumberU64(axis) {
			return current.Hash() == ancestor.Hash()
		}
		parent := f.get(axis, current.ParentHash(axis))
		if parent == nil || parent.NumberU64(axis)+1 != current.NumberU64(axis) {
			return false
		}
		descendant = parent
	}
	return false
}

// Retain the single-hint entry point for the archived regression harness.
func verifyAutomaticAnchor(ctx context.Context, hint startHint, candidates []*types.WorkObject, f *publicFrontier, floor uint64, fetch frontierFetch, review automaticOrigin, now func() time.Time) (*types.WorkObject, error) {
	return verifyAutomaticAnchors(ctx, []startHint{hint}, candidates, f, floor, fetch, review, now)
}

func verifyAutomaticAnchors(ctx context.Context, hints []startHint, candidates []*types.WorkObject, f *publicFrontier, floor uint64, fetch frontierFetch, review automaticOrigin, now func() time.Time) (*types.WorkObject, error) {
	ordered, err := orderedAutomaticHints(hints)
	if err != nil {
		return nil, err
	}
	// Known Zone heights can be rejected before any network I/O.
	if floor != 0 && ordered[0].zoneHeight != 0 && ordered[0].zoneHeight <= floor {
		return nil, errors.New("automatic anchor at or below checkpoint recovery floor; wait for a newer coincidence or use explicit manual review")
	}
	knot, err := resolveAutomaticKnot(ctx, ordered[0], fetch, review, now)
	if err != nil {
		return nil, err
	}
	height := knot.NumberU64(common.ZONE_CTX)
	if floor != 0 && height <= floor {
		return nil, errors.New("automatic anchor at or below checkpoint recovery floor; wait for a newer coincidence or use explicit manual review")
	}
	if err = f.bootstrap(ctx, knot, fetch); err != nil {
		return nil, err
	}
	previous := knot
	for _, hint := range ordered[1:] {
		next, err := resolveAutomaticKnot(ctx, hint, fetch, review, now)
		if err != nil {
			return nil, fmt.Errorf("automatic anchor cannot resolve Prime hint %s: %w", hint.hash, err)
		}
		if next.NumberU64(common.ZONE_CTX) <= previous.NumberU64(common.ZONE_CTX) {
			return nil, frontierRecoveryRequired(next, errors.New("incompatible Prime/Zone progression"))
		}
		// The stock follower independently checks all intervening hierarchical
		// coincidences, proof/entropy and selector representation. Never
		// substitute a claimed Prime parent or a greater height for this.
		if err = f.followPath(ctx, next, fetch); err != nil {
			return nil, frontierRecoveryRequired(next, err)
		}
		if !verifiedAncestor(f, common.PRIME_CTX, previous, next) || !verifiedAncestor(f, common.ZONE_CTX, previous, next) {
			return nil, frontierRecoveryRequired(next, errors.New("screened Prime hints do not establish compatible verified ancestry"))
		}
		log.Printf("automatic anchor compatible Prime=%d Zone=%d hash=%s two_peer_origin=verified", next.NumberU64(0), next.NumberU64(2), next.Hash())
		previous = next
	}
	// Every retained screened observation must still be independently
	// represented or the startup fails. The existing stock selector, not
	// the hint order, elects the verified compatible frontier.
	for _, candidate := range candidates {
		if !core.PublicMiningHeadFresh(candidate, now()) {
			return nil, errors.New("automatic anchor observation aged during verification")
		}
		if known := f.get(common.ZONE_CTX, candidate.Hash()); known != nil {
			if known.SealHash() != candidate.SealHash() {
				return nil, frontierRecoveryRequired(candidate, errors.New("inconsistent observed seal"))
			}
			continue
		}
		if candidate.NumberU64(common.ZONE_CTX) <= height {
			return nil, frontierRecoveryRequired(candidate, errFrontierFloor)
		}
		if err = f.followPath(ctx, candidate, fetch); err != nil {
			return nil, frontierRecoveryRequired(candidate, err)
		}
	}
	if !freshStartKnot(knot, now()) {
		return nil, errors.New("automatic anchor expired during verification")
	}
	log.Printf("automatic bounded anchor verified Prime=%d Region=%d Zone=%d hash=%s two_peer_origin=verified compatible_prime_hints=%d", knot.NumberU64(0), knot.NumberU64(1), height, knot.Hash(), len(ordered))
	return knot, nil
}
