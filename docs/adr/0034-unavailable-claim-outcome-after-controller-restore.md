# ADR 0034: Unavailable Claim Outcome After Controller Restore

- Status: internal protocol implemented; operational reconciliation remains open
- Date: 2026-09-08
- Extends: [ADR 0033](0033-retirement-aware-acknowledgement-delivery.md)

## Problem

The controller can accept an executor's durable outcome acknowledgement, lose
the response, and later restore a backup made before that outcome existed.
The executor still has the exact outcome and pending acknowledgement. Neither
an acceptance receipt nor a retirement checkpoint exists in the restored
controller. Repeating delivery cannot recover those missing records.

Closing this delivery is separate from reconciling the underlying assignment
or target. An explicit negative receipt can stop repeated delivery without
inventing acceptance, retirement, or proof that an old process stopped.

## Controller Decision

`Store.AcknowledgeClaimOutcome` keeps retained acceptance and covering retirement
checkpoints authoritative. Only an otherwise missing outcome can produce
`UnavailableClaimAcknowledgementReceipt`, and only when all these checks pass
inside the same transaction snapshot:

1. The current controller epoch is content-bound to an actual restore record:
   database ID, positive restore-gate generation, restore ID, source digest,
   and activation time. It differs from the request's assignment epoch.
2. Full controller snapshot verification succeeds, including protocol state,
   accepted positions, acknowledgements, retirement, and restore dependencies.
3. If the stream has a retained owner in any epoch, it matches the holder.
4. The requested position is not inside its epoch's accepted sequence range.
5. Neither a lease nor a claim-resolution record exists for the claim ID.

A missing record inside an accepted sequence cannot be classified as ordinary
restore disagreement. Corruption and conflicting identifiers remain errors.
Unknown outcomes in the current epoch or a controller without restore lineage
still return `ErrClaimOutcomeNotFound`; delivery remains pending.

The response creates no controller row. It binds the submitted acknowledgement
and full current epoch in canonical schema
`pgdrill.controller-unavailable-claim-acknowledgement-receipt/v1`, with a
content-derived receipt ID. Parsing is strict, bounded to 16 KiB, and
byte-canonical, including the nested request and epoch.

This states that the asserted outcome is unavailable in the checked restored
snapshot. **It does not prove that the asserted outcome ever existed**, or that
the request epoch chronologically preceded the current one. The executor must
match the receipt to its own durable request and outcome. Content hashes are
not signatures or peer authentication.

This exceptional path performs full snapshot verification; it is not a cheap
polling operation. No bounded-cost network endpoint or automatic retry loop is
provided. Restoring again changes the response identity. A completed local
receipt remains immutable and cannot be replaced by the new response.

## Executor State

Schema v10 extends the acknowledgement outbox's `receipt_kind` with
`unavailable_after_restore`. The migration preserves pending, accepted, and
retired v9 rows and retains the verified backup-before-migrate boundary.
Older readers reject v10; historical backups keep their original schema.

`Journal.MarkClaimOutcomeUnavailable` uses the existing transactional receipt
commit and exact-request compare-and-swap. A pending request accepts at most
one terminal receipt. Exact retries return the same retained record; different
bytes or another receipt kind conflict. Verification checks canonical type,
request identity, digest, and discriminator on open and backup/restore.

The Go record exposes `Unavailable` and local `UnavailableAt`, separately from
acceptance and retirement fields. The historical SQL `acknowledged_at` column
stores local completion time; it is not evidence of controller acceptance.
`PendingClaimOutcomeAcknowledgement` stops returning the request, but the
original outcome, assignment, and evidence remain. Diagnostics retain an
`UnavailableClaimAcknowledgements` count. There is no acknowledgement or
administrative API to clear this discrepancy.

`claimackdelivery.Service` validates exactly one response kind and its exact
request before committing. It returns `ReconciliationRequired=true` for this
negative completion, including an exact concurrent retry. Authentication,
validation, or persistence failure does not turn the request into success.
The intake still requires an independently supplied matching principal, but
the current in-process service does not authenticate network peers.

## Authority Boundary

Completing this outbox entry does not:

- advance controller acknowledgement progress or retire a claim;
- release, renew, end, or create an assignment lease;
- alter startup observations, activate workers, or bypass the restore gate;
- prove a target or an omitted executor process stopped;
- authorize cleanup, deletion, compaction, or sequence reuse;
- produce a recovery verdict or enable unattended operation.

Operator reconciliation of controller authority, retained executor evidence,
and actual target state remains required before work resumes. A future
operator workflow must display this state as requiring reconciliation, not
count a completed outbox as successful acceptance.

## Verification

Tests use actual controller backups from before enrollment, before claim,
before acknowledgement, and after acknowledgement. They cover both assignment
and non-assignment controller outcomes, lost acceptance responses, executor
restart, principal rejection after restore, canonical and mixed replies,
claim-ID conflicts, snapshot corruption, process exit before and after local
commit, pending/completed executor backup sources, populated v7/v8/v9 upgrades,
and parser fuzzing. The original outcome remains retained after completion.

These are internal protocol tests, not a production restore rehearsal or proof
that a remote target has been reconciled.
