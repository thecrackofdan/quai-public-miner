// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/params"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
)

const bootstrapDialLimit = 8
const bootstrapDialTimeout = 4 * time.Second

// All addresses are routing hints. Only the existing independent verification
// path can authorize mining; an authenticated transport alone is not evidence.
func bootstrapCandidates(cfg peerStartupConfig, now time.Time) ([]peer.AddrInfo, error) {
	var out []peer.AddrInfo
	index := map[peer.ID]int{}
	add := func(text string) error {
		a, err := ma.NewMultiaddr(text)
		if err != nil {
			return err
		}
		pi, err := peer.AddrInfoFromP2pAddr(a)
		if err != nil {
			return err
		}
		if i, ok := index[pi.ID]; ok {
			for _, a := range pi.Addrs {
				found := false
				for _, b := range out[i].Addrs {
					if a.Equal(b) {
						found = true
						break
					}
				}
				if !found {
					out[i].Addrs = append(out[i].Addrs, a)
				}
			}
			return nil
		}
		if len(out) < bootstrapDialLimit {
			index[pi.ID] = len(out)
			out = append(out, *pi)
		}
		return nil
	}
	for _, text := range common.BootstrapPeers[params.ColosseumName] {
		if err := add(text); err != nil {
			return nil, err
		}
	}
	retained := normalizePeerCache(cfg.retained, now)
	// Interleave the two fallback sources so a long configured list cannot
	// starve retained peers, or vice versa.
	for i := 0; i < len(cfg.bootstrap) || i < len(retained); i++ {
		if i < len(cfg.bootstrap) {
			if a, e := validatePeerCacheAddress(cfg.bootstrap[i]); e == nil {
				_ = add(a)
			}
		}
		if i < len(retained) {
			_ = add(retained[i].Address)
		}
	}
	return out, nil
}

func bootstrapWait(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func connectBootstrap(ctx context.Context, seeds []peer.AddrInfo, self peer.ID,
	dial func(context.Context, peer.AddrInfo) error, connected func() int,
	wait func(context.Context, time.Duration) error) (map[peer.ID]bool, error) {
	attempted := make(map[peer.ID]bool)
	for round := 0; round < 2; round++ {
		for i, pi := range seeds {
			if err := ctx.Err(); err != nil {
				return attempted, err
			}
			if pi.ID == self {
				continue
			}
			// Preserve room for hierarchical topic discovery when a source works.
			// With no connection, use the remaining initial eight-ID budget.
			if i >= 3 && connected() > 0 && len(attempted) >= 5 {
				break
			}
			if !attempted[pi.ID] && len(attempted) >= bootstrapDialLimit {
				break
			}
			attempted[pi.ID] = true
			attempt, cancel := context.WithTimeout(ctx, bootstrapDialTimeout)
			err := dial(attempt, pi)
			cancel()
			if err != nil {
				log.Printf("public bootstrap round=%d peer=%s: %v", round+1, pi.ID, err)
			}
		}
		if err := ctx.Err(); err != nil {
			return attempted, err
		}
		if connected() > 0 {
			return attempted, nil
		}
		if round == 0 {
			log.Printf("public bootstrap: no connected discovery peers; retrying once after backoff")
			if err := wait(ctx, 5*time.Second); err != nil {
				return attempted, err
			}
		}
	}
	return attempted, errors.New("public discovery unavailable: released seeds and supplied peer hints unreachable; check connectivity or configure a reachable public -bootstrap-peer")
}

// Use only authenticated live connections, not unverified DHT advertisements.
func connectedPeerCache(h host.Host, retained []peerCacheEntry, now time.Time) []peerCacheEntry {
	entries := append([]peerCacheEntry(nil), retained...)
	for _, c := range h.Network().Conns() {
		if c.Stat().Direction != network.DirOutbound {
			continue
		}
		addr := c.RemoteMultiaddr().String() + "/p2p/" + c.RemotePeer().String()
		if a, err := validatePeerCacheAddress(addr); err == nil {
			entries = append(entries, peerCacheEntry{Address: a, LastSuccess: now})
		}
	}
	return normalizePeerCache(entries, now)
}

// The cache is optional and is not part of verified checkpoint state.
// One low-frequency writer per process; failures never interrupt mining.
func (p *publicPeers) startPeerCache(ctx context.Context, cfg peerStartupConfig) {
	if cfg.cacheFile == "" {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	p.cacheStop = cancel
	p.cacheDone = make(chan struct{})
	go func() {
		defer close(p.cacheDone)
		retained := cfg.retained
		save := func() {
			now := time.Now()
			retained = connectedPeerCache(p.host, retained, now)
			if len(retained) == 0 {
				return
			}
			if err := savePeerCache(cfg.cacheFile, retained, now); err != nil {
				log.Printf("public peer cache save: %v", err)
			}
		}
		save()
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				save()
				return
			case <-ticker.C:
				save()
			}
		}
	}()
}

func discoveryError(err error) error {
	return fmt.Errorf("public bootstrap (released defaults plus untrusted hints): %w", err)
}
