# Omarchy laptop endurance — v0.1.0-beta.4 prerelease

Use this procedure after the prerelease assets are published. Install into
`$HOME/quai-beta4-public-test`. Keep the beta.2 and beta.3 laptop executables,
identity files, checkpoints, review markers and logs in their own directories.
Keep the production mining service running and save each device's existing pool
and failover configuration privately.

## Install on the laptop

The executable requires Linux on x86-64, GNU libc 2.34 or later, and kernel
pidfd support for managed operation. Run the setup in Bash as the laptop user.

```bash
set -euo pipefail
umask 077
test "$(uname -s)" = Linux
test "$(uname -m)" = x86_64
glibc=$(getconf GNU_LIBC_VERSION)
[[ "$glibc" == glibc\ * ]]
test "$(printf '%s\n' 2.34 "${glibc#glibc }" | sort -V | head -1)" = 2.34
command -v curl sha256sum jq ss ip

export QPM_ROOT="$HOME/quai-beta4-public-test"
mkdir -m 700 -- "$QPM_ROOT"
mkdir -m 700 -- "$QPM_ROOT/download" "$QPM_ROOT/bin" "$QPM_ROOT/config" \
  "$QPM_ROOT/state" "$QPM_ROOT/cache" "$QPM_ROOT/evidence"
cd "$QPM_ROOT/download"
base='https://github.com/thecrackofdan/quai-public-miner/releases/download/v0.1.0-beta.4'
curl --proto '=https' --fail --location --output SHA256SUMS "$base/SHA256SUMS"
curl --proto '=https' --fail --location --output quai-public-miner-linux-amd64 \
  "$base/quai-public-miner-linux-amd64"
awk '$2=="quai-public-miner-linux-amd64" {print; n++} END{if(n!=1)exit 1}' \
  SHA256SUMS > executable.sha256
sha256sum -c executable.sha256
install -m 755 quai-public-miner-linux-amd64 "$QPM_ROOT/bin/quai-public-miner"
test "$("$QPM_ROOT/bin/quai-public-miner" -version)" = v0.1.0-beta.4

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
```

For offline rebuilding, download the source and module archives listed in the
published SHA-256 manifest and follow [the reproducible build steps](BUILD.md).

## Start with native publication on the private LAN

Use the laptop's assigned private IPv4 address. Keep its address stable and
limit inbound mining ports to the intended devices with the existing firewall.
The management binds below are loopback-only. If a port is already occupied,
choose an unused port and update the configuration, checks and worker URLs
consistently. KawPoW is disabled in this two-lane example. For an existing
KawPoW worker, use the same private address on port 3335 and retain its worker
settings. Confirm intended payouts before directing workers to the laptop.

```bash
export QPM_ROOT="$HOME/quai-beta4-public-test"
ss -ltn
ip -o -4 address show scope global
read -r -p 'Laptop private IPv4 address: ' mining_ip
case "$mining_ip" in
  10.*|192.168.*|172.1[6-9].*|172.2[0-9].*|172.3[01].*) ;;
  *) printf '%s\n' 'Choose the laptop’s assigned private IPv4 address.' >&2; exit 1 ;;
esac
ip -o -4 address show scope global | awk '{split($4,a,"/");print a[1]}' |
  grep -Fx -- "$mining_ip"

install -d -m 700 "$QPM_ROOT/config/quai-public-miner"
jq -n --arg host "$mining_ip" '{
  sha: ($host+":3333"),
  scrypt: ($host+":3334"),
  kawpow: "",
  stratum_api: "127.0.0.1:3336",
  dashboard: "127.0.0.1:8090",
  bootstrap_peers: [],
  publish: true
}' > "$QPM_ROOT/config/quai-public-miner/config.json"
chmod 600 "$QPM_ROOT/config/quai-public-miner/config.json"
"$QPM_ROOT/qpm" start
"$QPM_ROOT/qpm" status
ss -ltn
curl --noproxy '*' -fsS http://127.0.0.1:3336/api/v1/telemetry |
  jq '{version,peer_count,frontier,unresolved,issuance_ready,template_ready,publication_mode,stratum_endpoints}'
```

Before moving a worker, wait for verified peers, a fresh advancing frontier,
zero unresolved observations, issuance readiness, and a fresh template on its
lane. Confirm sustained native publication mode in telemetry. Inspect the
dashboard locally at `http://127.0.0.1:8090/`. Use an authenticated SSH tunnel
for remote management if needed. Leave the management ports on loopback.

## Move workers and measure endurance

Keep each device's existing nonzero public Zone 0,0 QUAI or Qi payout username
and worker suffix. Change its pool endpoint to the laptop and preserve its
prior failover order and password settings.

| Worker | Lane and pool URL | Password setting |
| --- | --- | --- |
| Avalon | SHA-BCH, `stratum+tcp://LAPTOP_IP:3333` | `d=577564` |
| Qi DG1 | Scrypt, `stratum+tcp://LAPTOP_IP:3334` | `d=984192` |

For other workers, retain the previous supported worker and difficulty settings.
Move workers one at a time. Record the change in UTC and verify authorization,
negotiated difficulty and accepted submissions immediately with native
publication enabled. Record fixed-difficulty settings per device before any
reconnect. Compare equal, stable windows on the same worker and algorithm. Sum
`credited_difficulty` only on valid-share `Worker hashrate update` events.
Record submitted and rejected counts by reason, template and frontier
transitions, time to replacement jobs and accepted shares after interruptions,
peer and repair activity, RSS and storage growth. Track native publication
attempts per proof. A local GossipSub acceptance establishes a local handoff.
Confirm on-chain inclusion and QUAI/Qi payments separately.

```bash
export QPM_ROOT="$HOME/quai-beta4-public-test"
umask 077
out="$QPM_ROOT/evidence/telemetry-$(date -u +%Y%m%dT%H%M%SZ).jsonl"
while :; do
  at=$(date -u +%FT%TZ)
  if sample=$(curl --noproxy '*' -fsS --max-time 2 http://127.0.0.1:3336/api/v1/telemetry); then
    jq -c --arg at "$at" '. + {observed_utc:$at}' <<< "$sample" >> "$out"
  else
    jq -nc --arg at "$at" '{observed_utc:$at,telemetry_unavailable:true}' >> "$out"
  fi
  sleep 10
done
```

Ctrl-C stops only the sampler. Capture the rotated miner logs and correlate
network changes or suspends at incident time before files rotate. Keep payout
identifiers, peer addresses and process information private when sharing.

## Stop, preserve, or roll back

Return any trial worker to its saved production endpoint and verify a valid
production submission before stopping the laptop instance. Use
`"$QPM_ROOT/qpm" stop` and `"$QPM_ROOT/qpm" status` for a clean stop. Keep
the beta.4 marker, checkpoint, exit status and logs together if recovery ends
with review required. Consult [reviewed anchor recovery](AUTOMATIC-ANCHOR.md)
for an explicit review. A clean settled stop clears the marker. An unresolved
exit preserves automatic restart refusal. Keep other laptop roots and the
production service untouched during rollback.
