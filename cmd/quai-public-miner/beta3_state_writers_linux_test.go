//go:build linux

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBeta3StateWriterProcess(t *testing.T) {
	dir := os.Getenv("QUAI_TEST_WRITER_DIRECTORY")
	if dir == "" {
		return
	}
	now := time.Now()
	for _, name := range []string{checkpointFile, reviewRequiredFile, proposalFile} {
		path := filepath.Join(dir, name)
		flags := peerConfigFlags{cacheFile: path}
		_, err := flags.prepare("", "", "", now)
		if err == nil || !strings.Contains(err.Error(), "reserved for recovery state") {
			t.Fatalf("peer-cache flags accepted %s: %v", name, err)
		}
		err = savePeerCache(path, nil, now)
		if err == nil || !strings.Contains(err.Error(), "reserved for recovery state") {
			t.Fatalf("cache persistence accepted %s: %v", name, err)
		}
		if _, err := loadPeerIdentity(path); err == nil || !strings.Contains(err.Error(), "reserved for recovery state") {
			t.Fatalf("identity persistence accepted %s: %v", name, err)
		}
	}
	cache := filepath.Join(dir, "ordinary.cache")
	if err := savePeerCache(cache, nil, now); err == nil || !strings.Contains(err.Error(), "already owned") {
		t.Fatalf("cache writer entered an owned directory: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := discoverAnchor(ctx, dir); err == nil || !strings.Contains(err.Error(), "already owned") {
		t.Fatalf("discovery entered an owned directory: %v", err)
	}
	independent := filepath.Join(launcherTemp(t), "ordinary.cache")
	if err := savePeerCache(independent, []peerCacheEntry{{Address: cacheFixture(t, 1), LastSuccess: now}}, now); err != nil {
		t.Fatalf("independent cache write: %v", err)
	}
	entries, err := loadPeerCache(independent, now)
	if err != nil || len(entries) != 1 {
		t.Fatalf("independent cache read: %v, entries %d", err, len(entries))
	}
}

func TestBeta3StateWritersRespectCheckpointOwner(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	dir := launcherTemp(t)
	owner, pinned, err := ownCheckpointDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	parent := launcherTemp(t)
	alias := filepath.Join(parent, "alias")
	if err := os.Symlink(filepath.Dir(dir), alias); err != nil {
		t.Fatal(err)
	}
	contenderDir := filepath.Join(alias, filepath.Base(dir))
	run := func() {
		t.Helper()
		child := exec.Command(os.Args[0], "-test.run=^TestBeta3StateWriterProcess$")
		child.Env = append(os.Environ(), "QUAI_TEST_WRITER_DIRECTORY="+contenderDir)
		if output, err := child.CombinedOutput(); err != nil {
			t.Fatalf("state writer contender: %v\n%s", err, output)
		}
	}
	run() // An empty owned directory is also protected from proposal ingress.
	entries, err := os.ReadDir(pinned)
	if err != nil || len(entries) != 0 {
		t.Fatalf("an unrelated operation populated the owned directory: %v", err)
	}
	if err := recordReviewRequired(pinned); err != nil {
		t.Fatal(err)
	}
	if err := saveFrontierCheckpoint(pinned, window.Head().Hash(), beta3Knot, window.Headers(), f); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, checkpointFile))
	if err != nil {
		t.Fatal(err)
	}
	run()
	after, err := os.ReadFile(filepath.Join(dir, checkpointFile))
	if err != nil || !bytes.Equal(before, after) || checkAutomaticRecovery(pinned) == nil {
		t.Fatalf("owner checkpoint or marker changed: %v", err)
	}
}

func TestBeta3ManagedHandoffRefusesEarlySupervisorExit(t *testing.T) {
	state, checkpoint := launcherTemp(t), launcherTemp(t)
	lock, err := launcherLock(state)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	releaseRead, releaseWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer releaseRead.Close()
	defer releaseWrite.Close()
	entryRead, entryWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer entryRead.Close()
	defer entryWrite.Close()
	if err := entryRead.SetReadDeadline(time.Now().Add(launcherHandoffTimeout)); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	child := exec.Command(os.Args[0], "-test.run=^TestCheckpointOwnerFixture$")
	child.Env = append(os.Environ(), launcherHandoffEnv+"=1", "QUAI_TEST_CHECKPOINT_OWNER="+checkpoint)
	child.ExtraFiles = []*os.File{lock, releaseRead, entryWrite}
	child.Stdout, child.Stderr = &output, &output
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	releaseRead.Close()
	entryWrite.Close()
	var signal [1]byte
	if _, err := io.ReadFull(entryRead, signal[:]); err != nil || signal[0] != 1 {
		t.Fatalf("child did not announce entry: %v", err)
	}
	releaseWrite.Close()
	if err := child.Wait(); err == nil || !strings.Contains(output.String(), "managed start handoff: EOF") {
		t.Fatalf("child did not refuse the incomplete launch: %v %s", err, &output)
	}
	entries, err := os.ReadDir(checkpoint)
	if err != nil || len(entries) != 0 {
		t.Fatalf("child touched recovery state before release: %v, %v", entries, err)
	}
}
