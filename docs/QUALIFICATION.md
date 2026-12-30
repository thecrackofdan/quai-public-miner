# Beta.5 qualification and provenance

The operator reported an approximately 112-hour beta.5 laptop run followed by
a separate run exceeding 48 hours, with gross rejection rates around 1.5%.
The locally available material did not tie these windows to timestamped,
continuous runtime logs, process identity, the exact executable digest and
submitted/rejected denominators. Treat them as operator observations pending
that reconciliation. The earlier local archives describe other qualification
runs and incidents. The current laptop and production workers were left
running.

The candidate's [release notes](../RELEASE-NOTES.md) and accompanying
qualification evidence distinguish executed release qualification from
historical reports, fixture screenshots and operator observations.

## Historical qualification and limits

## v0.1.0-beta.2 prerelease

The exact qualified Linux amd64 executable SHA-256 is:

```text
b66d7f5805284898e0014e4fed864887d5a3b5896de6a41031dd9a289f47b1d4
```

On December 7, 2026, the corrected integrated candidate completed a
7,200-second five-worker hardware measurement with SHA-BCH, Scrypt and
KawPoW simultaneously mining to individual QUAI and Qi payout identities.
Live foreground startup selected an automatic compatible anchor without
manual Prime hash entry or a global startup payout address. All five
workers used the standard mining ports.

| Metric | Integrated run |
|---|---:|
| Dashboard observations with all expected workers and payouts | 121/121 |
| Submitted / accepted / authorization stales | 1077 / 1049 / 28 |
| Rejection rate | 2.5998% |
| Wrong-payout accepts | 0 |
| Unmatched or mismatched accepted notifications | 0 |
| Ordinary qualified workshares / local P2P handoffs | 13 / 13 |
| Exact wire payout, ledger and dashboard matches | 13/13 |
| SHA-BCH QUAI | 6 |
| Scrypt QUAI | 1 |
| Scrypt Qi | 4 |
| KawPoW QUAI | 2 |
| Median CPU (% of one core) | 2.84% |
| Median / maximum sampled RSS | 565.68 / 601.45 MiB |
| Median connected peers | 48 |

The operator independently confirmed actual QUAI and Qi wallet rewards
during the measurement. This is not an assertion of per-proof canonical
inclusion or payment; the client itself does not verify wallet receipts.

The full public Go test and race suites passed, including available archived
frontier, settlement, polling and mixed-payout regressions. Tests requiring
omitted private coordinator dependencies or private stock protocol mocks
cannot run unchanged against the public closure; public guard-model
substitutes and archived replay were used where applicable. The capture
archive is optional and not required to install or run the miner.

**Outstanding live qualification:** the operator elected to publish beta.2
as a prerelease after the completed two-hour run. Public-download clean
installation and automatic startup from fresh public state, live managed
background launcher operation and a twelve-hour stability measurement on
the laptop remain pending. Offline launcher and loopback tests are not
substitutes for those live gates.

## Historical comparison

| Two-hour run | Submitted | Accepted | Rejected | Rejection rate |
|---|---:|---:|---:|---:|
| December 6 dashboard-enabled reference (five workers) | 934 | 897 | 37 | 3.9615% |
| December 7 original mixed-ledger reference (four ASICs) | 851 | 793 | 58 | 6.8155% |
| December 7 isolated payout-independent polling (four ASICs) | 794 | 778 | 16 | 2.0151% |
| December 7 integrated beta.2 (five workers) | 1077 | 1049 | 28 | 2.5998% |

The isolated polling run had 779 exact accepted-log records, versus 778
dashboard accepts: one accepted SHA-BCH share arrived after the final
cached dashboard sample but before the frozen byte boundary. The integrated
run's accepted-log and dashboard counts both equal 1049. Dashboard samples
are asynchronous; exact per-share log credit is not summed with cumulative
dashboard estimates. Worker configurations and network conditions differ,
so gross rejection rates alone do not establish causal performance changes.

Earlier twelve-hour bounded-settlement reference: 5611 submissions, 5432
accepted, 179 rejected (178 authorization stales and one duplicate);
mean CPU 2.77% of one core, RSS start/peak/end 680040/746604/719124 KiB.
These historical measurements do not qualify the integrated executable or
prove indefinite memory stability. No reward estimates are inferred from
local handoffs or historical acceptance rates.
