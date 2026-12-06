// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"
	"errors"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
	"testing"
	"time"
)

func TestBootstrapResilience(t *testing.T) {
	now := time.Now()
	for _, mode := range []string{"released", "retained", "configured", "unreachable", "retry", "cancel", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			cfg := peerStartupConfig{}
			cached, configured := cacheFixture(t, 1), cacheFixture(t, 2)
			if mode == "retained" || mode == "invalid" {
				cfg.retained = []peerCacheEntry{{Address: cached, LastSuccess: now}}
			}
			if mode == "invalid" {
				cfg.retained[0].Address = "invalid"
			}
			if mode == "configured" {
				cfg.bootstrap = []string{configured}
			}
			seeds, err := bootstrapCandidates(cfg, now)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := map[peer.ID]int{}
			connected := 0
			dial := func(_ context.Context, pi peer.AddrInfo) error {
				calls[pi.ID]++
				switch mode {
				case "released":
					connected++
					return nil
				case "retained", "configured":
					if len(pi.Addrs) > 0 && pi.Addrs[0].String() == "/ip4/8.8.8.8/tcp/"+map[string]string{"retained": "10001", "configured": "10002"}[mode] {
						connected++
						return nil
					}
				case "retry":
					if calls[pi.ID] == 2 {
						connected++
						return nil
					}
				}
				return errors.New("fixture unavailable")
			}
			waits := 0
			wait := func(ctx context.Context, d time.Duration) error {
				waits++
				if d <= 0 {
					t.Fatal("no backoff")
				}
				if mode == "cancel" {
					cancel()
				}
				return ctx.Err()
			}
			attempted, err := connectBootstrap(ctx, seeds, "", dial, func() int { return connected }, wait)
			want := mode == "released" || mode == "retained" || mode == "configured" || mode == "retry"
			if (err == nil) != want {
				t.Fatalf("result %v, want success %t", err, want)
			}
			if len(attempted) > 8 {
				t.Fatal("dial bound")
			}
			if mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			for _, n := range calls {
				if n > 2 {
					t.Fatal("retry bound")
				}
			}
			if mode == "retry" && waits != 1 {
				t.Fatal("missing recovery backoff")
			}
		})
	}
}

func TestBootstrapWaitCancellationAndDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := bootstrapWait(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if err := bootstrapWait(ctx, time.Hour); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestBootstrapHintBounds(t *testing.T) {
	now := time.Now()
	cfg := peerStartupConfig{}
	for i := 0; i < 64; i++ {
		cfg.retained = append(cfg.retained, peerCacheEntry{Address: cacheFixture(t, i+1), LastSuccess: now})
	}
	cfg.bootstrap = []string{cacheFixture(t, 100), cacheFixture(t, 100)}
	candidates, err := bootstrapCandidates(cfg, now)
	if err != nil || len(candidates) != 8 {
		t.Fatalf("candidate count=%d error=%v", len(candidates), err)
	}
	// Source 0-2 are released seeds, alternate source goes first.
	if candidates[3].Addrs[0].String() != "/ip4/8.8.8.8/tcp/10100" {
		t.Fatal("configured hint not selected")
	}
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	_, err = connectBootstrap(ctx, candidates, "", func(ctx context.Context, _ peer.AddrInfo) error { calls++; cancel(); return ctx.Err() }, func() int { return 0 }, bootstrapWait)
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("cancelled dial continued: %d %v", calls, err)
	}
}

type fixtureCacheConn struct {
	network.Conn
	info      peer.AddrInfo
	direction network.Direction
}

func (c fixtureCacheConn) RemotePeer() peer.ID           { return c.info.ID }
func (c fixtureCacheConn) RemoteMultiaddr() ma.Multiaddr { return c.info.Addrs[0] }
func (c fixtureCacheConn) Stat() network.ConnStats {
	return network.ConnStats{Stats: network.Stats{Direction: c.direction}}
}

type fixtureCacheNetwork struct {
	network.Network
	conns []network.Conn
}

func (n fixtureCacheNetwork) Conns() []network.Conn { return n.conns }

type fixtureCacheHost struct {
	host.Host
	net network.Network
}

func (h fixtureCacheHost) Network() network.Network { return h.net }
func TestConnectedCachePersistenceAndRestart(t *testing.T) {
	addr := cacheFixture(t, 1)
	a, err := ma.NewMultiaddr(addr)
	if err != nil {
		t.Fatal(err)
	}
	pi, err := peer.AddrInfoFromP2pAddr(a)
	if err != nil {
		t.Fatal(err)
	}
	path := cacheFixturePath(t)
	h := fixtureCacheHost{net: fixtureCacheNetwork{conns: []network.Conn{
		fixtureCacheConn{info: *pi, direction: network.DirOutbound},
	}}}
	p := &publicPeers{host: h}
	p.startPeerCache(context.Background(), peerStartupConfig{cacheFile: path})
	p.cacheStop()
	<-p.cacheDone
	records, err := loadPeerCache(path, time.Now())
	if err != nil || len(records) != 1 || records[0].Address != addr {
		t.Fatalf("%+v %v", records, err)
	}
	seeds, err := bootstrapCandidates(peerStartupConfig{retained: records}, time.Now())
	if err != nil || len(seeds) != 4 || seeds[3].ID != pi.ID {
		t.Fatalf("retained identity not reused: %v %v", seeds, err)
	}
}
