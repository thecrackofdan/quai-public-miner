# Dashboard, publication evidence and private mobile access

The embedded dashboard is an original compact, responsive design using
local HTML, CSS and JavaScript. It does not load external libraries or
explorer data. It samples one immutable read-only telemetry snapshot every
five seconds and retains 120 observations.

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
