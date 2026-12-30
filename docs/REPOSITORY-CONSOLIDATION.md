# Beta.5 repository consolidation

`development/beta5` in `~/projects/quai-public-miner-beta5` is the canonical
development branch. The published source baseline is `dc2cc6e`; the operator
approved the Eclipse dashboard at `b0a0992`. The archival references and
reports documented in [repository preservation](REPOSITORY-PRESERVATION.md)
remain available for rollback and review.

The GitHub ref inventory was checked against `git ls-remote --symref origin
HEAD 'refs/heads/*' 'refs/tags/*'`. Both local `main` at `69ff875` and remote
`main` at `ec017a5` are ancestors of beta.5. Once approved, main can take the
exact candidate with an ancestry-checked fast-forward. The local handoff
bundle and its verification record identify the exact candidate and the
expected remote main tip. Wait for approval before updating the public main
ref or creating the release tag.

| Branch | Reviewed tip | Commits outside beta.5 | Disposition |
| --- | --- | ---: | --- |
| `development/beta5` | Candidate | 0 | Canonical development |
| Local `main` | `69ff875` | 0 | Fast-forward after approval |
| Remote `main`, `origin/HEAD` | `ec017a5` | 0 | Keep main and its symbolic remote alias |
| Local `fix/mixed-quai-qi-payout` | `69ff875` | 0 | Keep dirty worktree |
| Local `dashboard-3d-local` | `e6f7f19` | 4 | Keep unique local prototype and worktree |
| Remote `docs/beta-testing-guidelines` | `95aa084` | 0 | Merged to main; proposed removal |
| Remote `experiment/beta5-fresh-bootstrap` | `dc2cc6e` | 0 | Keep published source pointer through handoff |
| Remote `experiment/dashboard-redesign` | `bf36252` | 10 | Retain unique prior redesign |
| Remote `experiment/dashboard-redesign-meta` | `a7bbf80` | 1 | Same commit as verify, retained under dashboard-redesign |
| Remote `experiment/dashboard-redesign-verify` | `a7bbf80` | 1 | Same commit as meta, retained under dashboard-redesign |
| Remote `experiment/share-settlement-wait` | `e65f699` | 0 | In beta.5 ancestry; proposed removal |
| Remote `fix/beta3-frontier-recovery` | `abebc27` | 0 | Preserve tag and branch for beta.3 rollback |
| Remote `fix/beta4-recovery-peer-lifecycle` | `4fe642f` | 0 | Preserve tag and branch for beta.4 rollback |

The four local prototype commits are `2ae60ac`, `783711d`, `e3aea2f` and
`e6f7f19`. The ten earlier redesign commits are `a7bbf80`, `654636f`,
`5a0ea71`, `2eee5e1`, `d2f1998`, `526a4d2`, `9f9f385`,
`5f2c63a`, `6e8b86b` and `bf36252`. All are reachable from their
retained tip. Beta.1 through beta.4 tags and published assets retain their
recorded object IDs and checksums. The separate beta.3 repository retains
its local `main` at `ec017a5`, beta.3 recovery branch at `abebc27`, and
beta.4 recovery branch at `4fe642f`. Its remote-tracking experiment refs
point to the same historical lineages, with its beta.5 tracking ref still
at the ancestor `a894ad0`.

## Exact cleanup proposal

After operator approval, compare each live GitHub branch tip to the
recorded tip and verify its commits remain reachable from a retained ref.

- Remote branch `docs/beta-testing-guidelines`.
- Remote branch `experiment/dashboard-redesign-meta`.
- Remote branch `experiment/dashboard-redesign-verify`.
- Remote branch `experiment/share-settlement-wait`.

Local branch removals proposed now: none. Worktree removals proposed now:
none. The payout worktree contains 28 modified and 19 untracked paths plus
ignored logs. The local 3D worktree has its own unique commits and ignored
files. The older beta.3 repository and its beta.4 worktree contain archived
incident or ignored log material. Preserve the canonical beta.5 worktree,
both older worktrees and all incident folders until their owners have
reviewed any future migration. The existing private backup includes both
repositories, linked worktrees, ignored files and release rollback assets.

The active README points to the beta.5 runbook and Eclipse screenshots.
The beta.3 and beta.4 runbooks, beta.2 screenshots, qualification history
and preservation receipt remain available as historical records.
