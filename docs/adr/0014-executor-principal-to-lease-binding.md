# ADR 0014: Executor Principal To Lease Binding

- Status: accepted; internal application guard implemented
- Date: 2026-08-28

## Context

Controller lease proof contains a holder identity, but that value originates in
the operation payload. Heartbeat intake, execution start, and terminal report
intake previously accepted only the proof. Their documentation required a
future transport to authenticate the executor and compare it with the holder,
but the application signatures did not make that comparison mandatory. A
transport adapter could therefore validate a peer and still accidentally omit
the binding before invoking a durable operation.

The application layer must distinguish a principal supplied independently of
the request from a self-asserted holder without selecting HTTP, gRPC, mutual
TLS, certificate enrollment, or any other wire mechanism prematurely.

## Decision

`internal/application/executorprincipal` provides the common fail-closed guard
for executor-originated operations. The caller supplies the executor principal
separately from the request or lease proof. The guard requires that identity to
use the controller's bounded principal syntax and to equal the proof's exact
holder.

The guard is mandatory before:

- an assigned attempt crosses the durable execution-start boundary;
- a heartbeat reaches the controller receipt ledger; and
- a terminal engine report reaches either the report store or controller
  terminal ledger.

Identity rejection occurs after context validation and before any durable read
or write required by the operation. The controller store still validates the
complete attempt, claim, lease, holder, fencing token, state, and deadline. The
new guard does not replace those checks.

The separately supplied principal is not copied into reports or recovery
evidence. It is already represented by the controller lease holder and future
audit record.

## Security Boundary

The guard binds an identity; it does not establish one. A process or transport
adapter invoking these services remains responsible for authenticating its
peer, authorizing the operation, preventing confused-deputy use, and preserving
the trusted identity separately from untrusted request fields.

An in-process caller is trusted only within the future single-host controller
process boundary. A remote adapter must derive the identity from reviewed
mutual authentication and must never populate it from a request body, header,
query parameter, assignment payload, or lease proof.

## Failure Semantics

- A missing or different executor principal fails before attempt start,
  heartbeat acceptance, report persistence, or terminal transition.
- Retrying the exact operation with the correct principal preserves the
  existing idempotency and process-loss semantics.
- Identity failure does not release, expire, requeue, or otherwise reinterpret
  the lease.
- Context cancellation is reported before identity validation and causes no
  durable side effect.

## Explicit Non-Goals

This decision does not implement:

- peer authentication, certificate issuance, enrollment, rotation, or
  revocation;
- HTTP, gRPC, queue, Unix-socket, or other transport framing;
- RBAC, tenant scope, executor-pool scope, capability negotiation, or approval;
- heartbeat production, timing, retry, or liveness inference;
- executor polling, engine invocation, terminal delivery, or supervision;
- target-side fencing or stale-process termination; or
- a recovery verdict, report field, or commercial entitlement decision.

## Consequences

### Positive

- Future adapters cannot invoke the three implemented executor write paths
  without making principal binding explicit.
- A lease holder copied from an untrusted payload is insufficient on its own.
- Start, heartbeat, and terminal intake share one error and one comparison rule.
- Existing controller and executor durability semantics remain unchanged.

### Costs

- Every in-process caller must supply the executor principal separately from
  operation content.
- This is only one prerequisite for remote execution; it does not make the
  current services network-safe.
- Operator-initiated release, expiry, and reconciliation use different actor
  and authorization semantics and remain outside this guard.

## Promotion Criteria

Before any remote executor endpoint is supported:

1. the transport must establish the identity independently of request content;
2. endpoint tests must prove mismatch rejection before all durable side effects;
3. enrollment, revocation, pool scope, and protocol-version checks must precede
   application invocation;
4. replay and response-loss tests must preserve the exact lease and content
   identities; and
5. target and executor boundaries must reject stale fencing authority before
   every mutation.
