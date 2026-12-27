# ADR 0030: Durable Claim Outcome Acknowledgement

- Status: accepted and implemented as an internal protocol foundation
- Date: 2026-09-07

## Context

Controller schema v10 durably binds every new assignment claim to an enrolled
executor stream and a strictly increasing sequence. The controller retains the
exact lease or non-assignment resolution so response loss can be reconciled.
The executor retains the matching assignment or resolution in its private
journal.

That protocol has no durable statement that the executor committed the
outcome. Deleting a controller outcome would therefore make an unresolved
response-loss retry impossible to distinguish from a new request. Keeping all
outcomes avoids that ambiguity but leaves controller and executor claim state
unbounded. [ADR 0026](0026-acknowledged-claim-retirement-before-compaction.md)
requires acknowledgement before any supported retirement or compaction.

Acknowledgement must not be inferred from a later claim, heartbeat, process
restart, lease expiry, elapsed time, or stream revocation. None of those events
proves that the executor journal committed the exact controller response.

## Decision

The executor creates a claim-outcome acknowledgement only from a sequenced
claim whose exact outcome is already durable in the same journal. The
acknowledgement contains:

- controller database identity and claim assignment epoch;
- executor claim-stream identity and claim sequence;
- claim and holder identities;
- outcome kind, either `assignment` or `claim_resolution`;
- the controller-native outcome digest; and
- a deterministic acknowledgement identity covering all preceding fields.

For an assignment, the outcome digest is the content-bound controller lease
identity. For a non-assignment resolution, it is the content-bound resolution
identity. Both are represented as canonical `sha256:` digests. The
acknowledgement does not use an executor timestamp or random identifier, so the
same durable outcome always reconstructs the same request after process loss.

Preparing delivery records that exact request in the executor journal. The
controller returns an immutable receipt that repeats every acknowledged field,
adds its acceptance time, and has a content-derived receipt identity. The
executor commits only a byte-for-byte matching canonical receipt. Request loss,
response loss, and restart therefore retry one immutable operation.

The controller accepts an acknowledgement only when the named stream and exact
claim outcome already exist and every stream, epoch, sequence, holder, kind,
and digest field agrees. A revoked or historical stream may acknowledge an
existing outcome; revocation prevents new claims but does not erase response
delivery that already committed. An acknowledgement never creates, renews, or
revives a lease.

### Contiguous acknowledgement watermark

Controller state records an acknowledged prefix for every stream position.
The initial value is one less than that stream's accepted baseline. Individual
acknowledgements may arrive out of order and remain durable, but the prefix
advances only across a complete contiguous sequence. A gap leaves the prefix
unchanged. Closing the gap advances over any already retained consecutive
acknowledgements in the same transaction.

The watermark is acknowledgement evidence, not a deletion boundary. This ADR
defines detailed acceptance lookup. The separate retirement checkpoint in
[ADR 0031](0031-digest-confirmed-claim-retirement-boundary.md) permits a retired
claim response without physically compacting the interval. For acknowledgement
delivery after retirement,
[ADR 0033](0033-retirement-aware-acknowledgement-delivery.md) adds a distinct
negative closure instead of reproducing the original acceptance receipt.

### Executor lifecycle

The executor acknowledgement outbox is independent of assignment and heartbeat
outboxes:

1. commit the assignment or canonical controller resolution;
2. derive and durably prepare its exact acknowledgement;
3. submit it through a controller-authenticated application boundary;
4. commit only the matching immutable controller receipt; and
5. retain the claim and assignment-linked state until their separate retention
   conditions are satisfied.

A deployable assignment loop must prioritize retained acknowledgement work so
a controller partition cannot silently create unlimited unacknowledged claim
history. This ADR does not itself provide that loop.

## Compatibility

Only protocol-v3 claims with stream identity and sequence may be acknowledged.
Legacy epoch-less or unsequenced claims remain readable under their original
protocol and are not assigned synthetic acknowledgement evidence.

Controller migration creates an empty acknowledgement ledger and initializes
one no-progress watermark for every existing stream position. Existing
sequenced outcomes can then be acknowledged normally. Executor migration
creates an empty acknowledgement outbox; a resolved sequenced claim can derive
its request lazily without changing the retained outcome.

Controller and executor backup, restore, upgrade, diagnostics, and full
verification include the new rows. Restoring an older controller backup cannot
invent acknowledgements absent from that snapshot. Restoring an older executor
backup continues to preserve the greater claim-sequence high-water, but does
not claim that omitted acknowledgement receipts survived.

## Security Boundary

The request digest is integrity metadata, not caller authentication. The
application service requires a principal supplied independently of the request
and binds it to the retained holder identity. A deployable transport must
authenticate that principal and provide replay-resistant channel security.

An acknowledgement proves only that one exact controller outcome was committed
to the executor journal before the request was prepared. It does not prove:

- that assigned execution started or completed;
- that a lease or target mutation is no longer active;
- that recovery evidence is available;
- that owned resources are absent or isolated; or
- that the claim or any dependent record is eligible for deletion.

## Failure Semantics

- Failure before executor preparation leaves no acknowledgement request.
- Failure after preparation leaves the same request pending.
- Failure before controller commit leaves no acknowledgement or watermark
  advance.
- Failure after controller commit returns the original receipt on retry.
- Failure before executor receipt commit leaves the request pending and retries
  the same acknowledgement identity.
- A duplicate exact request is idempotent.
- Reuse of an acknowledgement, claim, stream position, or outcome identity with
  different content fails closed.
- An out-of-order acknowledgement is retained but cannot skip the missing
  prefix.

## Consequences

This protocol supplies the first durable proof required by claim retirement and
makes acknowledgement progress independently verifiable. It also adds state
that must remain protected by controller and executor backup, restore, and
corruption checks.

The separate digest-confirmed retirement watermark and retired-request response
are implemented internally under
[ADR 0031](0031-digest-confirmed-claim-retirement-boundary.md). Detailed outcome
deletion, compaction rollback artifacts, executor claim deletion, whole-stream
decommission, authenticated transport, and an unattended delivery loop remain
future work under ADR 0026.
