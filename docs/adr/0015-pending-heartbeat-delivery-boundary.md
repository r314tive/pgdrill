# ADR 0015: Pending Heartbeat Delivery Boundary

- Status: accepted; one-step in-process delivery implemented
- Date: 2026-08-31

## Context

[ADR 0012](0012-idempotent-heartbeat-intake.md) defines controller-side
idempotent acceptance, while
[ADR 0013](0013-durable-executor-assignment-and-heartbeat-outbox.md) retains one
exact pending request until its receipt is committed locally. Those two
durability boundaries still need a narrow delivery operation. Combining
heartbeat creation, timing, network retry, and acknowledgement in one loop
would make it easy for a response-loss retry to invent a new identity or hide
an unresolved request behind automatic backoff.

The delivery boundary must be useful for an in-process controller today and a
future authenticated client without choosing a wire protocol or claiming an
executor daemon.

## Decision

`internal/application/heartbeatdelivery.Service` delivers only a heartbeat
that already exists in the executor journal. It never prepares the next
heartbeat.

The service performs one visible operation:

1. read the exact pending request for one claim from the journal;
2. submit that request through a `ControllerClient`;
3. receive the controller's content-bound receipt; and
4. ask the journal to validate and commit that exact receipt.

No pending request is an explicit result, not permission to create one. The
caller remains responsible for deciding when a heartbeat is due and committing
it through `Journal.PrepareHeartbeat` before delivery.

`ControllerClient` does not accept an executor-principal argument. Its
implementation must use a channel already bound to an authenticated executor
identity, and the controller endpoint must derive that principal independently
of the heartbeat body. An in-process adapter may bind a reviewed principal when
it is constructed. A remote adapter must obtain the principal from its
authenticated session.

The service performs no hidden retry. The caller sees every controller or
journal error and may invoke the same operation again directly or through the
bounded worker in [ADR 0018](0018-bounded-heartbeat-worker.md). Because the journal
retains the request until acknowledgement, a retry after controller response
loss or executor restart submits the same heartbeat identity, sequence, and
lease proof. Controller intake returns the original receipt without extending
the lease twice.

## Failure And Retry Semantics

- Failure while reading local state sends nothing.
- Missing pending state sends nothing and does not advance a sequence.
- Controller rejection or transport failure leaves the durable request
  pending.
- If controller acceptance commits but the response is lost, restart and retry
  submit the exact retained request; the original receipt is returned.
- An invalid, mismatched, stale, or conflicting receipt is rejected by the
  journal and leaves the request pending.
- Successful acknowledgement removes pending delivery state and advances the
  locally known controller deadline exactly once.
- Concurrent delivery of the same pending request converges through exact
  controller and journal retries; each durable boundary commits once.
- A later call after acknowledgement reports no pending heartbeat and never
  creates a new request.
- Context cancellation is returned to the caller; it is not converted into a
  retry or liveness conclusion.

## Security Boundary

The service preserves request identity but authenticates neither endpoint. A
production `ControllerClient` must authenticate the controller, authenticate
the executor to the controller, verify protocol compatibility, enforce request
bounds, and prevent a request field from selecting the trusted executor
principal.

The heartbeat contains no provider credential, backup payload, WAL, restored
data, SQL evidence, or recovery verdict. Its lease proof is authorization input
for the controller, not a bearer credential that replaces transport identity
or target-side fencing.

## Explicit Non-Goals

This decision does not implement:

- heartbeat due-time calculation, jitter, backoff, or a supervised loop inside
  the delivery service;
- assignment polling, executor enrollment, capability advertisement, or drain;
- HTTP, gRPC, queue, mutual TLS, certificate rotation, or revocation;
- executor liveness inference, lease-expiry policy, or automatic requeue;
- engine invocation, ordered event delivery, terminal report delivery, or
  artifact transport;
- target-side fencing, secret resolution, cleanup, or reconciliation; or
- a controller process, service manager, CLI, TUI, or web interface.

## Consequences

### Positive

- A delivery retry cannot silently create a new heartbeat sequence.
- Controller response loss and executor restart converge through the two
  existing durable stores.
- A future authenticated transport has a small client boundary and cannot
  bypass local receipt validation.
- Scheduling, transport, and process supervision remain independently testable.

### Costs

- A caller must prepare heartbeats and schedule delivery separately.
- Delivery failure remains visible; the separate worker requires an explicit
  retry classifier and bounded retry policy.
- This slice does not make the controller or executor remotely deployable.

## Promotion Criteria

Before heartbeat delivery is enabled in a supported executor process:

1. the bounded timing and compare-and-swap preparation contract in
   [ADR 0016](0016-bounded-heartbeat-scheduling-cycle.md) and worker contract in
   [ADR 0018](0018-bounded-heartbeat-worker.md) must be integrated with durable
   assignment ownership and process supervision;
2. an authenticated transport must bind the executor principal independently
   of request fields and preserve exact request and receipt bytes;
3. response loss, process loss, partition, concurrent delivery, revocation,
   deadline expiry, and controller-restore gates must pass through the real
   transport;
4. diagnostics must distinguish pending, rejected, accepted-but-unacknowledged,
   and acknowledged delivery without direct SQLite access; and
5. target mutation must still validate current fencing authority independently
   of heartbeat delivery.
