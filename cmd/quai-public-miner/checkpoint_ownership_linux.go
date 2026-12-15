//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// Lock the directory inode itself. An interchangeable lock file would let two
// processes lock different inodes while writing the same recovery state.
func ownCheckpointDirectory(path string) (*os.File, string, error) {
	name := strings.TrimRight(path, "/")
	if name == "" && strings.HasPrefix(path, "/") {
		name = "/"
	}
	fd, err := unix.Open(name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, "", fmt.Errorf("open private checkpoint directory: %w", err)
	}
	dir := os.NewFile(uintptr(fd), path)
	info, err := dir.Stat()
	if err != nil || info.Mode().Perm()&0077 != 0 {
		dir.Close()
		return nil, "", errors.New("checkpoint directory must exist and be private")
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		dir.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, "", errors.New("checkpoint directory is already owned")
		}
		return nil, "", fmt.Errorf("lock checkpoint directory: %w", err)
	}
	// Keep all marker and checkpoint operations attached to this directory
	// even if an ancestor is renamed or the configured pathname is replaced.
	ownedPath := fmt.Sprintf("/proc/self/fd/%d", fd)
	resolved, err := os.Stat(ownedPath)
	if err != nil || !os.SameFile(info, resolved) {
		dir.Close()
		return nil, "", errors.New("cannot address the locked checkpoint directory through procfs")
	}
	return dir, ownedPath, nil
}
