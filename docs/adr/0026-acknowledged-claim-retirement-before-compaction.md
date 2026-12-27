# ADR 0026: Acknowledged Claim Retirement Before Compaction

- Status: accepted design constraint; acknowledgement and retirement watermark implemented internally; compaction open
- Date: 2026-09-07

## Context

The controller and executor retain assignment-claim history for correctness,
not only for diagnostics.

An unassigned or inactive controller resolution is a durable tombstone. It is
read in the same serialized acquisition path as `ClaimNextAttempt` and prevents
a delayed request with the same claim identity from acquiring work later. The
executor retains the matching controller receipt so a response-loss retry can
be reconciled exactly. A claim that produced an assignment is also linked to
durable assignment, lease, heartbeat, lifecycle, and startup state.

Deleting one of these records merely because it is old would remove protocol
state. A legacy claim could then look new and acquire a different queued
attempt. For a sequenced claim, the retained stream position rejects replay but
cannot reproduce the deleted outcome, so an executor recovering from response
loss could no longer close its pending request. Deleting both the outcome and
position would also remove the replay boundary. Wall-clock age or a transport
timeout does not prove that every old request and response has disappeared.

The current executor journal therefore has a hard limit of 10,000 retained
assignment claims and fails closed when the limit is reached. The controller
resolution ledger remains append-only and its verification requires a complete
contiguous sequence. Neither behavior is a finished retention mechanism, but
silently deleting rows would be less safe.

## Decision

No controller claim resolution or executor assignment claim may be deleted
merely because of age or row count under the current protocol. No
assignment-linked record may be removed as a side effect of claim compaction
without satisfying its own retention policy. Supported compaction requires a
new versioned retirement protocol with all of the following properties.

### Stable claim stream

Every new claim belongs to an authenticated executor claim stream identified by
at least:

- controller database identity;
- assignment epoch;
- enrolled executor identity;
- durable claim-stream identity; and
- a strictly increasing claim sequence allocated by the executor journal.

The journal must preserve a non-regressing sequence high-water mark across
backup, restore, migration, and process loss. Restoring an older snapshot must
carry the newer durable high-water mark forward or establish a separately
enrolled replacement stream before another claim is prepared. A claim
identifier remains content-bound and unique, but randomness alone is not a
retirement boundary. Legacy claims without this stream and sequence cannot be
inferred into the new protocol. The executor-side restore contract is specified
by [ADR 0028](0028-restore-safe-executor-claim-sequence.md).

### Durable executor acknowledgement

The executor may acknowledge a claim outcome only after it has transactionally
committed the exact assignment or canonical controller resolution. The
acknowledgement binds the claim stream, sequence, claim identity, outcome kind,
and outcome digest. It is authenticated separately from those content digests
and is idempotent under request or response loss.

Acknowledgement means that the executor no longer needs the original controller
response to resolve that claim. It does not mean that an assignment is
terminal, that its target is clean, or that associated lifecycle evidence can
be removed.

### Controller retirement watermark

The controller records only a contiguous acknowledged prefix for each claim
stream. It must reject every acquisition or reconciliation request at or below
the retired prefix before consulting the queue, even after detailed claim rows
have been compacted. Gaps never advance the prefix.

The watermark is durable controller protocol state. It is included in
verification, backup, restore, migration, and assignment-epoch derivation or
validation as required by the final schema. It cannot be reconstructed from a
retention timestamp.

A versioned retired-claim response may replace the original detailed receipt
only after the acknowledgement is committed. That response must bind the
controller identity, claim stream, retired prefix, current assignment epoch,
and retirement checkpoint. It grants no lease or execution authority.

### Dependency-aware compaction

Compaction is a bounded administrative transaction, not background best effort.
Before deleting detailed records, it must prove that:

1. the claim is within the controller's contiguous acknowledged prefix;
2. no pending executor request or response depends on its detailed receipt;
3. the claim has no active lease or retained startup authority;
4. an assignment-producing claim is also eligible under the separate attempt,
   report, artifact, and audit retention policies;
5. no post-restore reconciliation subject references the row; and
6. every retained aggregate and foreign-key invariant remains verifiable.

The operation first produces a dry-run plan with controller identity, claim
stream, sequence interval, row counts, dependency counts, and a deterministic
plan digest. Execution requires explicit confirmation of that digest, creates a
verified rollback artifact, applies a bounded batch, verifies the resulting
database, and records an immutable retirement checkpoint. A retry with the same
plan identity is exact; changed state requires a new plan.

Controller compaction precedes executor compaction. The executor removes a
resolved local claim only after it has received and committed the exact
controller acknowledgement receipt. Assignment-linked local records remain
until the assignment lifecycle has independently crossed its retention
boundary.

### Restore and decommission behavior

A controller restore continues to create a new assignment epoch. Claims from a
different epoch cannot acquire work even if the restored backup predates their
retirement watermark. The restored controller still completes the ordered
execution, ownership, and report reconciliation gate before assignment resumes.

Retiring an executor, deleting its journal, or abandoning a legacy claim stream
is a separate authenticated decommission operation. It requires proof that no
active authority or owned target remains and records a durable controller-side
deny boundary. Deleting a journal file is not such proof.

## Safety Properties

The finished protocol must preserve these properties after compaction:

- a delayed acknowledged claim cannot acquire a new assignment;
- an unacknowledged claim retains the exact response required after process or
  network loss;
- a sequence gap cannot be hidden by a later acknowledgement;
- controller restore cannot reactivate a pre-restore claim;
- deleting executor state cannot remove the controller's rejection boundary;
- active or reconciliation-required authority cannot become retention-eligible;
  and
- a maintenance retry cannot delete a different set of rows than the reviewed
  dry-run plan.

## Rejected Alternatives

### Delete resolutions after a fixed time

Rejected because time does not bound delayed delivery, offline executors,
restored snapshots, or operator retries.

### Keep only the most recent number of random claim IDs

Rejected because identifier entropy prevents accidental collision but does not
reject an authentic delayed request whose tombstone was deleted.

### Delete a controller receipt as soon as the executor stores it

Rejected because the controller has no durable proof of that local commit until
an authenticated acknowledgement is itself committed.

### Compact the executor first

Rejected because response loss can leave the controller uncertain whether the
executor durably accepted the outcome. It also risks removing assignment-linked
startup and recovery state before controller dependencies are terminal.

### Rely only on assignment epoch changes

Rejected because ordinary compaction occurs within a stable epoch. An epoch
change protects restore lineage; it is not a per-executor acknowledgement
watermark.

### Allow manual SQL deletion as an operator escape hatch

Rejected because it bypasses dependency checks, rollback construction,
verification, and the durable rejection boundary. Reaching the current limit is
an explicit operational failure until the supported protocol exists.

## Compatibility

Controller schema v9 adds the epoch-bound enrollment state described by
[ADR 0027](0027-epoch-bound-claim-stream-enrollment-state.md). Executor schema
v6 allocates and preserves the restore-safe stream position described by
[ADR 0028](0028-restore-safe-executor-claim-sequence.md). Controller schema v10
requires active enrollment and an exact next sequence for new assignment claims
as described by [ADR 0029](0029-sequenced-claim-stream-enforcement.md).
Controller schema v11 and executor schema v7 add exact claim-outcome
acknowledgement requests, immutable controller receipts, and a contiguous
acknowledged prefix as described by
[ADR 0030](0030-durable-claim-outcome-acknowledgement.md).
Controller schema v12 adds the monotonic retirement prefix and immutable
digest-confirmed checkpoints. Executor schema v8 stores exact retired-request
receipts under a distinct discriminator, as described by
[ADR 0031](0031-digest-confirmed-claim-retirement-boundary.md).

These internal persistence checks do not authenticate a remote peer. Existing
legacy claims and resolutions stay readable and are not automatically promoted
into the sequenced claim stream. The acknowledged prefix is evidence that the
executor committed exact outcomes; only a separate explicit retirement
checkpoint advances the rejection boundary. Neither boundary permits deletion.
Dependency-aware controller and executor compaction are not implemented.
The current read-only dependency assessment and remaining deletion protocol
are specified in [ADR 0032](0032-verified-claim-compaction-assessment.md). Its
digest is not a compaction approval token.

Legacy claims may be retained indefinitely, closed under their original
protocol, or retired only by a separately reviewed whole-stream decommission
procedure. A migration must never assign a synthetic sequence and treat it as
evidence that an executor acknowledged an old outcome.

## Implementation Sequence

1. persist epoch-bound enrollment, revocation, and stable claim-stream identity
   (implemented internally); authenticate the executor through a deployable
   transport (open);
2. add restore-safe executor sequencing, enforce active enrollment and the exact
   next position at assignment, and preserve exact legacy boundaries
   (implemented internally);
3. add content-bound acknowledgement requests, controller receipts, and
   contiguous acknowledgement progress (implemented internally);
4. add controller retirement watermarks and reject-before-queue semantics
   (implemented internally under [ADR 0031](0031-digest-confirmed-claim-retirement-boundary.md));
5. extend backup, restore, corruption, rollback, and delayed-message campaigns
   across the retirement protocol (implemented for the in-process stores;
   transport partition testing remains open);
6. implement dry-run, digest-confirmed bounded controller compaction;
7. implement dependency-aware executor compaction; and
8. expose diagnostics, capacity warnings, audit records, and documented
   decommission recovery through supported operator commands.

Each step must be independently fail-closed. A schema containing a deletion
command without the earlier identity, acknowledgement, and watermark steps is
not a partial implementation of this decision.

## Current Operational Consequence

There is no supported claim-history pruning command. The internal controller
API can advance an exact digest-confirmed retirement prefix in batches of at
most 1,000 acknowledged positions. This changes delayed-request handling but
deletes no controller or executor record. No CLI, authenticated administrative
endpoint, or unattended retirement process is provided.

Operators must still monitor the executor assignment-claim count and its
10,000-record limit through journal diagnostics. Reaching the limit blocks new
claim preparation and requires an upgrade or an explicitly reviewed recovery
decision; direct database edits are unsupported.

Controller diagnostics expose claim-resolution, acknowledgement, and retirement
checkpoint counts plus acknowledged positions still awaiting retirement. There
is no automatic retention policy, and detailed controller rows remain
append-only until dependency-aware compaction is implemented. An acknowledged
or retired prefix is not permission to prune rows directly.

## Promotion Criteria

Claim and journal retention may be marked implemented only after packaged
controller and executor processes prove:

1. authenticated identity and revocation for the claim stream;
2. exact acknowledgement under request loss, response loss, restart, rollback,
   duplicate delivery, reordering, and partition;
3. rejection of every delayed request at or below a compacted watermark;
4. safe controller restore from backups before and after acknowledgement and
   compaction;
5. dependency-safe treatment of assignment, heartbeat, terminal report,
   artifact, and startup state;
6. verified rollback and exact retry for bounded maintenance batches; and
7. operator diagnostics and recovery that require no direct SQLite mutation.
