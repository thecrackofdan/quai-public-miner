// SPDX-License-Identifier: GPL-3.0-only
//go:build linux

package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func launcherTemp(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLauncherDefaultsAndManualArguments(t *testing.T) {
	p := launcherPaths{config: filepath.Join(launcherTemp(t), "config.json"), state: launcherTemp(t)}
	c, err := loadLauncherConfig(p, true)
	if err != nil {
		t.Fatal(err)
	}
	if c.SHA != "127.0.0.1:3333" || c.Scrypt != "127.0.0.1:3334" || c.Kawpow != "127.0.0.1:3335" || c.API != "127.0.0.1:3336" || c.Dashboard != "127.0.0.1:8090" {
		t.Fatalf("bad defaults: %+v", c)
	}
	args := strings.Join(c.minerArgs("", 0), " ")
	if !strings.Contains(args, "-auto-anchor") || !strings.Contains(args, "-sustained-publication") || strings.Contains(args, "-payout") {
		t.Fatalf("bad flags: %s", args)
	}
	manual := strings.Join(c.minerArgs("0xmanual", 99), " ")
	if strings.Contains(manual, "-auto-anchor") || !strings.Contains(manual, "-prime-knot-zone-height 99") {
		t.Fatalf("bad manual flags: %s", manual)
	}
	c.API = "192.168.1.1:3336"
	if c.validate() == nil {
		t.Fatal("remote management listener accepted")
	}
	c.API = "127.0.0.1:3333"
	if c.validate() == nil {
		t.Fatal("duplicate ports accepted")
	}
}

func TestLauncherPrivateDirectoryAndLock(t *testing.T) {
	d := t.TempDir()
	if err := os.Chmod(d, 0755); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateDir(d); err == nil {
		t.Fatal("public directory accepted")
	}
	if err := os.Chmod(d, 0700); err != nil {
		t.Fatal(err)
	}
	first, err := launcherLock(d)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := launcherLock(d); !errors.Is(err, errLauncherBusy) {
		if second != nil {
			second.Close()
		}
		t.Fatalf("expected busy: %v", err)
	}
	first.Close()
	second, err := launcherLock(d)
	if err != nil {
		t.Fatal(err)
	}
	second.Close()
}

func TestLauncherRotateBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "miner.log")
	w, err := openLauncherLog(path, 8, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{"abcdefgh", "ijklmnop", "qrstuvwx", "yz"} {
		if n, err := w.Write([]byte(data)); err != nil || n != len(data) {
			t.Fatalf("write: %d %v", n, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	for name, expected := range map[string]string{path: "yz", path + ".1": "qrstuvwx", path + ".2": "ijklmnop"} {
		raw, err := os.ReadFile(name)
		if err != nil || !bytes.Equal(raw, []byte(expected)) {
			t.Fatalf("%s: %q %v", name, raw, err)
		}
	}
	if _, err := os.Stat(path + ".3"); !os.IsNotExist(err) {
		t.Fatal("retention exceeded")
	}
}

func TestLauncherStaleIdentityCannotSignal(t *testing.T) {
	m, err := readProcessIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	m.StartTicks++
	if fd, err := validatedPIDFD(m); err == nil {
		t.Fatalf("stale identity accepted: %d", fd)
	}
}

// TestMain only dispatches the explicitly marked synthetic background supervisor.
// It never starts a real miner or accesses the operator's runtime configuration.
func TestMain(m *testing.M) {
	if err := awaitManagedStart(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if os.Getenv("QUAI_LAUNCHER_TEST_CHILD") == "1" && len(os.Args) > 1 && os.Args[1] == "__managed-run" {
		_, err := dispatchLauncher(os.Args[1:])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestLauncherFixtureProcess(t *testing.T) {
	if os.Getenv("QUAI_LAUNCHER_TEST_CHILD") != "1" {
		return
	}
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM)
	defer signal.Stop(ch)
	fmt.Println("fixture ready")
	<-ch
	fmt.Println("fixture final accounting")
}
func TestLauncherFixtureViewer(t *testing.T) {
	if os.Getenv("QUAI_LAUNCHER_TEST_VIEWER") != "1" {
		return
	}
	p, err := launcherUserPaths()
	if err != nil {
		t.Fatal(err)
	}
	if err := launcherLogs(p, []string{"--follow"}); err != nil {
		t.Fatal(err)
	}
}

func waitLauncherText(t *testing.T, path, text string) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		raw, _ := os.ReadFile(path)
		if strings.Contains(string(raw), text) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q in synthetic log", text)
}

func TestLauncherBackgroundLifecycle(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", launcherTemp(t))
	t.Setenv("XDG_CONFIG_HOME", launcherTemp(t))
	t.Setenv("QUAI_LAUNCHER_TEST_CHILD", "1")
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
	if err := launchBackground(p, launcherConfig{}, []string{"-test.run=^TestLauncherFixtureProcess$"}, lock); err != nil {
		lock.Close()
		t.Fatal(err)
	}
	lock.Close()
	t.Cleanup(func() {
		if err := stopLauncher(p); err != nil {
			t.Error(err)
		}
	})
	path := filepath.Join(p.state, launcherLogName)
	waitLauncherText(t, path, "fixture ready")
	m, fd, err := launcherRunning(p)
	if err != nil || fd < 0 {
		t.Fatalf("running: %+v %d %v", m, fd, err)
	}
	unix.Close(fd)
	if again, err := launcherLock(p.state); !errors.Is(err, errLauncherBusy) {
		if again != nil {
			again.Close()
		}
		t.Fatalf("duplicate worker launch not fenced: %v", err)
	}

	// Invalid metadata must not send SIGTERM even to a valid but now stale PID.
	stale := m
	stale.StartTicks++
	if err := writePrivateJSON(filepath.Join(p.state, launcherMetaName), stale); err != nil {
		t.Fatal(err)
	}
	if err := stopLauncher(p); err == nil {
		t.Fatal("stale metadata accepted")
	}
	if err := writePrivateJSON(filepath.Join(p.state, launcherMetaName), m); err != nil {
		t.Fatal(err)
	}

	// Follow the synthetic log with a separate local process, close the viewer,
	// and verify the miner still owns the same lock and identity.
	viewer := exec.Command(os.Args[0], "-test.run=^TestLauncherFixtureViewer$")
	viewer.Env = append(os.Environ(), "QUAI_LAUNCHER_TEST_VIEWER=1")
	out, err := viewer.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	viewer.Stderr = os.Stderr
	if err := viewer.Start(); err != nil {
		t.Fatal(err)
	}
	viewerReady := make(chan bool, 1)
	go func() {
		scanner := bufio.NewScanner(out)
		for scanner.Scan() {
			if strings.Contains(scanner.Text(), "fixture ready") {
				select {
				case viewerReady <- true:
				default:
				}
			}
		}
	}()
	select {
	case <-viewerReady:
	case <-time.After(8 * time.Second):
		viewer.Process.Kill()
		viewer.Wait()
		t.Fatal("viewer did not follow fixture log")
	}
	if err := viewer.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := viewer.Wait(); err != nil {
		t.Fatalf("viewer exit: %v", err)
	}
	after, fd, err := launcherRunning(p)
	if err != nil || fd < 0 || after != m {
		t.Fatalf("viewer changed process: %+v %v", after, err)
	}
	unix.Close(fd)
	if err := stopLauncher(p); err != nil {
		t.Fatal(err)
	}
	waitLauncherText(t, path, "fixture final accounting")
	if _, fd, err := launcherRunning(p); err != nil || fd >= 0 {
		t.Fatalf("still running: %d %v", fd, err)
	}
	if _, err := os.Stat(filepath.Join(p.state, launcherMetaName)); !os.IsNotExist(err) {
		t.Fatalf("metadata not cleaned: %v", err)
	}
}

func TestLauncherPortConflict(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		if os.Getenv("QUAI_LAUNCHER_REQUIRE_TCP") == "1" {
			t.Fatal(err)
		}
		t.Skipf("ephemeral TCP unavailable: %v", err)
	}
	defer l.Close()
	if err := preflightLauncher(launcherConfig{SHA: l.Addr().String()}); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("port conflict not clear: %v", err)
	}
	// The conflicting listener was not terminated or closed.
	if c, err := net.DialTimeout("tcp", l.Addr().String(), time.Second); err != nil {
		t.Fatal(err)
	} else {
		c.Close()
	}
}
