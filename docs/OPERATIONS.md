# Operation and troubleshooting

Run as a regular user. See [launcher](LAUNCHER.md) for configuration,
private state, process ownership, log retention and operational commands.

## Manual discovery and foreground execution

Manual mode allows external review of an exact Prime hash. Preserve prior
checkpoint evidence before recovery. Never run concurrent clients against
the same state files or listening ports.

```bash
umask 077
miner="$HOME/.local/bin/quai-public-miner"
proposal=$(mktemp -d)
"$miner" -discover-anchor "$proposal"
cat "$proposal/proposal.txt"
```

Independently review the fresh proposal and only then run:
```bash
read -r zone_height prime_hash < "$proposal/proposal.txt"
"$miner" start --foreground \
  -prime-knot-zone-height "$zone_height" -prime-knot-hash "$prime_hash"
```

For raw foreground development flags use `quai-public-miner -help`. Raw
invocations retain explicit endpoint and publication flags, and are not
managed by the launcher. Stop raw runs with Ctrl-C or the actual miner's
SIGTERM and preserve final accounting. Normal managed operation requires no
wallet address or manual anchor.

## Common cases

- **Automatic anchor unavailable.** Check time synchronization, P2P
  reachability and logs. Sequential Prime hints are eligible only after
  two-peer origin and compatible Prime/Zone ancestry verification. A
  reported network height is only a hint; ambiguity fails closed.
- **Reviewed frontier required.** Preserve evidence and use the explicit
  manual recovery mode in [automatic anchor policy](AUTOMATIC-ANCHOR.md).
  Do not bypass the recovery floor or silently delete refusal markers.
- **Port conflict.** Configure an unused explicit address/port. No conflicting
  process is stopped automatically.
- **No work.** Check the lane, valid payout, authorization, selected frontier
  and signed-template readiness. Settlement and freshness can fence issuance.
- **Dashboard unavailable.** Verify process status, management port and startup
  log. A status of running is not mining readiness.
- **Sustained publication cap reached.** The process-local proof ledger is
  bounded at 65,536 identities. Preserve evidence and use a settled stop,
  then a fresh verified startup.
- **KawPoW local shares without qualification.** Local targets differ from
  ordinary workshare targets. Full-block-class proofs remain withheld.
- **Dashboard privacy.** Payout addresses and worker aliases are public
  identifiers but may be sensitive in aggregate. Do not expose management
  listeners or logs to untrusted clients. See [mobile access](DASHBOARD.md).
