# Dashboard, publication evidence and private mobile access

The embedded dashboard opens into an interactive 3D view of the miner.
The persistent top bar shows gross rejections (rejected / submitted),
native peer count, process uptime, mining readiness and publication mode.
Prime is the central core, Region the intermediate rings, and Zone the
outer lattice. Gold identifies SHA-BCH, cyan identifies Scrypt, and violet
identifies KawPoW. The surrounding peer dots represent a capped aggregate
of up to 24 native connections. Their positions are illustrative.

Select a scene object or use the frontier buttons, lane buttons or
**Objects** browser to open its inspection panel. Click the gross rejection
metric to see the full reason breakdown. Lane inspection links to connected
workers and recorded workshare handoffs. The scene displays up to 12
worker objects, and the object browser and lane inspectors list the
connected workers from the current snapshot. Close the inspector with
its dismiss button or Escape.

Drag to orbit, scroll or pinch to zoom, or use the canvas arrow keys
and plus/minus. Keys 1, 2 and 3 focus Prime, Region and Zone, and Home
resets the camera. Use **Orbit** for automatic rotation, **Motion** for
camera transitions and telemetry pulses, and the fullscreen button to
expand the scene. **2D view** gives keyboard and touch access to the
same telemetry inspectors and opens automatically if WebGL is unavailable
or loses its context.

The scene and text subscribe to one same-origin GET to
`/api/v1/telemetry` roughly every five seconds. The miner retains 120
observations. A connection failure marks the last snapshot as stale and
freezes reported uptime and motion. Startup, fresh bootstrap and
verification fencing use the reported process status and issuance readiness.
An explicit shutdown status can be displayed. The current miner closes
its management listener during teardown, so ordinary shutdown appears
as a telemetry disconnect once the endpoint stops responding.

Share pulses use positive deltas from the process's accepted and rejected
counters. Handoff pulses require newly observed published records with
serialized workshare identities. The view establishes a fresh baseline
after a process reset or break in telemetry and suppresses historical
pulses on initial load. Per-lane rates are estimates from process telemetry.

### Display preferences

Open **Display** to enable worker labels, privacy, the cinematic entry or
Showcase. Showcase retains the compact statistics bar and offers camera
speeds from 0.5× to 2×. Exit it with Escape or **Exit Showcase**.
Quality, view mode, motion, automatic rotation, labels, privacy, navigation
expansion and Showcase speed are stored in this browser. Showcase and the
entry animation start by explicit action.

The inspector outlines the selected station and offers a collapsible
**Related objects** list. Open a lane, then its handoffs and an activity
record to copy the exact workshare or proof hash. The clipboard requires
browser permission and a local secure context. The visible hash remains
selectable when direct copying is unavailable.

Privacy mode redacts worker names, payout details, endpoint addresses, exact
workshare and proof identifiers, and identifying per-worker details from
the dashboard presentation. The read-only telemetry endpoint still serves
its normal data to local tools. Privacy mode does not erase existing
clipboard contents, hide other browser tabs, or redact exported telemetry.

## Rendering presets and build

Balanced is the default. Low caps pixel ratio at 1 and targets 24 FPS on
desktop or 20 on mobile. Balanced caps at 1.5 / 1.25 DPR and targets
45 / 30 FPS. High caps at 2 / 1.5 DPR and targets 60 / 45 FPS. These
are ceilings during motion. With automatic orbit off, the scene redraws
on telemetry, interaction, or resize, and parks between updates. A hidden
document, offscreen canvas or 2D view suspends rendering. The OS
reduced-motion preference disables animation by default.

Run `npm ci`, `npm test` and `npm run build` in
`internal/dashboard/scene`. The lockfile pins Three.js and esbuild.
Go embeds the generated `internal/dashboard/web/scene.js`; the pinned
bundle and its source belong in the corresponding-source release.

Worker identity is the validated payout bytes, alias and algorithm, not
the alias alone. The active table uses authorized addresses and actual
issued-work identity. On reauthorization, the previous identity's issued
difficulty is not displayed as the new payout's difficulty before a new
notification. Disconnected identity history is separately labelled and
bounded. Local acceptance, credited work, qualifying proof and native
publication counters remain distinct. Estimated rates are per algorithm,
never added together.

Publication activity uses the exact verified workshare payout, ledger,
proof and serialized workshare identifier. Published means the local
native GossipSub handoff returned successfully. It does not mean the
network accepted or paid a share. Full addresses and identifiers are
copyable. Displayed metadata is not mining authority.

The integrated two-hour run had 121/121 telemetry observations with all five
expected payout identities and all 13 workshare attributions matching their
serialized wire identities. Screenshots use synthetic identities only.

## Explorer destinations

The official [Quai explorer](https://explorer.qu.ai/) offers public address,
block and workshare information. On December 7, 2026, a public example
[QUAI address page](https://explorer.qu.ai/address/0x006c515c33b7dd4f2A298626e3Bf931e05B480da)
returned account-specific HTML metadata and a canonical `/address/<address>`
URL. The [public Zone block example](https://explorer.qu.ai/block/9695139)
returned block-specific metadata and a canonical `/block/<hash>` URL.
The dashboard only emits a direct QUAI account link for validated 20-byte
hex syntax. It uses the verified explorer homepage and copyable identifiers
for Qi addresses and workshares, because a dedicated stable detail route
for them was not established. It does not turn a workshare hash into a
block hash or guess the including block. Links are fixed-origin HTTPS,
open in a new tab and set noopener/noreferrer.

## Confirmation feasibility

The lightweight client can establish local qualification and exact serialized
identity, then that the local stock P2P handoff succeeded. It cannot establish
canonical inclusion merely from a successful handoff or a peer assertion.

There is a feasible bounded **selected-frontier membership** extension:
`p2p/protocol/handler.go` returns exact or bounded range BlockViews;
`core/types/wo.go` encodes header and uncle/workshare headers, and
`CalcUncleHash` computes the authenticated list commitment. The existing
`core/public_frontier_verifier.go` validates origin commitment, seal/order,
hierarchical context and selected ancestry. A tracker could compare the
complete serialized proof identity/header hash, payout and algorithm
against the commitment-complete uncle list in an independently verified
selected Zone body. A match on a competing branch is not inclusion.
Tracking must update on selection changes, retract on reorg, and return
unknown outside the retained verification window. A bounded queue and
immutable copy of the relevant verified evidence could avoid blocking
issuance; missing or oversized evidence cannot be treated as absence.
No new tracker is shipped in beta.2, because its reorg and evidence lifecycle
would require independent qualification.

Payment has stricter evidence requirements. The upstream state processor
(`core/state_processor.go`, delayed workshare reward calculation and
coinbase processing) collects qualifying shares over the protocol's
version-dependent inclusion depth, computes reward allocation and emits
external coinbase transactions. QUAI allocation, exchange rate, lockups
and execution state matter; Qi creates locked denominated outputs.
A workshare commitment alone cannot establish reward receipt, amount or
spendability. A future verifier would need exact reward-transaction and
receipt/state or UTXO commitment witnesses on verified origin and
destination ancestry, including reorg/expiry handling and the actual
allocation rules. Current bounded header/frontier verification does not
execute that state or authenticate such wallet witnesses. Stock block
views include transaction data but do not by themselves prove successful
execution or the resulting state. No required RPC service, external
explorer polling, balance estimation, or payment confirmation is added.

## Trusted mobile access

Both management listeners bind to explicit loopback IPs only. They are
read-only; the HTTP server rejects foreign Host values and mutation
methods. This is not user authentication: any trusted local process can
read the telemetry, including public payout addresses and worker names.
There are no process control, private key, configuration or log routes.

For a trusted workstation or phone with an SSH client supporting local
port forwarding, authenticate to the miner host using an SSH key and
verify its host key. Forward only the local dashboard port:

```sh
ssh -N -L 127.0.0.1:8090:127.0.0.1:8090 user@miner-host
```

Then open `http://127.0.0.1:8090/` on that device while the tunnel remains
connected. Choose a different local port if 8090 is occupied. A Tailscale
tailnet can carry the same SSH tunnel: use the authenticated tailnet host
name or IP, restrict access with tailnet policy and SSH authorization,
and retain the miner's loopback HTTP binding. Do not use Tailscale Funnel
or a public port forward. No firewall or SSH configuration is changed by
the miner. Permit SSH only from trusted devices/network and restrict
mining listeners to intended ASIC/GPU addresses. No inbound 3336 or 8090
firewall allowance is needed for the SSH method.

Direct unauthenticated LAN HTTP management exposure is deliberately not
supported. Mobile responsive layout and the tunnel method do not require
an additional miner process or an external management service.
