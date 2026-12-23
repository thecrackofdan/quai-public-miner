# Managed Linux operation

Beta.5 retains the managed background startup, telemetry readiness and graceful
shutdown behavior exercised on the development host. Controlled laptop deployment
and hardware-backed qualification are separate. Follow the [beta.5 laptop runbook](LAPTOP-BETA5.md)
to use a separate executable, configuration and state. Fresh bootstrap recovery
does not restart the managed process or alter its supervision policy.

The normal public command is:

```bash
quai-public-miner start
quai-public-miner status
quai-public-miner logs --follow
quai-public-miner dashboard
quai-public-miner stop
```

`start` launches a detached, per-user managed supervisor and miner. Start reports **verification pending** once the miner's process identity has been recorded; it does not report mining readiness merely because a process exists. Follow the logs while anchor discovery and independent verification run. If startup fails, `status` shows the most recent exit result and `logs` records the reason. There is no automatic restart.

No payout address or private wallet key is needed to start. Configure each device's complete public QUAI or Qi payout address in the Stratum username. Ordinary workshare publication is sustained by default; set `publish` false in the launcher configuration for read-only qualification. The existing full-block-class withholding and verification policies are unchanged.

## Configuration and persistent state

The first managed start creates a private JSON configuration under:

- `$XDG_CONFIG_HOME/quai-public-miner/config.json` (default `~/.config/quai-public-miner/config.json`).
- The managed state directory is `$XDG_STATE_HOME/quai-public-miner/managed` (default `~/.local/state/quai-public-miner/managed`).
- The identity key and peer cache are separate files in state; checkpoint evidence lives in a separate `checkpoint/` subdirectory.

These directories must be owned by the mining user and private (0700). The configuration and state files are private, regular, non-symlink files. Edit the configuration only while the managed miner is stopped. An empty listener string disables that lane or management interface. At least one Stratum lane must remain enabled. Missing settings retain defaults; unknown JSON fields are rejected.

An example (path fields are omitted intentionally, allowing the launcher to supply absolute XDG-derived defaults):

```json
{
  "sha": "127.0.0.1:3333",
  "scrypt": "127.0.0.1:3334",
  "kawpow": "127.0.0.1:3335",
  "stratum_api": "127.0.0.1:3336",
  "dashboard": "127.0.0.1:8090",
  "bootstrap_peers": [],
  "publish": true
}
```

For LAN ASICs replace each required mining listener's loopback IP with an explicit private interface IP owned by the miner host. Do not use wildcards or public IP addresses. Use separate firewall rules limiting mining traffic to intended devices. Nothing in the launcher adds or changes firewall rules. API and dashboard listener IPs must remain loopback; a trusted encrypted SSH tunnel is the supported remote access method. For example, from a trusted workstation, `ssh -N -L 8090:127.0.0.1:8090 user@miner-host` and open `http://127.0.0.1:8090/`. See the dashboard guide for mobile access and risk details.

Optional configuration fields `identity_file`, `peer_cache_file` and `checkpoint_dir` configure alternative absolute paths; keep the identity and cache outside the checkpoint directory. All parent directories must already be private or be safe to create. Do not share these persistent files with a concurrently running legacy/raw client. The launcher refuses a duplicate managed instance sharing its state directory and checks all configured listener ports before starting; it never terminates another process occupying a requested port. Preflight is not a port reservation—an intervening competing bind may still cause startup to fail.

## Foreground and manual anchor review

Use the same managed configuration but retain a foreground supervisor and persistent logs:

```bash
quai-public-miner start --foreground
```

Ctrl-C asks the actual miner to terminate gracefully. A separate terminal can also use `quai-public-miner stop`. Raw flags and read-only discovery remain supported for development and hardware qualification.

An explicitly reviewed recent Prime hash can override automatic anchor selection:

```bash
quai-public-miner start --foreground \
  --prime-knot-zone-height "$ZONE_HEIGHT" --prime-knot-hash "$PRIME_HASH"
```

Both manual arguments are required together. The launcher passes them to the existing verified manual startup path; it does not bypass verification.

## Process ownership and logging

The launcher uses Linux advisory file locking and pidfds rather than a systemd service or a shell script. No root, daemon package, logrotate service, or extra process-management dependency is needed. A single supervised miner child inherits the same locked file description as its parent. That lock protects a managed instance even if the supervisor exits unexpectedly. A private process record binds the actual mining PID to Linux boot ID, process start ticks, executable device/inode, UID, a random launch token and the inherited lock descriptor. A stop action opens a kernel pidfd, checks the entire identity and sends SIGTERM through that handle, never through a raw stale PID. If identity cannot be established it refuses to signal. There is no forced kill, even after a shutdown timeout.

The background supervisor starts in a new session independent of the invoking terminal. Closing a following log viewer affects only the viewer. The supervisor captures miner stdout and stderr in `miner.log` with a 16 MiB maximum per file and three rotated backups (approximately 64 MiB retained). It drains the miner's final accounting before releasing the lock. `logs` displays the trailing 128 KiB of the current file; `logs --follow` follows it across normal rotation. Older files remain readable under the private state directory. Preserve separate qualification evidence promptly before rotation overwrites it.

`status` checks the managed lock and process identity first, then reads local telemetry only if its process ID matches the managed miner and its latest sample is fresh. Before telemetry is reachable, it explicitly reports that network, frontier and readiness are not yet observable. The dashboard command prints the configured local URL and, when a graphical session and `xdg-open` are available, opens it. It does not start a new miner or remote web service.

Linux support intentionally relies on kernels with pidfd support and readable same-user `/proc` process metadata. If those facilities are unavailable, process management fails closed; use foreground operation and Ctrl-C. The implementation is platform-separated so future macOS or Windows supervisors can be added without changing mining verification. The launcher does not start mining at login or reboot, does not install an operating-system service, and does not automatically restart a failed miner. Under a session manager configured to kill user processes on logout, background processes may still be terminated by that session manager; the launcher guarantees independence from the invoking terminal and log viewer, not an OS service's persistence across logout or reboot.
