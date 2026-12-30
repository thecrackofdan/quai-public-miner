# Quai Public Miner v0.1.0-beta.5 — prerelease candidate

A standalone Colosseum Zone 0,0 native public P2P ordinary-workshare miner for
controlled laptop mining, long-outage recovery and endurance qualification.
The candidate includes a reproducible Linux amd64 executable, matching source,
pinned offline Go modules and SHA-256 manifests.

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
- Eclipse adds an immersive network scene, selectable mining stations,
  accessible 2D mode and three graphics profiles. Showcase retains the
  essential live statistics and offers an adjustable camera speed.
- The dashboard offers persisted display preferences, a collapsible
  contextual list, exact hash copying and an optional privacy view.
  Privacy affects presentation. Local telemetry consumers still see the
  original read-only snapshot.

## Qualification and evidence

The release qualification record identifies the exact source and executable,
tests, graphics measurements, inherited test dispositions and remaining
hardware questions. The browser checks use labeled fixture telemetry. The
archived deep-outage regression exercises fence-preserving recovery and resume
using recorded stock fixtures.

The operator reported a laptop run of about 112 hours, then a separate run
exceeding 48 hours, with gross rejection rates around 1.5%. The available
material does not tie both windows to the release executable, process
identity, timestamped logs and submitted/rejected denominators. These
observations are recorded separately from independently verified endurance.

A local GossipSub **Published** result records a successful handoff. Chain
inclusion and wallet payment require separate evidence.

## Install and roll back

Use Linux amd64 with GNU libc 2.34 or later and Linux pidfd support for managed
operation. Verify the release assets and follow the
[beta.5 laptop runbook](docs/LAPTOP-BETA5.md) to install into a new
`$HOME/quai-beta5-public-test` directory. Keep prior runtimes and rollback
assets together and leave production workers in place during initial checks.
See the [dashboard guide](docs/DASHBOARD.md) for local or tunneled monitoring,
privacy and Showcase.

Fresh recovery never deletes the review-required marker, weakens checkpoint
ownership, bypasses conflicting evidence, or accepts stale/unauthorized work to
resume mining. Preserve the checkpoint and logs for manual review when recovery
cannot complete safely.
