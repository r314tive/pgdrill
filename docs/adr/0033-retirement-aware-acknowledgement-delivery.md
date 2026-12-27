# ADR 0033: Retirement-Aware Acknowledgement Delivery

- Status: internal protocol implemented; physical compaction remains open
- Date: 2026-09-08

## Problem

An executor can durably store a claim outcome and send its acknowledgement,
then lose the controller's acceptance response. The controller may subsequently
retire that acknowledged position while the executor still has a pending
acknowledgement outbox entry.

The retired-request receipt from [ADR 0031](0031-digest-confirmed-claim-retirement-boundary.md)
closes unresolved assignment requests, not this second outbox. Deleting the
acceptance receipt would otherwise strand delivery on an outcome lookup that
can no longer succeed. Current schemas retain those details, so this is a
compaction prerequisite, not a claim that deployed data was already lost.

An acknowledgement of the acknowledgement would move the same response-loss
problem one step further. Permanent per-request tombstones would also prevent
bounded protocol-history storage.

## Controller Response

`Store.AcknowledgeClaimOutcome` validates the request and controller database
identity, then checks its stream, assignment epoch, sequence, owner, and durable
retirement checkpoint before looking for detailed acceptance or outcome rows.

- Outside the retired prefix, existing acceptance and exact-retry semantics
  remain unchanged. Missing outcomes cannot advance acknowledgement progress.
- Inside the retired prefix, the controller returns
  `RetiredClaimAcknowledgementReceipt` without changing any row. The response
  binds the submitted acknowledgement, current controller epoch, retired
  high-water mark, checkpoint identity, and checkpoint time.
- The result contains exactly one kind. A retired response cannot carry an
  acceptance receipt or `Created=true`.

The canonical internal schema is
`pgdrill.controller-retired-claim-acknowledgement-receipt/v1`. Parsing is bounded,
strict, and byte-canonical, including the nested acknowledgement request.

This is **closure of delivery, not acceptance of the claimed outcome**. The
original per-position outcome is deliberately not consulted. A well-formed
different request for the same retired position and owner therefore receives
its own negative receipt, not proof that its asserted outcome ever occurred.
The executor still requires an exact match to its durable outbound request.

The current checkpoint may advance between retries, and controller restore may
change the current epoch. A new receipt can consequently differ; it cannot
overwrite an already committed local result. The request's original assignment
epoch remains unchanged. No response grants new work, renews a lease, advances
acknowledgement progress, or authorizes deletion.

If a restored controller snapshot predates the position or its retirement
checkpoint, this response cannot reconstruct missing history.
[ADR 0034](0034-unavailable-claim-outcome-after-controller-restore.md) defines a
separate negative completion for a missing outcome in a verified restored
snapshot. It stops delivery but preserves a visible reconciliation requirement;
it is neither acceptance nor retirement. Missing outcomes that do not meet
those checks still return an error and leave delivery pending.

## Executor Journal

Schema v9 adds an explicit `receipt_kind` to the existing acknowledgement
outbox. Historical v7/v8 rows migrate as ordinary acknowledgements; their
payloads, identifiers, times, and pending state are preserved. Upgrade retains
the verified backup-before-migrate boundary. Older readers reject schema v9.

`Journal.RetireClaimOutcomeAcknowledgement` commits the matching retirement
receipt through the same transactional, compare-and-swap boundary as normal
acceptance. Exactly one terminal receipt is retained. Exact retries return it
unchanged; a different receipt or a switch between kinds is a conflict.

The Go record exposes `Retirement` and local `RetiredAt` separately from
`Receipt` and `AcknowledgedAt`. The historical SQL column `acknowledged_at`
stores the local completion time for either kind; `receipt_kind` determines
its meaning. Controller checkpoint time remains inside the canonical receipt.
Cross-machine clock ordering is not used to grant authority.

Retirement removes the request from pending delivery but leaves its original
claim outcome and any assignment intact. Diagnostics report retired
acknowledgements separately. Verification and open reject a receipt whose
canonical type disagrees with its persisted discriminator.

## Delivery and Recovery

The one-step `claimackdelivery.Service` validates the exclusive result and the
exact pending request before committing either receipt kind. Transport or
validation failure leaves the request pending. A completed outbox entry is not
delivered again. A delayed competing response cannot replace committed evidence.

Tests cover controller response loss followed by retirement and executor
restart, process exit before and after local commit, concurrent ordinary retry,
pending and retired backup sources, controller restore with a changed epoch,
populated v7/v8 upgrades, malformed and mixed responses, wrong owners, request
mismatches, corruption at open, and canonical parser fuzzing.

## Remaining Boundary

This change neither compacts history nor frees the executor's retained-claim
capacity. [ADR 0032](0032-verified-claim-compaction-assessment.md) still requires
compacted-span evidence, a replacement verifier for omitted sequence ranges,
rollback-backed mutation, and independent lifecycle retention for assignments,
reports, artifacts, ownership subjects, and audit records.

All APIs here are internal. Hashes bind content, not identity or authorization;
the supplied principal is not network authentication. There is no supported
wire endpoint, daemon, unattended delivery loop, administrative CLI, or claim
that an old executor snapshot proves omitted work has stopped.
