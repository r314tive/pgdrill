# ADR 0025: Restore-Lineage-Bound Assignment Claims

- Status: accepted; internal controller and executor foundation implemented
- Date: 2026-09-07

## Context

ADR 0024 made assignment acquisition and claim reconciliation unambiguous
within one controller state lineage. The controller either retained the active
lease for an exact claim or committed a resolution that prevented that claim
from acquiring work later.

An offline controller restore can replace the database with an earlier
snapshot. The database identity remains the same, but claim-resolution rows and
leases committed after the snapshot may disappear. The post-restore
reconciliation gate prevents assignment while external execution, ownership,
and report state is unresolved, but completing that gate alone did not identify
the new assignment lineage. A delayed `ClaimNext` request created before the
restore could therefore arrive after the gate completed and acquire an attempt
that belonged to the restored state.

The controller and every durable executor claim need a common identity that
changes when a restore publishes a new lineage, remains stable while its gate
is reconciled, and does not require a second mutable epoch counter.

## Decision

The controller derives one content-bound assignment epoch from authoritative
durable state:

- the controller database identity;
- the latest restore-gate generation;
- the restore identity and verified source-backup digest when a gate exists;
  and
- the database creation time for the genesis lineage, or gate creation time for
  a restored lineage.

The canonical `pgdrill.controller-assignment-epoch/v1` envelope is hashed with
SHA-256. The resulting raw digest is the epoch ID. No extra mutable epoch table
or independently incremented counter is introduced.

The genesis epoch has gate generation zero and no restore identity. Publishing
a successful offline restore gate creates a different epoch as part of the
restore's durable database replacement and gate-publication boundary. Completing
that gate does not change the epoch. A failed restore that rolls back, including
an explicit rollback after process loss, retains the prior epoch.

Controller schema v8 adds `claim_epoch` and `controller_epoch` to assignment
claim resolutions. New requests and receipts use the following rules:

1. `ClaimNextAttempt` accepts only the current epoch. A stale request returns
   `ErrAttemptEpochMismatch` before it can read or acquire queued work.
2. `ReconcileAttemptClaim` may close a stale request, but it cannot assign work
   to it. The receipt records both the claim's epoch and the current controller
   epoch. If the restored snapshot already contains the matching epoch-aware
   tombstone, the controller deterministically confirms that immutable row for
   the current epoch without rewriting the append-only ledger. Its sequence and
   `resolved_at` remain the original claim-closure coordinates;
   `controller_epoch` identifies the lineage that returned the confirmation,
   not a second closure event.
3. An active lease collision from another epoch fails closed rather than being
   converted into an assignment or tombstone.
4. A current request cannot reuse a legacy receipt that has no epoch, even when
   the claim ID, holder, and lease duration match.
5. Assignments carry the controller database and epoch identity that produced
   them.

Executor schema v5 adds a versioned claim protocol plus the controller database
and assignment epoch to every new durable claim. The journal admits only an
assignment or controller receipt that matches that retained identity. A claim
prepared before controller rollback therefore remains bound to its old epoch
after executor restart and can only be reconciled closed; it cannot be silently
retargeted to the restored controller lineage.

## Safety Properties

For an epoch-bound claim `C` and current controller epoch `E`:

- `ClaimNext(C)` can acquire work only when `C.epoch == E`;
- changing the controller to a restored lineage invalidates every uncommitted
  pre-restore `ClaimNext` request;
- reconciliation of an invalidated request may publish closure evidence but
  cannot grant authority;
- completion of the restore gate does not reactivate an old request; and
- controller and executor retries preserve the original claim epoch rather
  than replacing it with current configuration.

This boundary supplements the restore gate. It does not replace execution-state
or owned-resource reconciliation: the gate still blocks all assignment until
those independent authorities are safe.

## Failure Semantics

| Failure point | Durable result | Required continuation |
| --- | --- | --- |
| Restore fails before replacement or rolls back automatically | Prior database and prior epoch | Continue under the prior lineage after ordinary verification |
| Process exits after replacement but operator selects rollback | Rollback database and prior epoch | Reopen and verify the prior lineage |
| Restore commits and publishes its gate | Restored database and new epoch; assignment blocked | Complete the ordered restore requirements |
| Old `ClaimNext` arrives while the gate is pending | Restore-gate rejection | Retry reconciliation only after the gate permits controller operations |
| Old `ClaimNext` arrives after gate completion | `ErrAttemptEpochMismatch`; no lease | Reconcile the retained old claim |
| Old reconciliation arrives after gate completion | Epoch-bound resolution with old claim epoch and current controller epoch | Commit the matching receipt in the executor journal |
| Restored snapshot already contains the claim tombstone | Append-only row, sequence, and original closure time remain unchanged; controller returns a deterministic confirmation bound to the current epoch | Commit that current-epoch confirmation; exact retries reproduce it |
| Current request collides with a legacy epoch-less receipt | Conflict; no lease | Diagnose identity collision; do not accept the legacy receipt |
| Executor loses the response before local commit | Original epoch-bound claim remains pending | Repeat reconciliation with the retained claim, not refreshed configuration |

## Compatibility And Migration

Controller schema v7 receipts remain readable and are preserved byte-for-byte
through the v8 migration. They remain historical evidence only and cannot
resolve a current epoch-bound request.

An epoch-aware receipt restored from a schema v8 backup remains the immutable
ledger fact for its claim. Reconciliation derives a current-epoch confirmation
from that fact when necessary. It neither updates the stored receipt nor
reopens the claim identity.

Resolved executor schema v4 claims remain readable after migration to schema
v5. A pending schema v4 claim has no controller epoch and cannot be safely
upgraded or inferred. Upgrade fails with `ErrAssignmentClaimEpochRequired` and
retains the verified pre-upgrade backup and unchanged source journal. An
operator must resolve that legacy ambiguity under the old binary and controller
state or deliberately retire the journal through a separately defined recovery
procedure.

Assignment snapshots and claim-resolution parsers continue to accept their
canonical historical schemas for verification and migration. Current producers
emit the epoch-bound schemas.

## Security Boundary

The database ID, epoch ID, assignment digest, receipt ID, and other SHA-256
values are integrity and disagreement checks. They are not signatures,
credentials, or peer authentication. A privileged actor able to replace the
database and recompute every digest remains outside this protection.

The protocol still requires an independently authenticated and authorized
controller/executor transport before remote deployment. A configured executor
also needs a controlled way to learn a newly committed epoch. It rejects a
response whose current controller epoch differs from that configuration, while
an existing durable claim keeps its original claim epoch for reconciliation.
Replacing the epoch in that claim is never allowed.

## Explicit Non-Goals

This decision does not implement:

- a controller or executor daemon, continuous polling, or post-startup dynamic
  admission;
- remote transport, enrollment, authentication, authorization, revocation, or
  credential rotation;
- automatic executor configuration refresh after an epoch change;
- target-side fencing, production observers, resource cleanup, or process
  reattachment;
- claim-history compaction and retention administration; or
- a recovery verdict, supported deployment profile, or availability claim.

## Verification Evidence

Tests cover genesis and restored epochs, stable identity after gate completion,
failed restore rollback, explicit rollback before and after gate publication,
delayed pre-restore claims, current post-restore acquisition, stale-claim
closure, current-epoch confirmation of a tombstone already present in the
restore source, controller and executor schema migration, exact retry, response
and process loss, stale executor configuration, legacy receipt isolation,
storage constraints, malformed identity, canonical parsing, backup
verification, and ordinary-open corruption checks.

These are repository-local internal protocol tests. They are not remote
transport, packaged-process, operator, or production evidence.

## Promotion Criteria

Before this boundary is used by a supported unattended executor:

1. authenticate controller and executor identities and authorize every holder;
2. distribute and refresh controller epoch state without rewriting a pending
   claim or admitting work into an active fixed startup batch;
3. implement the acknowledged claim-retirement protocol, bounded compaction,
   diagnostics, backup, restore, and operator recovery defined in
   [ADR 0026](0026-acknowledged-claim-retirement-before-compaction.md);
4. enforce fencing or isolation at the target and reconcile retained running
   work;
5. integrate the protocol into supervised controller and executor processes;
   and
6. repeat rollback, partition, delayed-message, migration, corruption, and
   process-loss campaigns through the packaged wire protocol.
