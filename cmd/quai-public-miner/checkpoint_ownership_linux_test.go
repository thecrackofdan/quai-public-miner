//go:build linux

package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestCheckpointOwnershipRejectsRawStartup(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err := recordReviewRequired(dir); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, reviewRequiredFile)
	before, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	out := checkpointRawStartup(t, dir)
	if !strings.Contains(out, "checkpoint directory is already owned") {
		t.Fatalf("raw startup must reject a second directory owner before checking the marker: %s", out)
	}
	after, err := os.ReadFile(marker)
	if err != nil || string(before) != string(after) {
		t.Fatalf("contending startup touched the marker: %v", err)
	}
}

func checkpointRawStartup(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCheckpointRawFixture$")
	cmd.Env = append(os.Environ(), "QUAI_TEST_RAW_CHECKPOINT="+dir)
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("raw startup fixture process: %v: %s", err, raw)
	}
	return string(raw)
}

func TestCheckpointRawFixture(t *testing.T) {
	dir := os.Getenv("QUAI_TEST_RAW_CHECKPOINT")
	if dir == "" {
		return
	}
	// A deliberately invalid listener stops this production startup before
	// any network activity, even on an unlocked directory.
	flag.CommandLine = flag.NewFlagSet("quai-public-miner", flag.ContinueOnError)
	os.Args = []string{"quai-public-miner", "-checkpoint-dir", dir, "-auto-anchor", "-kawpow", "invalid"}
	fmt.Println("startup error:", run())
}

// Fixture owners run in a separate raw or supervised process. They use the
// production state lock and marker durability functions without native P2P.
func TestCheckpointOwnerFixture(t *testing.T) {
	path := os.Getenv("QUAI_TEST_CHECKPOINT_OWNER")
	if path == "" {
		return
	}
	dir, owned, err := ownCheckpointDirectory(path)
	if err != nil {
		fmt.Println("fixture ownership error:", err)
		return
	}
	defer dir.Close()
	if err := recordReviewRequired(owned); err != nil {
		t.Fatal(err)
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM)
	defer signal.Stop(signals)
	fmt.Println("checkpoint owner ready")
	<-signals
	if err := clearReviewRequired(owned); err != nil {
		t.Fatal(err)
	}
}

func startCheckpointOwner(t *testing.T, dir string) *exec.Cmd {
	t.Helper()
	child := exec.Command(os.Args[0], "-test.run=^TestCheckpointOwnerFixture$")
	child.Env = append(os.Environ(), "QUAI_TEST_CHECKPOINT_OWNER="+dir)
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	ready := make(chan bool, 1)
	go func() {
		scan := bufio.NewScanner(out)
		for scan.Scan() {
			if strings.Contains(scan.Text(), "checkpoint owner ready") {
				ready <- true
			}
		}
		ready <- false
	}()
	select {
	case ok := <-ready:
		if !ok {
			t.Fatal("owner exited without acquiring the checkpoint directory")
		}
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for the checkpoint directory owner")
	}
	return child
}

func TestCheckpointOwnershipRawProcessLifecycle(t *testing.T) {
	path, independent := launcherTemp(t), launcherTemp(t)
	checkpoint := []byte("fixture last checkpoint")
	if err := os.WriteFile(filepath.Join(path, "verified-window.json"), checkpoint, 0600); err != nil {
		t.Fatal(err)
	}
	first := startCheckpointOwner(t, path)
	other := startCheckpointOwner(t, independent)
	aliasParent := launcherTemp(t)
	parentLink := filepath.Join(aliasParent, "alias")
	if err := os.Symlink(filepath.Dir(path), parentLink); err != nil {
		t.Fatal(err)
	}
	if out := checkpointRawStartup(t, filepath.Join(parentLink, filepath.Base(path))); !strings.Contains(out, "already owned") {
		t.Fatalf("parent-directory alias bypassed the raw owner's inode lock: %s", out)
	}
	assertCheckpointFixtureUnchanged(t, path, checkpoint)
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := first.Wait(); err == nil {
		t.Fatal("expected abnormal termination")
	}
	if out := checkpointRawStartup(t, path); !strings.Contains(out, "previous run did not settle cleanly") {
		t.Fatalf("abnormal exit must release ownership and preserve restart refusal: %s", out)
	}
	assertCheckpointFixtureUnchanged(t, path, checkpoint)

	if err := other.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := other.Wait(); err != nil {
		t.Fatal(err)
	}
	if out := checkpointRawStartup(t, independent); !strings.Contains(out, "require") && !strings.Contains(out, "listener") {
		t.Fatalf("a clean owner should let raw startup acquire the directory and reach listener validation: %s", out)
	}
	if err := checkAutomaticRecovery(independent); err != nil {
		t.Fatalf("clean owner left automatic restart refused: %v", err)
	}
}

func assertCheckpointFixtureUnchanged(t *testing.T, path string, expected []byte) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(path, "verified-window.json"))
	if err != nil || !bytes.Equal(raw, expected) {
		t.Fatalf("checkpoint changed under contention: %v", err)
	}
	if err := checkAutomaticRecovery(path); err == nil {
		t.Fatal("the active or crashed owner's marker was removed")
	}
}

func launchCheckpointOwner(t *testing.T, path, mode string) (launcherPaths, error) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", launcherTemp(t))
	t.Setenv("XDG_CONFIG_HOME", launcherTemp(t))
	t.Setenv("QUAI_LAUNCHER_TEST_CHILD", "1")
	t.Setenv("QUAI_TEST_CHECKPOINT_OWNER", path)
	t.Setenv("QUAI_TEST_RAW_CHECKPOINT", path)
	p, err := launcherUserPaths()
	if err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateDir(p.state); err != nil {
		t.Fatal(err)
	}
	lock, err := launcherLock(p.state)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	return p, launchBackground(p, launcherConfig{}, []string{"-test.run=^" + mode + "$"}, lock)
}

func TestCheckpointOwnershipManagedAndRawProcesses(t *testing.T) {
	path := launcherTemp(t)
	checkpoint := []byte("fixture last checkpoint")
	if err := os.WriteFile(filepath.Join(path, "verified-window.json"), checkpoint, 0600); err != nil {
		t.Fatal(err)
	}
	first, err := launchCheckpointOwner(t, path, "TestCheckpointOwnerFixture")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := stopLauncher(first); err != nil {
			t.Error(err)
		}
	})
	waitLauncherText(t, filepath.Join(first.state, launcherLogName), "checkpoint owner ready")
	if out := checkpointRawStartup(t, path); !strings.Contains(out, "already owned") {
		t.Fatalf("raw contender entered the managed owner's directory: %s", out)
	}
	second, err := launchCheckpointOwner(t, path, "TestCheckpointRawFixture")
	if err != nil {
		t.Fatalf("contender did not complete managed handoff: %v", err)
	}
	// Handoff establishes process identity. The raw child must then refuse
	// state-directory ownership while the first managed child still holds it.
	waitLauncherText(t, filepath.Join(second.state, launcherLogName), "checkpoint directory is already owned")
	assertCheckpointFixtureUnchanged(t, path, checkpoint)
}

func TestCheckpointOwnershipPinsRenamedDirectory(t *testing.T) {
	parent := launcherTemp(t)
	path := filepath.Join(parent, "checkpoint")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	owner, pinned, err := ownCheckpointDirectory(path)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	moved := filepath.Join(parent, "moved")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := recordReviewRequired(pinned); err != nil {
		t.Fatal(err)
	}
	if checkAutomaticRecovery(moved) == nil || checkAutomaticRecovery(path) != nil {
		t.Fatal("checkpoint marker followed the replacement path instead of the locked inode")
	}
}

func TestCheckpointOwnershipResolvesParentAfterDirectoryAlias(t *testing.T) {
	top := launcherTemp(t)
	physical := filepath.Join(top, "physical")
	shortcut := filepath.Join(top, "shortcut")
	for _, dir := range []string{filepath.Join(physical, "child"), filepath.Join(physical, "checkpoint"), filepath.Join(shortcut, "checkpoint")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(shortcut, "link")
	if err := os.Symlink(filepath.Join(physical, "child"), link); err != nil {
		t.Fatal(err)
	}
	owner, _, err := ownCheckpointDirectory(filepath.Join(physical, "checkpoint"))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	// A lexical clean of this path would select shortcut/checkpoint.
	contender, _, err := ownCheckpointDirectory(link + "/../checkpoint")
	if contender != nil {
		contender.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "already owned") {
		t.Fatalf("ownership must follow kernel path resolution through a parent alias: %v", err)
	}
}
