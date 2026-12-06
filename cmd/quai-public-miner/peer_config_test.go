// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func parsePeerConfig(t *testing.T, args ...string) (*peerConfigFlags, error) {
	t.Helper()
	fs := flag.NewFlagSet("offline", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	f := registerPeerConfigFlags(fs)
	return f, fs.Parse(args)
}

func TestPeerConfigDefaults(t *testing.T) {
	f, err := parsePeerConfig(t)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := f.prepare("", "", "", time.Now())
	if err != nil || cfg.cacheFile != "" || len(cfg.bootstrap) != 0 || len(cfg.retained) != 0 || cfg.cacheWarning != nil {
		t.Fatalf("default configuration: %+v, %v", cfg, err)
	}
}

func TestPeerConfigBootstrap(t *testing.T) {
	a, b := cacheFixture(t, 1), cacheFixture(t, 2)
	f, err := parsePeerConfig(t, "-bootstrap-peer", a, "-bootstrap-peer", b, "-bootstrap-peer", a)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := f.prepare("", "", "", time.Now())
	if err != nil || len(cfg.bootstrap) != 2 || cfg.bootstrap[0] != a || cfg.bootstrap[1] != b {
		t.Fatalf("bootstrap config: %+v, %v", cfg, err)
	}
	for _, bad := range []string{"", "garbage", strings.Replace(a, "8.8.8.8", "127.0.0.1", 1), a + "/p2p-circuit", strings.Replace(a, "/ip4/8.8.8.8", "/dns4/example.invalid", 1)} {
		if _, err := parsePeerConfig(t, "-bootstrap-peer", bad); err == nil {
			t.Errorf("accepted bootstrap %q", bad)
		}
	}
	var args []string
	for i := 0; i <= maxConfiguredBootstrapPeers; i++ {
		args = append(args, "-bootstrap-peer", cacheFixture(t, i))
	}
	if _, err := parsePeerConfig(t, args...); err == nil {
		t.Error("accepted too many bootstrap addresses")
	}
}

func TestPeerConfigCacheRead(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	path := cacheFixturePath(t)
	f, err := parsePeerConfig(t, "-peer-cache-file", path)
	if err != nil {
		t.Fatal(err)
	}
	check := func(at time.Time, want int, warning bool) {
		t.Helper()
		cfg, err := f.prepare("", "", "", at)
		if err != nil || cfg.cacheFile != path || len(cfg.retained) != want || (cfg.cacheWarning != nil) != warning {
			t.Fatalf("cache config: %+v, %v", cfg, err)
		}
	}
	check(now, 0, false)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("configuration created cache: %v", err)
	}
	if err := savePeerCache(path, []peerCacheEntry{{cacheFixture(t, 1), now}}, now); err != nil {
		t.Fatal(err)
	}
	check(now, 1, false)
	check(now.Add(peerCacheTTL), 0, false)
	for _, bad := range []string{"{", strings.Repeat(" ", peerCacheMaxBytes+1)} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		check(now, 0, true)
		data, err := os.ReadFile(path)
		if err != nil || string(data) != bad {
			t.Fatal("configuration modified invalid cache")
		}
	}
}

func TestPeerConfigPathIsolation(t *testing.T) {
	path := cacheFixturePath(t)
	parent := filepath.Dir(path)
	nested := filepath.Join(parent, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(filepath.Dir(parent), "alias")
	if err := os.Symlink(parent, link); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		cache, checkpoint, proposal, identity string
	}{
		{path, parent, "", ""},
		{filepath.Join(nested, "peers.json"), "", parent, ""},
		{path, link, "", ""},
		{path, "", "", path},
		{path, "", "", filepath.Join(link, "peers.json")},
		{filepath.Join(parent, "missing", "peers.json"), "", "", ""},
		{nested, "", "", ""},
		{filepath.Join(link, "peers.json"), "", "", ""},
	} {
		f, err := parsePeerConfig(t, "-peer-cache-file", tc.cache)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.prepare(tc.checkpoint, tc.proposal, tc.identity, time.Now()); err == nil {
			t.Errorf("accepted unsafe cache configuration: %+v", tc)
		}
	}
	f, err := parsePeerConfig(t, "-peer-cache-file", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.prepare(nested, "", filepath.Join(parent, "identity.key"), time.Now()); err != nil {
		t.Fatalf("separate cache rejected: %v", err)
	}
}
