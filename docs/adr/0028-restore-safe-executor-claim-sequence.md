# ADR 0028: Restore-Safe Executor Claim Sequence

- Status: accepted and implemented as an internal persistence foundation
- Date: 2026-09-07

## Context

The controller enrollment ledger introduced by
[ADR 0027](0027-epoch-bound-claim-stream-enrollment-state.md) identifies an
executor claim stream by the executor journal identity. Assignment acquisition
needs a strictly increasing sequence in that stream so the controller can
reject delayed, duplicated, conflicting, and gapped claims before queue lookup.

The executor journal can be restored from one of its older verified backups.
Replacing the current SQLite database with that snapshot also replaces every
counter stored only in the snapshot. Reusing the restored counter would allow a
new claim to reuse a sequence that the controller may already have accepted.
The existing restore barrier prevents the journal from opening while recovery
is uncertain, but it does not by itself prevent this logical rollback.

Moving the counter to a second local file would avoid snapshot rollback, but it
would split claim preparation across two durability domains. A crash between
advancing that file and inserting the claim could create an unexplained gap;
reversing the order could reuse a sequence. An external monotonic service would
solve that problem but would make the self-hosted executor depend on a new
distributed system.

## Decision

Executor schema v6 stores one durable claim-stream state row. The stream ID is
the journal's existing 128-bit `journal_id`; it is not supplied by a claim
request and is not an authentication credential. The state row records the last
allocated claim sequence, the corresponding preparation time, and a
`preserved_through_sequence` boundary. The boundary is zero in an unrestored
journal. It records the highest sequence whose detailed claim row may be absent
because an older snapshot was restored while a newer high-water mark was kept.

Preparing a protocol-v3 claim performs all of the following in one serialized
SQLite transaction:

1. verifies the journal and current stream state;
2. returns the existing unresolved claim unchanged, if one exists;
3. allocates exactly `last_sequence + 1` and rejects integer exhaustion;
4. inserts the content-bound claim with stream ID and sequence; and
5. advances the stream head with a compare-and-swap update.

A failed transaction allocates no sequence. A response-loss retry reads the
same unresolved claim and does not advance the head. Resolved protocol-v1 and
protocol-v2 claims remain historical records without synthetic stream data.

### Offline restore

Normal restore still requires a verified current journal and a verified source
backup with the same journal and executor identities. Before replacement, the
restore operation reads the stream state from both. Their stream IDs and stream
creation times must agree.

The commit target carries the greater of the current and source sequence heads.
When the current head is greater, its matching preparation time is carried
forward into the restored database and `preserved_through_sequence` advances to
that head. This is a high-water mark, not a claim that all detailed local rows
up to that sequence remain present: restoring an older snapshot intentionally
restores older local detail. Claims prepared after the preserved boundary must
again be present and contiguous through the current head. A later claim starts
after the preserved head and therefore cannot reuse a sequence accepted before
the restore.

The durable restore marker records the exact target stream head, preparation
time, and preserved-history boundary. Journal replacement and stream-head
preservation are recoverable as one offline operation:

- normal `Open` remains blocked while the marker exists;
- a commit recovery accepts only the exact source snapshot before preservation
  or a fully verified journal with the recorded target stream state;
- if necessary, commit recovery reapplies the verified source and then applies
  the same target state;
- rollback recovery restores the verified pre-restore backup, including its
  original stream head; and
- the marker is removed only after the selected journal and stream state verify.

An older v1 restore marker remains recoverable under the schema version recorded
in that marker. It completes the old exact-snapshot operation first; schema
upgrade remains a separate, backup-gated action.

### Migration

Upgrade from schema v5 creates the stream state with sequence zero and the
journal creation identity. It does not infer sequence from random claim IDs or
row order. An unresolved protocol-v1 or protocol-v2 claim blocks migration,
because a pending request cannot be assigned trustworthy stream coordinates
after it may already have crossed the controller boundary. Resolved legacy
claims remain readable.

## Safety Properties

The implementation must preserve these properties:

- one committed local claim consumes exactly one sequence;
- no failed or retried local transaction creates a gap;
- an older journal backup cannot lower the durable stream head;
- a restore cannot change stream identity or executor identity;
- normal startup cannot observe a replaced snapshot before high-water
  preservation is complete;
- rollback returns to the complete pre-restore journal state;
- migration never promotes a legacy pending request into the sequenced
  protocol; and
- stream and sequence fields remain content-bound through controller assignment
  and resolution receipts.

## Boundaries

Schema v6 and restore preservation do not by themselves:

- authenticate the executor or controller transport;
- prove that work omitted by restoring an older journal snapshot has stopped;
- prove that a restore target is absent, isolated, or no longer mutable;
- by itself acknowledge outcomes or establish a retirement watermark;
- permit claim-history deletion;
- rotate or decommission a stream; or
- make it safe to run two writable copies of the same executor journal.

Enrollment and controller-side sequence enforcement are implemented separately
by [ADR 0029](0029-sequenced-claim-stream-enforcement.md). Those checks prevent
a stale stream position from acquiring new work; they do not authenticate the
caller.

Preserving a high-water mark prevents sequence reuse only. Restoring an older
snapshot can intentionally remove local claim, assignment, heartbeat, startup,
or terminal detail at or below the preserved boundary. The resulting journal
does not prove that processes represented only by the removed detail have
stopped, that their controller authority has expired, or that their targets are
safe to reuse. A deployable executor restore procedure must first quiesce every
writable copy of the old journal and then reconcile controller authority and
target ownership before assignment resumes. Successful journal verification or
`Open` is not execution authority.

Cloning a journal creates two copies of one stream and is unsupported. A stale
clone fails closed on the controller sequence boundary after the other copy
advances; that rejection is not a supported failover procedure.

## Rejected Alternatives

### Restore the sequence from the selected snapshot

Rejected because the controller may already have accepted later sequence
numbers from the same stream.

### Keep the sequence in an uncoordinated sidecar file

Rejected because claim insertion and counter allocation would not be atomic
across process loss.

### Rotate the stream after every restore

Rejected as the default because the current journal provides a verified
high-water mark and preserving it keeps outstanding controller reconciliation
addressable under one stable identity. Rotation remains a future explicit
recovery or decommission protocol for cases where lineage cannot be proven.

### Infer a sequence for existing claims during migration

Rejected because local row order does not prove controller delivery or outcome
acknowledgement.

## Controller Boundary

Controller schema v10 carries stream ID and sequence through claim acquisition,
leases, assignment snapshots, and non-assignment receipts, as specified by
[ADR 0029](0029-sequenced-claim-stream-enforcement.md). It advances the accepted
position only with an outcome that can be reproduced after response loss.

Durable outcome acknowledgement is implemented separately under
[ADR 0030](0030-durable-claim-outcome-acknowledgement.md). Authenticated
transport, restore-time process and target reconciliation, retirement
watermarks, and bounded compaction remain separate work.
