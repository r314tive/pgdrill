# ADR 0024: Authoritative Assignment Claim Reconciliation

- Status: accepted; restore-lineage binding extended by ADR 0025
- Date: 2026-09-05

## Context

ADR 0023 made assignment acquisition response-loss safe when `ClaimNext`
returned an assignment: the executor retained the exact request before the
controller call and could retry the same `claim_id`. It deliberately left a
request pending when the queue was empty, the request never reached the
controller, or a prior lease had already become inactive. Local time and a
transport error cannot distinguish those cases from a committed assignment.

Retrying `ClaimNext` indefinitely is also incorrect. A request that previously
observed an empty queue could acquire unrelated work added later, and a delayed
original request could race with a separate attempt to abandon its identity.
The controller needs one serializable operation that either returns authority
already committed for the exact claim or makes later acquisition by that
identity impossible in the same controller state.

## Decision

Controller schema v7 adds an append-only assignment-claim resolution ledger and
a monotonic resolution head. `ReconcileAttemptClaim` accepts the same immutable
`claim_id`, holder, and lease duration as `ClaimNextAttempt` and commits one of
two outcomes:

1. If the exact claim has a currently active leased or running attempt, return
   that attempt without creating a resolution row.
2. Otherwise, return an immutable resolution receipt and insert a tombstone for
   the exact claim identity.

The receipt disposition is `unassigned` when the claim never acquired a lease,
or `inactive` when a historical lease ended through a release, expiry, or
terminal event. An inactive receipt binds the immutable original lease and the
specific authority-ending event. Every receipt contains the controller
database identity, global resolution sequence, exact request, disposition,
resolution time, and a SHA-256 content identity. The identity is an integrity
binding, not a signature.

`ClaimNextAttempt` checks the same ledger before reading or creating a lease.
Both operations use serializable transactions. Whichever transaction commits
first therefore determines the exact result:

- a committed lease is returned by reconciliation; or
- a committed resolution makes the same `claim_id` ineligible for a later
  lease.

Executor schema v4 extends each durable assignment-claim row to exactly one of
three shapes:

- `pending`: no controller outcome has been committed locally;
- `assignment`: the row references the matching admitted assignment; or
- `claim_resolution`: the row retains the controller's canonical receipt,
  receipt digest, and local commit time.

`ResolveAssignmentClaim` accepts only evidence matching the pending claim's
identity, holder, and lease duration. It validates and hashes the canonical
receipt before committing it. Exact retries return the retained record;
different evidence, an admitted assignment, a missing request, or a malformed
receipt fails closed. Direct and claimed assignment admission reject a
`claim_id` already closed by controller evidence.

Schema v3 to v4 migration preserves pending and assignment-bound rows. As with
other executor migrations, upgrade requires a separately published and
verified pre-upgrade backup. A version-aware verifier reads the immutable v3
format only for backup and migration validation; normal open does not operate
an older journal.

`assignmentacquire.Service.AcquireOne` remains a bounded operation:

1. Prepare a new durable claim or load the one pending claim.
2. Send `ClaimNext` only for a newly prepared claim.
3. If that call returns an assignment, validate and admit it.
4. If it reports an empty queue, immediately reconcile the same claim.
5. If the request was already pending after an earlier error or process loss,
   reconcile it instead of sending `ClaimNext` again.
6. Admit an active assignment only while it still represents the original
   newly leased snapshot, or commit its resolution receipt locally. If the
   assignment has already advanced through start or renewal, fail closed and
   leave the claim pending for a separate execution-reconciliation path.

The service is configured with the expected controller database identity and
rejects a resolution receipt from another database. Assignment schema v2 and
executor claim protocol v2, added by
[ADR 0025](0025-restore-lineage-bound-assignment-claims.md), also bind the
controller assignment epoch. Trust still depends on an independently
authenticated controller client boundary.

## Failure Semantics

| Failure point | Durable state | Next bounded call |
| --- | --- | --- |
| Before local claim preparation commits | No claim | Prepare a new claim |
| After local preparation, before controller call | Pending claim | Reconcile; do not issue `ClaimNext` again |
| Controller commits a lease but its response is lost | Controller lease and local pending claim | Reconciliation returns the same active assignment; local admission succeeds only while it remains the original newly leased snapshot |
| The assignment starts or renews before local admission | Advanced controller authority and local pending claim | Reject retrospective admission and require execution reconciliation |
| Controller receives no claim, or reports an empty queue | Local pending claim | Reconciliation commits an `unassigned` tombstone and receipt |
| Historical claim authority already ended | Local pending claim and controller lease history | Reconciliation commits an `inactive` receipt linked to the ending event |
| Controller resolution response is lost | Controller tombstone and local pending claim | Exact reconciliation returns the same receipt |
| Local assignment or receipt commit fails before commit | Local claim remains pending | Repeat reconciliation |
| Local commit succeeds but its response is lost | Assignment or receipt is durable | Exact local retry returns the original record |
| Receipt identity, request, or configured controller identity differs | Local claim remains pending | Diagnose the controller boundary; do not accept the result |

## Integrity And Retention

Controller verification checks contiguous resolution sequence, receipt content
identity, exact request binding, lease history, authority-ending event, and the
absence of a lease for an `unassigned` tombstone. Controller backup and schema
v6 to v7 upgrade include the ledger.

Executor verification checks the exclusive row shape, canonical receipt and
digest, request match, causal timestamps, assignment exclusion, journal holder,
and the single-pending-request invariant. Backup and restore retain both
assignment and non-assignment outcomes. The executor journal currently retains
at most 10,000 claim rows and has no claim-history compaction operation. An
unattended polling process must not be shipped until retention and operator
diagnostics have an explicit lifecycle.

## Subsequent Restore Boundary

This decision originally established only same-lineage safety. Restoring a
controller backup created before a tombstone can remove that tombstone while
retaining the database identity.

[ADR 0025](0025-restore-lineage-bound-assignment-claims.md) closes that internal
gap by deriving an assignment epoch from the current restore lineage, binding
new controller requests, assignments, receipts, and executor claims to it, and
preventing a delayed pre-restore request from acquiring post-restore work. This
still does not provide authenticated transport, a deployable controller, or an
unattended executor.

## Security Boundary

The protocol prevents ambiguous local abandonment and same-state delayed claim
reuse. It does not authenticate either peer. The transport must authenticate
and authorize the executor holder independently, protect integrity and replay
at the protocol boundary, and bind the response to the configured controller.

Receipts and executor claim rows are secret-free. They contain operational
identity, timing, and lifecycle evidence, but no provider credential, backup
payload, WAL, restored data, SQL result, or engine report body. SHA-256 fields
detect disagreement and corruption; they do not protect against a privileged
actor who can rewrite the state and all of its digests.

## Explicit Non-Goals

This decision does not implement:

- automatic executor epoch refresh or fleet-wide claim convergence;
- a continuous polling loop, dynamic post-startup admission, daemon, or service
  manager integration;
- remote transport, enrollment, authentication, authorization, drain,
  revocation, or credential rotation;
- target-side fencing, secret resolution, engine invocation, cleanup, or
  process reattachment;
- claim-history compaction or retention administration; or
- a recovery verdict, supported deployment profile, availability claim, or
  commercial entitlement check.

## Verification Evidence

Tests cover both transaction orderings between claim and resolution, exact and
conflicting retries, active and inactive leases, rejection after execution
start, release/expiry/terminal event
binding, empty queues, response loss, process termination before and after
commit, executor restart, concurrent reconciliation, controller identity
mismatch, schema upgrades, backup verification, parser fuzzing, storage
corruption, cancellation, and direct-admission bypass.

## Promotion Criteria

The restore-lineage criterion is implemented internally by
[ADR 0025](0025-restore-lineage-bound-assignment-claims.md). Before this
protocol is used by a supported unattended executor:

1. authenticate controller and executor identities and authorize the holder;
2. define bounded claim retention, compaction, backup, restore, and diagnostics;
3. integrate acquisition with dynamic worker ownership without mutating an
   active fixed startup snapshot;
4. distribute and validate lease, poll, retry, clock, and epoch-refresh policy;
5. enforce fencing at the target and reconcile retained running work; and
6. repeat the partition, rollback, process-loss, migration, and corruption
   campaign through the eventual wire protocol and packaged processes.
