// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxConfiguredBootstrapPeers = 8

type bootstrapPeerFlags []string

func (b *bootstrapPeerFlags) String() string {
	return strings.Join(*b, ", ")
}

func (b *bootstrapPeerFlags) Set(text string) error {
	addr, err := validatePeerCacheAddress(text)
	if err != nil {
		return fmt.Errorf("invalid bootstrap multiaddress: %w", err)
	}
	for _, existing := range *b {
		if existing == addr {
			return nil
		}
	}
	if len(*b) >= maxConfiguredBootstrapPeers {
		return fmt.Errorf("at most %d distinct bootstrap addresses are supported", maxConfiguredBootstrapPeers)
	}
	*b = append(*b, addr)
	return nil
}

type peerConfigFlags struct {
	cacheFile string
	bootstrap bootstrapPeerFlags
}

// The existing released Colosseum seeds remain in the connection path.
type peerStartupConfig struct {
	cacheFile    string
	bootstrap    []string
	retained     []peerCacheEntry
	cacheWarning error
}

func registerPeerConfigFlags(fs *flag.FlagSet) *peerConfigFlags {
	f := new(peerConfigFlags)
	fs.StringVar(&f.cacheFile, "peer-cache-file", "", "optional private persistent public peer cache file")
	fs.Var(&f.bootstrap, "bootstrap-peer", "optional public IP/TCP/peer-ID multiaddress (repeatable; untrusted discovery hint)")
	return f
}

// Resolve existing directories including ancestor symlinks before comparing
// paths. A cache must never reside inside the verification output trees.
func resolvedDirectory(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(absolute)
}

func pathWithin(root, path string) (bool, error) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false, err
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)), nil
}

func validatePeerCachePath(path, checkpoint, proposal, identity string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if err := checkNonRecoveryOutput(path); err != nil {
		return "", err
	}
	// Validate the original path first: do not silently accept symlinks,
	// directories, non-private parents or unsafe existing file modes.
	info, err := peerCacheFileInfo(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	parent, err := resolvedDirectory(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	path = filepath.Join(parent, filepath.Base(path))
	for _, dir := range []string{checkpoint, proposal} {
		if dir == "" {
			continue
		}
		root, err := resolvedDirectory(dir)
		if err != nil {
			return "", fmt.Errorf("resolve verification directory: %w", err)
		}
		inside, err := pathWithin(root, path)
		if err != nil {
			return "", err
		}
		if inside {
			return "", errors.New("peer cache must be outside checkpoint and anchor proposal directories")
		}
	}
	if identity != "" {
		dir, err := resolvedDirectory(filepath.Dir(identity))
		if err != nil {
			return "", fmt.Errorf("resolve identity directory: %w", err)
		}
		if path == filepath.Join(dir, filepath.Base(identity)) {
			return "", errors.New("peer cache must not be the identity file")
		}
		identityInfo, err := os.Stat(identity)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if info != nil && identityInfo != nil && os.SameFile(info, identityInfo) {
			return "", errors.New("peer cache must not alias the identity file")
		}
	}
	return path, nil
}

// prepare is shared by both CLI startup modes. Invalid configuration fails
// before networking; unreadable/corrupt cache content is merely a warning.
// Missing and expired cache records are expected and are not errors.
func (f *peerConfigFlags) prepare(checkpoint, proposal, identity string, now time.Time) (peerStartupConfig, error) {
	cfg := peerStartupConfig{bootstrap: append([]string(nil), f.bootstrap...)}
	if f.cacheFile == "" {
		return cfg, nil
	}
	path, err := validatePeerCachePath(f.cacheFile, checkpoint, proposal, identity)
	if err != nil {
		return peerStartupConfig{}, fmt.Errorf("invalid peer cache configuration: %w", err)
	}
	cfg.cacheFile = path
	cfg.retained, cfg.cacheWarning = loadPeerCache(path, now)
	return cfg, nil
}
