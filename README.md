# Quai Public Miner

**v0.1.0-beta.5 prerelease** adds bounded fresh public bootstrap after
unrecoverable peer/witness exhaustion. It rediscovers public peers, independently
verifies a new anchor and frontier, persists the checkpoint before installation,
and resumes mining only after a verified successor and fresh templates. The
one-second bounded share-settlement experiment and its final authorization
recheck are included. The Eclipse dashboard provides a live network scene and privacy controls.
Start with the [beta.5 laptop runbook](docs/LAPTOP-BETA5.md) and see the
[qualification record](docs/QUALIFICATION.md) for the evidence and its limits.

A standalone ordinary-workshare miner for Colosseum Zone 0,0. Embedded Stratum
serves SHA-BCH, Scrypt and KawPoW workers. The client connects to native stock
Quai public P2P, independently verifies a bounded Prime, Region and Zone
frontier and signed auxiliary templates, and constructs worker-specific mining
work. No full node, external Stratum provider, external RPC service or custom
mining provider is required. No upstream node modifications are required.

QUAI and Qi payout addresses can mine concurrently. Full-block-class proofs
are withheld. Local qualification and successful local GossipSub publication
are not chain inclusion or wallet payment.

## Install

Supported platform: Linux amd64, GNU libc 2.34 or later and Linux pidfd
support for managed operation. Use the [beta.5 laptop runbook](docs/LAPTOP-BETA5.md)
to verify the source and install without overwriting an earlier miner or
sharing its runtime directory. The release asset manifest covers the executable,
source archive and offline module archive. The extracted source has its own
per-file SHA-256 manifest.

To build on Linux amd64 from the matching verified source with Go 1.24.4 and GCC:

```bash
sha256sum -c SHA256SUMS
mkdir -p bin
env GOTOOLCHAIN=local GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=1 CC=gcc \
  go build -trimpath -buildvcs=false -mod=readonly -o bin/quai-public-miner ./cmd/quai-public-miner
```

See [reproducible build and qualification tests](docs/BUILD.md).

## Start mining

```bash
quai-public-miner start
quai-public-miner status
quai-public-miner logs --follow
quai-public-miner dashboard
```

Normal startup creates a private user configuration and persistent state,
selects an automatic bounded network anchor, and runs a supervised background
miner with sustained ordinary-workshare publication. No wallet address is
required at startup. The initial start report establishes process identity,
**not mining readiness**. Use status and the dashboard to check connectivity,
verified frontier, and fresh work per lane. Closing a log viewer does not
stop mining. No automatic restart loop is configured. When intentionally
finished, run `quai-public-miner stop` for graceful shutdown.

Automatic startup intentionally refuses ambiguous or insufficient evidence.
It does not claim full-chain validation or externally authenticated checkpoint
trust. See [automatic anchor policy](docs/AUTOMATIC-ANCHOR.md), including
manual-anchor recovery and the persistent review-required marker.

During automatic operation, a reviewed-frontier failure caused by unavailable
witnesses, excessive recovery depth, or exhausted recovery dispatch can enter
fresh public bootstrap. Each episode is limited to three 75-second attempts with
5- and 15-second retry backoff. Conflicting origins, recovery-floor violations,
representation/capacity failures, and checkpoint errors remain review conditions;
they are never retried until accepted. Fresh recovery keeps the process, Stratum
server and GossipSub subscriptions alive, keeps mining fenced, and never deletes
the review-required marker. A clean settled shutdown still clears it.

For development and troubleshooting:
```bash
quai-public-miner start --foreground
```
Ctrl-C or the stop command requests graceful shutdown and final accounting.
Explicit manual-anchor mode is described in [Operations](docs/OPERATIONS.md).

## Ports and device configuration

| Service | Default listener |
|---|---|
| SHA-BCH Stratum | 127.0.0.1:3333 |
| Scrypt Stratum | 127.0.0.1:3334 |
| KawPoW Stratum | 127.0.0.1:3335 |
| Standalone read-only Stratum telemetry API | 127.0.0.1:3336 |
| Integrated dashboard | 127.0.0.1:8090 |

Defaults are loopback-only. For LAN devices, set each mining listener to the
explicit private IP of the miner host in the configuration. Leave unused
lanes blank. Firewall access to trusted devices. The client does not open
firewall rules or stop conflicting processes. The management interfaces
remain loopback-only.

Configuration: `${XDG_CONFIG_HOME:-$HOME/.config}/quai-public-miner/config.json`.
Before first start, LAN operators may create this private JSON file using
the [example configuration](examples/config.json.example). For example,
from the extracted corresponding-source directory:

```bash
umask 077
config_dir="${XDG_CONFIG_HOME:-$HOME/.config}/quai-public-miner"
mkdir -p -m 700 "$config_dir"
# Only for a new configuration; do not overwrite an existing file.
if [ ! -e "$config_dir/config.json" ]; then
  install -m 600 examples/config.json.example "$config_dir/config.json"
fi
```

Edit the three mining listener IPs to the explicit private address of your
miner host before starting. Leave management listeners loopback-only.
See [launcher management](docs/LAUNCHER.md) and [example JSON](examples/config.json.example).
The API serves `GET /api/v1/telemetry` from the same bounded snapshot as the
dashboard; it is not a full-node pool payment API.

Each device uses its own complete nonzero Zone 0,0 hexadecimal payout address
followed by a worker suffix. QUAI and Qi may be mixed on all supported lanes.
Invalid addresses or malformed authorization are rejected; the deprecated
`-payout` flag never configures or overrides worker payouts.

| Worker | Pool URL | Username | Password |
|---|---|---|---|
| SHA-BCH ASIC | `stratum+tcp://MINER_HOST:3333` | `PAYOUT.asic-sha` | `x` or `d=50000` |
| Scrypt ASIC | `stratum+tcp://MINER_HOST:3334` | `PAYOUT.asic-scrypt` | `x` or device-appropriate `d=<number>` |
| KawPoW GPU | `stratum+tcp://MINER_HOST:3335` | `PAYOUT.gpu` | `x` or `d=0.3` |

Use device-appropriate fixed difficulty, or `x` for VarDiff. Reconnect after
changing configuration and verify the authorized payout, algorithm, mode and
issued difficulty. Difficulty units are algorithm-specific.

## Operation and privacy

The user-owned state directory retains the persistent identity, peer cache,
bounded checkpoint evidence and logs. The peer cache retains at most 64
public endpoints, expires entries after seven days, and confers no trust.
Released discovery seeds remain in use; configured and retained public
endpoints may assist bounded connection recovery. Never run concurrent
writers against the same identity or checkpoint state.

The dashboard shows the actual public payout addresses, ledger, worker and
algorithm accounting, estimated hashrate, resource metrics, recent qualifying
proofs and local publication statuses. It contains no wallet key, private
identity, management actions or speculative reward estimates. A successful
local publication is displayed as Published, not confirmed inclusion.

### Eclipse dashboard

![Eclipse dashboard with labeled fixture data](docs/screenshots/eclipse-desktop.png)

[Worker inspection](docs/screenshots/eclipse-worker-inspection.png) ·
[Showcase mode](docs/screenshots/eclipse-showcase.png) ·
[Mobile view](docs/screenshots/eclipse-mobile.png)

These screenshots use synthetic telemetry fixtures. See the qualification record
for observations from mining hardware.

See [dashboard and secure mobile access](docs/DASHBOARD.md),
[operations](docs/OPERATIONS.md), [verification model](docs/VERIFICATION.md)
and [qualification status](docs/QUALIFICATION.md).

## Beta Testing & Reporting

Thanks for testing the beta. Aim for a 24-hour run where practical. Shorter
runs are welcome too, especially for startup, disconnect and recovery reports.
Start with the default VarDiff (Stratum password `x`). Use device-appropriate
fixed difficulty (`d=<number>`) when a test calls for it. After connecting or
changing difficulty settings, wait for the issued difficulty to settle before
starting the measurement window. Keep settings consistent within each window
and record any interruptions or changes with timestamps.

Include the following in your report.

- Miner version, hardware model, firmware, host OS, algorithm, observed
  hashrate (with units and source), network connection (such as Ethernet or
  Wi-Fi), and difficulty mode and values.
- Measurement start and end times with time zone, and submitted, accepted and
  rejected shares per worker or algorithm. Break down rejections by reported
  reason, such as authorization stales or duplicates.
- Credited difficulty at intervals over the run, grouped by algorithm, and any
  independently confirmed paid rewards by ledger (QUAI or Qi). The dashboard
  status **Published** records a successful local GossipSub handoff. Confirm
  payment separately in your wallet and say when payment is unconfirmed.
- Connection interruptions, graceful or unexpected shutdowns, and what it
  took to recover. Note whether workers reconnected and resumed receiving
  fresh work, and how long that took.

Rejection percentages alone are insufficient to evaluate mining performance.
Changes in difficulty can alter how many shares are submitted and how much
work each accepted share represents. Changes in network conditions can affect
stales and uptime. Compare credited difficulty over equal time windows on
the same algorithm, alongside rejection reasons and network conditions.

For managed Linux runs, use these commands to identify the version,
check status and collect relevant log excerpts.

```bash
quai-public-miner -version
quai-public-miner status
quai-public-miner logs
quai-public-miner logs --follow
```

Remove credentials, wallet seed phrases and private keys, private IPs or
hostnames, and other sensitive information before sharing logs or screenshots.
Redact payout addresses and worker names if they could identify you.

## License and upstream

Independent project based on [go-quai v0.57.1](https://github.com/dominant-strategies/go-quai/tree/6561a9f89a027fb5b76fbe75ecf48ffe93c8370d).
[GPLv3](LICENSE), upstream notices, [file provenance](SOURCE-PROVENANCE.tsv)
and pinned dependencies accompany the corresponding source distribution.
