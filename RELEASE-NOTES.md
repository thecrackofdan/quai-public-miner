# Quai Public Miner v0.1.0-beta.5 — source prerelease

A standalone Colosseum Zone 0,0 native public P2P ordinary-workshare miner for
controlled laptop mining, long-outage recovery and endurance qualification.
This branch publishes corresponding source and documentation, not a binary release.

## Changes since beta.4

- Add automatic fresh public bootstrap after a running reviewed-frontier recovery
  terminates for unavailable stock witnesses, excessive exact recovery depth or
  exhausted recovery dispatch. The previous behavior returned the error and left
  automatic mining stopped.
- Repeat public seed connection and hierarchical DHT provider discovery on the
  existing host. Existing Stratum, telemetry, publication and GossipSub
  subscriptions remain continuous.
- Independently corroborate a fresh Prime origin from two distinct stock peers,
  verify the bounded Prime/Region/Zone frontier and recovery floor, persist the
  new checkpoint, and only then replace the active mining window.
- Keep issuance and local credit fenced throughout recovery. Invalidate old
  templates and require a verified successor and fresh templates before mining
  resumes. Old issued-work and final-publication guards remain in force.
- Limit each episode to three 75-second attempts with 5- and 15-second retry
  backoff. No process restart or automatic supervisor restart loop is added.
- Preserve conflicting origin evidence, recovery-floor violations,
  representation/capacity failures, checkpoint errors and unclassified reviewed
  failures for explicit review. They are not retried until accepted.
- Include the one-second bounded share-settlement experiment. Final authorization
  is rerun after settlement; the separate 250 ms socket-write deadline is unchanged.
- The command-dashboard redesign remains a separate experiment and is not merged
  into this beta.5 recovery branch.

## Source qualification

The beta.5 implementation passed the following focused checks with Go 1.24.4 on
Linux amd64:

- `go test ./cmd/quai-public-miner -run '^TestBeta5' -count=1`
- `go test -race ./cmd/quai-public-miner -run '^TestBeta5' -count=1`
- `go test ./cmd/quai-public-miner -run '^(TestBeta5|TestAutomatic|TestBootstrap|TestPeer)' -count=1`
- `go test ./stratum -run '^TestShareSettlement' -count=1`

The archived deep-outage regression drives the production follower into bounded
recovery exhaustion, performs fresh verified checkpoint installation, follows a
new successor on the replacement window and returns to issuance-ready. Separate
checks cover recovery classification, fresh frontier verification, old-template
invalidation, checkpoint-before-install ordering, checkpoint-failure cleanup and
review-marker preservation.

A full inherited-suite pass is **not claimed**. During earlier beta.4 settlement
qualification, `TestBeta3AdversarialSlowExactCandidate` also failed on the
unmodified beta.4 base, and the broad bounded-recovery race run exceeded its
ten-minute package timeout. That pre-existing issue is separate from the focused
beta.5 results above and still requires independent resolution.

## Hardware qualification and limits

Laptop mining, actual long-outage public-network recovery, worker submissions,
public workshare handoffs, network inclusion, wallet rewards and long-run
endurance remain open. Archived verification and race tests are not hardware
evidence. A local GossipSub `Published` result does not prove chain inclusion or
payment.

Use Linux amd64 with GNU libc 2.34 or later and Linux pidfd support for managed
operation. Follow the [beta.5 laptop source procedure](docs/LAPTOP-BETA5.md) to
verify `SHA256SUMS`, build with the exact README command, install into a new
`$HOME/quai-beta5-public-test` directory, and start through the normal
`quai-public-miner start` path. Preserve previous incident directories and leave
production infrastructure unchanged.

Fresh recovery never deletes the review-required marker, weakens checkpoint
ownership, bypasses conflicting evidence, or accepts stale/unauthorized work to
resume mining. Preserve the checkpoint and logs for manual review when recovery
cannot complete safely.
