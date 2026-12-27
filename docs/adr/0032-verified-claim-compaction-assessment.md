# ADR 0032: Verified Claim Compaction Assessment

- Status: read-only assessment implemented; deletion protocol open
- Date: 2026-09-08

## Context

[ADR 0026](0026-acknowledged-claim-retirement-before-compaction.md) requires
controller compaction before executor compaction. The retirement watermark
from [ADR 0031](0031-digest-confirmed-claim-retirement-boundary.md) prevents an
old request from acquiring work, but the current database still needs detailed
records to verify accepted sequences, acknowledgement receipts, retirement
intervals, and attempt history.

Deletion cannot be implemented as a range of SQL `DELETE` statements behind
the retirement watermark. There are several independent dependencies:

- an acknowledged assignment can still have active or uncertain authority;
- a deactivated claim remains linked to attempt events, heartbeat receipts,
  and possibly an inactive resolution;
- a terminal attempt remains a terminal-report reconciliation subject;
- an attempt with an `execution_started` event remains an owned-resource
  reconciliation subject, including after terminal completion;
- acknowledgement heads and retirement checkpoint boundaries have foreign
  keys to exact acknowledgement records; and
- the global resolution ledger and per-stream accepted positions currently
  require contiguous detailed history. Compacting one stream creates holes
  in the interleaved global sequence unless the verifier gains a replacement
  proof for those exact holes.

Age, revocation, a passed report, and lease release do not satisfy all of these
dependencies. External executor startup records, reports, artifact retention
classes, and audit policies cannot be inferred from controller rows alone.

## Decision

The response-loss prerequisite for pending acknowledgement delivery is covered
by [ADR 0033](0033-retirement-aware-acknowledgement-delivery.md). Its distinct
retired-position response closes delivery without needing the detailed
acceptance row. It does not remove the verification dependencies below.

The controller exposes `Store.AssessClaimCompaction` as an internal read-only
dependency assessment. It is intentionally distinct from an executable plan.

The request names a stream, its assignment epoch, and an inclusive interval of
at most 1,000 accepted positions. Non-one baselines and the maximum signed
64-bit sequence are supported. Unknown streams, out-of-range intervals, and
legacy requests without stream coordinates are rejected rather than omitted.

The operation verifies the complete current database and reads its dependencies
from the same transaction snapshot. Store open, explicit verification, upgrade
verification, and assessment use the same current-schema verifier. A corrupt
acknowledgement or retirement ledger is therefore rejected at open, not only
when an operator later invokes `Verify`.

The result binds:

- controller database identity and current assignment epoch;
- stream owner, enrollment/revocation event identities, and status;
- the exact interval and accepted, acknowledged, and retired positions;
- the current retirement checkpoint and restore-gate content digest;
- exact claim, outcome, acknowledgement, and inactive-resolution identities;
- linked attempt identity, current state, and last event position; and
- counts and ordered content digests of attempt events, claim heartbeats, and
  retirement checkpoints referencing the acknowledgement.

Reference counts describe dependencies of each claim. They are not unique
deletion-row counts: two claims for the same attempt share its event history.
Output is bounded, but full database verification and reference hashing still
read retained history. This is an administrative inspection, not a cheap
polling endpoint or a constant-time operation.

### Retain reasons

| Reason | Meaning |
| --- | --- |
| `outcome_not_acknowledged` | No durable acknowledgement exists for this outcome. |
| `outside_acknowledged_prefix` | Earlier missing acknowledgements prevent contiguous progress through this position. |
| `claim_not_retired` | The durable rejection watermark does not cover this claim. |
| `acknowledgement_head_reference` | The acknowledgement position directly references this receipt. |
| `retirement_boundary_reference` | One or more immutable retirement checkpoints directly reference this receipt. |
| `assignment_lifecycle_retained` | An assignment-producing claim still belongs to retained attempt history; its independent lifecycle retention policy is not implemented. |
| `execution_authority_retained` | This exact claim still holds leased, running, or reconciliation-required authority. |
| `owned_resource_subject_retained` | The linked attempt crossed execution start and remains an ownership-reconciliation subject. |
| `terminal_report_subject_retained` | The linked attempt retains an authoritative terminal-report reference. |

Reasons are sorted and are not mutually exclusive. A historical claim whose
attempt now holds a different lease is not labelled as holding that newer
lease, but its attempt lifecycle remains protected.

An empty reason list identifies only the absence of these observed per-claim
dependencies. It is **not permission to delete**. The assessment digest is
integrity metadata, not an authenticated principal, an approval token, or an
input to any mutation endpoint. The schema is
`pgdrill.controller-claim-compaction-assessment/v1`; there is no apply operation
for this schema.

## Remaining Deletion Protocol

Before adding physical controller compaction:

1. Define immutable compacted-span evidence for the per-stream accepted and
   acknowledged intervals and the affected global resolution positions. It
   must distinguish a reviewed omission from corruption without allocating
   one new permanent tombstone for every removed row.
2. Define the migration of acknowledgement-head and retirement-boundary
   references, and reject the new schema from old binaries. Neither disabling
   foreign keys nor silently skipping absent receipts is acceptable.
3. Build a separate exact deletion plan from a verified snapshot. Include
   all affected identities and dependency sets, and reject active authority,
   unacknowledged outcomes, changed state, and missing retention decisions.
4. Hold the maintenance boundary across a verified rollback backup and the
   bounded transaction. Record immutable attributed completion, verify before
   commit, and make response-loss retries return the original result without
   deleting a different interval.
5. Prove delayed-request rejection, corruption detection, rollback, old-backup
   restore, migration, and process-loss behavior with detailed rows absent.
6. Only then add executor compaction, preserving stream high-water, exact
   controller receipt evidence, and independent assignment/startup retention.

The current assessment makes no decision about deleting external reports,
artifacts, backup-provider data, or recovery targets. It creates no backup,
checkpoint, schema migration, command, daemon, or authenticated endpoint.
