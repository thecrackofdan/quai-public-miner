# Quai Workshare Miner

Quai Workshare Miner is a standalone ordinary-workshare miner for Colosseum Zone 0,0. It serves SHA-BCH, Scrypt and KawPoW miners over its embedded Stratum server. It discovers stock Quai peers, verifies a bounded Prime, Region and Zone frontier, validates signed auxiliary templates and constructs payout-specific work locally. It requires no custom mining provider, local full-chain database, external Stratum service or upstream RPC.

Publication is off by default. With explicit enablement, eligible ordinary workshares are published via stock GossipSub. Local share credit, qualifying proof, publication attempt, local GossipSub handoff, canonical inclusion and wallet payment are separate stages. Verify inclusion and wallet credit independently. **Full-block production is outside this project's scope.** The client withholds full-block-class solutions. Under some inputs KawPoW's ordinary target collapses to its block target, so there may be no ordinary workshare range.

## Install

The beta target is **Linux amd64**. With the staged release assets in the same directory, verify the binary before installation.

```bash
sha256sum -c SHA256SUMS
install -D -m 755 quai-public-miner-linux-amd64 "$HOME/.local/bin/quai-public-miner"
"$HOME/.local/bin/quai-public-miner" -version
```

To build from source, use Go 1.24.4 and a C toolchain. Debian-based systems can install `build-essential`. The first build needs the Go module proxy and checksum service, or the supplied pinned module archive. Run the commands from the source root.

```bash
sha256sum -c SHA256SUMS
mkdir -p bin
env GOTOOLCHAIN=local GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=1 CC=gcc \
  go build -trimpath -buildvcs=false -mod=readonly -o bin/quai-public-miner ./cmd/quai-public-miner
install -D -m 755 bin/quai-public-miner "$HOME/.local/bin/quai-public-miner"
go test -race ./cmd/quai-public-miner ./internal/dashboard ./stratum
```

See [Build and provenance](docs/BUILD.md) for exact reproducibility inputs.

## Start mining

1. Save a copy of [the example settings](examples/mining.env.example) as `~/.config/quai-public-miner/mining.env`. Set a public payout address in Colosseum Zone 0,0. Set an explicit private LAN listener for each algorithm served over the LAN. Leave unused Stratum lanes empty. Keep these ports firewalled to your devices.
2. Propose a fresh anchor using a read-only operation. Review its exact Zone height, Prime hash and reported freshness before proceeding.

```bash
miner="$HOME/.local/bin/quai-public-miner"
proposal=$(mktemp -d)
"$miner" -discover-anchor "$proposal" &&
cat "$proposal/proposal.txt"
```

3. Launch with publication disabled for the initial connection check. Source only a settings file you control.

```bash
source "$HOME/.config/quai-public-miner/mining.env"
read -r zone_height prime_hash < "$proposal/proposal.txt"
state_dir="$HOME/.local/state/quai-public-miner"
install -d -m 700 "$state_dir"
"$miner" -checkpoint-dir "$state_dir" -identity-file "$state_dir/peer.key" \
  -prime-knot-zone-height "$zone_height" -prime-knot-hash "$prime_hash" \
  -payout "$PAYOUT" -sha "$SHA_LISTEN" -scrypt "$SCRYPT_LISTEN" -kawpow "$KAWPOW_LISTEN"
```

4. Open `http://127.0.0.1:8090/` on the miner host. Confirm the selected frontier, issuance and workers. A lane needs fresh validated template evidence even when the frontier is ready. After a clean stop and a fresh reviewed proposal, append `-publish-stock-workshares -sustained-publication` to enable sustained ordinary-workshare publication. For a short pilot instead use `-publish-stock-workshares -publish-sha-budget 1 -publish-scrypt-budget 1 -publish-kawpow-budget 1`.

### Device examples

Each device uses the payout address followed by a worker suffix in its Stratum username. Use the miner host address in place of `MINER_HOST`.

| Worker | Pool URL | Username | Password |
|---|---|---|---|
| SHA-BCH ASIC | `stratum+tcp://MINER_HOST:24333` | `PAYOUT.asic-sha` | `x` or `d=50000` |
| Scrypt ASIC | `stratum+tcp://MINER_HOST:24334` | `PAYOUT.asic-scrypt` | `x` or a device-appropriate `d=<number>` |
| KawPoW GPU | `stratum+tcp://MINER_HOST:24335` | `PAYOUT.gpu` | `x` or `d=0.3` |

Use a GPU miner with KawPoW Stratum support and select its KawPoW algorithm explicitly. Use the examples as syntax, then choose difficulty for the worker's actual hash rate. `x` uses VarDiff. Reconnect after changing the password and verify the mode and issued difficulty in the dashboard or the authorization log. Minimums and difficulty units are algorithm-specific.

## Operation and recovery

Without `-identity-file`, the libp2p identity is ephemeral. With it, the client creates a mode-0600 key in the existing private directory and reuses that file across restarts. Use a separate private directory and identity per instance. The identity is independent of the payout address. Never publish the key, logs or checkpoint evidence without review. Checkpoint evidence is written during operation and does not replace a currently reviewed anchor.

### Optional peer configuration (validation-only development stage)

The source accepts the same optional flags for anchor discovery and mining startup:

- `-peer-cache-file PATH`: an optional cache snapshot. Its parent directory must already exist and be private (no group or other access); an existing file must be a regular mode-0600 file, not a symlink. Keep this file outside both the checkpoint and anchor proposal directories, including their subdirectories, and separate from the identity key. Use a dedicated private directory per instance.
- `-bootstrap-peer MULTIADDRESS`: repeatable; accepts up to eight distinct literal public IP/TCP/peer-ID multiaddresses. The supported forms are `/ip4/IP/tcp/PORT/p2p/PEER_ID` and `/ip6/IP/tcp/PORT/p2p/PEER_ID`. DNS names, private/loopback addresses, relays, missing peer IDs and zero ports are not accepted for operator-supplied addresses. Validation does not prove reachability or peer trust.

Omitting both flags preserves the released defaults. A missing or expired cache is treated as empty; corrupt or oversized cache contents are ignored with a diagnostic. The cache format is a JSON array of `address` and `last_success` (UTC timestamp) records, limited to 64 distinct addresses, 32 KiB and seven days of retention. The configuration phase reads but does not create, refresh or rewrite the cache.

**Limitation:** these flags currently validate and load hints only. The existing released Colosseum bootstrap addresses and connection behavior remain unchanged; neither cached nor operator-supplied addresses are dialed yet. Startup still fails if the released bootstrap peers cannot be reached. Recording actual successful connections, reusing hints and bounded retry integration remain future work. No address is verified frontier evidence, and no flag replaces reviewed-anchor or freshness checks.

Stop with Ctrl-C or send SIGTERM to the miner process and wait for it to exit. Prepare a fresh reviewed proposal before recovery or restart. Mining startup retrieves the reviewed coincidence from two distinct peers and verifies it again. It refuses an anchor older than five minutes and fails closed when required ancestry or context is unavailable. If the client reports `reviewed frontier required`, preserve the evidence, propose and review a new anchor, then relaunch. Do not bypass the recovery floor.

The dashboard listens on an explicit loopback IP. Use `-dashboard 127.0.0.1:8091` to change port or `-dashboard=''` to disable it. A busy or invalid dashboard bind is logged and mining continues. For remote local inspection, use an SSH loopback tunnel. The API at `/api/v1/telemetry` is read-only, refreshes roughly every five seconds and retains 120 observations in memory. It includes worker aliases and telemetry only, with no wallet key, payout address, peer IDs or passwords. Hashrates are estimates from credited work, not hardware counters. CPU is expressed as a percentage of one core. Local hosts that share the machine can read the dashboard.

See [Operations](docs/OPERATIONS.md) for systemd and troubleshooting, [Verification model](docs/VERIFICATION.md) for the trust assumptions and [Qualification](docs/QUALIFICATION.md) for measured limits.

## License and upstream

This is an independent project based on [go-quai v0.57.1](https://github.com/dominant-strategies/go-quai/tree/6561a9f89a027fb5b76fbe75ecf48ffe93c8370d). The [GNU GPLv3 text](LICENSE), upstream copyright notices and [file provenance](SOURCE-PROVENANCE.tsv) accompany this distribution. The build includes stock library code shared with go-quai. It builds the standalone workshare miner, with no custom provider command. See [Attribution and corresponding source](docs/BUILD.md) for dependency notices and release materials.

### Individual worker and workshare dashboard

The dashboard displays the configured Stratum endpoints, publication mode, last
successful refresh, independent worker rows and algorithm-specific estimated
hashrates. Reconnecting with the same payout bytes, worker suffix and algorithm
retains share accounting; address capitalization is not a separate identity.
Use unique worker suffixes to distinguish devices. Historical inactive dashboard
worker identities are capped at 128 and the publication attribution table at 256
entries; old history can be evicted. Active sessions and fleet totals are not
pruned by the inactive-worker limit. The recent activity feed retains 128
qualifying proof events. A worker's published count is a local GossipSub
handoff count, **not a verified reward count**. Confirm payment separately through
your wallet or QuaiScan; see [Verification model](docs/VERIFICATION.md).
The dashboard contains operator-configured listener endpoints and worker aliases;
do not expose it to untrusted users.

### Resilient public discovery

The released Colosseum bootstrap defaults remain enabled. For a persistent
discovery cache, create a private directory separate from the checkpoint
and anchor-proposal directories, for example:

```bash
install -d -m 700 "$HOME/.local/state/quai-peer-discovery"
PEER_CACHE="$HOME/.local/state/quai-peer-discovery/peers.json"
```

Pass `-peer-cache-file "$PEER_CACHE"` to **both** the read-only
`-discover-anchor` command and the subsequent mining command. The same file
can be reused after a restart. The client retains up to 64 recently observed
outbound public IP/TCP/peer-ID endpoints, expires records after seven days,
and updates the private cache atomically at startup, periodically and at
shutdown. The file is optional, mode 0600 and limited to 32 KiB. Avoid using
the same cache concurrently in multiple processes.

Optional repeatable `-bootstrap-peer` arguments accept literal public
IP/TCP/peer-ID multiaddresses (up to eight distinct configured addresses).
DNS, relay addresses and private endpoints are not supported by these
optional inputs. The released DNS seeds remain unchanged. Only use endpoints
obtained from known public Quai discovery evidence or supplied by a node
operator. Neither cached nor configured addresses confer consensus trust.

Startup explicitly attempts at most eight distinct bootstrap identities,
with per-dial deadlines and one retry after a cancellation-aware five-second
backoff if no connection succeeds. It reserves part of its existing explicit
dial budget for stock hierarchical provider discovery where possible.
The retry phase is capped at 75 seconds. Independent anchor verification
has a separate bounded budget; its age and two-peer requirements still apply.
A first-time install without a reachable public discovery endpoint fails
with an explicit diagnostic. Corrupt or oversized cache contents are ignored
with a warning; unsafe file paths and modes fail configuration validation.
