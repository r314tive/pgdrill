# ADR 0003: Single-Tenant Self-Hosted Control Plane First

- Status: accepted
- Date: 2026-08-25

Implementation note (2026-09-08): typed application services now include
inventory, technical run admission, attempt dispatch, assignment acquisition,
leases, heartbeat delivery, startup reconciliation, terminal intake, and
fixed-batch local engine ownership. They use separate private controller and
executor stores with explicit backup, restore, and migration contracts. These
are internal Go components, not an installable controller or executor service.
Scheduling, an unattended assignment loop, authenticated transport, and the
multi-user operating surface remain unimplemented. The current boundaries and
remaining steps are maintained in the
[control-plane roadmap](../control-plane-roadmap.md) and
[executor configuration contract](../executor-configuration.md).

## Context

The standalone engine already has typed fleet planning, immutable drill specs,
attempt identity, operation ownership, ordered events, terminal reports, local
history, artifacts, and interrupted-attempt recovery. Fleet users will
eventually need schedules, leases, shared history, authorization, audit, and
notifications, but those needs do not justify putting backup data or restore
correctness into a hosted service.

Starting with multi-tenant SaaS would combine several unproven problems at once:
distributed execution, tenant isolation, privacy roles, service operation,
commercial entitlement, and a new user interface. It would also create a risk
that controller availability or vendor access becomes part of recovery safety.

## Decision

The first control plane will be a single-site, single-customer administrative
domain. Controller, transactional state, artifact storage, and executors are
self-hosted together for the first supported profile.

The engine remains the only component that executes provider/target protocols
and produces a passed report. The controller compiles and schedules immutable
work; it cannot bypass engine validation or synthesize recovery evidence.

The initial sequence is:

1. in-process service boundary over existing planner, run, event, report, and
   history contracts;
2. one self-hosted controller with one or more local execution pools;
3. leases, heartbeat, fencing, cancellation, process-loss reconciliation,
   controller backup/restore, and audit;
4. outbound mutually authenticated remote executors;
5. optional hosted metadata control only after the data inventory, privacy,
   tenancy, and service-recovery gates pass; and
6. multi-user web interface only after stable RBAC, approval, and audit
   workflows exist.

Secrets are executor-local. Backup payloads, WAL, restored data, and raw custom
SQL evidence do not enter controller state. A future hosted controller receives
only an allowlisted, bounded, redacted metadata contract.

The first controller stays in this repository and Go module while it shares the
engine release cadence and contracts. A repository/module split requires a real
independent release, security, licensing, ownership, or consumer boundary.

## Consequences

### Positive

- Distributed scheduling can be proven without adding multi-tenant and hosted
  service risks at the same time.
- The standalone CLI remains deployable and supportable without a daemon.
- Customer recovery data stays inside the customer's execution boundary.
- Controller loss can stop new assignments without blocking local inspection,
  attempt recovery, evidence export, or owned cleanup.
- One repository avoids premature public wire types and incompatible release
  trains while contracts are still changing together.

### Costs

- The first control plane is not a login-based SaaS and requires customer-side
  deployment and operation.
- Controller backup, restore, upgrade, rollback, credential rotation, and
  reconciliation must be productized before it can be called low-touch.
- Remote executors and a browser interface arrive later than a UI-first plan.
- A later hosted offering will require a separate privacy, tenant-isolation,
  service-recovery, and incident-response program.

## Rejected Alternatives

### Browser-first hosted platform

Rejected because it makes presentation precede stable identity, lease, audit,
and recovery contracts and expands the vendor data boundary without validated
customer need.

### Generic shell/DAG scheduler

Rejected because arbitrary commands erase provider, target, ownership, evidence,
and fail-closed semantics. Compatibility shell code may exist at adapter edges;
the control plane remains typed Go code.

### Separate controller repository immediately

Rejected because binaries and editions are not sufficient boundaries. A split
now would add versioning and release coordination before an out-of-process
consumer exists.

## Promotion Criteria

The self-hosted controller cannot be promoted beyond preview until it has
repeatable retained tests for process loss, lease expiry and fencing, partition,
queue saturation, controller-store failure, artifact-store failure, backup and
restore, migration and rollback, executor drain, identity rotation/revocation,
and orphaned-attempt reconciliation.

Remote executors additionally require mutually authenticated enrollment,
capability negotiation, scoped pools, assignment replay protection, and proof
that controller compromise does not expose recovery credentials or payloads.

Hosted metadata and multi-tenancy additionally require the gates in
[the security architecture](../security-architecture.md).
