# ADR 0011: Post-Restore Owned Resource Reconciliation

- Status: accepted; typed protocol and service foundation implemented
- Date: 2026-08-27

## Context

Restoring the controller database rewinds its attempt ledger without rewinding
local restore directories, Kubernetes objects, PVCs, PostgreSQL processes, or
other target-side state. The restored database may refer to resources that have
already been cleaned up, and it may omit resources created after the backup.

The controller cannot infer target safety from a terminal report or from its
restored attempt state. A configured engine cleanup contract may intentionally
retain a stopped work directory or PVC. Conversely, lease expiry and missing
controller metadata do not prove that an external resource is absent, isolated,
or safe for a later assignment using the same mutation scope.

[ADR 0009](0009-post-restore-assignment-gate.md) reserves an independent
`owned_resources` condition. [ADR 0010](0010-post-restore-execution-authority-reconciliation.md)
defines how execution authority becomes quiescent, but not how target ownership
is observed.

## Decision

Owned-resource reconciliation runs only after `execution_state` is complete.
This ordering is mandatory: an executor with live authority could otherwise
create or change a target after the ownership observation. The complete gate
order is:

1. `execution_state`;
2. `owned_resources`; and
3. `terminal_reports`.

`internal/controllerstore.OwnedResourceSnapshot` returns a canonical bounded
subject containing every restored attempt with a committed
`execution_started` event. The subject includes attempt, run, spec, mutation
scope, current controller state, event sequence, and admitted-run payload
identity. It includes terminal attempts and attempts requeued after explicit
reconciliation because either may still have retained external state. The
current limit is 10,000 owners.

`internal/application/resourcereconcile` resolves each restored reference to
its immutable admitted run and deterministic engine `OwnershipID`. A trusted
external observer must then enumerate the complete target scope for the
controller database, including resources created by attempts absent from the
restored snapshot. The response is bound to the exact database, restore,
generation, controller subject, observation time, observer, and coverage
evidence.

Each observation identifies one exact attempt owner, mutation scope, target,
resource count, inventory digest, evidence digest, and disposition:

- `absent`: no resource remains for that owner;
- `isolated`: retained resources are externally quarantined from both
  pre-restore authority and the mutation scope available to new assignments;
- `mutable`: attempt-owned resources can still be changed;
- `conflict`: observed ownership does not safely agree with the attempt; or
- `unknown`: safety cannot be established.

Only `absent` and `isolated` are safe. `isolated` is an external enforcement
claim, not a synonym for `remove_work_dir: false`, `cleanup_pvc: false`, a
stopped process, or an expired lease. Every restored owner requires one exact
matching observation. Additional observations are accepted because they may
represent post-snapshot work. Incomplete coverage, a missing restored owner,
identity mismatch, malformed or duplicate data, stale or future-dated evidence,
and every `mutable`, `conflict`, or `unknown` disposition fail closed.
Observation time must be after gate creation, no more than five minutes old,
and no more than five minutes ahead of the validator clock.

When the observation is safe, the service derives content-addressed evidence.
The store recomputes the controller ownership subject and checks the execution
prerequisite in the same transaction that completes `owned_resources`. A
controller transition racing with the audit therefore conflicts instead of
publishing stale evidence. Exact retries after commit are idempotent; different
evidence or attribution conflicts.

The observer is read-only from this service's perspective. Cleanup, quarantine,
process termination, credential revocation, and attempt requeue are explicit
external or engine transitions and are never inferred from a successful audit.

## Failure And Retry Semantics

- Observer failure leaves `owned_resources` pending.
- Calling the service before `execution_state` completes does not call the
  observer and leaves the gate unchanged.
- Missing complete controller-database coverage leaves the condition pending.
- A resource that is mutable, conflicting, or not understood leaves the
  condition pending.
- A changed restored-owner subject between observation and commit conflicts.
- Failure before the store commit leaves the requirement pending.
- An exact retry after commit returns the retained completion without another
  observer call.
- `terminal_reports` remains pending after successful ownership reconciliation.

## Security Boundary

The observer is a trusted integration boundary. Coverage flags, dispositions,
and content digests do not authenticate the observer or prove that its
enumeration is complete. A production adapter must authenticate the source,
define the controller-database scope, retain referenced evidence, prevent
replay, and enforce the meaning of `isolated` outside controller metadata.

This service does not inspect backup repositories, WAL, restored rows, custom
SQL output, or credentials. It does not construct or change an engine recovery
report or policy verdict.

## Explicit Non-Goals

This decision does not implement:

- local-filesystem, Kubernetes, CNPG, or cloud target observer adapters;
- authenticated remote transport, observer enrollment, or RBAC;
- automatic cleanup, quarantine, target repair, or attempt requeue;
- target-side fencing or rejection of stale executor authority;
- controller scheduling, heartbeat production/transport, or a controller process;
- report-store retention pinning or artifact transport; or
- any recovery claim, policy verdict, or alternate engine lifecycle.

## Consequences

### Positive

- A restored controller cannot equate its rewound attempt ledger with complete
  external target state.
- Attempts known to the snapshot and resources created after it share one
  fail-closed observation boundary.
- Intentional retention is not mislabeled as absence, while retained resources
  require a stronger isolation proof before assignment can resume.
- The transaction rejects stale ownership evidence when controller state
  changes during an audit.
- Recovery verdict ownership remains in the engine.

### Costs

- Production use needs an independently durable and authenticated ownership
  inventory for every supported target type.
- Complete enumeration and evidence retention add operational state outside the
  controller database.
- Long-lived terminal history is bounded at 10,000 owners until retention and
  compaction semantics are designed.
- The restore gate remains blocked without a production observer and external
  enforcement.

## Promotion Criteria

Before `owned_resources` reconciliation is used in a supported controller:

1. each supported target must have an authenticated observer with documented
   complete-scope semantics;
2. `isolated` must be enforced outside controller metadata and tested against a
   stale executor and a new assignment for the same mutation scope;
3. missing labels, replaced resources, partial API results, observer outage,
   post-snapshot creation, cleanup races, and replay campaigns must fail closed;
4. operator diagnostics must expose owners, findings, and retained evidence
   without direct SQLite access;
5. retention or compaction must preserve the ability to account for resources
   of removed controller attempts; and
6. the complete restore procedure must authenticate execution observation and
   pin terminal reports through the final gate commit.
