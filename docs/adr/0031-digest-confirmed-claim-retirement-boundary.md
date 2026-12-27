# ADR 0031: Digest-Confirmed Claim Retirement Boundary

- Status: accepted and implemented as an internal protocol foundation
- Date: 2026-09-07

## Context

Protocol-v3 assignment claims have a stable executor stream, a strictly
increasing sequence, an immutable controller outcome, and a durable executor
acknowledgement. The controller materializes only the contiguous acknowledged
prefix. Those properties prove that the executor committed every exact outcome
through that prefix, but they do not yet change how delayed requests are
handled.

Detailed lease and resolution rows currently remain part of response-loss
reconciliation. Removing one would prevent the controller from reproducing the
original response. A later request at the same stream position could then look
new unless a separate durable rejection boundary is consulted before queue
selection. Acknowledgement alone is not that boundary: it records delivery,
not an operator decision to replace detailed responses with a retired response.

[ADR 0026](0026-acknowledged-claim-retirement-before-compaction.md) therefore
requires retirement before any supported claim compaction.

## Decision

The controller maintains a monotonic retired prefix for every accepted claim
stream and assignment epoch. The initial value is one less than the stream
baseline. It can advance only through a contiguous acknowledged prefix and
never regresses.

Advancement is an explicit administrative operation:

1. an operator requests one exact stream, epoch, and target sequence;
2. the controller builds a canonical dry-run plan from one transaction
   snapshot;
3. the plan identifies the controller database and current assignment epoch,
   stream owner, accepted and acknowledged boundaries, previous retirement
   checkpoint, target interval, and boundary acknowledgement;
4. execution requires the exact `sha256:` plan digest;
5. the controller rebuilds and compares the plan in the mutation transaction;
6. it records one immutable, attributed checkpoint and advances the
   materialized prefix with compare-and-swap semantics; and
7. an exact retry returns the original checkpoint.

One plan advances at most 1,000 positions. A larger acknowledged prefix
requires multiple independently planned and confirmed transactions. This
keeps validation, lock duration, and failure scope bounded.

A changed database, assignment epoch, stream position, acknowledgement prefix,
retirement prefix, ownership binding, or boundary acknowledgement makes the
confirmation stale. No wall-clock cutoff or row-count threshold can advance
the prefix.

### Eligibility

Every position in the requested interval must have an exact acknowledgement.
An acknowledged non-assignment resolution is eligible because it grants no
authority. An acknowledged assignment is eligible only after its exact lease
has been durably deactivated and that claim no longer holds `leased`, `running`,
or `reconciliation_required` authority. The same attempt may already hold a
different lease; that does not reactivate the old claim. Retirement does not
make active or uncertain authority disappear. The checkpoint timestamp cannot
precede the exact acknowledgement, the lease-deactivation event that made the
interval eligible, or activation of the current controller epoch.

This eligibility check permits a rejection boundary while detailed rows remain
present. It does not prove that those rows, the attempt, report, artifacts,
audit events, startup state, or executor journal records may be deleted.

### Reject before queue lookup

For a protocol-v3 request at or below the retired prefix, the controller checks
the retirement boundary before loading detailed claim outcomes or selecting
queued work. `ClaimNextAttempt` returns a typed retired error.
`ReconcileAttemptClaim` returns a canonical retired-claim receipt.

The receipt binds:

- controller database identity and current assignment epoch;
- request assignment epoch, stream, sequence, claim, holder, and lease
  duration;
- retired prefix and immutable checkpoint identity; and
- checkpoint time.

The receipt proves that this request cannot acquire work. It does not claim to
reproduce the original assignment or non-assignment outcome. Its content
digest is integrity metadata, not authentication or authorization.

The executor may commit the receipt only against the exact pending request. A
restored older journal can therefore close that request without acquiring new
work. A retired receipt is not acknowledged again: the checkpoint already
depends on a previously committed acknowledgement for the original outcome.
Executor schema v8 gives this receipt a distinct `claim_retirement` on-disk
discriminator. Upgrade from schema v7 requires the existing verified
backup-before-migrate path; older binaries reject schema v8 instead of
misreading the new receipt as an ordinary claim resolution.

### Restore behavior

Controller backup, restore, migration, diagnostics, and full verification
include checkpoints and materialized retired prefixes. A backup predating a
checkpoint cannot invent it. A restored controller still creates a new
assignment epoch, so pre-restore requests cannot acquire post-restore work even
when a later retirement checkpoint was absent from the restored snapshot.

The retired receipt always names the current controller epoch as well as the
request epoch. A checkpoint from a historical stream remains a rejection
boundary when it survives in the restored database.

## Failure Semantics

- Planning performs no mutation.
- A missing acknowledgement, a sequence gap, or active or uncertain authority
  rejects the plan.
- An invalid or stale confirmation performs no mutation.
- Failure before commit leaves no checkpoint and no prefix advance.
- Failure after commit returns the original checkpoint on exact retry.
- Reusing a plan digest with different attribution or request content fails
  closed.
- A request above the retired prefix follows the existing detailed-outcome and
  queue path.
- A legacy or unsequenced request cannot use this protocol.

## Security Boundary

Stream enrollment and content-derived identities do not authenticate a remote
caller. A deployable transport must authenticate the executor principal, bind
it to the enrolled stream owner, protect the channel from replay and
substitution, and authorize the administrative retirement actor separately.

Retirement grants no lease, revives no assignment, deletes no record, and
weakens no post-restore reconciliation gate. Direct SQLite mutation remains
unsupported.

## Consequences

The controller gains a durable rejection boundary that can later survive
detailed claim compaction. Administrative intent and exact reviewed state are
recorded independently of acknowledgement delivery.

Physical controller compaction, rollback artifacts for deleted rows,
dependency-aware executor compaction, whole-stream decommission, packaged
operator commands, authenticated transport, and unattended scheduling remain
future work under ADR 0026.
