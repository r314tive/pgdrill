# ADR 0023: Durable Assignment Claim Acquisition

- Status: accepted; extended by ADR 0024 and ADR 0025
- Date: 2026-09-04

## Context

The controller's `ClaimNext` operation changes durable authority: it leases one
queued attempt to one executor and binds that lease to a caller-supplied
`claim_id`. An executor that generates the identity only in memory has an
ambiguous failure window. The controller may commit the lease and lose its
response before the executor records the assignment. After process restart,
the executor cannot distinguish that case from a request that never committed.
Generating another identity can leave the first attempt leased while claiming
different work.

The existing executor journal could idempotently admit an assignment supplied
by a caller, but it did not prove that the assignment was the response to a
request committed locally before the controller call. Direct admission was
therefore sufficient for fixed integration tests, not for assignment discovery
across response or process loss.

This decision closes that request/response durability boundary without yet
creating a daemon or changing the fixed startup-worker ownership model.

[ADR 0024](0024-authoritative-assignment-claim-reconciliation.md) extends this
initial v3 decision with controller tombstones, executor schema v4, and bounded
authoritative reconciliation. Statements below about retaining queue-empty or
inactive claims unresolved describe the original v3 boundary, not the current
internal behavior.

[ADR 0025](0025-restore-lineage-bound-assignment-claims.md) further binds
current requests, assignments, receipts, and executor claims to the controller
restore lineage. Statements below that omit controller identity or epoch fields
describe the original request format.

Executor schema v11 extends the original empty-journal restriction with a
verified `ready -> acquiring` boundary. The exact request freezes the existing
startup snapshot until a matching outcome commits; no worker can activate that
snapshot. Subsequent acquisition and execution require fresh reconciliation.
See [the current local-owner contract](../executor-configuration.md#local-process-owner).
The first-assignment-only statements below describe the original v3 decision.

## Original V3 Decision

Executor journal schema v3 adds a durable assignment-claim ledger. Each row
contains:

- a random canonical `claim_id`;
- the journal-bound executor identity used as `holder_id`;
- the exact requested lease duration;
- the local preparation time; and
- after successful admission, the exact assignment digest and resolution time.

At most one row may be unresolved. A resolved row is retained as causal
evidence rather than deleted.

`PrepareAssignmentClaim` commits the request before it can cross the controller
boundary. If an unresolved row already exists, it returns that exact request
unchanged. A caller-supplied replacement duration does not mutate or supersede
pending input. Random identity generation is bounded and rejects collisions.

`internal/application/assignmentacquire.Service.AcquireOne` performs one
transport-neutral operation:

1. prepare or load the exact durable request;
2. call `ClaimNext` with its `claim_id`, holder, and lease duration;
3. distinguish an empty queue from a returned assignment;
4. canonicalize and validate a returned assignment; and
5. atomically insert the assignment, initialize heartbeat state, and resolve
   the claim ledger row.

The controller response must match the pending `claim_id`, holder, and lease
duration. Exact retries after local admission return the retained assignment.
Different content, a missing request, or a mismatched response fails closed.

The first implementation permits preparation only when the startup generation
is `unresolved` and the journal has no assignments. An unresolved request
blocks direct assignment admission and startup reconciliation. This preserves
the current fixed startup snapshot: a claim cannot appear while another set of
workers is ready or supervising. Supporting later assignments requires a new
ownership protocol rather than relaxing this guard.

## Original V3 Failure Semantics

| Failure point or outcome | Durable result | Required next action |
| --- | --- | --- |
| Before request preparation commits | No request exists | A later call may prepare a new request |
| After preparation, before controller commit | The request remains unresolved | Retry the same request |
| Controller queue is empty | The request remains unresolved | A later poll reuses the same request |
| Controller commits but its response is lost | Controller lease and unresolved local request may coexist | Reopen if needed and retry the same request |
| Controller returns malformed or mismatched content | The request remains unresolved | Diagnose the controller boundary; do not admit the content |
| Assignment transaction fails before commit | The request remains unresolved | Retry the same request and assignment response |
| Assignment transaction commits but its response is lost | Assignment, heartbeat state, and resolved claim are all durable | Exact local retry returns the retained assignment |
| Controller reports that the claim is no longer active | The request remains unresolved | Reconcile or explicitly abandon it through a future authoritative protocol |

An unresolved claim is deliberately not discarded on a controller error or
empty queue. Absence of a response does not prove absence of a controller
commit. The v3 API had no abandonment operation because local time or an
untrusted transport error is insufficient authority to release the identity.

## Original V3 Integrity And Recovery

Journal verification checks that:

- every claim holder matches the journal identity;
- preparation and resolution timestamps are canonical and causal;
- an unresolved claim exists only at the supported empty, unresolved startup
  boundary;
- every resolved claim matches one admitted assignment's digest, holder,
  `claim_id`, lease duration, and admission time;
- assignment-claim cardinality remains within the assignment retention bound;
  and
- the database contains at most one unresolved claim.

Verified journal backup and offline restore include unresolved and resolved
claim state. Schema v2 to v3 migration uses the existing verified
backup-before-migrate path. A schema v2 journal has no historical claim ledger,
so existing admitted assignments are not retroactively represented as claimed
through this protocol.

## Security Boundary

The durable request prevents accidental identity loss and conflicting local
admission. It is not peer authentication. The controller client must establish
and authorize the executor principal independently, and the authenticated
principal must agree with the request holder.

The ledger is secret-free. It stores assignment identity, timing, and a digest,
not provider credentials, backup payload, WAL, restored files, SQL output, or
report content. Its digests provide local consistency and binding, not a
signature or proof against a privileged host actor.

## Original V3 Non-Goals

This decision does not implement:

- a polling loop, daemon, service-manager integration, or process supervision;
- assignment admission after the current fixed startup batch is created;
- remote transport, executor enrollment, authentication, authorization, or
  revocation;
- timing-policy distribution, clock qualification, retry policy, or queue
  notification;
- authoritative pending-claim resolution after lease loss, which ADR 0024
  subsequently defines;
- engine invocation, target fencing, secret resolution, cleanup, or running
  process reattachment; or
- a recovery verdict, availability claim, supported deployment profile, or
  commercial entitlement check.

## Original V3 Consequences

### Positive

- Controller response loss and executor restart reuse one exact claim
  identity.
- A controller assignment cannot be admitted through the claimed path without
  durable request history.
- Assignment insertion, heartbeat initialization, and claim resolution have
  one local commit boundary.
- Under the original v3 behavior, queue-empty polling reused one unresolved
  identity instead of generating a new identity on every call.
- Backup, migration, diagnostics, and integrity verification expose the
  unresolved boundary without retaining secret payloads.

### Costs

- An unresolved request blocks startup until it succeeds or a future
  authoritative reconciliation operation resolves it.
- The current operation can acquire only the first assignment for an empty
  unresolved journal; it is not a dynamic executor loop.
- Resolved ledger rows consume bounded local metadata for the lifetime of their
  retained assignments.
- Controller and executor commits remain separate durability domains, so exact
  retries are required to converge after ambiguous failures.

## Promotion Criteria At This Decision

Before assignment acquisition is used by a supported unattended executor:

1. define authenticated executor enrollment, holder authorization, rotation,
   drain, and revocation;
2. add an authoritative observation and abandonment protocol for unresolved
   claims that are no longer active;
3. integrate acquisition with startup recovery and a bounded dynamic worker
   ownership model without changing the fixed snapshot underneath active
   workers;
4. distribute and validate lease, polling, retry, and clock policy;
5. package the controller and executor process lifecycle, upgrades, journal
   backup, restore, and operator diagnostics;
6. add target-side fencing and retained-running reconciliation; and
7. retain adversarial evidence for partitions, queue races, claim expiry,
   process termination, restart, upgrade, corruption, and controller restore.
