# Quai Public Miner v0.1.0-beta.3 — prerelease

A standalone native public P2P ordinary-workshare miner for Colosseum Zone 0,0. Designed for controlled operator deployment and recovery qualification.

## Changes

- Bound recovery rounds, time, dispatches, pending observations and retained graph state. Continue authenticated exact walks across work slices and give eligible paths a final settlement opportunity.
- Replace rejected pending bodies under the same authenticated block identity through stock verification. Settle already verified candidates locally when network dispatch allowances close.
- Preserve verified checkpoint and durable review-required protections across process contention. Guard cache and discovery writers and use a two-way managed startup handshake.
- Preserve the stock Prime, Region and Zone verification path, mining-history bound, issuance and publication fences, and independent native P2P architecture.

## Completed qualification

- On quainode, startup with fresh state and restart from copied settled state both reached native signed template intake, verified frontier advancement and authorized localhost SHA-BCH, Scrypt and KawPoW job notifications. The first notifications were observed at 51.1 and 24.5 elapsed seconds respectively. A managed quainode smoke run reached all-lane readiness after about 40 seconds and stopped cleanly.
- Controlled native TCP loopback testing recovered from a measured peer disconnect. A 64-height stock by-height-only catch-up installed its target in about **142 elapsed seconds** with **143 dispatches** and kept issuance fenced while the recovered target was stale.
- Disposable storage tests exercised write and rename failures, injected file and directory sync failures, process death at sync boundaries, last-good checkpoint behavior and automatic restart refusal. These cover userspace behavior and local process failure. Power-loss durability and device-specific error behavior remain unqualified.
- The reviewed candidate passed 126 focused tests and subtests, 31 targeted race tests and 25 managed contention repetitions. The 128-height stock case remains skipped because the available capture is shorter.

## Remaining gates

Fresh Omarchy laptop deployment, hardware-backed local submission, successful native workshare publication after recovery, network inclusion, independently confirmed QUAI and Qi wallet payments, full-duration recovery saturation, live multi-peer churn and endurance are still qualification work for beta.3. Beta.2 hardware outcomes are historical comparison evidence. The original peer-loss trigger remains unproven. An installed frontier or a job notification does not establish any reward outcome.

Automatic startup can remain fenced after installing a fresh range-derived frontier until it receives a new independently verified successor observation. Measure this during startup qualification. Preserve any checkpoint and review marker after a refusal and use explicit reviewed recovery.

## Installation

Use Linux amd64 with GNU libc 2.34 or later. Managed operation requires Linux pidfd support. Verify the binary against the published asset checksum before running it. Keep this release's executable, configuration and state separate from any beta.2 incident environment. Start with loopback listeners and publication disabled. The [laptop deployment runbook](https://github.com/thecrackofdan/quai-public-miner/blob/v0.1.0-beta.3/docs/LAPTOP-BETA3.md) includes installation, monitoring, worker migration and rollback commands.

GPLv3 corresponding source, pinned Go module source and third-party notices accompany the Linux executable. The asset manifest covers the four distributed files. The source archive has a separate full-tree checksum manifest.
