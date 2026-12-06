// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/multiformats/go-multihash"
)

func cacheFixture(t *testing.T, n int) string {
	t.Helper()
	hash, err := multihash.Sum([]byte(fmt.Sprint("offline fixture ", n)), multihash.SHA2_256, -1)
	if err != nil {
		t.Fatal(err)
	}
	// These addresses are never dialed; only their syntax is tested.
	return fmt.Sprintf("/ip4/8.8.8.8/tcp/%d/p2p/%s", 10000+n, peer.ID(hash))
}

func cacheFixturePath(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "peers.json")
}

func TestPeerCacheRoundTrip(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	path := cacheFixturePath(t)
	a, b := cacheFixture(t, 1), cacheFixture(t, 2)
	records := []peerCacheEntry{
		{Address: a, LastSuccess: now.Add(-time.Hour)},
		{Address: a, LastSuccess: now},
		{Address: b, LastSuccess: now.Add(-peerCacheTTL)},
		{Address: cacheFixture(t, 3), LastSuccess: now.Add(time.Second)},
		{Address: "invalid", LastSuccess: now},
	}
	if err := savePeerCache(path, records, now); err != nil {
		t.Fatal(err)
	}
	got, err := loadPeerCache(path, now)
	if err != nil || len(got) != 1 || got[0].Address != a || !got[0].LastSuccess.Equal(now) {
		t.Fatalf("round trip: %+v, %v", got, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("cache mode: %v, %v", info, err)
	}
	if got, err := loadPeerCache(path, now.Add(peerCacheTTL)); err != nil || len(got) != 0 {
		t.Fatalf("expired on load: %+v, %v", got, err)
	}
	if err := savePeerCache(path, nil, now); err != nil {
		t.Fatal(err)
	}
	got, err = loadPeerCache(path, now)
	if err != nil || len(got) != 0 {
		t.Fatalf("replacement: %+v, %v", got, err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatalf("temporary file leak: %v, %v", entries, err)
	}
}

func TestPeerCacheBounds(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	path := cacheFixturePath(t)
	var records []peerCacheEntry
	for i := 0; i < peerCacheMaxEntries+10; i++ {
		records = append(records, peerCacheEntry{cacheFixture(t, i), now.Add(-time.Duration(i) * time.Second)})
	}
	if err := savePeerCache(path, records, now); err != nil {
		t.Fatal(err)
	}
	got, err := loadPeerCache(path, now)
	if err != nil || len(got) != peerCacheMaxEntries {
		t.Fatalf("bounded entries: %d, %v", len(got), err)
	}
	for i, entry := range got {
		if entry.Address != records[i].Address {
			t.Fatalf("unexpected order at %d: %s", i, entry.Address)
		}
	}
}

func TestPeerCacheInvalidFiles(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	path := cacheFixturePath(t)
	if got, err := loadPeerCache(path, now); len(got) != 0 || err != nil {
		t.Fatalf("missing file: %+v, %v", got, err)
	}
	for _, data := range []string{"{", "null", "[] {}", strings.Repeat(" ", peerCacheMaxBytes+1)} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := loadPeerCache(path, now); len(got) != 0 || err == nil {
			t.Fatalf("invalid file accepted: %+v, %v", got, err)
		}
	}
	link := path + ".link"
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if got, err := loadPeerCache(link, now); len(got) != 0 || err == nil {
		t.Fatalf("symlink accepted: %+v, %v", got, err)
	}
	if err := savePeerCache(link, nil, now); err == nil {
		t.Fatal("symlink replaced")
	}
	if _, err := os.Lstat(link); errors.Is(err, os.ErrNotExist) {
		t.Fatal("symlink removed")
	}
}

func TestPeerCacheAddressValidation(t *testing.T) {
	valid := cacheFixture(t, 1)
	for _, addr := range []string{
		strings.Replace(valid, "8.8.8.8", "127.0.0.1", 1),
		strings.Replace(valid, "8.8.8.8", "10.0.0.1", 1),
		strings.Replace(valid, "8.8.8.8", "192.0.2.1", 1),
		strings.Replace(valid, "10001", "0", 1),
		strings.Replace(valid, "/ip4/8.8.8.8", "/dns4/example.invalid", 1),
		strings.Split(valid, "/p2p/")[0],
		valid + "/p2p-circuit",
		valid + "/tcp/4002",
		"/ip4/8.8.8.8/tcp/4002/p2p/not-a-peer",
	} {
		if _, err := validatePeerCacheAddress(addr); err == nil {
			t.Errorf("accepted invalid address: %s", addr)
		}
	}
	if got, err := validatePeerCacheAddress(valid); err != nil || got != valid {
		t.Fatalf("valid fixture: %s, %v", got, err)
	}
}

func TestPeerCacheAtomicReplacement(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	path := cacheFixturePath(t)
	a := []peerCacheEntry{{cacheFixture(t, 1), now}}
	b := []peerCacheEntry{{cacheFixture(t, 2), now}}
	if err := savePeerCache(path, a, now); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			got, err := loadPeerCache(path, now)
			if err != nil || len(got) != 1 || (got[0].Address != a[0].Address && got[0].Address != b[0].Address) {
				t.Errorf("partial or invalid snapshot: %+v, %v", got, err)
				return
			}
		}
	}()
	for i := 0; i < 20; i++ {
		records := a
		if i%2 == 0 {
			records = b
		}
		if err := savePeerCache(path, records, now); err != nil {
			t.Error(err)
			break
		}
	}
	wg.Wait()
}
