# Controlled Omarchy laptop deployment — v0.1.0-beta.3 prerelease

Leave the beta.2 executable, review marker, checkpoint and logs in their existing locations. Keep production miners on their existing endpoints during installation and the initial laptop checks. All commands below use Bash, the laptop user's account, and a new beta.3 directory. The example uses the production-supported ports. If one is already occupied, choose an unused port and use it consistently in the JSON, checks and pool URLs.

## Install the verified Linux amd64 executable

This requires Linux on x86-64, GNU libc 2.34 or later and kernel pidfd support for managed commands. Install or identify `curl`, `sha256sum`, `jq` and `ss` before the session. Inspect existing bindings and keep the firewall in place.

Open a Bash terminal before pasting the setup block.

```bash
set -euo pipefail
umask 077
test "$(uname -s)" = Linux
test "$(uname -m)" = x86_64
glibc=$(getconf GNU_LIBC_VERSION)
printf '%s\n' "$glibc"
[[ "$glibc" == glibc\ * ]]
test "$(printf '%s\n' 2.34 "${glibc#glibc }" | sort -V | head -1)" = 2.34
command -v curl sha256sum jq ss
ss -ltn

export QPM_ROOT="$HOME/quai-beta3-public-test"
mkdir -m 700 -- "$QPM_ROOT"
mkdir -m 700 -- "$QPM_ROOT/download" "$QPM_ROOT/bin" "$QPM_ROOT/config" \
  "$QPM_ROOT/state" "$QPM_ROOT/cache" "$QPM_ROOT/evidence"
cd "$QPM_ROOT/download"
base='https://github.com/thecrackofdan/quai-public-miner/releases/download/v0.1.0-beta.3'
curl --proto '=https' --fail --location --output SHA256SUMS "$base/SHA256SUMS"
curl --proto '=https' --fail --location --output quai-public-miner-linux-amd64 "$base/quai-public-miner-linux-amd64"
awk '$2 == "quai-public-miner-linux-amd64" { print; n++ } END { if (n != 1) exit 1 }' \
  SHA256SUMS > executable.sha256
sha256sum --check executable.sha256
install -m 755 quai-public-miner-linux-amd64 "$QPM_ROOT/bin/quai-public-miner"
"$QPM_ROOT/bin/quai-public-miner" -version
```

The separately versioned install leaves the existing `~/.local/bin` and beta.2 state alone. For source inspection or an offline build, fetch the matching source and module archives into the same download directory and verify their matching rows in the published asset manifest. The source archive has its own full-tree checksum file and [build instructions](BUILD.md).

```bash
cd "$QPM_ROOT/download"
for asset in quai-public-miner-v0.1.0-beta.3-source.tar.gz quai-public-miner-v0.1.0-beta.3-go-modules.tar.gz; do
  curl --proto '=https' --fail --location --output "$asset" "$base/$asset"
  awk -v name="$asset" '$2 == name { print; n++ } END { if (n != 1) exit 1 }' \
    SHA256SUMS | sha256sum --check -
done
mkdir -m 700 "$QPM_ROOT/source"
tar -xzf quai-public-miner-v0.1.0-beta.3-source.tar.gz -C "$QPM_ROOT/source" --strip-components=1
(cd "$QPM_ROOT/source" && sha256sum --check SHA256SUMS)
```

A Git checkout can use the same release source via `git clone --branch v0.1.0-beta.3 --single-branch https://github.com/thecrackofdan/quai-public-miner.git`. Compare `git rev-parse HEAD` with the release tag target and verify the in-tree source manifest. A local build has its own fingerprint if the toolchain differs.

## Start with loopback and publication off

```bash
cat > "$QPM_ROOT/qpm" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
export XDG_CONFIG_HOME="$root/config"
export XDG_STATE_HOME="$root/state"
export XDG_CACHE_HOME="$root/cache"
exec "$root/bin/quai-public-miner" "$@"
SH
chmod 700 "$QPM_ROOT/qpm"
install -d -m 700 "$QPM_ROOT/config/quai-public-miner"
cat > "$QPM_ROOT/config/quai-public-miner/config.json" <<'JSON'
{
  "sha": "127.0.0.1:3333",
  "scrypt": "127.0.0.1:3334",
  "kawpow": "127.0.0.1:3335",
  "stratum_api": "127.0.0.1:3336",
  "dashboard": "127.0.0.1:8090",
  "bootstrap_peers": [],
  "publish": false
}
JSON
chmod 600 "$QPM_ROOT/config/quai-public-miner/config.json"
"$QPM_ROOT/qpm" start
"$QPM_ROOT/qpm" status
"$QPM_ROOT/qpm" dashboard
"$QPM_ROOT/qpm" logs --follow
```

Closing the log viewer leaves the miner running. In another terminal set `QPM_ROOT="$HOME/quai-beta3-public-test"` again. Wait for verified native peers, advancing selected frontier, zero unresolved observations, issuance readiness and template readiness on the intended lanes. The managed start indication establishes process identity. Open `http://127.0.0.1:8090/` locally; keep it and telemetry on loopback.

```bash
export QPM_ROOT="$HOME/quai-beta3-public-test"
"$QPM_ROOT/qpm" status
curl --noproxy '*' -fsS http://127.0.0.1:3336/api/v1/telemetry |
  jq '{version,process_id,peer_count,status,frontier,unresolved,issuance_ready,
       template_ready,publication_mode,stratum_endpoints}'
ss -ltn
```

A retained marker means manual review is required. Preserve it and the relevant checkpoint and logs. Consult [automatic anchor recovery](AUTOMATIC-ANCHOR.md) for explicit reviewed startup. Do not automate retries through a review-required exit.

## Expose the intended mining lanes to the private LAN

First confirm the baseline above. Stop the managed instance cleanly before editing. Choose a laptop IPv4 address attached to its private interface and restrict incoming mining ports to the intended device addresses through the existing firewall. Keep management loopback-only. Use a trusted LAN and reserve the laptop address so saved pool settings remain valid.

```bash
export QPM_ROOT="$HOME/quai-beta3-public-test"
"$QPM_ROOT/qpm" stop
"$QPM_ROOT/qpm" status
state="$QPM_ROOT/state/quai-public-miner/managed"
test ! -e "$state/checkpoint/review-required"
ip -o -4 address show scope global
read -r -p 'Laptop private IPv4 address from the list above: ' mining_ip
case "$mining_ip" in
  10.*|192.168.*|172.1[6-9].*|172.2[0-9].*|172.3[01].*) ;;
  *) echo 'Use the laptop’s assigned private IPv4 address.' >&2; exit 1 ;;
esac
ip -o -4 address show scope global | awk '{split($4,a,"/"); print a[1]}' | grep -Fx -- "$mining_ip"
config="$QPM_ROOT/config/quai-public-miner/config.json"
tmp=$(mktemp "$config.XXXXXX")
jq --arg host "$mining_ip" '.sha=($host+":3333") | .scrypt=($host+":3334")
  | .kawpow=($host+":3335") | .publish=false' "$config" > "$tmp"
mv -- "$tmp" "$config"
"$QPM_ROOT/qpm" start
"$QPM_ROOT/qpm" status
ss -ltn
```

For an unused lane set its JSON value to the empty string while stopped. Keep at least one lane enabled. Recheck readiness after this restart. For management from another trusted host, use the existing authenticated SSH path and forward the loopback dashboard; do not expose the telemetry or dashboard port to the LAN.

## Progressively move workers and account for results

1. Save the current production pool URLs and failover order, public payout with worker suffix, and difficulty mode privately for each device. Leave the existing production service running. Record each transition in UTC with miner model, firmware, algorithm, connection type and negotiated difficulty.
2. Change one designated worker manually to the laptop. SHA-BCH uses `stratum+tcp://LAPTOP_IP:3333`, Scrypt uses `:3334`, KawPoW uses `:3335`. Keep each worker's full, nonzero public Zone 0,0 QUAI or Qi address and suffix as its username (`0x….worker`). Preserve the existing supported password convention, `x` for VarDiff or the device-appropriate `d=<number>`. Keep settings stable after the initial settling period.
3. With publication off, verify one authorized worker and valid accepted submissions under the expected algorithm, payout ledger and difficulty. Establish a steady measurement window with no unexpected authorization, invalid PoW, malformed or unknown-job rejection pattern. Add the next lane or worker only after the prior observation is understood.
4. For the separate public workshare window, confirm the intended payouts first. Stop cleanly, check the marker is absent, then enable the existing managed publication setting. This is sustained ordinary-workshare publication. Keep the cohort small, and record a new measurement baseline after restart.

```bash
"$QPM_ROOT/qpm" stop
test ! -e "$QPM_ROOT/state/quai-public-miner/managed/checkpoint/review-required"
config="$QPM_ROOT/config/quai-public-miner/config.json"
tmp=$(mktemp "$config.XXXXXX")
jq '.publish=true' "$config" > "$tmp"
mv -- "$tmp" "$config"
"$QPM_ROOT/qpm" start
"$QPM_ROOT/qpm" status
```

Measure accepted share counts and exact credited difficulty separately per algorithm and worker. Sum `credited_difficulty` only on accepted `Worker hashrate update` log events in the chosen interval. Preserve raw events before log rotation. Current dashboard aggregate share totals are counts; the legacy hashrate/work accumulator also includes some stale credit and should not substitute for the accepted-only total. Use telemetry for accepted/rejected deltas, rejection reasons, worker association, qualifying workshares and local publication. Track each qualifying proof by algorithm, payout ledger and proof identifier. A local GossipSub success is evidence of the handoff. Check inclusion independently against chain data and actual QUAI/Qi payment in the receiving wallets. Keep verification evidence privately and redact identifiers as appropriate before sharing.

Record both selected-frontier and template-ready transitions during interruptions, with elapsed time until the worker receives a new job and resumes accepted work. Compare equal stable windows on the same worker/algorithm. The historical beta.2 endurance control ran 382,828 seconds with 42,888 submitted, 41,460 accepted and 1,428 rejected (3.33% gross), 439 local GossipSub acceptances and independently confirmed QUAI and Qi payouts. Its final RSS was 408,936 KiB. These are historical comparison inputs, with no presumed beta.3 rejection target.

## Collect evidence and stop or roll back

This loop is read-only and can run in a separate terminal. Ctrl-C ends sampling only.

```bash
export QPM_ROOT="$HOME/quai-beta3-public-test"
umask 077
out="$QPM_ROOT/evidence/telemetry-$(date -u +%Y%m%dT%H%M%SZ).jsonl"
while :; do
  at=$(date -u +%FT%TZ)
  if sample=$(curl --noproxy '*' --max-time 2 -fsS http://127.0.0.1:3336/api/v1/telemetry); then
    jq -c --arg at "$at" '. + {observed_utc:$at}' <<< "$sample" >> "$out"
  else
    jq -nc --arg at "$at" '{observed_utc:$at,telemetry_unavailable:true}' >> "$out"
  fi
  sleep 10
done
```

Useful adjuncts are `free -h`, `df -h "$QPM_ROOT"`, `du -sh "$QPM_ROOT/state"`, and `ip -s link`. Telemetry reports one-core CPU, RSS, peer count and readiness. Network interface byte counters include other laptop traffic. Record Wi-Fi/Ethernet changes, free disk and resource contention. In a separate terminal preserve logs across rotation with `"$QPM_ROOT/qpm" logs --follow`, redirecting its output into the private evidence directory if needed.

Use `"$QPM_ROOT/qpm" stop` and `"$QPM_ROOT/qpm" status` for graceful shutdown. In a clean settled stop the marker is absent. Restart with the same wrapper and recheck readiness; an automatic refusal is a review gate. Separately preserve stopped logs and checkpoints from `"$QPM_ROOT/state/quai-public-miner/managed"`. Keep identity keys and the managed process metadata out of shared reports.

If a trial worker must roll back, restore its saved production pool configuration manually, check it again receives and submits valid work there, then gracefully stop the laptop candidate after its last trial worker has moved. Leave the beta.2 incident executable and state stopped and untouched. This is controlled Phase 3E. Long-duration endurance is a separate, explicitly authorized phase.
