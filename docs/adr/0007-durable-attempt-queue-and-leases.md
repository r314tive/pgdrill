# ADR 0007: Durable Attempt Queue And Leases

- Status: accepted; internal foundation, idempotent heartbeat intake, bounded
  expiry sweep, and in-process worker implemented
- Date: 2026-08-26

## Context

Technical run admission proves that one immutable planner run belongs to an
exact inventory generation and complete plan. It does not answer whether an
execution attempt was created, which executor owns it, or whether a delayed
executor may still mutate the restore target.

These questions must survive duplicate delivery, controller restart, and
process loss. A retry after an uncertain claim must return the same assignment,
not claim additional work. Loss of an executor after mutation begins must not
cause an automatic retry until external state has been reconciled.

## Decision

The first single-site controller uses an append-only attempt event ledger over
the embedded transactional store.

Schema v4 adds:

- immutable attempts bound by foreign key to one admitted run;
- one monotonically numbered attempt series per logical run;
- FIFO queue order based on the global event sequence;
- immutable lease claims with caller-supplied idempotency identity;
- globally monotonic fencing tokens and per-attempt lease generations;
- append-only, content-bound lifecycle events;
- explicit pre-mutation `execution_started` state;
- fail-closed `reconciliation_required` state after a running lease expires;
  and
- terminal references bound to an engine status and content digest.

The implemented state transitions are:

```text
queued -> leased -> running -> terminal
   ^         |          |
   |         |          +-> reconciliation_required -> queued
   |         +-> queued
   +--------- lease expiry before execution_started
```

An executor must durably record `execution_started` before its first engine
mutation. A lease that expires before that event may return to the queue. A
lease that expires after it becomes running remains bound to its mutation scope
until reconciliation evidence is recorded. It cannot be claimed again merely
because time elapsed.

Each lease acquisition consumes the next global fencing token. Renewal extends
the expiry without changing that token. Schema v6 accepts renewal only through
the idempotent heartbeat receipt protocol in
[ADR 0012](0012-idempotent-heartbeat-intake.md). Release is accepted only while
the attempt is leased and before mutation begins. Every operation after claim
requires exact attempt, claim, lease, holder, and fencing identities.

One non-terminal attempt may exist for a run. One leased, running, or
reconciliation-required attempt may own a mutation scope. The application
service derives that scope from the admitted target-pool and target identities;
it does not accept an arbitrary scope from an external caller.

Full verification reconstructs every attempt from immutable events and leases.
It checks contiguous global sequence and fencing tokens, content-bound IDs,
monotonic time, legal state transitions, lease expiry, admission binding,
single active attempt per run, single active owner per mutation scope, and
agreement with the state head.

## Assignment Boundary

`internal/application/attemptdispatch` returns:

- the immutable admitted `PlannedRun`;
- run and attempt identity;
- mutation scope;
- lease and claim identity;
- holder identity, expiry, lease generation, and fencing token.

It does not return secret values or provider command environments. The package
does not invoke the engine. It is an in-process use-case boundary, not a public
wire protocol.

## Failure And Recovery Semantics

Attempt creation and lease acquisition are transactional. Process loss before
commit leaves no event; process loss after commit leaves a complete record that
an exact retry can read. Reusing an attempt or claim identity with different
input fails closed.

`execution_started` follows the same uncertain-response rule. An exact retry
with the original lease proof returns the existing running attempt without a
second event while that lease remains current. A retry after expiry or with
different proof fails as lease loss; it cannot turn historical authority into
permission to mutate.

Lease expiry is an observation recorded by an explicit transaction. It is not
an implicit wall-clock state change. This keeps replay and verification
deterministic and requires the controller reconciliation loop to make expiry
decisions visible in the audit ledger.

The implemented in-process expiry sweep observes one controller timestamp,
loads a bounded set of active lease candidates, orders due work by expiry and
immutable creation identity, and appends at most the requested batch size in one
transaction. Expiry remains available while post-restore assignment is blocked
because it can only remove current controller authority. A pre-mutation expiry
returns the attempt to the queue. A running expiry records
`reconciliation_required` and retains the lease identity until separate
reconciliation evidence permits requeue.

Process loss before the batch commit leaves every selected attempt unchanged.
Process loss after commit leaves the complete events; repeating the sweep
observes no currently due transition for those attempts. A direct retry of one
exact expiry returns its existing latest transition. Reusing that retry with
different attribution fails closed, and an old expiry proof cannot match after
the attempt advances to another lease.

`internal/application/attemptdispatch` also provides a blocking expiry worker.
It performs an immediate sweep, drains only a configured maximum number of
batches in one cycle, then waits on a context-aware interval. Sweeps never
overlap. The worker exits on its first store or wait failure; retry, restart,
backoff, goroutine ownership, and process supervision belong to a future
controller lifecycle rather than being hidden in this use case.

Reconciliation completion requires a content digest. The digest binds the
decision to retained evidence, but schema v4 does not create or validate that
evidence itself. The post-restore execution-state service now defines a strict
external-observation boundary in
[ADR 0010](0010-post-restore-execution-authority-reconciliation.md). Attempt
requeue still requires its own engine checkpoint, ownership, and cleanup
evidence before calling this transition.

Controller backup, restore, and upgrade verification include the complete
attempt ledger. Migration from schema v3 creates an empty ledger while
preserving inventory and admitted runs. Migration from schema v5 preserves
legacy renewal events and establishes the boundary after which every renewal
requires a heartbeat receipt.

## Security Boundary

The fencing token is currently a controller-side authorization primitive. It
prevents stale state transitions in the store, but it is not yet enforced by a
restore target or executor transport. End-to-end split-brain prevention remains
unproven until executor intake validates assignment and fencing immediately
before every mutation and the target ownership protocol rejects stale work.

No claim is made that the embedded single-process store provides controller HA
or protects against a privileged local administrator modifying the binary or
database.

## Explicit Non-Goals

This decision does not implement:

- schedules, approvals, retry budgets, backoff, or a scheduler loop;
- automatic heartbeat production, collection, or transport; durable intake is
  specified separately in [ADR 0012](0012-idempotent-heartbeat-intake.md);
- executor enrollment, capability negotiation, or remote transport;
- target-side enforcement of fencing tokens;
- automatic reconciliation or cleanup;
- report-store replication, remote report or artifact transport, or artifact
  blob availability verification; in-process durable terminal report intake is
  specified separately in [ADR 0008](0008-durable-terminal-report-intake.md);
- authorization, RBAC, commercial entitlement, or subscription enforcement;
- a controller process, CLI, HTTP, gRPC, TUI, or web UI; or
- an alternate recovery engine or recovery verdict.

## Consequences

### Positive

- Duplicate create and claim delivery cannot silently create extra work.
- Duplicate heartbeat delivery cannot silently extend a lease twice.
- A delayed executor cannot advance controller state with stale lease proof.
- Running work is never retried solely because its lease expired.
- Bounded expiry processing survives duplicate loops and uncertain process
  outcomes without creating duplicate transitions.
- The in-process worker cannot overlap sweeps or consume an unbounded due
  backlog in one cycle, and it exposes operational failure to its caller.
- The queue, lease history, and terminal reference survive controller restart
  and are independently reconstructable.
- Future scheduler and executor services can reuse one state machine instead of
  introducing another recovery lifecycle.

### Costs

- Every lifecycle transition adds an ordered durable event.
- Queue and scope selection currently scan bounded single-site state rather
  than relying on a distributed scheduler index.
- The conservative mutation scope permits one active lease per planned target;
  capacity slots require a later, explicitly proven target-isolation contract.
- End-to-end fencing and automatic reconciliation remain promotion gates.

## Promotion Criteria

Before controller-managed execution is enabled, retained tests must prove:

1. assignment validation and `execution_started` commit precede every engine
   mutation;
2. stale fencing tokens are rejected at the executor/target boundary;
3. heartbeat expiry and restart reconciliation preserve the same state machine;
4. the implemented in-process terminal-intake invariant remains intact across
   executor integration and any future transport: the exact engine report is
   validated and durably stored before its controller reference is published;
5. controller restore blocks assignment until active leases and external owned
   resources are reconciled (the durable gate is implemented in
   [ADR 0009](0009-post-restore-assignment-gate.md); the typed execution-state
   and owned-resource protocols exist in
   [ADR 0010](0010-post-restore-execution-authority-reconciliation.md) and
   [ADR 0011](0011-post-restore-owned-resource-reconciliation.md), while their
   production observers and external enforcement remain open); and
6. entitlement failure never interrupts active work, evidence access,
   reconciliation, or owned cleanup.

The first transport-neutral one-assignment composition and its remaining
execution limits are specified in
[ADR 0020](0020-assigned-engine-execution-boundary.md). Fixed-batch ownership
with the startup supervisor is specified in
[ADR 0021](0021-unified-startup-assignment-worker-ownership.md). Retained
running terminal reconstruction and no-renewal expiry are specified in
[ADR 0022](0022-retained-running-terminal-reconstruction.md).
