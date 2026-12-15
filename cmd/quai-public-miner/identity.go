// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"

	"github.com/libp2p/go-libp2p/core/crypto"
)

func loadPeerIdentity(path string) (crypto.PrivKey, error) {
	if err := checkNonRecoveryOutput(path); err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	parent, err := os.Lstat(dir)
	if err != nil || !parent.IsDir() || parent.Mode().Perm()&0077 != 0 {
		return nil, errors.New("identity parent directory must exist and be private")
	}
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 4096 {
			return nil, errors.New("identity must be a regular mode-0600 key file")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return crypto.UnmarshalPrivateKey(data)
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}

	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		return nil, err
	}
	data, err := crypto.MarshalPrivateKey(key)
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, ".peer-key-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return nil, errors.Join(err, closeErr)
	}
	// Link atomically without replacing a key created by another miner.
	if err := os.Link(f.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return loadPeerIdentity(path)
		}
		return nil, err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	err = directory.Sync()
	return key, errors.Join(err, directory.Close())
}
