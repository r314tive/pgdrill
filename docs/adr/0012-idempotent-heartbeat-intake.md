# ADR 0012: Idempotent Heartbeat Intake

- Status: accepted; internal store and application service implemented
- Date: 2026-08-28

## Context

A controller must renew an active executor lease without turning a lost network
response into a second renewal. The previous internal renewal operation accepted
only lease proof and duration. Repeating it after an uncertain response extended
the deadline again, so a caller could not distinguish an exact retry from a new
heartbeat.

Heartbeat delivery also needs an ordering rule. Accepting a later heartbeat
before a missing earlier one would hide a delivery gap and make replay behavior
depend on arrival races. Allowing the executor to choose the renewal duration
would move controller scheduling policy across the trust boundary.

## Decision

Controller schema v6 adds an immutable heartbeat receipt ledger. Each request
contains:

- a caller-generated `heartbeat_id`;
- a per-claim `sequence` starting at one and advancing without gaps; and
- the exact attempt, claim, lease, holder, and fencing proof.

The request contains no renewal duration. The store derives it from the
immutable initial lease interval already covered by `lease_id`; the executor
and the application service cannot override it. This policy binding is defined
in [ADR 0017](0017-lease-bound-heartbeat-renewal-policy.md). The service also
requires the executor identity established by its caller separately from the
heartbeat payload and rejects a missing or different identity before the
receipt store is called. See
[ADR 0014](0014-executor-principal-to-lease-binding.md).

Acceptance occurs in one serializable transaction. The store:

1. rejects a pending post-restore assignment gate;
2. observes controller time once;
3. validates the exact current lease and its exclusive deadline;
4. rejects heartbeat identity reuse, sequence reuse, stale sequence, and gaps;
5. requires the new deadline to extend the current deadline;
6. appends one `lease_renewed` event; and
7. inserts one content-bound receipt linked to that exact event.

An exact retry with the same heartbeat identity, sequence, and lease proof
returns the original receipt without another event or extension. The applied
lease-bound duration recorded in that receipt remains unchanged. Reuse of the
heartbeat identity or claim sequence with different immutable input fails
closed.

An old exact retry may return its historical receipt while the same lease is
still current, even after later heartbeats have been accepted. It fails with
lease loss after the claim is no longer active or its deadline has elapsed. A
receipt proves only that a renewal committed at its recorded controller time;
it is not proof that the lease remains current when the receipt is read.

## Migration And Verification

Schema v6 records the sequence and content-bound identity of the last attempt
event present when the receipt ledger is introduced. This boundary permits
valid `lease_renewed` events from schema v5 to remain readable without
inventing heartbeat identities that did not exist. Verification binds the
boundary to that exact event rather than trusting a mutable sequence alone.

Every renewal after that boundary must have exactly one receipt. Full store and
backup verification checks:

- migration-boundary, receipt, lease, and event content identities;
- exact event linkage and controller attribution;
- canonical observation and expiry timestamps;
- the previous-to-renewed expiry chain;
- contiguous per-claim heartbeat sequences; and
- absence of missing, orphaned, or pre-boundary receipts.

Upgrade from schema v5 first publishes and verifies a pre-upgrade snapshot, then
creates the empty receipt ledger and boundary transactionally. Existing lease
state and renewal history are preserved.

## Failure Semantics

Process loss before commit leaves neither event nor receipt. A retry creates
both. Process loss after commit leaves both, and a retry returns the original
receipt. Concurrent identical requests serialize to one created result and one
exact retry.

Heartbeat expiry remains a separate controller observation. Missing heartbeat
delivery does not prove that an executor stopped. A running lease that reaches
its deadline still enters `reconciliation_required`; it is not automatically
reassigned.

## Security Boundary

The receipt ledger authenticates no network peer. The application boundary now
requires a separately supplied executor principal and binds it to the holder in
the lease proof. The future transport must establish that trusted
identity independently of request content, reject replay outside the current
assignment, and preserve the request identity unchanged. Controller-side
fencing still requires executor and target-side enforcement before it prevents
stale physical mutation end to end.

The controller clock is authoritative for acceptance and expiry. Executor clock
values are neither requested nor trusted.

## Explicit Non-Goals

This decision does not implement:

- a heartbeat sender, collector loop, or network protocol;
- executor enrollment, mTLS identity, revocation, or capability negotiation;
- controller process lifecycle, supervision, restart, or backoff;
- executor health inference from a receipt;
- target-side fencing, cancellation, cleanup, or reconciliation;
- scheduling, commercial entitlement, or a deployable controller; or
- any recovery verdict or engine evidence.

## Consequences

### Positive

- Lost responses cannot silently extend a lease twice.
- Delivery order is explicit and durable per claim.
- The content-bound initial lease interval, rather than untrusted executor or
  parallel process configuration, sets the renewal term.
- Migration preserves earlier valid renewal history without weakening new
  receipt requirements.
- Backup, restore, corruption, concurrency, process-loss, and sequence behavior
  are independently verifiable.

### Costs

- Every accepted heartbeat adds both an attempt event and a receipt row.
- A missing sequence must be retried before later heartbeats can be accepted.
- A sender must retain heartbeat identity and sequence until acceptance is
  certain.
- The protocol still needs authenticated transport, supervised scheduling, and
  executor/engine integration before it is operational. Local assignment and
  retry durability are defined in
  [ADR 0013](0013-durable-executor-assignment-and-heartbeat-outbox.md), while
  bounded one-cycle timing is defined in
  [ADR 0016](0016-bounded-heartbeat-scheduling-cycle.md).

## Promotion Criteria

Before remote heartbeat delivery is supported:

1. transport authentication must establish the peer identity consumed by the
   implemented application-layer holder binding;
2. reconnect and replay tests must preserve heartbeat identity and ordering;
3. partition tests must prove that expiry never implies executor termination;
4. executor and target boundaries must reject stale fencing tokens before each
   mutation; and
5. controller restart and supervision must surface intake and expiry-worker
   failure without hidden retry loops.
