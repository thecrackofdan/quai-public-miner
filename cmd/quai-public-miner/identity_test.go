package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPersistentIdentity(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "peer.key")
	first, err := loadPeerIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := loadPeerIdentity(path)
	if err != nil || !first.Equals(second) {
		t.Fatalf("missing stable identity: %v", err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPeerIdentity(path); err == nil {
		t.Fatal("accepted a publicly readable identity")
	}
	if err := os.Symlink(path, filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPeerIdentity(filepath.Join(dir, "alias")); err == nil {
		t.Fatal("accepted a symlink as an identity")
	}
}
