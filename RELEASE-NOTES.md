# Quai Public Miner v0.1.0-beta.4 — prerelease

A standalone Colosseum Zone 0,0 native public P2P ordinary-workshare miner for
controlled laptop mining and endurance qualification.

## Changes since beta.3

- Repair a depleted native peer swarm with bounded, paced seed reconnection.
- Look up stock context providers after exact witness retrieval exhausts a live
  cohort. Discoveries prioritize candidate sources for verification. An
  in-flight repair can help the second final pass within the existing deadline.
- Record repair, provider, connection and source-cohort activity separately
  from witness dispatch and verified frontier progress.
- Reconcile recovery regression fixtures with the published policy. Retain
  stock verification, mining fences, checkpoint ownership and durable restart
  refusal with the existing recovery allowances.

## Qualification and limits

Real loopback recovery and race tests covered complete and permanent peer loss,
late Prime providers, deadline and source changes, and final settlement.
Controlled public-network tests verified native startup and signed jobs on
SHA-BCH, Scrypt and KawPoW. An interruption confined to the test client took
its native swarm from 35 peers to zero. The client repaired its connections,
verified a frontier and resumed signed job notifications on all three lanes.
A separate live control exercised the production Prime provider lookup. The
returned provider could not be connected to during that lookup. Ordinary stock
retrieval and signed job notifications resumed after the local fault cleared.
These tests used loopback Stratum observers with no submissions.

The cause of the December 16 laptop swarm loss remains unresolved. The stock
archive covers the tested 64-height catch-up envelope under the documented
source and freshness conditions. Separate provisional and exact limits can
still require review, as the 82-height fixture demonstrates. The 128-height
scenario awaits a longer pinned stock capture. Hardware-backed submission,
public workshare publication, network inclusion, wallet rewards and long-run
laptop behavior are the next qualification stage.

## Run

Use Linux amd64 with GNU libc 2.34 or later and Linux pidfd support for managed
operation. Verify the asset checksums before installing. Start from
`$HOME/quai-beta4-public-test`, with both previous laptop incident directories
preserved. The [laptop deployment procedure](https://github.com/thecrackofdan/quai-public-miner/blob/v0.1.0-beta.4/docs/LAPTOP-BETA4.md)
uses native publication, private LAN mining listeners and loopback-only
management. Keep the review marker and checkpoint if the miner requires an
explicit reviewed restart.
