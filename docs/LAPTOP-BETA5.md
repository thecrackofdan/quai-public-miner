# Omarchy laptop qualification — v0.1.0-beta.5 source prerelease

Use a new `$HOME/quai-beta5-public-test` directory. Preserve every earlier
executable, identity, checkpoint, review marker, incident log and runtime
directory. Keep production miners on their existing endpoints during source
verification and initial startup. This procedure builds the published
`experiment/beta5-fresh-bootstrap` source branch; it does not install a binary
release or modify production infrastructure.

## Verify and build

The executable requires Linux on x86-64, GNU libc 2.34 or later, and kernel
pidfd support for managed operation. Use Bash as the laptop user with Go 1.24.4,
GCC, Git, curl, jq, ss and ip installed.

```bash
set -euo pipefail
umask 077
test "$(uname -s)" = Linux
test "$(uname -m)" = x86_64
glibc=$(getconf GNU_LIBC_VERSION)
[[ "$glibc" == glibc\ * ]]
test "$(printf '%s\n' 2.34 "${glibc#glibc }" | sort -V | head -1)" = 2.34
command -v git go gcc curl sha256sum jq ss ip
test "$(go env GOVERSION)" = go1.24.4

export QPM_ROOT="$HOME/quai-beta5-public-test"
test ! -e "$QPM_ROOT"
mkdir -m 700 "$QPM_ROOT"
mkdir -m 700 "$QPM_ROOT/bin" "$QPM_ROOT/config" "$QPM_ROOT/state" \
  "$QPM_ROOT/cache" "$QPM_ROOT/evidence"

git clone --branch experiment/beta5-fresh-bootstrap --single-branch \
  https://github.com/thecrackofdan/quai-public-miner.git "$QPM_ROOT/source"
test "$(git -C "$QPM_ROOT/source" branch --show-current)" = experiment/beta5-fresh-bootstrap
git -C "$QPM_ROOT/source" rev-parse HEAD
cd "$QPM_ROOT/source"

# Exact README source verification and build path.
sha256sum -c SHA256SUMS
mkdir -p bin
env GOTOOLCHAIN=local GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=1 CC=gcc \
  go build -trimpath -buildvcs=false -mod=readonly -o bin/quai-public-miner ./cmd/quai-public-miner

install -m 755 bin/quai-public-miner "$QPM_ROOT/bin/quai-public-miner"
test "$("$QPM_ROOT/bin/quai-public-miner" -version)" = v0.1.0-beta.5
```

Every source manifest row must pass. Stop on any checksum, build or version
failure. The branch head reported by `rev-parse` is the exact source identity to
include in the qualification report.

## Configure an isolated runtime

```bash
export QPM_ROOT="$HOME/quai-beta5-public-test"
export PATH="$QPM_ROOT/bin:$PATH"
export XDG_CONFIG_HOME="$QPM_ROOT/config"
export XDG_STATE_HOME="$QPM_ROOT/state"
export XDG_CACHE_HOME="$QPM_ROOT/cache"

install -d -m 700 "$XDG_CONFIG_HOME/quai-public-miner"
install -m 600 "$QPM_ROOT/source/examples/config.json.example" \
  "$XDG_CONFIG_HOME/quai-public-miner/config.json"
```

The example enables sustained ordinary-workshare publication and loopback
mining listeners. For LAN workers, replace only `sha`, `scrypt` and `kawpow`
with the laptop's assigned private IPv4 address and the intended ports. Set
unused lanes to `""`. Keep `stratum_api` at `127.0.0.1:3336` and `dashboard` at
`127.0.0.1:8090`; use authenticated SSH forwarding for remote management.

Each worker retains its existing complete nonzero Zone 0,0 QUAI or Qi payout
address and worker suffix. Preserve the existing pool failover order and
password setting privately. Do not place a payout address in the miner command
line or share identity files, private addresses, credentials or unredacted logs.

## Start through the normal README command path

```bash
quai-public-miner start
quai-public-miner status
quai-public-miner dashboard
```

The initial start report establishes process identity, not mining readiness.
Wait for verified peers, an advancing verified frontier, zero unresolved
observations, issuance readiness and fresh templates on the intended lane.
Confirm sustained native publication mode before moving one trial worker.

In another terminal export the same `QPM_ROOT`, `PATH` and XDG variables, then:

```bash
quai-public-miner logs --follow
```

Closing the log viewer does not stop the miner. The managed supervisor has no
automatic process-restart loop. Beta.5 recovery occurs inside the existing
miner process and keeps the existing Stratum server and GossipSub subscriptions.

## Qualify long-outage recovery

First establish a stable hardware baseline with one worker. Record UTC start and
end times, miner model, algorithm, difficulty, submitted and accepted shares,
credited difficulty, rejection reasons and publication outcomes. Compare equal
stable windows; do not optimize the displayed rejection percentage by accepting
stale or unauthorized work.

After the baseline, create a controlled client-side public-network interruption
without modifying the production node. Allow bounded peer repair to exhaust
naturally. Beta.5 should then:

1. Keep issuance and local credit fenced.
2. Enter `fresh_bootstrap` only for unavailable witness, recovery-depth or
   recovery-dispatch exhaustion.
3. Make at most three 75-second fresh-bootstrap attempts, with 5- and 15-second
   retry backoff; it does not restart the process.
4. Rediscover public seed and DHT provider sources, corroborate the new origin
   from two distinct stock peers, and independently verify the anchor/frontier.
5. Persist the new checkpoint before replacing the active window, invalidate old
   templates, and resume only after a verified successor and fresh templates.
6. Preserve the review-required marker throughout recovery. A clean settled
   shutdown clears it; a crash or unresolved stop leaves it for explicit review.

Conflicting origins, recovery-floor violations, representation/capacity errors
and checkpoint failures must not be retried until accepted. Preserve those logs
and use manual review. Never delete the marker, weaken checkpoint ownership, or
extend freshness/expiration windows to force recovery.

A local GossipSub `Published` result is only a successful handoff. Confirm
workshare inclusion and actual QUAI/Qi payment independently. Laptop hardware,
long-outage recovery, publication, wallet rewards and endurance are not claimed
by source-level or archived-fixture tests.

## Stop and preserve evidence

Return each trial worker to its saved production endpoint and verify valid work
there before stopping the laptop candidate. Then run:

```bash
quai-public-miner stop
quai-public-miner status
```

Preserve the source commit, build output, logs, checkpoint, review marker and
telemetry evidence. Sanitize payouts, worker identities, public/private IP
addresses, peer IDs and authentication material before sharing. Do not run two
writers against the same identity or checkpoint state.
