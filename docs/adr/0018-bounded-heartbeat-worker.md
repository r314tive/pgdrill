# ADR 0018: Bounded Heartbeat Worker

- Status: accepted; per-claim worker and assignment-owned in-process supervisor
  implemented
- Date: 2026-08-31
- Last updated: 2026-09-01

## Context

[ADR 0016](0016-bounded-heartbeat-scheduling-cycle.md) defines one heartbeat
scheduling cycle, but deliberately leaves polling, retry, jitter, backoff, and
lifecycle to its caller. Repeating that cycle without one explicit policy
would create several failure modes:

- a transport error could cause a tight retry loop;
- a permissive default could retry corruption or authorization failures;
- response loss could be hidden behind creation of a different heartbeat;
- concurrent loops could run against one worker instance; and
- shutdown could be reported as lease loss or persistent delivery failure.

The executor journal already preserves one pending heartbeat across every
cycle and process restart. A worker can therefore supervise cycle invocation
without owning heartbeat identity or adding another durable state machine.

## Decision

`internal/application/heartbeatschedule.Worker` is one blocking worker for one
already known `claim_id`. Construction binds that claim for the lifetime of the
worker; `Run` cannot substitute another identity. The assignment-owned caller
implemented in [ADR 0019](0019-durable-executor-startup-and-heartbeat-supervision.md)
creates one worker per durable active disposition and owns its goroutine. The
deployment still owns process lifecycle and restart policy.

`Run` invokes the bounded scheduling cycle immediately. After a successful
cycle it:

- waits until the earlier of the cycle's calculated due time and the configured
  poll interval for `wait`; or
- waits one poll interval after delivery or `state_changed`.

A cycle error is never retryable by default. `NewWorker` requires a
caller-supplied `RetryClassifier`. A rejected error returns immediately as
`ErrHeartbeatWorkerNonRetryable`. An accepted error increments a consecutive
failure counter and uses equal-jitter exponential backoff:

```text
retry delay in [ceiling / 2, ceiling)
next ceiling = min(ceiling * 2, max_retry_delay)
```

The first ceiling is `initial_retry_delay`. Any successful cycle resets both
the counter and ceiling. Reaching `max_consecutive_failures` returns
`ErrHeartbeatWorkerPersistent` without another wait. `WorkerFailure` retains
the claim, count, and original cause for `errors.Is` and `errors.As`.

The worker calls only `Cycle.RunOnce`. Existing scheduler and journal rules
therefore keep a pending request ahead of new preparation and preserve its
identity across every retry. The worker never creates or edits a heartbeat
itself.

## Configuration Bounds

The current internal bounds are:

- poll interval: 100 milliseconds through 1 hour;
- initial retry delay: 100 milliseconds through 1 hour;
- maximum retry delay: initial delay through 1 hour; and
- consecutive failure limit: 1 through 1000.

These are structural abuse bounds, not recommended production values. A
supported executor must choose values consistent with its lease interval,
renewal lead time, qualified clock skew, measured delivery latency, and process
restart policy.

Backoff state is intentionally process-local. Restart resets the failure count
and retry ceiling, while the durable outbox preserves the pending request. A
service manager must therefore apply its own bounded restart backoff to prevent
a persistent failure from becoming a crash loop.

## Failure And Concurrency Semantics

- Cancellation before, during, or after a cycle returns the context error
  directly.
- Cancellation during a wait returns the context error, not a worker failure.
- A non-retryable error performs no wait.
- The final retryable error at the consecutive-failure limit performs no wait.
- An invalid successful cycle result fails as
  `ErrHeartbeatWorkerCycleContract`; it is not passed to the retry classifier.
- A timer dependency failure is returned directly and cannot be mistaken for a
  controller or transport failure.
- Concurrent `Run` calls on one worker return
  `ErrHeartbeatWorkerAlreadyRunning` to the later caller.
- Separate worker instances remain protected by the scheduler's deadline
  compare-and-swap and durable outbox, but running duplicates is not the
  supported lifecycle model.
- The worker does not declare lease loss when local time passes an expected
  dispatch window. The controller remains authoritative.

## Security Boundary

Mandatory classification avoids a fail-open retry default. The deployment
must classify transient transport failures narrowly and stop on malformed
receipts, authorization failures, lease conflicts, journal corruption, and
other permanent conditions.

The worker does not authenticate transport, establish executor identity,
qualify time synchronization, enforce fencing at the target, or prove
liveness. It does not store provider credentials, backup data, WAL, restored
data, SQL evidence, or recovery verdicts.

Equal jitter is load-spreading behavior, not a cryptographic operation.

## Explicit Non-Goals

This decision does not implement:

- assignment polling or discovery, admission, drain, or revocation;
- a shared multi-claim scheduler or concurrency limits;
- a durable retry ledger, delivery audit stream, or operator diagnostics;
- an authenticated remote controller client or wire protocol;
- clock qualification or delivery-latency measurement;
- process spawning, service-manager integration, restart, or crash-loop
  control;
- executor liveness inference, lease expiry, or automatic reassignment;
- engine invocation, event/report/artifact delivery, secret resolution,
  target fencing, cleanup, or reconciliation; or
- a deployable controller, executor daemon, CLI, TUI, or web interface.

## Consequences

### Positive

- Retry policy is bounded, jittered, testable, and explicit.
- Persistent and non-retryable failures are distinguishable without parsing
  text.
- Cancellation and local lateness cannot become false lease verdicts.
- Response-loss retries continue to use the durable pending identity.
- Timing, one-step delivery, and worker lifecycle remain separate contracts.

### Costs

- A future executor must define and test its retry classifier.
- Worker retry state and outcome history are not durable.
- The in-process supervisor must discover, create, stop, and release one worker
  per durable active claim; the deployment still owns process supervision.
- Configuration can still be operationally unsafe until it is distributed and
  validated against qualified deployment timing.

## Promotion Criteria

Before this worker is enabled in a supported executor process:

1. preserve the implemented durable startup disposition and single-owner
   heartbeat supervision when assignment observation moves to an authenticated
   transport;
2. the retry classifier and timing settings must be versioned, reviewed, and
   exposed through payload-free diagnostics;
3. time synchronization and delivery latency must be qualified against the
   configured bounds;
4. process supervision must apply bounded restart backoff and surface terminal
   worker failures;
5. authenticated transport tests must cover response loss, partition,
   revocation, malformed receipts, deadline boundaries, and restart; and
6. target-side fencing and post-expiry reconciliation must remain independent
   of heartbeat success.
