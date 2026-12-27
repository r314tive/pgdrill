# ADR 0017: Lease-Bound Heartbeat Renewal Policy

- Status: accepted; controller intake and executor timing implemented
- Date: 2026-08-31

## Context

Heartbeat intake originally received a renewal duration from an in-process
controller service, while executor scheduling received another duration in its
own configuration. The executor could not set the value in a network payload,
but nothing durable proved that both processes used the same value. A
configuration mismatch could make an otherwise correct executor send every
heartbeat outside the controller's expected timing window.

Every controller lease already has an immutable initial interval:

```text
R = initial_expires_at - issued_at
```

Both timestamps are stored in `controller_attempt_leases`, covered by the
content-bound `lease_id`, and included in the admitted assignment retained by
the executor. The existing durable model therefore contains one suitable
renewal policy without another schema field or trust input.

## Decision

The initial lease interval is the heartbeat renewal duration for that claim.
It is fixed for the lifetime of the claim.

`AttemptHeartbeatRequest` contains only heartbeat identity, sequence, and exact
lease proof. It has no duration field. `heartbeatintake.Service` has no renewal
configuration. In the same serializable transaction that validates the active
lease, `controllerstore.Store` derives `R` from the immutable lease row and
records the applied value in the receipt.

`heartbeatschedule.Service` independently derives the same `R` from the
executor's admitted assignment. The scheduling configuration contains only
renewal lead time, maximum assumed clock skew, and delivery budget. A cycle
fails before preparation when the lease interval is invalid or cannot satisfy
the configured timing inequalities.

The receipt continues to retain `renewal_duration_ns`. It records the exact
duration applied by the controller and remains part of receipt identity and
deadline-chain verification.

## Compatibility

No controller schema migration is required. Schema v6 already binds the
initial interval in the lease identity and stores the applied duration in every
heartbeat receipt.

Historical schema-v6 receipts may contain a duration selected by the earlier
controller configuration. They remain valid historical evidence and exact
retries return their original content. The first new heartbeat accepted by this
implementation, and every later heartbeat for the claim, uses the immutable
initial lease interval. Verification therefore preserves existing receipt
chains without pretending that old records were produced under the new rule.

Existing executor assignments already contain the initial lease timestamps.
No assignment schema change or journal migration is needed.

## Failure Semantics

- Missing, malformed, or content-inconsistent lease state fails as controller
  corruption before a new heartbeat event is written.
- An invalid lease interval fails executor scheduling before a request is
  prepared.
- A stale or mismatched proof still fails as lease loss; policy derivation does
  not weaken authority checks.
- An exact retry returns the original receipt even when that historical receipt
  used a different duration.
- A malformed receipt presented to the executor is classified as a heartbeat
  conflict and cannot advance the local known deadline.

## Security Boundary

Removing duration from the request eliminates one policy input from the
executor-to-controller trust boundary. It does not authenticate either peer,
measure clock skew, prove delivery latency, or establish liveness. The
controller clock and exact current lease remain authoritative.

The lease and receipt hashes are integrity identities, not signatures. An
authenticated transport and protected controller storage remain required.

## Explicit Non-Goals

This decision does not implement:

- a separately tunable heartbeat duration;
- distribution of lead time, clock-skew bounds, or delivery budgets;
- polling, retry, jitter, backoff, or process supervision;
- transport authentication, enrollment, revocation, or authorization;
- target-side fencing, engine execution, cleanup, or reconciliation; or
- a deployable controller or executor.

## Consequences

### Positive

- Controller intake and executor scheduling now use one content-bound renewal
  duration without configuration coordination.
- The untrusted heartbeat request has a smaller immutable input surface.
- Existing schema-v6 stores and executor journals remain readable.
- Policy drift fails structurally instead of depending on operator discipline.

### Costs

- Initial lease duration and heartbeat renewal duration cannot be tuned
  independently for one claim.
- A future separate renewal policy requires a versioned lease identity,
  assignment contract, migration boundary, and compatibility tests.
- Lead time, clock qualification, and transport latency remain deployment
  assumptions until later control-plane stages.

## Promotion Criteria

Before remote heartbeat delivery is supported:

1. assignment delivery must preserve the exact content-bound initial lease
   timestamps;
2. installation checks must verify time synchronization and expose violations
   of configured skew and delivery bounds;
3. the bounded worker from [ADR 0018](0018-bounded-heartbeat-worker.md) must be
   integrated with durable assignment ownership, diagnostics, and process
   restart policy;
4. authenticated transport tests must cover replay, response loss, deadline
   boundaries, restart, revocation, and clock steps; and
5. target-side fencing and post-expiry reconciliation must remain independent
   of heartbeat timing success.
