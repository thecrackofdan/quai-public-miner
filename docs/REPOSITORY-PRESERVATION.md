# Beta.5 repository preservation

Before dashboard development resumed at `dc2cc6ea711ed4426a33e46e170588419ca0748c`,
a private archive captured the miner Git repositories and their linked
worktrees, including the local 3D branch, the dirty payout worktree,
reflogs, Git indexes, ignored files, local release artifacts and incident
records. Separate Git bundles capture every ref from both Git repositories.
The private archive also includes the public release metadata, uploaded
assets and GitHub source archives for beta.1 through beta.4.

The restore exercise extracted the private archive, matched its files and
permissions against the archive, relocated linked-worktree pointers in
the test copy and checked Git object integrity. Ref names and object IDs
matched both the restored repositories and separate bundle imports.
Restored worktree status matched the original staged, unstaged, untracked
and ignored paths. The public asset copies matched their published checksums.
The backup directory contains the archive digests and the restore receipts.

Keep this preservation archive private. It includes untracked working
files, incident evidence and runtime logs. Keep historical release assets
and the preserved branch tips when reviewing redundant refs.
