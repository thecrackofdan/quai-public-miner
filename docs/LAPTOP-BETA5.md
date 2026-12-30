# Omarchy laptop installation, monitoring and rollback — beta.5

Keep production miners on their existing endpoints while verifying the candidate.
Preserve each earlier executable, identity, checkpoint, review marker, incident
log and runtime directory. Use a new directory for the candidate and its state.

## Verify the release assets and install

The executable targets Linux amd64 with GNU libc 2.34 or later and requires
Linux pidfd support for managed operation. Download the executable, corresponding
source, module archive, documentation and release `SHA256SUMS` from the same
approved beta.5 release. Set `QPM_ASSETS` to the directory containing those files.

```bash
set -euo pipefail
umask 077
: "${QPM_ASSETS:?Set QPM_ASSETS to the beta.5 release asset directory}"
test "$(uname -s)" = Linux
test "$(uname -m)" = x86_64
glibc=$(getconf GNU_LIBC_VERSION)
[[ "$glibc" == glibc\ * ]]
test "$(printf '%s\n' 2.34 "${glibc#glibc }" | sort -V | head -1)" = 2.34
command -v curl sha256sum tar jq ss ip
(cd "$QPM_ASSETS" && sha256sum -c SHA256SUMS)

export QPM_ROOT="$HOME/quai-beta5-public-test"
test ! -e "$QPM_ROOT"
mkdir -m 700 "$QPM_ROOT"
mkdir -m 700 "$QPM_ROOT/bin" "$QPM_ROOT/config" "$QPM_ROOT/state" \
  "$QPM_ROOT/cache" "$QPM_ROOT/evidence" "$QPM_ROOT/source"
tar -xzf "$QPM_ASSETS/quai-public-miner-v0.1.0-beta.5-source.tar.gz" \
  --strip-components=1 -C "$QPM_ROOT/source"
(cd "$QPM_ROOT/source" && sha256sum -c SHA256SUMS)
install -m 755 "$QPM_ASSETS/quai-public-miner-linux-amd64" "$QPM_ROOT/bin/quai-public-miner"
test "$("$QPM_ROOT/bin/quai-public-miner" -version)" = v0.1.0-beta.5
sha256sum "$QPM_ROOT/bin/quai-public-miner"
```

Record the source commit from the release notes and the executable digest.
Follow [reproducible build instructions](BUILD.md) if you choose to rebuild
from the corresponding source. Stop before installation or startup if any
manifest, platform or version check fails.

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

## Roll back a trial migration

Keep the previous installation and its original configuration and runtime
directories together. Move trial workers back to their saved earlier endpoints
and verify they receive and submit valid work there. If you need to stop the
trial client, do so only from its isolated beta.5 environment after those
workers are restored. Preserve the beta.5 checkpoint, identity and review
marker for investigation. Restart the previous binary only with the matching
previous configuration and state, after confirming there is no other writer
for that state. Never reuse the beta.5 directory as earlier-release state.

For browser monitoring, open the loopback dashboard locally or through the
documented authenticated SSH tunnel. Use **Display** to enable privacy while
sharing the dashboard. For incident review, record timestamped telemetry and
corresponding miner logs privately. Dashboard **Published** reports a
local handoff.
