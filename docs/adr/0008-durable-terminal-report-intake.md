# ADR 0008: Durable Terminal Report Intake

- Status: accepted; internal foundation implemented
- Date: 2026-08-26

## Context

Schema v4 can bind a terminal attempt to an engine status and report digest,
but the store deliberately does not validate or retain the report artifact.
Calling that transition directly with an arbitrary digest would make the
controller record stronger than its evidence.

The engine already produces a strict, versioned terminal report. The local
history store already validates that report, writes it immutably, and makes an
exact retry idempotent. The controller needs a use-case boundary that composes
those existing contracts without constructing a second verdict or copying raw
backup data into controller state.

The report store and controller metadata store are separate durability
domains. Their publication order and every process-loss window therefore need
explicit semantics.

## Decision

`internal/application/terminalintake` is the only implemented application
boundary for completing a controller attempt from an engine report.

The service:

1. binds the separately supplied executor principal to the exact lease holder
   before reading or writing durable operation state;
2. validates the current produced-report contract;
3. encodes the report in its deterministic canonical JSON representation and
   computes the content digest and size;
4. binds report run, attempt, spec digest, and status to the durable running
   attempt and exact lease proof;
5. durably saves the complete report through an immutable report store; and
6. records the same status and digest in the controller attempt ledger.

The controller does not infer or recalculate a recovery verdict. `passed`,
`failed`, and `aborted` are accepted only from a report that passes the current
engine producer contract.

The canonical report is saved before the controller terminal reference is
published. This ordering ensures that a newly committed terminal reference
does not intentionally point at a report that was never accepted by the report
store.

The controller terminal transition is idempotent only for the exact original
lease proof, terminal status, and report digest. A different proof, status, or
digest fails closed. This makes response-loss retry safe after the terminal
ledger commit.

The report's bounded artifact references are validated as part of the current
producer contract and retained inside the report. Artifact blobs remain in
their configured artifact boundary; terminal intake does not upload, proxy,
or inspect backup payloads, WAL, restored files, or arbitrary customer data.

## Failure Semantics

The two durable writes have these outcomes:

- failure before report-store commit leaves the controller attempt running;
- process loss after report-store commit but before controller commit leaves an
  immutable report that an exact retry can reuse;
- process loss after controller commit but before the response is resolved by
  an exact terminal-transition retry; and
- a lease expiry or competing state transition between the two writes leaves
  the report retained but does not publish a terminal controller state.

The final case is conservative. Reconciliation may later use the retained
report as evidence, but terminal intake does not override an expired lease or
`reconciliation_required` state.

Controller backup and report-store backup are not one transaction. Restoring
only controller metadata may therefore leave terminal references whose report
store has not been restored to the same point. Schema v5 now creates a
post-restore assignment gate, and `internal/application/reportreconcile`
verifies the terminal-report condition last. Executor and owned-resource
reconciliation must complete before that audit can close the gate. See
[ADR 0009](0009-post-restore-assignment-gate.md).

## Security Boundary

Terminal intake accepts an in-memory typed report, lease proof, and a separately
supplied executor principal. The application guard binds
that identity to the holder before the report store or controller store is
accessed. It is not a network authentication or authorization protocol. A
future transport must establish the trusted identity independently of request
content and add message integrity, replay protection, request bounds, and
authorization before exposing this operation remotely. See
[ADR 0014](0014-executor-principal-to-lease-binding.md).

The report digest proves content identity, not who produced the report. Target
ownership and stale-executor rejection remain separate executor and target
fencing requirements.

## Explicit Non-Goals

This decision does not implement:

- executor transport, enrollment, signatures, or mutual TLS;
- ordered remote event streaming or heartbeat production and transport;
- target-enforced fencing or automatic reconciliation;
- report-store replication, controller/report-store atomic backup, or remote
  artifact transport;
- scheduling, approval, RBAC, commercial entitlement, or notifications;
- a controller binary, CLI, HTTP, gRPC, TUI, or web UI; or
- a new recovery verdict or report schema.

## Consequences

### Positive

- Controller terminal state can no longer be reached through the typed
  application boundary without a validated, durably accepted engine report.
- Every terminal reference is content-addressed and bound to the admitted spec
  and exact execution attempt.
- Retrying either side of an uncertain response cannot silently replace the
  report or create another terminal outcome.
- The controller remains independent of backup-provider credentials and raw
  recovery payloads.

### Costs

- Terminal publication spans two durability domains and therefore requires
  ordered idempotent writes rather than one database transaction.
- A report may remain retained for an attempt that entered reconciliation
  before its terminal reference committed.
- Controller restore cannot prove report availability without checking the
  configured report store.

## Promotion Criteria

Before terminal intake is exposed across a process or network boundary,
retained tests must prove:

1. transport authentication establishes the executor identity consumed by the
   implemented holder binding, while the controller validates the exact fencing
   token;
2. transport retries preserve the exact canonical report bytes and digest;
3. controller and report-store restore reconciliation detects missing or
   divergent reports before new assignment (implemented internally; the other
   restore-gate requirements remain open);
4. artifact references are authorized for the tenant and executor scope;
5. stale or revoked executors cannot publish events or terminal state; and
6. report retention and export remain available after entitlement expiry.
