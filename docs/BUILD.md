# Reproducible build and corresponding source

The reviewed source snapshot records retained upstream files by Git blob, the qualified standalone inputs by SHA-256, and beta-only changes separately in SOURCE-PROVENANCE.tsv. Upstream is released go-quai v0.57.1 at `6561a9f89a027fb5b76fbe75ecf48ffe93c8370d`. The beta closure retains original upstream copyrights and license headers. Project changes are recorded in this snapshot and are distributed with the GPLv3 license. No private development Git lineage is needed to build the application. The Go module path is retained to preserve released Go imports.

The release is assembled using Go 1.24.4 and GCC 14.2.0 on Debian Linux amd64, `GOAMD64=v1` and cgo enabled. Build with the exact command in the README from the matching source. The release archive includes a complete source closure for the miner and the dependency versions are pinned by `go.mod` and `go.sum`. Compiler and linker versions influence executable bytes, especially for cgo. Verify the release SHA-256 before running a distributed binary. The binary is dynamically linked; its highest required GLIBC symbol version is 2.34. The exact hardware-qualified executable SHA-256 is `b66d7f5805284898e0014e4fed864887d5a3b5896de6a41031dd9a289f47b1d4`. The source archive differs from the qualified source only in release documentation and checksum/provenance metadata; mining code and embedded assets are identical.

The release asset `quai-public-miner-v0.1.0-beta.2-go-modules.tar.gz` provides pinned source archives for the linked Go modules. Check its download using the release asset manifest. To build without a public module proxy, unpack it in a temporary directory and use the Go proxy files included there.

```bash
modules=$(mktemp -d)
tar -xzf /path/to/quai-public-miner-v0.1.0-beta.2-go-modules.tar.gz -C "$modules"
mkdir -p bin
GOMODCACHE="$modules/module-cache" GOPROXY="file://$modules/module-proxy" GOSUMDB=off \
  GOTOOLCHAIN=local GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=1 CC=gcc \
  go build -trimpath -buildvcs=false -mod=readonly -o bin/quai-public-miner ./cmd/quai-public-miner
```

The offline build still checks downloaded module archives against the committed `go.sum`. `third-party-notices/INDEX.tsv` maps linked modules to their notices. Supply the matching source tarball, module-source archive, build instructions, license and notices when distributing this beta binary. Modifications to upstream are part of the corresponding source. Native code included in module archives retains its upstream notices.

## Host dashboard gate

Run the normal Go race tests first. On a Linux host with loopback sockets, run the required listener and shutdown test explicitly. This uses an ephemeral port and does not contact public peers.

```bash
QUAI_DASHBOARD_REQUIRE_TCP=1 go test -race ./internal/dashboard -run '^TestListenerDisabledAndShutdown$' -count=1
```

Then use the read-only startup instructions and check the local dashboard from a browser. Use `curl -fsS http://127.0.0.1:8090/api/v1/telemetry` to inspect its JSON independently. Use an unused loopback dashboard port and unused private Stratum ports if a miner is already running. Test `-dashboard=''` separately when convenient.
