# ADR 0006: Durable Technical Run Admission

- Status: accepted; internal foundation implemented
- Date: 2026-08-26

## Context

The planner deterministically compiles secret-free fleet inventory into logical
runs. A future controller must not begin scheduling or execution from a stale
preview, an arbitrary run payload, or a run whose resolved revisions no longer
match current inventory. It also needs a durable answer after an uncertain
client retry: either the exact run was admitted once, or it was not admitted.

This is a technical consistency boundary. Commercial entitlement, operator
approval, queue admission, attempt identity, assignment, and lease ownership
are separate decisions with different failure semantics.

## Decision

Before any controller-managed execution side effect, the controller will
publish one immutable technical admission for the selected planner run.

The admission service:

1. loads one complete typed current inventory generation;
2. recompiles the complete plan through `internal/planner`;
3. requires the caller's expected inventory generation and plan digest to match;
4. requires the requested run ID to exist in that exact plan; and
5. commits the selected planned run and its proof fields in one store
   transaction.

The durable record contains:

- a monotonic admission sequence and content-bound event ID;
- logical run ID;
- inventory generation;
- planner input, complete-plan, and engine-spec digests;
- canonical secret-free planned-run payload;
- actor, reason, and canonical admission time; and
- a payload digest.

The store schema uses a foreign key to the immutable inventory audit generation.
Full verification checks contiguous sequence, event identity, canonical payload,
digest agreement, inventory binding, monotonic time, and state-head agreement.

An exact retry of an already committed record returns that original record even
after inventory advances. This resolves uncertain delivery; it does not create
new work from stale inventory. Reusing the same run ID with a different
generation, digest, payload, actor, or reason fails with a conflict. A new
admission must always target the current inventory generation.

The application service is the semantic boundary for admission. It proves the
run by recompiling the planner output. The lower controller-store method remains
an internal persistence primitive and validates structural and transactional
invariants only.

## Explicit Non-Goals

Technical run admission does not:

- evaluate a commercial entitlement or subscription;
- grant operator approval or authorization;
- enqueue or schedule the run;
- create an execution attempt;
- select an executor or acquire a lease;
- resolve secrets;
- invoke a provider, target, probe, or engine; or
- create a recovery verdict or report.

Commercial admission remains deferred under
[ADR 0004](0004-safe-commercial-entitlement.md). Queue, attempt, lease, and
controller-side fencing state are specified separately in
[ADR 0007](0007-durable-attempt-queue-and-leases.md); executor and target
enforcement remain promotion gates.

## Failure And Recovery Semantics

The admission record commits before any execution side effect. Process loss
before commit leaves no record; process loss after commit leaves one fully
verifiable record. Duplicate delivery is idempotent only for byte-equivalent
input and admission context.

Controller backup, restore, and integrity verification include the admission
ledger. Schema v3 introduces an empty ledger when migrating an existing schema
v2 inventory. The verified pre-upgrade snapshot remains the rollback point.

Restoring controller state does not authorize execution. Post-restore
reconciliation must remain closed until later attempt, assignment, lease, and
external-resource state can be reconciled safely.

## Data Boundary

The admitted payload is the existing planner `PlannedRun`, which is designed to
contain immutable identities, compatibility data, policy, target placement, and
an engine drill spec without credentials or arbitrary command environments.
Repository credentials, database credentials, private keys, backup data, WAL,
restored rows, and raw probe output are not admission fields.

## Consequences

### Positive

- A controller cannot persist a run that the current planner did not produce.
- Inventory and plan drift are detected before queueing or infrastructure
  mutation.
- An uncertain retry has a durable exact-once identity.
- Later scheduler and assignment records can reference one immutable run proof
  instead of copying mutable inventory.

### Costs

- Admission recompiles the complete current plan.
- The controller store gains another ordered immutable ledger and migration.
- Admission alone does not make the controller executable or externally usable.

## Promotion Criteria

Before a controller can consume this record for execution, retained tests must
also prove:

1. scheduler and approval decisions reference the exact admitted run;
2. attempt and assignment identities cannot be reused across run/spec digests;
3. lease and fencing checks complete before the first engine mutation;
4. post-restore reconciliation blocks new work until ownership is safe; and
5. any later entitlement decision cannot interrupt active attempts, evidence
   access, attempt recovery, or owned cleanup.
