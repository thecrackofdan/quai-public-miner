# Reproducible build and corresponding source

The corresponding source records checked-out content and origin in
`SOURCE-PROVENANCE.tsv`, and checksums in `SHA256SUMS`. The inherited source is
based on go-quai v0.57.1, commit `6561a9f89a027fb5b76fbe75ecf48ffe93c8370d`.
The module path, upstream notices and project GPLv3 terms are retained.

The beta.3 executable targets Linux amd64 with Go 1.24.4, GCC, GOAMD64=v1 and
cgo. The executable is dynamically linked and requires GNU libc 2.34 or
later. Verify the published asset checksum before running the distributed
binary. Compiler and linker versions may influence executable bytes.

Use the separately verified `quai-public-miner-v0.1.0-beta.3-go-modules.tar.gz`
for an offline build. It contains the same pinned source archives as beta.2
because `go.mod` and `go.sum` are unchanged. Verify the source archive's own
manifest from its extracted root before building.

```bash
sha256sum -c SHA256SUMS
modules=$(mktemp -d)
tar -xzf /path/to/quai-public-miner-v0.1.0-beta.3-go-modules.tar.gz -C "$modules"
mkdir -p bin
env GOMODCACHE="$modules/module-cache" GOPROXY="file://$modules/module-proxy" GOSUMDB=off \
  GOTOOLCHAIN=local GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=1 CC=gcc \
  go build -trimpath -buildvcs=false -mod=readonly -o bin/quai-public-miner ./cmd/quai-public-miner
```

Offline extraction still checks module content against the committed `go.sum`.
`third-party-notices/INDEX.tsv` maps linked modules to their notices. Distribute
the corresponding source, module-source archive, build instructions, license
and notices with any distributed beta.3 executable.

## Candidate test selection

The historical characterization controls retain assertions for earlier
implementations and intentionally have different expectations from the
corrected candidate. For the current focused recovery and lifecycle suite:

```bash
QUAI_BETA3_LOOPBACK_NOTIFY=1 go test -p 1 ./cmd/quai-public-miner -count=1 \
  -run '^Test(Beta3|FrontierRepresentationRequiresReview|CheckpointOwnership|Launcher|PeerConfig|PeerCache|Identity|Checkpoint|ReviewRequired|Automatic)' \
  -skip '^TestBeta3(DepthBeforeNextPoll|AdversarialCatchupEnvelope|AdversarialSlowExactCandidate|AdversarialFinalWindowAfterOrdinaryExpiry|AdversarialFinalSettlement|CandidateSettlesAfterNextPoll|CandidateOrdersPendingBridges|CandidateExhaustsUnrelatedRecovery|PendingLimitAndRestartRefusal)$'
```

The 128-height stock test is explicitly skipped while a complete pinned
capture is unavailable. For a local dashboard listener and shutdown check:

```bash
QUAI_DASHBOARD_REQUIRE_TCP=1 go test -race ./internal/dashboard -run '^TestListenerDisabledAndShutdown$' -count=1
```
