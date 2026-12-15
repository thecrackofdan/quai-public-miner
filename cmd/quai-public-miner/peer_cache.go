// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"syscall"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"
)

const (
	peerCacheMaxEntries = 64
	peerCacheMaxBytes   = 32 * 1024
	peerCacheMaxAddress = 256
	peerCacheTTL        = 7 * 24 * time.Hour
)

// peerCacheEntry is an untrusted address hint, never frontier evidence.
// Callers must supply the timestamp of a previously successful connection.
type peerCacheEntry struct {
	Address     string    `json:"address"`
	LastSuccess time.Time `json:"last_success"`
}

// Only literal public IP/TCP peer endpoints are retained. DNS resolution,
// relays and actual connections are deliberately outside this storage layer.
func validatePeerCacheAddress(text string) (string, error) {
	if len(text) == 0 || len(text) > peerCacheMaxAddress {
		return "", errors.New("invalid peer cache address length")
	}
	addr, err := ma.NewMultiaddr(text)
	if err != nil {
		return "", err
	}
	protocols := addr.Protocols()
	if len(protocols) != 3 ||
		(protocols[0].Code != ma.P_IP4 && protocols[0].Code != ma.P_IP6) ||
		protocols[1].Code != ma.P_TCP || protocols[2].Code != ma.P_P2P {
		return "", errors.New("peer cache requires literal IP/TCP/peer ID")
	}
	ip, err := manet.ToIP(addr)
	if err != nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || !manet.IsPublicAddr(addr) ||
		(protocols[0].Code == ma.P_IP6 && ip.To4() != nil) {
		return "", errors.New("peer cache requires a public IP")
	}
	port, err := addr.ValueForProtocol(ma.P_TCP)
	if err != nil {
		return "", err
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return "", errors.New("peer cache requires a nonzero TCP port")
	}
	info, err := peer.AddrInfoFromP2pAddr(addr)
	if err != nil || info.ID == "" || len(info.Addrs) != 1 {
		return "", errors.New("invalid peer cache peer ID")
	}
	return addr.String(), nil
}

// Keep only the newest valid distinct endpoints. The intermediate collection
// is bounded even when a caller supplies a large slice.
func normalizePeerCache(entries []peerCacheEntry, now time.Time) []peerCacheEntry {
	out := make([]peerCacheEntry, 0, peerCacheMaxEntries)
	newer := func(a, b peerCacheEntry) bool {
		if a.LastSuccess.Equal(b.LastSuccess) {
			return a.Address < b.Address
		}
		return a.LastSuccess.After(b.LastSuccess)
	}
	for _, entry := range entries {
		if entry.LastSuccess.IsZero() || entry.LastSuccess.After(now) || !entry.LastSuccess.After(now.Add(-peerCacheTTL)) {
			continue
		}
		addr, err := validatePeerCacheAddress(entry.Address)
		if err != nil {
			continue
		}
		entry.Address = addr
		entry.LastSuccess = entry.LastSuccess.UTC()
		found := false
		for i := range out {
			if out[i].Address == addr {
				if newer(entry, out[i]) {
					out[i] = entry
				}
				found = true
				break
			}
		}
		if !found {
			if len(out) < peerCacheMaxEntries {
				out = append(out, entry)
			} else if newer(entry, out[len(out)-1]) {
				out[len(out)-1] = entry
			} else {
				continue
			}
		}
		sort.Slice(out, func(i, j int) bool { return newer(out[i], out[j]) })
	}
	return out
}

func peerCacheFileInfo(path string) (os.FileInfo, error) {
	parent, err := os.Lstat(filepath.Dir(path))
	if err != nil || !parent.IsDir() || parent.Mode().Perm()&0077 != 0 {
		return nil, errors.New("peer cache parent must exist and be private")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return nil, errors.New("peer cache must be a regular mode-0600 file")
	}
	return info, nil
}

// A missing cache is normal. Invalid files return no hints and an error;
// callers can diagnose and ignore that error without trusting partial data.
func loadPeerCache(path string, now time.Time) ([]peerCacheEntry, error) {
	info, err := peerCacheFileInfo(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Size() > peerCacheMaxBytes {
		return nil, errors.New("peer cache exceeds byte limit")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || opened.Mode().Perm() != 0600 {
		return nil, errors.New("peer cache is not a regular mode-0600 file")
	}
	data, err := io.ReadAll(io.LimitReader(f, peerCacheMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > peerCacheMaxBytes {
		return nil, errors.New("peer cache exceeds byte limit")
	}
	var entries []peerCacheEntry
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&entries); err != nil {
		return nil, fmt.Errorf("decode peer cache: %w", err)
	}
	if entries == nil {
		return nil, errors.New("peer cache requires an array")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, errors.New("unexpected trailing peer cache data")
	}
	return normalizePeerCache(entries, now), nil
}

// Atomically replace the cache in its private directory. This is a snapshot
// API, not a multi-writer merge; concurrent saves are last-writer-wins.
func savePeerCache(path string, entries []peerCacheEntry, now time.Time) error {
	if err := checkNonRecoveryOutput(path); err != nil {
		return err
	}
	owner, dir, err := ownCheckpointDirectory(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer owner.Close()
	path = filepath.Join(dir, filepath.Base(path))
	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if info != nil && (!info.Mode().IsRegular() || info.Mode().Perm() != 0600) {
		return errors.New("peer cache must be a regular mode-0600 file")
	}
	data, err := json.Marshal(normalizePeerCache(entries, now))
	if err != nil {
		return err
	}
	if len(data) > peerCacheMaxBytes {
		return errors.New("peer cache exceeds byte limit")
	}
	f, err := os.CreateTemp(dir, ".peer-cache-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}
