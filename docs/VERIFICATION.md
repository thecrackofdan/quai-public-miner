# Public verification model

Startup requires a recent Prime coincidence, corroborated through two peers. Automatic startup uses the conservative [bounded anchor policy](AUTOMATIC-ANCHOR.md); manual startup retains explicit operator anchor selection. The client checks the exact origin evidence, builds a bounded compatible Prime, Region and Zone frontier, and follows stock P2P views. Prime and Region manifests and interlinks are checked in their own contexts. The installed frontier is chosen with released coordinator and PoEM primitives from the compatible candidates whose ancestry and commitments the client verified in its window. Height and peer agreement alone do not determine the winner.

This is bounded verification from an automatically corroborated or explicitly reviewed anchor. It does not validate historical global chain state or provide the security of an independently validated full node. If the network withholds or provides conflicting evidence outside the supported recovery window, the client may need a newly reviewed frontier. Its limits allow up to 256 context objects and 20 MiB of encoded frontier data. These do not bound total process RSS, which also includes the Go runtime, proof caches and P2P resources.

Stratum retains session-owned immutable jobs and uses their issued targets for proof checks. Loss of new-job issuance authority does not automatically invalidate ordinary local work. Local credit requires a fresh signed template and verified eligible ancestry. For an already-hashed submission during active frontier settlement, the final guard may wait up to 250 ms and then recheck once. No credit is authorized while the needed evidence is unresolved. Duplicate and displacement checks remain in force.

Public publication repeats the independent proof, wire identity, selected ancestry and freshness checks. The miner does not submit full blocks, run a remote payment API, or verify a wallet balance. In the dashboard, local share counters and GossipSub handoffs are separate from canonical inclusion and paid rewards.

## Workshare activity and rewards

A locally qualifying proof is not an inclusion receipt. The activity feed records
the exact proof identity, workshare hash, worker alias, algorithm, achieved proof
difficulty, time and the local publication outcome. Publication means the local
GossipSub handoff returned successfully; it does not establish remote acceptance.
A successful handoff is displayed as Published, without implying inclusion or payment.

Stock block views can contain the committed uncle/workshare headers. Establishing
inclusion would require checking the exact workshare hash in a commitment-complete
body on the verified selected frontier and handling subsequent branch replacement.
This beta does not implement that ongoing inclusion tracker. Reward calculation in
upstream `core/state_processor.go` also depends on the inclusion context,
reward allocation, exchange rate and execution state. A validated header or local
publication event alone cannot prove payment or amount. This client neither
executes the full state nor requests a wallet key; per-worker paid rewards and
amounts are therefore **unverified**, not zero. Inspect wallet receipts separately.
