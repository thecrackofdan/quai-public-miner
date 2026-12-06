# Qualification and limits

The qualified **mining reference** is the standalone bounded-settlement executable with SHA-256 `7a53b01892c4bc802fe9613ddeee573080dee821ebb282c7cc40dd465bc364d6`. The release executable rebuilds its mining path from a clean source closure and adds the local dashboard and operator tooling. It has a different checksum and needs its own live-soak decision.

| Hardware result | Submitted | Accepted | Rejected | Rejection rate |
|---|---:|---:|---:|---:|
| Two-hour reference | 899 | 875 | 24 | 2.6696% |
| 12-hour sustained qualification | 5,611 | 5,432 | 179 | 3.1902% |
| 12-hour SHA-BCH | 2,348 | 2,255 | 93 | 3.9608% |
| 12-hour Scrypt | 2,337 | 2,260 | 77 | 3.2948% |
| 12-hour KawPoW | 926 | 917 | 9 | 0.9719% |

Across the 12 hours there were 178 authorization stales (14.8333 per hour) and one duplicate. The workers followed their assigned difficulty modes and the frontier continued progressing. Mean process CPU was 2.77% of one core. RSS started at 680,040 KiB, peaked at 746,604 KiB and ended at 719,124 KiB. The final four hours fluctuated rather than showing sustained growth in that window. This does not establish an indefinite RSS plateau. The dashboard's resource overhead is not included in those figures.

In this window, 37 distinct ordinary workshares qualified, 36 were handed to local GossipSub (19 SHA-BCH and 17 Scrypt), and one SHA-BCH proof was withheld at eligibility. KawPoW had no ordinary qualifying proof in that window and withheld five full-block-class proofs. The operator has observed wallet rewards for SHA-BCH, Scrypt and KawPoW across operation. These observations are not per-proof payout attribution for this window. Local handoff never implies acceptance by a remote node, inclusion or payment.

The miner does not expose exact counts or latency for shares saved by the bounded settlement wait. Final stale predicates are recorded. Report reproducible rates alongside work credited per hour, worker modes and measurement length. Avoid extrapolating profitability or counterfactual rewards from these measurements.
