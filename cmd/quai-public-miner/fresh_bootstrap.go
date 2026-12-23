// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
)

const (
	freshBootstrapAttemptLimit = 3
	freshBootstrapAttemptTime  = 75 * time.Second
)

var freshBootstrapBackoff = [freshBootstrapAttemptLimit]time.Duration{0, 5 * time.Second, 15 * time.Second}

// Conflicting origin evidence is never a reason to keep trying fresh anchors
// until the conflict disappears. Preserve it for explicit operator review.
var errFrontierEvidenceConflict = errors.New("conflicting public frontier evidence")

// Only a terminated reviewed-frontier recovery with an unavailable witness,
// excessive depth, or exhausted dispatch budget can enter fresh bootstrap.
// Selection, representation, checkpoint, and other integrity failures cannot.
func freshBootstrapRecoverable(err error) bool {
	if err == nil || freshBootstrapIntegritySentinel(err) {
		return false
	}
	var review *reviewedFrontierError
	if !errors.As(err, &review) {
		return false
	}
	return errors.Is(err, errFrontierDepth) ||
		errors.Is(err, errFrontierWitnessUnavailable) ||
		errors.Is(err, errRecoveryDispatchLimit)
}

func freshBootstrapIntegritySentinel(err error) bool {
	return errors.Is(err, errFrontierEvidenceConflict) ||
		errors.Is(err, errFrontierFloor) ||
		errors.Is(err, errFrontierCapacity) ||
		errors.Is(err, errFrontierRepresentation)
}

func freshBootstrapIntegrityFailure(err error) bool {
	if freshBootstrapIntegritySentinel(err) {
		return true
	}
	var review *reviewedFrontierError
	return errors.As(err, &review) && !freshBootstrapRecoverable(err)
}

type freshFrontier struct {
	window   *core.PublicMiningWindow
	frontier *publicFrontier
	knot     *types.WorkObject
}

func (f *freshFrontier) close() {
	if f == nil {
		return
	}
	if f.frontier != nil {
		f.frontier.verify.Close()
		f.frontier = nil
	}
	if f.window != nil {
		_ = f.window.Close()
		f.window = nil
	}
	f.knot = nil
}

type freshPeerDiscovery func(context.Context) error
type automaticKnotSelection func(context.Context, *publicPeers, *core.PublicMiningWindow, *publicFrontier, uint64) (*types.WorkObject, error)

// rediscoverFreshPeers repeats public seed connection and hierarchical provider
// discovery on the existing host. Existing GossipSub subscriptions and the
// publication pilot remain attached to that host throughout recovery.
func (p *publicPeers) rediscoverFreshPeers(ctx context.Context) error {
	if p == nil || p.host == nil || p.dht == nil || p.repair == nil {
		return errors.New("fresh public bootstrap has no discovery runtime")
	}
	attempted, err := connectBootstrap(ctx, p.repair.seeds, p.host.ID(), p.host.Connect,
		func() int { return len(p.host.Network().Peers()) }, bootstrapWait)
	if err != nil {
		return discoveryError(err)
	}
	if err := p.dht.Bootstrap(ctx); err != nil {
		log.Printf("fresh public DHT bootstrap: %v", err)
	}
	p.discoverPeers(ctx, attempted)
	if err := ctx.Err(); err != nil {
		return err
	}
	log.Printf("fresh public peer discovery connected=%d Prime topic peers=%d", len(p.host.Network().Peers()), len(p.primePeers))
	return nil
}

// freshPublicFrontierWith performs one complete discovery and independent
// verification attempt. It never changes the active mining window or checkpoint.
func freshPublicFrontierWith(ctx context.Context, p *publicPeers, floor uint64,
	discover freshPeerDiscovery, automatic automaticKnotSelection, now func() time.Time) (candidate *freshFrontier, err error) {
	if discover == nil || automatic == nil || now == nil {
		return nil, errors.New("fresh public bootstrap is missing a verification stage")
	}
	if err := discover(ctx); err != nil {
		return nil, err
	}
	candidate = &freshFrontier{window: core.NewPublicMiningWindow()}
	candidate.frontier = newPublicFrontier(candidate.window)
	created := candidate
	defer func() {
		if err != nil {
			created.close()
			candidate = nil
		}
	}()
	candidate.knot, err = automatic(ctx, p, candidate.window, candidate.frontier, floor)
	if err != nil {
		return nil, err
	}
	if candidate.knot == nil {
		return nil, errors.New("fresh public bootstrap returned no verified Prime coincidence")
	}
	if err = candidate.frontier.selectWindow(candidate.window); err != nil {
		return nil, err
	}
	if !freshStartKnot(candidate.knot, now()) {
		return nil, errors.New("fresh public bootstrap anchor aged before installation")
	}
	log.Printf("fresh public bootstrap verified Prime=%d Region=%d Zone=%d hash=%s peers=%d recovery_floor=%d",
		candidate.knot.NumberU64(common.PRIME_CTX), candidate.knot.NumberU64(common.REGION_CTX),
		candidate.knot.NumberU64(common.ZONE_CTX), candidate.knot.Hash(), len(p.host.Network().Peers()), floor)
	return candidate, nil
}

// freshPublicFrontier bounds each recovery episode. Backoff and the lack of an
// automatic process restart prevent a persistent outage from becoming a
// process-restart or discovery storm.
func freshPublicFrontier(ctx context.Context, p *publicPeers, floor uint64) (*freshFrontier, error) {
	var last error
	for attempt, delay := range freshBootstrapBackoff {
		if delay != 0 {
			log.Printf("fresh public bootstrap retry backoff=%s", delay)
			if err := bootstrapWait(ctx, delay); err != nil {
				return nil, err
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		attemptCtx, stop := context.WithTimeout(ctx, freshBootstrapAttemptTime)
		candidate, err := freshPublicFrontierWith(attemptCtx, p, floor, p.rediscoverFreshPeers, automaticKnot, time.Now)
		stop()
		if err == nil {
			return candidate, nil
		}
		last = err
		log.Printf("fresh public bootstrap attempt=%d/%d failed: %v", attempt+1, freshBootstrapAttemptLimit, err)
		if freshBootstrapIntegrityFailure(err) {
			return nil, fmt.Errorf("fresh public bootstrap requires review: %w", err)
		}
	}
	return nil, fmt.Errorf("fresh public bootstrap exhausted after %d bounded attempts: %w", freshBootstrapAttemptLimit, last)
}

// frontierRuntime owns the replaceable verified state while the process,
// Stratum server, subscriptions, checkpoint ownership, and publication pilot
// remain continuous.
type frontierRuntime struct {
	public        *publicPeers
	backend       *miningBackend
	window        *core.PublicMiningWindow
	frontier      *publicFrontier
	anchor        common.Hash
	height        uint64
	floor         uint64
	checkpointDir string
	fresh         func(context.Context, *publicPeers, uint64) (*freshFrontier, error)
}

func (r *frontierRuntime) close() {
	if r.frontier != nil {
		r.frontier.verify.Close()
		r.frontier = nil
	}
	if r.window != nil {
		_ = r.window.Close()
		r.window = nil
	}
}

func (r *frontierRuntime) checkpoint() error {
	if r.checkpointDir == "" {
		return nil
	}
	return saveFrontierCheckpoint(r.checkpointDir, r.anchor, r.height, r.window.Headers(), r.frontier)
}

// installFreshWindow keeps the existing mining fence and settlement channel,
// invalidates every old template, and swaps the window under the same lock used
// by job construction and final share authorization.
func (b *miningBackend) installFreshWindow(window *core.PublicMiningWindow) {
	b.lockFrontier()
	defer b.mu.Unlock()
	if b.ready || b.localSettled {
		b.settlement = make(chan struct{})
	}
	b.window = window
	b.templates = make(map[types.PowID]*types.AuxTemplate)
	b.ready = false
	b.localSettled = false
	b.frontierPhase.Store(uint32(frontierFreshBootstrap))
	b.timing.transition(false, false)
}

func (r *frontierRuntime) installFresh(candidate *freshFrontier) {
	previousWindow, previousFrontier := r.window, r.frontier
	r.window, r.frontier = candidate.window, candidate.frontier
	r.anchor = candidate.knot.Hash()
	r.height = candidate.knot.NumberU64(common.ZONE_CTX)
	r.floor = max(r.floor, candidate.frontier.floor)
	candidate.window, candidate.frontier, candidate.knot = nil, nil, nil
	r.backend.installFreshWindow(r.window)
	previousFrontier.verify.Close()
	_ = previousWindow.Close()
}

func (r *frontierRuntime) recoverFresh(ctx context.Context, cause error) error {
	r.backend.setFrontierReady(false, frontierFreshBootstrap)
	floor := max(r.floor, r.frontier.floor)
	log.Printf("bounded peer repair exhausted; entering fresh public bootstrap recovery_floor=%d: %v", floor, cause)
	fresh := r.fresh
	if fresh == nil {
		fresh = freshPublicFrontier
	}
	candidate, err := fresh(ctx, r.public, floor)
	if err != nil {
		return errors.Join(cause, fmt.Errorf("automatic fresh public bootstrap: %w", err))
	}
	if r.checkpointDir == "" {
		candidate.close()
		return errors.Join(cause, errors.New("fresh public bootstrap requires the owned checkpoint directory"))
	}
	if err := saveFrontierCheckpoint(r.checkpointDir, candidate.knot.Hash(), candidate.knot.NumberU64(common.ZONE_CTX),
		candidate.window.Headers(), candidate.frontier); err != nil {
		candidate.close()
		return errors.Join(cause, fmt.Errorf("persist fresh verified checkpoint before installation: %w", err))
	}
	r.installFresh(candidate)
	log.Printf("fresh public frontier installed; mining remains fenced until a verified successor and fresh templates")
	return nil
}

func (r *frontierRuntime) follow(ctx context.Context, automatic bool, startStratum func() error,
	next func(context.Context) (*pubsub.Message, error)) error {
	for {
		err := r.public.followFrontiers(ctx, r.frontier, r.backend, r.checkpoint, startStratum, next)
		if err == nil || !automatic || ctx.Err() != nil || !freshBootstrapRecoverable(err) {
			return err
		}
		if err := r.recoverFresh(ctx, err); err != nil {
			return err
		}
	}
}
