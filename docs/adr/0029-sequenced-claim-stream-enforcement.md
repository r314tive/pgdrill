# ADR 0029: Sequenced Claim Stream Enforcement

- Status: accepted and implemented as an internal protocol foundation
- Date: 2026-09-07

## Context

[ADR 0027](0027-epoch-bound-claim-stream-enrollment-state.md) records which
executor journal streams an operator enrolled in one controller assignment
epoch. [ADR 0028](0028-restore-safe-executor-claim-sequence.md) gives each new
executor claim a restore-safe stream ID and strictly increasing sequence.
Neither decision alone prevents an unenrolled, revoked, delayed, duplicated, or
gapped request from reaching the controller queue.

The claim protocol must preserve response-loss recovery. If the controller has
committed an assignment or a non-assignment resolution, the exact request must
always reproduce that outcome. If it has committed neither, it must not advance
the accepted stream position because no durable outcome exists to reconcile.

Controller schema v9 may already contain leases and resolutions created before
sequenced claims existed. Those records must remain readable and reconcilable,
but they cannot establish authority for new queue assignments.

## Decision

Controller schema v10 makes stream ID and sequence part of the immutable claim
request. A sequenced request carries:

- the executor journal stream ID;
- a positive sequence allocated by that journal;
- the executor ID represented by the holder, which a deployable transport must
  bind to an independently authenticated principal;
- the controller assignment epoch; and
- the existing claim ID and lease duration.

The controller stores stream ID and sequence on every new lease and claim
resolution. Lease and resolution content identities include those fields.
Within one assignment epoch, one stream position and one claim ID can each name
only one immutable request and outcome.

For a request with no existing outcome, the controller requires an active
enrollment whose stream ID, executor ID, and assignment epoch all match. The
first accepted request for an enrollment may establish any positive baseline.
This permits an executor whose local high-water survived restore to join a new
controller epoch without replaying unavailable history. After that baseline,
only `last_sequence + 1` is accepted. Lower positions are regressions and
higher positions are gaps.

The stream position advances only in the same transaction that commits one of
these reproducible outcomes:

1. a lease for an assigned attempt; or
2. an immutable claim resolution proving that the request did not acquire
   active authority.

An empty queue response does not advance the position. The executor follows it
with `ReconcileAttemptClaim`; that operation commits an unassigned resolution
and advances the position atomically. A failed transaction consumes no
controller position.

Exact outcome lookup precedes current enrollment and sequence checks. This
keeps a committed outcome retrievable after response loss, revocation, or a
later controller restore. The request must still match every immutable field,
including stream ID and sequence. An existing active assignment from another
controller epoch is never revived as current authority.

## Legacy Boundary

A request omitting both stream ID and sequence is a legacy request. Supplying
only one is invalid.

Epoch-aware unsequenced requests may:

- retrieve an exact unsequenced lease that is still active in the current assignment
  epoch; and
- return an exact epoch-aware unsequenced resolution or, when no current
  authority exists, commit an `unassigned` or `inactive` unsequenced resolution
  without queue lookup.

Legacy requests may not acquire new queue work. A legacy `ClaimNextAttempt`
without an exact existing outcome fails closed. Schema migration does not infer
stream coordinates for old leases or resolutions. The controller application
serializes an exact retained unsequenced lease as assignment schema v2; new
sequenced leases use assignment schema v3.

An epoch-less schema-v7 resolution remains byte-stable historical evidence. A
current request necessarily names an assignment epoch, so it cannot match that
receipt and reuse of its claim ID is a conflict, as specified by
[ADR 0025](0025-restore-lineage-bound-assignment-claims.md). "Exact legacy
resolution" in this decision therefore means an epoch-aware schema-v8 or
schema-v9 resolution without stream coordinates, not an epoch-less schema-v7
receipt.

New sequenced requests cannot reuse a legacy claim ID, and legacy requests
cannot match a sequenced result.

## Persistence And Verification

Schema v10 adds nullable stream coordinates to the existing lease and resolution
tables and a materialized position row for each accepted enrollment epoch. New
rows require a complete stream position; migrated rows retain those fields as
null.

Database verification checks:

- stream fields are either both absent or both valid;
- every sequenced lease and resolution matches an enrollment with the same
  executor and epoch;
- accepted positions are positive, unique within the stream and epoch, and
  contiguous from the stored baseline;
- each materialized baseline and high-water position agrees with exactly one
  stored outcome at each position;
- no claim ID or stream position binds conflicting lease and resolution input;
- lease and resolution content identities cover stream coordinates; and
- legacy rows remain internally consistent but do not contribute to stream
  high-water state.

Controller backup, restore, migration, diagnostics, and integrity verification
include this state. Controller restore activates a new assignment epoch; old
positions remain historical and do not authorize new work in that epoch.

## Security Boundary

Enrollment and sequencing are authorization state, not peer authentication.
The transport must authenticate the caller and bind that principal to the
request executor ID before invoking this protocol. The store cannot derive
identity from request fields and does not implement certificates, key issuance,
network policy, or tenant isolation.

Revocation prevents a new position from being accepted. It does not terminate
an already issued lease; normal lease fencing and reconciliation remain the
authority boundary for in-flight work.

Accepting the first post-restore baseline proves only that the request follows
the executor's preserved local high-water mark. It does not prove that work
missing from the restored executor snapshot stopped or that its target is safe.
The quiescence and ownership boundary is defined in
[ADR 0028](0028-restore-safe-executor-claim-sequence.md).

## Implementation Evidence

The internal implementation includes controller schema v10 migration, verified
backup and restore, materialized-position verification, protocol-v3 assignment
and resolution documents, and propagation through executor assignment
acquisition. Tests cover exact and concurrent retry, first-baseline acceptance,
regression and gap rejection, absent and revoked enrollment, queue-empty
reconciliation, stale epochs, process loss on both sides of commit, migration,
restore, malformed legacy boundaries, and materialized-state corruption.

These are store and in-process application tests. No controller endpoint,
executor daemon, authenticated transport, credential lifecycle, or operator
enrollment command is provided by this decision.

## Consequences

The protocol detects rollback and gaps before queue lookup and makes every
accepted position reproducible after response loss. A restored executor can
present its preserved high-water without controller-side history import, but
may resume assignment only after the separate restore reconciliation boundary
has been satisfied.

The first accepted position in a new enrollment epoch is a baseline rather than
proof that the controller observed all prior executor claims. Claim outcome
acknowledgement and the retirement watermark are implemented separately under
[ADR 0030](0030-durable-claim-outcome-acknowledgement.md) and
[ADR 0031](0031-digest-confirmed-claim-retirement-boundary.md). Bounded
compaction, stream rotation, and authenticated network transport remain open.
