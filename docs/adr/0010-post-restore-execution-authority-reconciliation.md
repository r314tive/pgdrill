# ADR 0010: Post-Restore Execution Authority Reconciliation

- Status: accepted; typed protocol and service foundation implemented
- Date: 2026-08-27

## Context

Restoring the controller database rewinds only one durability domain. Executors
and recovery targets continue to exist outside that snapshot. The restored
database may contain a lease that is no longer current, and it may omit work
that the controller assigned after the backup was created.

Lease expiry or heartbeat absence is not proof that an executor stopped. A
delayed process may still hold repository credentials, a PostgreSQL process, or
an attempt-owned target. Reassigning the same mutation scope from restored
metadata alone can therefore create concurrent mutators.

[ADR 0009](0009-post-restore-assignment-gate.md) reserves an independent
`execution_state` condition but does not define what evidence may complete it.

## Decision

The controller uses two inputs for post-restore execution reconciliation:

1. a canonical snapshot of every `leased`, `running`, or
   `reconciliation_required` authority retained in the restored controller
   database; and
2. an independently current observer snapshot covering every execution
   authority for the controller database, including authority absent from the
   restored database.

`internal/controllerstore.ExecutionStateSnapshot` returns the first input in
attempt-creation order. Each reference binds the attempt, run, state, mutation
scope, claim, lease generation, fencing token, holder, issue and expiry times,
and latest event sequence. A schema-tagged canonical digest binds the complete
bounded set. The limit is 10,000 retained authorities.

`internal/application/executionreconcile` defines the second input as a typed
in-process observer boundary. The request identifies the exact controller
database, gate generation, restore operation, source snapshot, gate creation
time, controller subject digest, and known restored authorities. The observer
response must:

- identify the same database, generation, restore operation, and subject;
- be observed after the restore gate was created, no more than five minutes
  before validation, and no more than five minutes ahead of the validator
  clock;
- identify the observer and retained coverage evidence by content digest;
- assert complete controller-database coverage; and
- enumerate bounded, exact lease observations with a disposition and evidence
  digest.

Supported dispositions are:

- `stopped`: the exact executor instance cannot resume with that authority;
- `revoked`: an external enforcement boundary rejects that authority;
- `active`: the authority can still execute; and
- `unknown`: its ability to execute cannot be established.

Heartbeat absence does not qualify as `stopped`. An observer may report leases
that are absent from the restored snapshot because those leases may have been
issued after the backup. Every restored lease must have one exact matching
observation. Every observed `active` or `unknown` authority blocks completion,
whether or not the restored snapshot knows it.

An external `stopped` or `revoked` disposition does not retire the durable
controller assignment. Before `execution_state` can complete, every retained
`leased` or `running` attempt must also cross an explicit controller transition:
release before execution, expiry, or terminal intake. The store enforces this
inside the completion transaction, and store verification rejects the same
contradiction while the gate remains incomplete. This prevents the old
`claim_id` retry path from returning a restored assignment after the gate
closes.

`reconciliation_required` is quiescent for this condition: an exact claim retry
cannot return it, and its mutation scope remains blocked. It is not silently
requeued. Returning that attempt to the queue still requires the separate
attempt-reconciliation transition and its own evidence. Target ownership must
also satisfy the independent `owned_resources` gate condition.

When all observations are safe and controller state is quiescent, the service
derives a canonical evidence digest over the gate identity, source snapshot,
restored subject, observer, coverage proof, observation time, and sorted
observations. The store then recomputes the execution-authority subject and
checks quiescence in the same transaction that completes `execution_state`. A
release, expiry, terminal transition, or other subject change racing with the
audit causes a conflict instead of accepting stale evidence.

Completing `execution_state` does not close the restore gate. It is the required
prerequisite for the independent `owned_resources` audit defined in
[ADR 0011](0011-post-restore-owned-resource-reconciliation.md); the final
`terminal_reports` audit runs only after both conditions complete.

## Failure And Retry Semantics

- Missing, malformed, duplicate, stale, future-dated, or replayed observation
  data fails closed.
- Incomplete coverage, a missing restored lease, identity mismatch, or any
  `active` or `unknown` disposition leaves `execution_state` pending.
- Any controller attempt still recorded as `leased` or `running` leaves the
  condition pending even when the observer reports it stopped or revoked.
- Observer failure leaves controller state unchanged.
- Failure before the store commit leaves the requirement pending.
- A changed controller subject between observation and commit conflicts.
- An exact retry after commit returns the existing completion without calling
  the observer again. Different actor or reason attribution conflicts.

The observer does not requeue an attempt or clean a target. Existing attempt
reconciliation and owned-resource observation remain separate state
transitions with their own evidence; cleanup remains an explicit engine or
operator action.

## Security Boundary

The observer is a trusted integration boundary. `CoverageComplete`, content
digests, and dispositions are not signatures and do not authenticate the
source. A production implementation must authenticate the observer, establish
how it enumerates the complete controller-database scope, retain the referenced
evidence, and prevent replay.

This service does not itself stop a process, revoke credentials, inspect a
target, or enforce a fencing token. Without an authenticated production
observer and executor/target enforcement, the implementation is a protocol and
application-service foundation, not proof that unattended controller restore
is safe.

The controller still receives no backup credentials, WAL, restored data,
custom SQL output, or engine verdict construction capability.

## Explicit Non-Goals

This decision does not implement:

- executor enrollment, registry persistence, heartbeat production/transport, or remote
  transport;
- a production observer adapter or operator command;
- executor credential revocation or target-enforced fencing;
- owned-resource discovery, reconciliation, or cleanup;
- automatic lease expiry, attempt requeue, or scheduler policy;
- report or artifact transport and retention coordination;
- controller HTTP, gRPC, CLI, TUI, or web UI; or
- any recovery claim, policy verdict, or alternate engine lifecycle.

## Consequences

### Positive

- A rewound controller cannot treat its own restored lease set as a complete
  account of external execution.
- Known restored leases and lost post-snapshot leases share one fail-closed
  decision boundary.
- An observer assertion alone cannot make a restored exact-claim retry active
  again after the gate closes.
- Observation replay is bound to an exact restore and exact controller subject.
- Concurrent controller state changes cannot silently validate stale evidence.
- Recovery verdict ownership remains in the engine.

### Costs

- A production deployment needs an independently durable and authenticated way
  to enumerate executor authority across a controller restore.
- Safe completion may require explicit process termination or external
  revocation plus a durable controller transition even when a lease is already
  expired.
- Content-addressed evidence adds retention and operator-diagnostic work.
- The restore gate remains intentionally blocked until the remaining ownership
  and report conditions are complete.

## Promotion Criteria

Before `execution_state` reconciliation is used in a supported controller:

1. a production observer must prove complete scope after snapshot rewind,
   process restart, and network partition;
2. observer identity, transport authentication, replay protection, clock-skew
   policy, and evidence retention must be specified and tested;
3. stale authority must be rejected at the executor or target boundary, not
   only by controller metadata;
4. lost post-snapshot assignment, active executor, unknown executor, observer
   outage, response loss, concurrent transition, and restored exact-claim retry
   campaigns must pass;
5. normal diagnostics must expose findings without direct SQLite access; and
6. the complete restore procedure must also reconcile owned resources and pin
   terminal reports through the final gate commit.
