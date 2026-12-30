# Reproducible build and corresponding source

The corresponding source records checked-out content and origin in
`SOURCE-PROVENANCE.tsv`, and checksums in `SHA256SUMS`. The inherited source is
based on go-quai v0.57.1, commit `6561a9f89a027fb5b76fbe75ecf48ffe93c8370d`.
The module path, upstream notices and project GPLv3 terms are retained.

The beta.5 executable targets Linux amd64 with Go 1.24.4, GCC, GOAMD64=v1 and
cgo. The executable is dynamically linked and requires GNU libc 2.34 or
later. Verify the published asset checksum before running the distributed
binary. Compiler and linker versions may influence executable bytes.

Use the beta.5 Go modules asset for an offline build. Its bytes match the
verified beta.4 Go modules archive because `go.mod` and `go.sum` are unchanged.
From the extracted source, verify its own manifest before building. From the
release asset directory, verify the separate asset manifest before extraction.

```bash
sha256sum -c SHA256SUMS
modules=$(mktemp -d)
tar -xzf /path/to/quai-public-miner-v0.1.0-beta.5-go-modules.tar.gz -C "$modules"
mkdir -p bin
env GOMODCACHE="$modules/module-cache" GOPROXY="file://$modules/module-proxy" GOSUMDB=off \
  GOTOOLCHAIN=local GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=1 CC=gcc \
  go build -trimpath -buildvcs=false -mod=readonly -o bin/quai-public-miner ./cmd/quai-public-miner
```

The offline build checks module content against the committed `go.sum`.
`third-party-notices/INDEX.tsv` maps linked modules to their notices. Distribute
the corresponding source, module-source archive, build instructions, license
and notices with any distributed beta.5 executable.

## Candidate test selection

The current checkout includes recovery, launcher, ownership and stock fixture
tests. Use a longer timeout for broad race builds, which generate stock
verification caches under the race detector. The focused beta.5 fresh-bootstrap
checks are:

```bash
go test ./cmd/quai-public-miner -run '^TestBeta5' -count=1
go test -race ./cmd/quai-public-miner -run '^TestBeta5' -count=1
go test ./cmd/quai-public-miner -run '^(TestAutomatic|TestBootstrap|TestPeer)' -count=1
go test ./stratum -run '^TestShareSettlement' -count=1
```

The broader inherited suite can be invoked with:

```bash
QUAI_BETA3_LOOPBACK_NOTIFY=1 go test -p 1 -timeout=20m ./cmd/quai-public-miner ./stratum -count=1
go test -p 1 -race -timeout=30m ./cmd/quai-public-miner ./stratum -count=1
QUAI_BETA3_LOOPBACK_NOTIFY=1 go test -timeout=30m ./... -count=1
QUAI_BETA3_LOOPBACK_NOTIFY=1 go test -race -timeout=30m ./... -count=1
```

The two opt-in `TestPublishedBeta2...` oracles are historical. Run them only
against the published beta.2 checkout with the matching characterization
fixture. Current recovery coverage does not depend on those oracles.

The 128-height stock test is explicitly skipped while a complete pinned
capture is unavailable. For a local dashboard listener and shutdown check:

```bash
QUAI_DASHBOARD_REQUIRE_TCP=1 go test -race ./internal/dashboard -run '^TestListenerDisabledAndShutdown$' -count=1
```
