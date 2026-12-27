# ADR 0016: Bounded Heartbeat Scheduling Cycle

- Status: accepted; one-cycle in-process scheduling implemented
- Date: 2026-08-31

## Context

[ADR 0012](0012-idempotent-heartbeat-intake.md) makes heartbeat acceptance
exactly idempotent, [ADR 0013](0013-durable-executor-assignment-and-heartbeat-outbox.md)
retains one exact pending request, and
[ADR 0015](0015-pending-heartbeat-delivery-boundary.md) delivers that request
once. None of those decisions determines when a new request may be prepared.

Heartbeat timing has two controller-side boundaries. Acceptance is valid only
before the current exclusive lease deadline. It must also extend that deadline:
a request sent too early is rejected when controller observation time plus the
lease-bound renewal duration does not exceed the current expiry.

The executor has the last controller deadline proven by an acknowledged
receipt, but its local clock is not authoritative. A useful scheduling rule
therefore needs explicit assumptions about clock skew and delivery latency. It
must also prevent two concurrent scheduling cycles from creating a new request
for a deadline that another cycle already advanced.

## Decision

`internal/executor.Journal` exposes a transactionally consistent
`HeartbeatScheduleState`. The snapshot contains the exact admitted assignment,
its controller-known deadline, and the one pending heartbeat when present. It
does not prove that the lease remains current at the controller.

`PrepareHeartbeatForDeadline` is a compare-and-swap boundary. It creates the
next sequence only if the locally known deadline still equals the deadline used
for the scheduling decision. If another cycle acknowledged a receipt first,
preparation returns `ErrHeartbeatStateChanged`. An already pending request is
returned unchanged regardless of the expected deadline because no later
sequence may be created until that request is resolved.

`internal/application/heartbeatschedule.Service` evaluates one claim once. It:

1. reads one consistent local scheduling snapshot;
2. delivers an existing pending request immediately;
3. returns `wait` before the calculated due time;
4. prepares a request with the exact-deadline compare-and-swap at or after due
   time;
5. delegates one exact delivery attempt; and
6. returns `state_changed` when concurrent local work already advanced or
   consumed the state.

The operation does not sleep or retry. The bounded per-claim worker defined in
[ADR 0018](0018-bounded-heartbeat-worker.md) invokes it under a separate
polling and retry policy.

## Timing Contract

For one locally known controller deadline `E`, the admitted assignment supplies:

- `R`: the immutable initial lease interval defined in
  [ADR 0017](0017-lease-bound-heartbeat-renewal-policy.md).

Executor configuration defines:

- `L`: renewal lead time;
- `S`: maximum assumed absolute controller/executor clock skew; and
- `B`: delivery budget from dispatch to controller acceptance.

One assignment and configuration pair is accepted only when:

```text
S >= 0
B > 0
S + B < L
L + S < R
```

The local calculation is:

```text
expected acceptance window opens = E - R + S
due time                         = E - L
latest expected dispatch        = E - S - B   (exclusive)
```

Under the stated skew and delivery bounds, due time lies after the earliest
time a renewal is expected to extend the lease and before the latest dispatch
expected to reach the controller before expiry. The controller still validates
both conditions from its own clock.

A cycle invoked at or after the latest expected dispatch is marked as past the
expected window but still sends the exact request. Local time cannot establish
lease loss, and refusing the attempt would discard the only authoritative
answer available from the controller. Controller rejection remains visible and
leaves the request pending for an explicit later decision.

Controller intake and executor scheduling derive `R` independently from the
same content-bound initial lease timestamps. No parallel renewal-duration
configuration or negotiation is required. Lead time, clock skew, and delivery
budget remain executor deployment assumptions.

## Failure And Concurrency Semantics

- State-read failure prepares and sends nothing.
- A pending request is never replaced by a new identity or sequence.
- Deadline compare-and-swap failure prepares and sends nothing; the refreshed
  state is returned as `state_changed`.
- Preparation commit followed by process loss leaves one request for startup
  reconciliation and exact later delivery.
- Controller or transport failure leaves the request pending.
- Controller acceptance followed by response loss leaves the same request
  pending; exact retry returns the original receipt.
- Concurrent cycles converge on one prepared request, one controller renewal,
  and one local acknowledgement. A cycle that observes the other commit returns
  `state_changed` rather than preparing against stale state.
- Context cancellation is returned directly and does not become a lease or
  liveness conclusion.

## Clock And Security Boundary

The timing calculation does not measure clock skew, authenticate a time source,
or prove the delivery budget. A supported remote executor requires monitored
time synchronization and operational bounds stricter than the configured
values. Exceeding those assumptions may cause an early rejection or missed
deadline; fencing and controller reconciliation remain the safety boundary.

The scheduling state contains no provider credential, backup/WAL payload,
restored data, raw SQL evidence, or recovery verdict. The service authenticates
neither controller nor executor. The delivery client remains responsible for a
mutually authenticated channel that binds the executor principal independently
of request fields.

## Explicit Non-Goals

This decision does not implement:

- a goroutine, timer loop, polling cadence, retry budget, jitter, or backoff
  inside the one-cycle service;
- distribution or capability negotiation for lead time, clock skew, or
  delivery budget;
- NTP configuration, clock-skew measurement, or delivery-SLO measurement;
- assignment polling, executor enrollment, drain, revocation, or supervision;
- a remote protocol, mutual TLS, credential rotation, or authorization;
- engine invocation, event/report/artifact delivery, target fencing, cleanup,
  or reconciliation;
- executor liveness inference or automatic lease requeue; or
- a deployable controller or executor process.

## Consequences

### Positive

- Heartbeat preparation now has an explicit and reviewable timing model.
- Concurrent scheduling cannot create a request for a stale known deadline.
- Existing pending requests retain priority across restart and response loss.
- Late local observation remains diagnostic rather than becoming false
  lease-loss evidence.
- The separate bounded worker can be tested independently from timing,
  journal, and delivery correctness.

### Costs

- Deployment must define and monitor realistic skew and delivery bounds.
- Initial lease duration cannot be tuned independently from heartbeat renewal
  duration for one claim.
- Persistent delivery failure remains visible to the separate worker rather
  than being retried automatically here.
- This slice still does not make remote execution operational.

## Promotion Criteria

Before this cycle runs in a supported remote executor:

1. assignment transport must preserve the exact content-bound initial lease
   timestamps used by both intake and scheduling;
2. installation checks must verify time synchronization and expose skew and
   delivery-budget violations;
3. the worker from [ADR 0018](0018-bounded-heartbeat-worker.md) must be
   integrated with durable assignment ownership, diagnostics, and process
   restart policy without changing request identity;
4. real-transport tests must cover early delivery, deadline boundary, response
   loss, partition, restart, revocation, policy mismatch, and clock-step events;
5. diagnostics must expose due, pending, late, rejected, acknowledged, and
   state-changed outcomes without direct SQLite access; and
6. target-side fencing and post-expiry reconciliation must remain independent
   of heartbeat timing success.
