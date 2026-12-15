// SPDX-License-Identifier: GPL-3.0-only
//go:build linux

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	launcherName           = "quai-public-miner"
	launcherLockName       = "miner.lock"
	launcherMetaName       = "process.json"
	launcherLogName        = "miner.log"
	launcherTokenEnv       = "QUAI_PUBLIC_MINER_PROCESS_TOKEN"
	launcherHandoffEnv     = "QUAI_PUBLIC_MINER_START_HANDOFF"
	launcherHandoffTimeout = 10 * time.Second
	launcherLogLimit       = 16 << 20
	launcherLogBackups     = 3
	launcherMetadataLimit  = 64 << 10
)

var errLauncherBusy = errors.New("another managed miner is starting or running; use status or stop")

type launcherPaths struct{ config, state string }

func launcherUserPaths() (launcherPaths, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return launcherPaths{}, errors.New("cannot determine absolute home directory")
	}
	base := func(key, fallback string) string {
		if path := os.Getenv(key); filepath.IsAbs(path) {
			return path
		}
		return filepath.Join(home, fallback)
	}
	return launcherPaths{
		config: filepath.Join(base("XDG_CONFIG_HOME", ".config"), launcherName, "config.json"),
		state:  filepath.Join(base("XDG_STATE_HOME", ".local/state"), launcherName, "managed"),
	}, nil
}

func ensurePrivateDir(path string) error {
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 || !ok || stat.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("directory %q must be owned by the current user, private and not a symlink", path)
	}
	return nil
}

// Validate the opened file, not merely a path checked before open.
func openPrivateFile(path string, flags int) (*os.File, error) {
	fd, err := unix.Open(path, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || !ok || stat.Uid != uint32(os.Getuid()) || stat.Nlink != 1 {
		f.Close()
		return nil, fmt.Errorf("file %q must be a private, user-owned regular file with one link", path)
	}
	return f, nil
}

func readPrivateJSON(path string, out any) error {
	f, err := openPrivateFile(path, unix.O_RDONLY)
	if err != nil {
		return err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, launcherMetadataLimit+1))
	if err != nil {
		return err
	}
	if len(raw) > launcherMetadataLimit {
		return errors.New("private JSON exceeds size limit")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("unexpected trailing JSON")
	}
	return nil
}

func writePrivateJSON(path string, data any) error {
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".metadata-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.Write(append(raw, '\n')); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	parent, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}

type launcherConfig struct {
	SHA            string   `json:"sha"`
	Scrypt         string   `json:"scrypt"`
	Kawpow         string   `json:"kawpow"`
	API            string   `json:"stratum_api"`
	Dashboard      string   `json:"dashboard"`
	Identity       string   `json:"identity_file"`
	PeerCache      string   `json:"peer_cache_file"`
	Checkpoint     string   `json:"checkpoint_dir"`
	BootstrapPeers []string `json:"bootstrap_peers"`
	Publication    bool     `json:"publish"`
}

func loadLauncherConfig(p launcherPaths, create bool) (launcherConfig, error) {
	c := launcherConfig{
		SHA: "127.0.0.1:3333", Scrypt: "127.0.0.1:3334", Kawpow: "127.0.0.1:3335",
		API: "127.0.0.1:3336", Dashboard: "127.0.0.1:8090",
		Identity: filepath.Join(p.state, "peer.key"), PeerCache: filepath.Join(p.state, "peers.json"),
		Checkpoint: filepath.Join(p.state, "checkpoint"), Publication: true,
	}
	if create {
		if err := ensurePrivateDir(filepath.Dir(p.config)); err != nil {
			return c, err
		}
	} else if _, err := os.Lstat(p.config); err == nil {
		if err := ensurePrivateDir(filepath.Dir(p.config)); err != nil {
			return c, err
		}
	}
	err := readPrivateJSON(p.config, &c)
	if errors.Is(err, os.ErrNotExist) && create {
		// Caller owns the launcher lock; write the default once.
		err = writePrivateJSON(p.config, c)
	}
	if errors.Is(err, os.ErrNotExist) && !create {
		err = nil
	}
	if err != nil {
		return c, fmt.Errorf("load %s: %w", p.config, err)
	}
	return c, c.validate()
}

func (c launcherConfig) endpoints() []string {
	return []string{c.SHA, c.Scrypt, c.Kawpow, c.API, c.Dashboard}
}

func (c launcherConfig) validate() error {
	if c.SHA == "" && c.Scrypt == "" && c.Kawpow == "" {
		return errors.New("configure at least one Stratum listener")
	}
	seen := map[string]bool{}
	for i, addr := range c.endpoints() {
		if addr == "" {
			continue
		}
		host, port, err := net.SplitHostPort(addr)
		ip := net.ParseIP(host)
		n, e := strconv.ParseUint(port, 10, 16)
		if err != nil || e != nil || n == 0 || ip == nil || !(ip.IsLoopback() || (i < 3 && ip.IsPrivate())) {
			return fmt.Errorf("invalid listener %q: explicit loopback IP (or private mining interface) and nonzero port required", addr)
		}
		key := net.JoinHostPort(ip.String(), strconv.FormatUint(n, 10))
		if seen[key] {
			return fmt.Errorf("duplicate listener %q", addr)
		}
		seen[key] = true
	}
	for _, path := range []string{c.Identity, c.PeerCache, c.Checkpoint} {
		if !filepath.IsAbs(path) {
			return errors.New("persistent paths must be absolute")
		}
	}
	for _, addr := range c.BootstrapPeers {
		if _, err := validatePeerCacheAddress(addr); err != nil {
			return fmt.Errorf("invalid bootstrap peer: %w", err)
		}
	}
	if len(c.BootstrapPeers) > maxConfiguredBootstrapPeers {
		return errors.New("too many bootstrap peers")
	}
	return nil
}

func (c launcherConfig) minerArgs(hash string, height uint64) []string {
	args := []string{"-sha", c.SHA, "-scrypt", c.Scrypt, "-kawpow", c.Kawpow, "-stratum-api", c.API, "-dashboard", c.Dashboard,
		"-identity-file", c.Identity, "-peer-cache-file", c.PeerCache, "-checkpoint-dir", c.Checkpoint}
	if hash == "" {
		args = append(args, "-auto-anchor")
	} else {
		args = append(args, "-prime-knot-hash", hash, "-prime-knot-zone-height", strconv.FormatUint(height, 10))
	}
	if c.Publication {
		args = append(args, "-publish-stock-workshares", "-sustained-publication")
	}
	for _, addr := range c.BootstrapPeers {
		args = append(args, "-bootstrap-peer", addr)
	}
	return args
}

func preflightLauncher(c launcherConfig) error {
	var listeners []net.Listener
	defer func() {
		for _, l := range listeners {
			l.Close()
		}
	}()
	for _, addr := range c.endpoints() {
		if addr == "" {
			continue
		}
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("listener %s unavailable (no process was stopped): %w", addr, err)
		}
		listeners = append(listeners, l)
	}
	return nil
}

func launcherLock(state string) (*os.File, error) {
	f, err := openPrivateFile(filepath.Join(state, launcherLockName), unix.O_RDWR|unix.O_CREAT)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errLauncherBusy
		}
		return nil, err
	}
	return f, nil
}

// PID alone is never evidence of process ownership. Proc start ticks, boot ID,
// executable inode, UID and per-launch token protect against stale metadata.
type processIdentity struct {
	PID        int    `json:"pid"`
	StartTicks uint64 `json:"start_ticks"`
	BootID     string `json:"boot_id"`
	Device     uint64 `json:"device"`
	Inode      uint64 `json:"inode"`
	UID        uint32 `json:"uid"`
	Token      string `json:"token"`
}

type launcherProcess struct {
	processIdentity
	API       string `json:"stratum_api"`
	Dashboard string `json:"dashboard"`
}

// The managed child waits before running any command so a fast refusal
// cannot exit before its supervisor has published its process identity.
func awaitManagedStart() error {
	if os.Getenv(launcherHandoffEnv) != "1" {
		return nil
	}
	_ = os.Unsetenv(launcherHandoffEnv)
	unix.CloseOnExec(3) // Retain the launcher lock only in this miner.
	unix.CloseOnExec(4)
	unix.CloseOnExec(5)
	handoff := os.NewFile(4, "managed start handoff")
	defer handoff.Close()
	started := os.NewFile(5, "managed child entry")
	_, err := started.Write([]byte{1})
	err = errors.Join(err, started.Close())
	if err != nil {
		return fmt.Errorf("signal managed child entry: %w", err)
	}
	var start [1]byte
	if _, err := io.ReadFull(handoff, start[:]); err != nil {
		return fmt.Errorf("managed start handoff: %w", err)
	}
	if start[0] != 1 {
		return errors.New("invalid managed start handoff")
	}
	return nil
}

func readProcessIdentity(pid int) (processIdentity, error) {
	if pid <= 1 {
		return processIdentity{}, errors.New("invalid process ID")
	}
	dir := fmt.Sprintf("/proc/%d", pid)
	proc, err := os.Stat(dir)
	if err != nil {
		return processIdentity{}, err
	}
	owner, ok := proc.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != uint32(os.Getuid()) {
		return processIdentity{}, errors.New("not owned by current user")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return processIdentity{}, err
	}
	end := strings.LastIndexByte(string(raw), ')')
	if end < 0 {
		return processIdentity{}, errors.New("invalid proc stat")
	}
	fields := strings.Fields(string(raw[end+1:]))
	if len(fields) <= 19 || fields[0] == "Z" {
		return processIdentity{}, errors.New("process is not running")
	}
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return processIdentity{}, err
	}
	exe, err := os.Stat(filepath.Join(dir, "exe"))
	if err != nil {
		return processIdentity{}, err
	}
	st, ok := exe.Sys().(*syscall.Stat_t)
	if !ok {
		return processIdentity{}, errors.New("invalid executable metadata")
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return processIdentity{}, err
	}
	env, err := os.ReadFile(filepath.Join(dir, "environ"))
	if err != nil {
		return processIdentity{}, err
	}
	var token string
	for _, entry := range strings.Split(string(env), "\x00") {
		if strings.HasPrefix(entry, launcherTokenEnv+"=") {
			token = strings.TrimPrefix(entry, launcherTokenEnv+"=")
			break
		}
	}
	return processIdentity{PID: pid, StartTicks: ticks, BootID: strings.TrimSpace(string(boot)), Device: st.Dev, Inode: st.Ino, UID: owner.Uid, Token: token}, nil
}

func validatedPIDFD(expected processIdentity) (int, error) {
	// Open the kernel identity handle before inspecting /proc. PID reuse after
	// this point cannot redirect a subsequent signal to a replacement process.
	fd, err := unix.PidfdOpen(expected.PID, 0)
	if err != nil {
		return -1, fmt.Errorf("open process identity: %w", err)
	}
	actual, err := readProcessIdentity(expected.PID)
	if err != nil || actual != expected {
		unix.Close(fd)
		return -1, errors.New("process metadata is stale or does not match; refusing to signal")
	}
	return fd, nil
}

func launcherRunning(p launcherPaths) (launcherProcess, int, error) {
	var m launcherProcess
	if _, err := os.Lstat(p.state); errors.Is(err, os.ErrNotExist) {
		return m, -1, nil
	}
	if err := ensurePrivateDir(p.state); err != nil {
		return m, -1, err
	}
	lock, err := launcherLock(p.state)
	if err == nil {
		defer lock.Close()
		// Stale metadata cannot imply an owned process if no managed owner
		// holds the lock. Do not signal or remove anything on status.
		return m, -1, nil
	}
	if !errors.Is(err, errLauncherBusy) {
		return m, -1, err
	}
	if err := readPrivateJSON(filepath.Join(p.state, launcherMetaName), &m); err != nil {
		return m, -1, fmt.Errorf("managed lock held but process identity unavailable (starting or failed metadata): %w", err)
	}
	if len(m.Token) != 64 {
		return m, -1, errors.New("invalid launch token; refusing process management")
	}
	fd, err := validatedPIDFD(m.processIdentity)
	if err != nil {
		return m, -1, err
	}
	// Actual miner inherits the lock's open file description as FD 3.
	fi, e1 := os.Stat(fmt.Sprintf("/proc/%d/fd/3", m.PID))
	li, e2 := os.Stat(filepath.Join(p.state, launcherLockName))
	if e1 != nil || e2 != nil || !os.SameFile(fi, li) {
		unix.Close(fd)
		return m, -1, errors.New("process is not the owner of this managed lock; refusing management")
	}
	return m, fd, nil
}

type launcherLog struct {
	mu          sync.Mutex
	path        string
	file        *os.File
	size, limit int64
	backups     int
}

func openLauncherLog(path string, limit int64, backups int) (*launcherLog, error) {
	if limit < 1 || backups < 1 {
		return nil, errors.New("invalid log retention")
	}
	f, err := openPrivateFile(path, unix.O_WRONLY|unix.O_APPEND|unix.O_CREAT)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	w := &launcherLog{path: path, limit: limit, backups: backups, file: f, size: fi.Size()}
	if w.size >= limit {
		if err := w.rotate(); err != nil {
			w.Close()
			return nil, err
		}
	}
	return w, nil
}
func (w *launcherLog) rotate() error {
	if err := w.file.Close(); err != nil {
		return err
	}
	for n := w.backups; n > 0; n-- {
		src := w.path
		if n > 1 {
			src = fmt.Sprintf("%s.%d", w.path, n-1)
		}
		dst := fmt.Sprintf("%s.%d", w.path, n)
		if err := os.Rename(src, dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	f, err := openPrivateFile(w.path, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL)
	if err != nil {
		return err
	}
	w.file, w.size = f, 0
	return nil
}
func (w *launcherLog) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	written := 0
	for len(data) > 0 {
		if w.size >= w.limit {
			if err := w.rotate(); err != nil {
				return written, err
			}
		}
		n, err := w.file.Write(data[:min(int64(len(data)), w.limit-w.size)])
		written += n
		w.size += int64(n)
		data = data[n:]
		if err != nil {
			return written, err
		}
		if n == 0 {
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}
func (w *launcherLog) Close() error { w.mu.Lock(); defer w.mu.Unlock(); return w.file.Close() }

// No automatic restart. The supervisor only relays termination and drains
// stdout/stderr through a bounded rotating local file; mining logic stays in
// the existing raw foreground entry point.
type launcherExit struct {
	FinishedAt time.Time `json:"finished_at"`
	Error      string    `json:"error,omitempty"`
}

func superviseLauncher(p launcherPaths, c launcherConfig, args []string, lock, ready *os.File, foreground bool) (result error) {
	defer func() {
		out := launcherExit{FinishedAt: time.Now().UTC()}
		if result != nil {
			out.Error = result.Error()
		}
		if err := writePrivateJSON(filepath.Join(p.state, "last-exit.json"), out); err != nil && result == nil {
			result = fmt.Errorf("persist final process status: %w", err)
		}
	}()
	logFile, err := openLauncherLog(filepath.Join(p.state, launcherLogName), launcherLogLimit, launcherLogBackups)
	if err != nil {
		return err
	}
	defer logFile.Close()
	var output io.Writer = logFile
	if foreground {
		output = io.MultiWriter(logFile, os.Stdout)
	}
	var rawToken [32]byte
	if _, err := rand.Read(rawToken[:]); err != nil {
		return err
	}
	token := hex.EncodeToString(rawToken[:])
	handoffRead, handoffWrite, err := os.Pipe()
	if err != nil {
		return err
	}
	defer handoffRead.Close()
	defer handoffWrite.Close()
	childEntryRead, childEntryWrite, err := os.Pipe()
	if err != nil {
		return err
	}
	defer childEntryRead.Close()
	defer childEntryWrite.Close()
	if err := childEntryRead.SetReadDeadline(time.Now().Add(launcherHandoffTimeout)); err != nil {
		return err
	}
	cmd := exec.Command("/proc/self/exe", args...)
	// Give the miner a private cwd/umask-independent data path and retain the
	// lock in the actual miner if its supervisor is unexpectedly terminated.
	cmd.Dir = p.state
	cmd.ExtraFiles = []*os.File{lock, handoffRead, childEntryWrite}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, launcherTokenEnv+"=") && !strings.HasPrefix(entry, launcherHandoffEnv+"=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, launcherTokenEnv+"="+token, launcherHandoffEnv+"=1")
	cmd.Stdout, cmd.Stderr = output, output
	// Isolate the foreground miner from terminal signals; supervisor relays
	// SIGTERM exactly once, avoiding duplicate or inconsistent signal delivery.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	if err := cmd.Start(); err != nil {
		return err
	}
	handoffRead.Close()
	childEntryWrite.Close()
	// Start can return after the kernel closes the exec-error descriptor,
	// before the new program can reliably be inspected through procfs.
	var entered [1]byte
	_, err = io.ReadFull(childEntryRead, entered[:])
	childEntryRead.Close()
	if err != nil || entered[0] != 1 {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if err == nil {
			err = errors.New("invalid managed child entry signal")
		}
		return fmt.Errorf("wait for managed child entry: %w", err)
	}
	m, err := readProcessIdentity(cmd.Process.Pid)
	if err != nil || m.Token != token {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = cmd.Wait()
		if err != nil {
			return fmt.Errorf("establish managed miner identity: %w", err)
		}
		return errors.New("managed miner token did not match")
	}
	meta := launcherProcess{processIdentity: m, API: c.API, Dashboard: c.Dashboard}
	if err := writePrivateJSON(filepath.Join(p.state, launcherMetaName), meta); err != nil {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = cmd.Wait()
		return err
	}
	defer os.Remove(filepath.Join(p.state, launcherMetaName))
	fmt.Fprintf(output, "managed miner started pid=%d\n", m.PID)
	_, err = handoffWrite.Write([]byte{1})
	if err != nil {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = cmd.Wait()
		return fmt.Errorf("release managed miner: %w", err)
	}
	handoffWrite.Close()
	if ready != nil {
		fmt.Fprintln(ready, "ready")
		ready.Close()
	}
	finished := make(chan error, 1)
	go func() { finished <- cmd.Wait() }()
	select {
	case err := <-finished:
		if err != nil {
			fmt.Fprintf(output, "managed miner exited: %v\n", err)
		}
		return err
	case <-signals:
		_ = cmd.Process.Signal(syscall.SIGTERM)
		err := <-finished
		if err != nil {
			fmt.Fprintf(output, "managed miner exited: %v\n", err)
		}
		return err
	}
}

func launchBackground(p launcherPaths, c launcherConfig, args []string, lock *os.File) error {
	read, write, err := os.Pipe()
	if err != nil {
		return err
	}
	defer read.Close()
	defer write.Close()
	// Supervisor will report identity establishment, not readiness to mine.
	hidden := append([]string{"__managed-run", c.API, c.Dashboard}, args...)
	cmd := exec.Command("/proc/self/exe", hidden...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Dir = p.state
	cmd.ExtraFiles = []*os.File{lock, write}
	cmd.Env = os.Environ()
	if err := cmd.Start(); err != nil {
		return err
	}
	write.Close()
	_ = cmd.Process.Release()
	_ = read.SetReadDeadline(time.Now().Add(launcherHandoffTimeout))
	raw, err := io.ReadAll(io.LimitReader(read, 4096))
	if err != nil {
		return fmt.Errorf("managed startup handoff failed: %w; inspect logs/status", err)
	}
	if strings.TrimSpace(string(raw)) != "ready" {
		return fmt.Errorf("managed startup failed: %s; inspect logs/status", strings.TrimSpace(string(raw)))
	}
	fmt.Printf("Managed miner started (verification pending). Logs: %s\n", filepath.Join(p.state, launcherLogName))
	return nil
}

func launcherHidden(p launcherPaths, args []string) error {
	unix.Umask(0077)
	if len(args) < 3 {
		return errors.New("invalid internal supervisor invocation")
	}
	lock := os.NewFile(3, "managed lock")
	ready := os.NewFile(4, "managed handoff")
	if lock == nil || ready == nil {
		return errors.New("missing supervisor descriptors")
	}
	defer lock.Close()
	defer ready.Close()
	unix.CloseOnExec(3)
	unix.CloseOnExec(4)
	// Do not accept arbitrary hidden invocation or an unrelated descriptor.
	fi, e1 := lock.Stat()
	li, e2 := os.Stat(filepath.Join(p.state, launcherLockName))
	ri, e3 := ready.Stat()
	if e1 != nil || e2 != nil || e3 != nil || ri.Mode()&os.ModeNamedPipe == 0 || !os.SameFile(fi, li) {
		return errors.New("invalid supervisor handoff")
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	err := superviseLauncher(p, launcherConfig{API: args[0], Dashboard: args[1]}, args[2:], lock, ready, false)
	if err != nil {
		fmt.Fprintln(ready, err)
	}
	return err
}

func startLauncher(p launcherPaths, args []string) error {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	foreground := fs.Bool("foreground", false, "run in foreground and persist logs")
	height := fs.Uint64("prime-knot-zone-height", 0, "explicit reviewed Zone height")
	hash := fs.String("prime-knot-hash", "", "explicit reviewed Prime hash")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected start argument")
	}
	if (*hash == "") != (*height == 0) || (*hash != "" && (!hashText.MatchString(*hash) || *height < 16 || *height > 1<<53)) {
		return errors.New("manual mode requires exact -prime-knot-zone-height and -prime-knot-hash")
	}
	if err := ensurePrivateDir(p.state); err != nil {
		return err
	}
	lock, err := launcherLock(p.state)
	if err != nil {
		return err
	}
	defer lock.Close()
	c, err := loadLauncherConfig(p, true)
	if err != nil {
		return err
	}
	for _, dir := range []string{filepath.Dir(c.Identity), filepath.Dir(c.PeerCache), c.Checkpoint} {
		if err := ensurePrivateDir(dir); err != nil {
			return err
		}
	}
	if err := preflightLauncher(c); err != nil {
		return err
	}
	minerArgs := c.minerArgs(*hash, *height)
	if *foreground {
		oldMask := unix.Umask(0077)
		defer unix.Umask(oldMask)
		return superviseLauncher(p, c, minerArgs, lock, nil, true)
	}
	return launchBackground(p, c, minerArgs, lock)
}

func stopLauncher(p launcherPaths) error {
	m, fd, err := launcherRunning(p)
	if err != nil {
		return err
	}
	if fd < 0 {
		fmt.Println("Managed miner not running.")
		return nil
	}
	defer unix.Close(fd)
	if err := unix.PidfdSendSignal(fd, unix.SIGTERM, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		n, err := unix.Poll(poll, 1000)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if n > 0 {
			// The child has exited; wait for the supervisor to drain final
			// accounting and release its lock before reporting completion.
			for time.Now().Before(deadline) {
				lock, err := launcherLock(p.state)
				if err == nil {
					lock.Close()
					fmt.Printf("Managed miner pid=%d stopped. See logs for final accounting.\n", m.PID)
					return nil
				}
				if !errors.Is(err, errLauncherBusy) {
					return err
				}
				time.Sleep(50 * time.Millisecond)
			}
			return errors.New("miner exited but final log drain is still pending; inspect logs/status")
		}
	}
	return errors.New("miner did not exit within 60 seconds; no forced kill or restart was attempted")
}

type launcherTelemetry struct {
	ProcessID     int                                   `json:"process_id"`
	PeerCount     int                                   `json:"peer_count"`
	Frontier      *struct{ Prime, Region, Zone uint64 } `json:"frontier"`
	IssuanceReady bool                                  `json:"issuance_ready"`
	TemplateReady [3]bool                               `json:"template_ready"`
	LocalReady    bool                                  `json:"local_ready"`
	Status        string                                `json:"status"`
	History       []struct {
		Unix int64 `json:"unix"`
	} `json:"history"`
}

func launcherStatus(p launcherPaths) error {
	m, fd, err := launcherRunning(p)
	if err != nil {
		return err
	}
	if fd < 0 {
		fmt.Println("Process: stopped (no managed owner; stale metadata ignored)")
		var last launcherExit
		if readPrivateJSON(filepath.Join(p.state, "last-exit.json"), &last) == nil {
			if last.Error != "" {
				fmt.Printf("Last run failed at %s: %s; inspect 'quai-public-miner logs'\n", last.FinishedAt.Format(time.RFC3339), last.Error)
			} else {
				fmt.Printf("Last graceful exit: %s\n", last.FinishedAt.Format(time.RFC3339))
			}
		}
		return nil
	}
	defer unix.Close(fd)
	fmt.Printf("Process: running (pid=%d)\n", m.PID)
	addr := m.API
	if addr == "" {
		addr = m.Dashboard
	}
	if addr == "" {
		fmt.Println("Network, frontier, mining readiness: unavailable (telemetry disabled)")
		return nil
	}
	host, _, splitErr := net.SplitHostPort(addr)
	if splitErr != nil || !net.ParseIP(host).IsLoopback() {
		return errors.New("management endpoint is not loopback")
	}
	client := http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	resp, err := client.Get("http://" + addr + "/api/v1/telemetry")
	if err != nil {
		fmt.Println("Network, frontier, mining readiness: not yet observable; see logs")
		return nil
	}
	defer resp.Body.Close()
	var t launcherTelemetry
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&t) != nil || t.ProcessID != m.PID {
		fmt.Println("Network, frontier, mining readiness: unverified telemetry (missing or wrong process identity)")
		return nil
	}
	if len(t.History) == 0 || time.Since(time.Unix(t.History[len(t.History)-1].Unix, 0)) > 15*time.Second || time.Until(time.Unix(t.History[len(t.History)-1].Unix, 0)) > 5*time.Second {
		fmt.Println("Network, frontier, mining readiness: telemetry sample is stale or absent")
		return nil
	}
	if t.PeerCount > 0 {
		fmt.Printf("Network: connected (%d public peers)\n", t.PeerCount)
	} else {
		fmt.Println("Network: disconnected (0 public peers)")
	}
	if t.Frontier == nil {
		fmt.Println("Frontier: not verified")
	} else {
		fmt.Printf("Frontier: verified snapshot Prime=%d Region=%d Zone=%d\n", t.Frontier.Prime, t.Frontier.Region, t.Frontier.Zone)
	}
	fmt.Printf("Frontier issuance: %t, local credit: %t (%s)\n", t.IssuanceReady, t.LocalReady, t.Status)
	fmt.Printf("Fresh template readiness: SHA-BCH=%t Scrypt=%t KawPoW=%t (disabled lanes false)\n", t.TemplateReady[0], t.TemplateReady[1], t.TemplateReady[2])
	return nil
}

func launcherLogs(p launcherPaths, args []string) error {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	follow := fs.Bool("follow", false, "follow the active log (Ctrl-C closes viewer only)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected logs argument")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	path := filepath.Join(p.state, launcherLogName)
	f, err := openPrivateFile(path, unix.O_RDONLY)
	if err != nil {
		return fmt.Errorf("open managed log: %w", err)
	}
	defer func() { f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if _, err := f.Seek(max(0, info.Size()-(128<<10)), io.SeekStart); err != nil {
		return err
	}
	if _, err := io.Copy(os.Stdout, f); err != nil {
		return err
	}
	if !*follow {
		return nil
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if _, err := io.Copy(os.Stdout, f); err != nil {
			return err
		}
		current, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !os.SameFile(info, current) {
			next, err := openPrivateFile(path, unix.O_RDONLY)
			if err != nil {
				return err
			}
			fi, err := next.Stat()
			if err != nil {
				next.Close()
				return err
			}
			f.Close()
			f, info = next, fi
		}
	}
}

func launcherDashboard(p launcherPaths) error {
	m, fd, err := launcherRunning(p)
	if err != nil {
		return err
	}
	var addr string
	if fd >= 0 {
		unix.Close(fd)
		addr = m.Dashboard
	} else {
		c, err := loadLauncherConfig(p, false)
		if err != nil {
			return err
		}
		addr = c.Dashboard
	}
	if addr == "" {
		return errors.New("dashboard is disabled")
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return errors.New("dashboard requires a loopback address")
	}
	url := "http://" + addr + "/"
	fmt.Println(url)
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return nil
	}
	if opener, err := exec.LookPath("xdg-open"); err == nil {
		cmd := exec.Command(opener, url)
		if err := cmd.Start(); err != nil {
			return err
		}
		_ = cmd.Process.Release()
	}
	return nil
}

func dispatchLauncher(args []string) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}
	switch args[0] {
	case "start", "stop", "status", "logs", "dashboard", "__managed-run":
	default:
		return false, nil
	}
	p, err := launcherUserPaths()
	if err != nil {
		return true, err
	}
	switch args[0] {
	case "start":
		err = startLauncher(p, args[1:])
	case "logs":
		err = launcherLogs(p, args[1:])
	case "__managed-run":
		err = launcherHidden(p, args[1:])
	default:
		if len(args) != 1 {
			return true, errors.New("unexpected management argument")
		}
		switch args[0] {
		case "stop":
			err = stopLauncher(p)
		case "status":
			err = launcherStatus(p)
		case "dashboard":
			err = launcherDashboard(p)
		}
	}
	return true, err
}
