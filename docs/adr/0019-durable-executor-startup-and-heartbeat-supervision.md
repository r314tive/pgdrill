# ADR 0019: Durable Executor Startup And Heartbeat Supervision

- Status: accepted; worker scope extended by ADR 0021 and ADR 0022
- Date: 2026-09-01

## Context

[ADR 0013](0013-durable-executor-assignment-and-heartbeat-outbox.md) defines a
private executor journal and a bounded read-only inventory of retained
assignments. [ADR 0018](0018-bounded-heartbeat-worker.md) defines one blocking
heartbeat worker for one already known claim. Neither decision previously
answered the process-start questions between them:

- which retained assignments still have current controller authority;
- how the observation is bound to one exact startup pass;
- where the resulting active or inactive decision survives process failure;
- when one process obtains exclusive ownership of all selected workers; and
- what happens when a worker fails or ignores cancellation.

A read-only snapshot alone cannot grant authority. Starting workers directly
from retained local state could revive a released, expired, terminal, or
superseded claim. Starting them before durable ownership is committed could also
allow two lifecycle paths to supervise the same claim.

## Subsequent Decision

[ADR 0021](0021-unified-startup-assignment-worker-ownership.md) extends the
supervisor with explicit continuous and completing worker policies and places
newly leased execution plus retained running work under the same durable startup
session. [ADR 0022](0022-retained-running-terminal-reconstruction.md) replaces
running heartbeat maintenance with completing terminal reconstruction or
no-renewal expiry quarantine. The heartbeat-only restrictions below describe
the original scope of this decision; they are not the current assembled
application boundary.

Executor schema v11 adds a non-executable `acquiring` phase to preserve a pending
assignment request and its frozen ready snapshot across reopen. The matching
outcome invalidates the snapshot transactionally; a worker still requires fresh
reconciliation and exclusive activation. See
[the local-owner lifecycle](../executor-configuration.md#local-process-owner).

## Decision

Executor journal schema v2 adds one singleton startup state row and one durable
disposition per retained claim. The lifecycle is:

```text
unresolved -> reconciling -> ready -> supervising -> unresolved
                 |             |
                 +-- replaced -+
```

`idle` exists only in a newly initialized schema before the first successful
open. Every successful `Open` fully verifies the journal and then atomically
invalidates any previous startup session by incrementing its generation,
deleting dispositions, and entering `unresolved`. This makes process restart a
durable ownership boundary. An open journal never resumes workers solely from a
prior process's `ready` or `supervising` state.

### Reconciliation Session

`BeginStartupReconciliation`:

1. verifies the complete journal in one serializable transaction;
2. captures the compact assignment and heartbeat snapshot from ADR 0013;
3. creates a random 96-bit session identity and increments the generation;
4. deletes dispositions from an obsolete non-supervising session; and
5. commits `reconciling` with controller database identity, snapshot digest,
   assignment count, and start time.

An active `supervising` session cannot be replaced while that journal handle is
open. A later exclusive `Open` invalidates the state after acquiring the process
lock. That lock proves that no other journal owner remains; it does not prove
that a caller which explicitly closed the old handle has stopped every goroutine
in the same process.

`internal/application/executorstartup.Service` reads the exact snapshot in
bounded deterministic pages and asks a trusted observer for every assignment.
It commits nothing unless it receives one identity-matching observation for the
complete unchanged snapshot.

Each observation is bound to:

- controller database identity, random startup session, and generation;
- claim, assignment digest, attempt, lease identity and generation, holder, and
  fencing token;
- observation time and latest controller event sequence;
- active or inactive disposition and a typed authority state; and
- the current controller deadline for active authority.

Active authority is limited to the exact retained lease in `leased` or
`running` state. Inactive authority is classified as `released`, `expired`,
`terminal`, `superseded`, or `absent`. Every observation time is at or after the
current startup-session start and local assignment admission. Active
observations must have a deadline after both observation and durable commit.
They cannot regress behind the last
controller deadline already acknowledged by the executor. Inactive transition
evidence must advance beyond the retained assignment or latest acknowledged
heartbeat event; absence has no event sequence.

`CommitStartupReconciliation` re-verifies the complete unchanged journal,
canonicalizes every observation, stores each payload and SHA-256 digest, and
commits one aggregate content digest with phase `ready`. Missing, duplicate,
stale, malformed, replayed, assignment-mismatched, deadline-regressing, or
concurrently changed input fails closed. Observation payloads are bound to the
random session and generation, so a response from an earlier startup pass
cannot be replayed into a later pass.

The journal freezes the retained assignment set while a session is `ready` or
`supervising`. A new assignment is rejected because it would not belong to the
complete disposition set. A new heartbeat write is also rejected while the
session is `ready`; exact assignment admission and pending-heartbeat retries
remain idempotent because they do not change durable state. Heartbeat writes are
allowed after activation in `supervising` only for claims with an `active`
disposition. Full verification requires the disposition set to cover every
retained assignment.

Executor diagnostics expose the startup generation, phase, reconciled
assignment count, and active/inactive counts. They do not expose the random
session identity or observation payloads.

The current `LocalObserver` reads a process-locked local controller store in the
same process. It checks the controller database identity and exact attempt on
every call without mutating controller state. A pending controller restore
reconciliation gate rejects the startup pass before attempt observation. This
is a testable in-process trust boundary, not a remote authentication protocol.

Controller observations are individual point-in-time reads. They are not one
atomic controller snapshot, and the controller and executor databases do not
share a transaction. A controller transition after an observation but before
the executor commit can therefore make that durable observation historical.
This original slice started heartbeat workers only: their controller requests are
validated again against the exact current lease. The disposition must not be
used to authorize recovery-engine or target mutation.

### Assignment-Owned Heartbeat Supervision

`internal/application/executorsupervisor.Supervisor` reads only durable active
dispositions for one exact `ready` session. It:

1. discovers assignments in bounded pages and enforces a configured worker cap;
2. constructs every worker before any durable activation or goroutine start;
3. rechecks that every active authority deadline is still in the future;
4. atomically changes the exact session from `ready` to `supervising`;
5. starts one context-bound heartbeat worker per active claim; and
6. cancels all peers on parent cancellation or the first worker exit.

The factory contract is construction-only. It must not start a goroutine or
perform external mutation. A duplicate claim, invalid page, capacity overflow,
construction failure, nil worker, stale session, expired active authority, or
activation race fails before worker start.

Worker failures retain their claim identity and are returned in deterministic
claim order. A worker that returns nil before cancellation is an unexpected
exit. A peer that returns nil after supervisor cancellation is treated as a
graceful shutdown. Parent cancellation remains cancellation. After every
started worker has stopped, the supervisor uses a separate bounded context to
release the durable session back to `unresolved`, forcing a new authority pass
before restart.

If any worker ignores cancellation beyond the configured shutdown timeout, the
supervisor deliberately leaves the session in `supervising`. Releasing it would
permit another lifecycle to start while the old goroutine may still act. The
caller must not close and reopen the journal in that surviving process. The
process supervisor must terminate it; only then may the next process acquire the
lock and let `Open` invalidate the stale session. The internal API cannot prove
this process-lifecycle condition by itself.

This decision originally limited the supervisor to heartbeat workers.
[ADR 0020](0020-assigned-engine-execution-boundary.md) later defined the
one-assignment engine composition, and ADR 0021 now places both lifecycles under
one durable ownership decision. ADR 0022 prevents false liveness for retained
running work. Target-observed reconciliation, fencing, cleanup, process
supervision, and restart of an already running engine remain outside that
composition.

## Schema Upgrade

Executor schema changes are never applied automatically by `Open`. A schema-v1
journal returns `ErrJournalMigrationRequired`.

The internal `executor.Upgrade` primitive:

1. takes the exclusive journal lock and rejects pending restore recovery;
2. validates the exact supported old schema and complete migration ledger;
3. creates and publishes a private manifest-bound online backup outside the
   journal directory;
4. independently verifies that published backup;
5. applies v1 to v2 in one serializable transaction; and
6. fully verifies the migrated current schema before success.

Schema v1 backup artifacts remain independently verifiable. Offline restore
accepts only the current schema because restoring an old journal without the
upgrade procedure would make normal startup unusable. A failure before migration
commit leaves schema v1 retryable; process loss after commit leaves a fully
verifiable schema v2 journal. The verified pre-upgrade artifact is retained in
both cases.

This is an internal storage primitive. There is no operator CLI command,
service lifecycle, retention policy, or packaged upgrade runbook yet, so it is
not an operator-ready upgrade workflow.

## Failure Semantics

- Process loss during observation leaves `reconciling`; the next `Open`
  invalidates it and requires a new pass.
- Process loss after disposition commit leaves `ready`; the next `Open`
  invalidates it and requires a new pass.
- Process loss while workers run leaves `supervising`; the next exclusive
  `Open` invalidates it only after the old process has released the lock.
- Journal change between snapshot and commit rejects the complete pass; partial
  dispositions are never published.
- A controller transition after an individual observation may make that
  observation historical before commit. The next heartbeat is still validated
  against current controller authority; this disposition grants no engine or
  target-mutation authority.
- Controller commit followed by lost response preserves the exact pending
  heartbeat for retry. Cancellation before executor acknowledgement does not
  invent a new heartbeat.
- Concurrent activation permits exactly one owner of one exact session.
- A release failure remains visible and is joined with the original worker or
  cancellation result.
- A shutdown timeout does not release ownership.
- After a shutdown timeout, same-process journal close and reopen is an unsafe
  caller error; process termination is required before another `Open`.
- Startup state, observation payload, row identity, or aggregate digest drift
  fails full journal verification and reopen.
- Migration failure before commit preserves the old schema and verified backup;
  failure after commit leaves the new schema subject to normal full verification.

## Security Boundary

The startup observation and disposition contain no repository credential,
database password, private key, backup payload, WAL, restored row, raw SQL
output, or engine verdict. Their hashes provide local consistency and replay
binding, not signatures or proof of origin.

`LocalObserver` trusts access through the local controller store's process lock.
It does not establish a controller or executor principal over a network, and it
does not create a transaction spanning the controller and executor journals. A
remote observer must mutually authenticate both endpoints, authorize the
executor and controller domain independently of request fields, bind responses
to the exact session nonce, enforce message size and time bounds, and retain the
same fail-closed identity checks.

Durable heartbeat ownership does not make target mutation safe. The fencing
token is not yet enforced at the executor/target mutation boundary. A released
or expired executor could therefore remain dangerous outside this heartbeat
path until target-side fencing and process isolation are implemented.

## Explicit Non-Goals

This decision does not implement:

- a controller or executor daemon, service manager, or supported process profile;
- remote assignment polling, enrollment, mTLS, authorization, or revocation;
- timing and retry-policy distribution or clock qualification;
- engine invocation, secret resolution, target provisioning, target-side
  fencing, cleanup, or terminal report delivery;
- automatic controller expiry, attempt requeue, or post-expiry target
  reconciliation;
- dynamic recovery-worker admission or retained-running restart semantics;
- operator-facing journal backup, upgrade, restore, retention, or inspection
  commands; or
- a recovery claim, policy verdict, SLA, HA, or multi-controller guarantee.

## Consequences

### Positive

- Retained local work cannot start a heartbeat worker without one complete set
  of identity-bound point-in-time controller observations.
- Startup response replay, partial observation, journal races, and duplicate
  process ownership fail closed.
- A pending heartbeat survives restart and is delivered under the same durable
  assignment-owned lifecycle.
- Worker construction, activation, run, shutdown, and release have explicit
  bounded failure semantics.
- Schema migration has a mandatory verified rollback point and no automatic
  startup mutation.

### Costs

- Every successful journal open writes a new startup generation and requires a
  fresh authority pass before worker activation.
- The local observer is useful only for the in-process single-site foundation;
  remote execution still needs a separate authenticated protocol.
- Separate controller and executor transactions leave a bounded observation
  race; current authority is rechecked by heartbeat intake, not proven by the
  stored disposition alone.
- An uncooperative worker requires process termination rather than in-process
  ownership reuse.
- The operator surface for journal migration and lifecycle is still absent.
- Heartbeat supervision advances one control-plane slice but does not make the
  controller or executor deployable.

## Promotion Criteria

Before this path is enabled in a supported executor process:

1. add an authenticated, bounded remote observer and heartbeat client with
   enrollment, rotation, revocation, replay, partition, and response-loss tests;
2. distribute versioned timing and retry policy and qualify clock skew and
   delivery latency against those bounds;
3. implement target-side fencing and prove stale authority is rejected before
   every engine mutation independently of heartbeat success;
4. define target-specific checkpoint, process reattachment, cancellation,
   cleanup, release, and requeue semantics beyond ADR 0022's no-renewal
   quarantine;
5. add an operator-facing, artifact-verified executor upgrade and rollback
   workflow with retention and failure diagnosis;
6. run the lifecycle under a real process supervisor and prove clean shutdown,
   forced termination, restart, and journal-lock behavior; and
7. retain end-to-end tests across controller and executor durability domains for
   restart, response loss, corruption, migration, concurrent activation, and
   uncooperative shutdown.
