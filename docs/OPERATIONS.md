# Operation and troubleshooting

Run as a regular user. Keep the state directory private. Share only sanitized excerpts from logs that may contain wallet addresses, worker names, public peer identities and device IPs.

## Optional user systemd service

First qualify the foreground command with publication off. A service should use the same flags and a separately reviewed fresh anchor. Specify the full binary path or use the systemd home-directory specifier, `%h`. For example, save the following as `~/.config/systemd/user/quai-public-miner.service`.

```ini
[Unit]
Description=Quai ordinary-workshare miner

[Service]
Type=simple
EnvironmentFile=%h/.config/quai-public-miner/service.env
ExecStart=%h/.local/bin/quai-public-miner -checkpoint-dir %h/.local/state/quai-public-miner -identity-file %h/.local/state/quai-public-miner/peer.key -prime-knot-zone-height ${ZONE_HEIGHT} -prime-knot-hash ${PRIME_HASH} -payout ${PAYOUT} -sha ${SHA_LISTEN} -scrypt ${SCRYPT_LISTEN} -kawpow ${KAWPOW_LISTEN}
TimeoutStopSec=30
Restart=no
```

Use a private `service.env` with the four keys from the mining example plus `ZONE_HEIGHT` and `PRIME_HASH` from the fresh reviewed proposal. Set `SHA_LISTEN=`, `SCRYPT_LISTEN=` or `KAWPOW_LISTEN=` explicitly for any disabled lane. Add the sustained-publication flags to `ExecStart` only when intended. Run `systemctl --user daemon-reload`, then `systemctl --user start quai-public-miner`. Inspect with `journalctl --user -u quai-public-miner -f`. Use `systemctl --user stop quai-public-miner` for a graceful stop. Update the anchor after review before relaunching. Automatic restart is disabled because an old proposal can expire and deep recovery calls for an operator-reviewed anchor.

## Common cases

- **Proposal expired or could not be verified.** Confirm the machine clock is synchronized and outbound public P2P connectivity is available. Run discovery again in a new empty mode-0700 directory and review the new tuple. A peer's reported height is a discovery hint.
- **Stratum connects but no work arrives.** Verify the lane, zone payout, accepted authorization and current frontier. Each lane needs a fresh signed auxiliary template. A frontier conflict can suspend issuance while the node collects evidence.
- **No dashboard.** Check the startup log and port, or use a different explicit loopback address and port. The HTTP listener is independent of mining. The API may return HTTP 503 until its first sample.
- **Mining dashboards disagree.** Use credited difficulty and elapsed time for comparison. Local rejection counters include authorization and template health. A local gossip success is not a pool credit or evidence of a reward.
- **Sustained publication cap reached.** The bounded process-local proof ledger caps at 65,536 identities. Check the ledger-full counter. Preserve logs and use the normal reviewed restart procedure when needed.
- **KawPoW has local shares but no qualifying work.** A locally valid share can be below the network target. Full-block-class solutions are always withheld. A run may have no ordinary-workshare interval for that lane under its observed inputs.
