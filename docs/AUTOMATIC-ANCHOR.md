# Automatic anchor policy

The public `start` command uses a bounded network bootstrap by default.
Live automatic startup was successfully exercised during the beta.2 foreground
five-worker hardware run. A fresh public-download startup remains a pending
clean-install qualification gate.
It does not execute historical global state or establish chain validity from
genesis. An independently authenticated operator-selected anchor may provide
an external trust assumption that automated discovery cannot reproduce.
Explicit manual mode remains available for that case.

The beta.1 discovery prompt presented a recent candidate selected by height
for review; the prompt itself did not authenticate the hash against any
external signed checkpoint. The subsequent bootstrap retrieved the exact
candidate from two distinct stock peer IDs, checked the origin and uncle
commitments, verified Prime order, bounded Zone ancestry, Prime and Region
context, hierarchical commitments and entropy. Automatic mode keeps the
same checks, but **does not rank competing Prime hints by height or select
the first candidate that happens to verify**.

Automatic mode observes up to 16 messages in 15 seconds within a 75-second
verification deadline, screens the fresh Zone block view and independently
checks its seal/order. Several sequential Prime coincidences may naturally
appear within that interval. A non-Prime observation carries the Prime
terminus hash and Prime height, but not the origin's Zone height; zero is
an unresolved retrieval hint, never an actual anchor height.

The policy orders distinct Prime hints by their claimed Prime height solely
to begin verification at the oldest candidate, then independently resolves
each exact identity. A missing Zone height is obtained through exact Prime
context retrieval, followed by the same two-peer Zone origin corroboration
used for a direct Prime observation. The oldest corroborated candidate must
be fresh and above the checkpoint recovery floor. The existing hierarchical
bootstrap verifies it. Every later candidate must be fresh, corroborated by
two distinct peer IDs, independently verified through the bounded stock
follower, and shown to descend from the preceding candidate in both Prime
and Zone context. Height is not branch-selection authority.

Distinct Prime hints at the same reported height, incompatible verified
ancestry, missing evidence, stale origins and unrepresentable candidates
fail closed. All retained screened Zone observations are still processed
by the existing stock frontier verifier and entropy selector; no potentially
competitive observation is discarded. The original 256-context/20 MiB
frontier and observation bounds remain in force. The oldest verified anchor
retains four-minute maximum age, and the selected frontier is elected by
the existing stock entropy primitives, not by greatest reported height.
The normal follower still requires a fresh verified successor before
starting Stratum.

Distinct peer IDs are not proof of administrative independence, and a
network eclipse can hide competing evidence. This policy does not claim
equivalence to full historical verification or an externally authenticated
anchor. Ambiguous or incomplete startup can still require explicit retry
or reviewed recovery; there is no automatic restart loop.

The private checkpoint file is not a trust source. Automatic startup
validates bounded metadata and refuses a new candidate at or below the
previous recovery floor. The bootstrap always reconstructs and verifies
the frontier from exact network evidence. This is a fresh bounded
bootstrap, not a proof of historical continuity across an arbitrary
offline gap.

Beta.5 can repeat that fresh bounded bootstrap in-process after a running
reviewed-frontier recovery terminates specifically for unavailable stock
witnesses, excessive exact recovery depth, or an exhausted recovery dispatch
allowance. The follower remains fenced while seed reconnection and hierarchical
DHT provider discovery refresh the live peer cohort. A fresh episode has three
75-second attempts with 5- and 15-second retry backoff. It reuses the existing
host and subscriptions, but constructs a new mining window and frontier verifier;
the old templates and selected window never authorize fresh work.

A fresh candidate must satisfy the same two-peer origin, hierarchical,
freshness, entropy and recovery-floor checks as automatic startup. Its checkpoint
is persisted atomically before the new window is installed. Checkpoint failure
leaves the previous active window in place. Conflicting origin evidence,
recovery-floor violations, capacity/representation failures, and unclassified
reviewed-frontier errors do not trigger fresh bootstrap and are not retried until
accepted. Manual review remains necessary for those conditions.

Before entering the follower, the client durably records a review-required
marker in the checkpoint directory. A crash, terminal recovery error or
unresolved shutdown leaves that marker. A settled graceful stop removes
it. Automatic startup refuses while it exists. Preserve all evidence,
use a fresh manually reviewed anchor, and complete a settled graceful
run; do not delete the marker to bypass recovery. Automatic retry loops
are not provided.

For missing evidence, check synchronized system time, P2P reachability,
and log messages, then explicitly retry. For competing or unrepresentable
evidence, preserve the checkpoint and logs and use manual review. Use
explicit manual startup with both `-prime-knot-zone-height` and
`-prime-knot-hash`; mixing these with `-auto-anchor` is rejected.
