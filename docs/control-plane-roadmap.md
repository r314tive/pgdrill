# Control Plane And Interface Roadmap

Status as of 2026-09-08: the daemon-free planner, local history, manual
interrupted-attempt recovery, typed native/CNPG execution, fleet planning,
bounded read-only history query, local current-producer execution intake, and
transactional typed inventory, technical run admission, attempt dispatch, and
durable terminal report intake are implemented in the current source. The
executor-local foundation also includes durable startup reconciliation and
one fixed startup session that owns newly leased engine execution and retained
running terminal reconstruction or no-renewal expiry quarantine using separate
local controller and executor stores. Assignment requests, snapshots,
resolutions, and executor claims are bound to a derived controller restore
lineage, so delayed pre-restore requests cannot acquire post-restore work. The
complete
CP1 service set and every distributed control-plane section remain incomplete;
there is no dynamic assignment loop, controller binary, executor daemon, or
supported wire API.

`executorlocal.Owner` now assembles that fixed batch under both exclusive
process locks with file-bound engine configuration and real local heartbeat
delivery. It opens initialized state only and refuses lock release after
unproven worker shutdown. This closes local ownership composition, not process
installation, continuous queue refill, or external target quiescence. Its
operational contract is in [executor configuration](executor-configuration.md).

Before running a batch, the owner can now acquire subsequent assignments through
the same journal. Executor schema v11 freezes a verified ready snapshot in a
non-executable `acquiring` phase until the exact request is resolved. Process loss
retains the pending request; admission or resolution atomically invalidates the
snapshot. Fresh reconciliation is mandatory before another request or execution.
This is explicit bounded acquisition between batches, not admission into running
workers, automatic stream enrollment, or an unattended executor loop.

This document describes how `pgdrill` can grow from a single-run CLI engine
into a fleet product without moving restore correctness into a scheduler or UI.
The prerequisite engine gates are tracked in [the main roadmap](roadmap.md) and
[ADR 0001](adr/0001-engine-v0.2-and-control-plane-boundary.md).

## Product Boundary

The engine proves one concrete recovery attempt. The control plane decides
which attempts should exist, where they may run, and when they may overlap.

The engine owns:

- immutable run input and attempt identity
- provider and target protocol validation
- restore execution, checks, evidence, and cleanup
- lifecycle events and a terminal report
- idempotency and reconciliation of its own mutations

The control plane owns:

- source and target inventory
- selectors and placement
- schedules and concurrency
- leases, retry policy, and attempt history
- RBAC, audit, notifications, and retention

Neither the controller nor an interface may bypass engine validation or
construct a passed report directly.

The accepted first deployment is one self-hosted controller for one customer
administrative domain. Multi-tenancy, hosted metadata, and a browser interface
are later gates, not assumptions embedded in the first schema. This decision and
its alternatives are recorded in
[ADR 0003](adr/0003-single-tenant-self-hosted-control-plane.md).

## Topology Model

The user-facing model should describe intent with typed resources, not an
arbitrary graph of shell commands or server-to-server copies.

### BackupSource

A logical PostgreSQL cluster and its backup repository:

- stable source identity and labels
- provider driver and non-secret repository reference
- execution pool able to reach the repository
- PostgreSQL/provider compatibility metadata discovered by an executor

The live database host is inventory context. A drill normally reads a backup
repository and does not copy data from the live server.

### TargetPool

A set of disposable restore destinations:

- target driver and execution pool
- capacity class, PostgreSQL compatibility, and placement labels
- namespace, account, region, network, or filesystem boundary references
- cleanup policy and maximum lease duration

Secrets and concrete credentials are resolved by the selected executor and are
never embedded in planner output.

### ProbeProfile

A named, versioned set of required checks and their timeouts. A run records the
resolved profile revision so later edits cannot change the meaning of history.

### RecoveryPolicy

The proof expected from a run:

- backup selection and recovery target
- maximum backup age and RPO
- maximum restore and readiness duration
- required probe profile
- required evidence and cleanup outcome

### DrillSet

Fleet intent:

- source selector
- target-pool reference or selector
- schedule and concurrency policy
- placement constraints, spread keys, and exclusions
- recovery-policy reference

### DrillRun

One immutable planner output consumed by the engine. It contains concrete
source, backup-selection intent, target placement, policy/profile revisions,
and idempotency identity. A retry creates another attempt under the same
logical run; changing resolved inputs creates a new run.

## Topology Coverage

The current planner supports:

- one source to one fixed target
- many selected sources to one compatible target pool
- exact source/target ID filters combined with exact label matches
- explicit execution-pool, engine-mode, source-driver, and native-target
  compatibility
- deterministic least-assigned placement with per-target capacity
- fleet-wide and per-drill-set expansion bounds

The following topology behavior remains future work:

- one source intentionally expanded across several target classes or regions
- a full source-by-target compatibility matrix
- spread across zones or executors
- anti-affinity and failure-domain exclusions
- schedules and concurrency across separately compiled plans

The planner must reject an empty or incompatible expansion and expose the
reason before scheduling. It must also provide a bounded expansion preview so a
broad selector cannot create an accidental fleet-wide drill storm.

The current fleet format is an offline planning contract, not controller desired
state. In particular, schedules, secret references, executor identities, leases,
RBAC, approvals, and retention are intentionally absent. They require separate
versioned controller records rather than backward-incompatible additions that
change the meaning of the stable `pgdrill.fleet/v1` planner input.

The accepted pre-GA inventory shape is documented in
[fleet-plan-format.md](fleet-plan-format.md), with a runnable example in
[`examples/fleet.yaml`](../examples/fleet.yaml):

```yaml
schema_version: pgdrill.fleet/v1
max_runs: 20
drill_sets:
  - id: production-weekly
    revision: sha256:...
    source_selector:
      match_labels:
        environment: production
        recovery-tier: critical
    target_pool: isolated-local
    probe_profile: standard
    recovery_policy: weekly-full-proof
    max_runs: 10
```

## Planning And Execution Flow

1. Resolve and snapshot source, target, policy, and probe-profile revisions.
2. Expand selectors and validate compatibility without infrastructure mutation.
3. Produce immutable runs with canonical digests and idempotency identities.
4. Durably admit one exact run against the current inventory generation and
   complete-plan digest.
5. Evaluate separate schedule, approval, allowance, and capacity policy.
6. Create an attempt, acquire its lease, and assign an execution pool.
7. The executor durably admits the exact assignment, then resolves secrets and
   full configuration locally.
8. Prepare the existing engine, start lease maintenance, commit
   `execution_started`, and only then invoke the engine in process.
9. Persist ordered events, bounded artifact references, and the terminal report.
10. Reconcile leases and owned resources after executor loss or unknown mutation
   outcomes.
11. Consume engine-produced policy verdicts and emit notifications from
   canonical state.

Retries must not mean blindly running the previous shell command again. The
controller first reconciles the attempt checkpoint and ownership identity, then
either resumes a safe operation or starts a new attempt.

Step 4 has a complete internal persistence implementation. The durable
attempt, FIFO queue, and controller-side lease portion of step 6 is also
implemented. A canonical assignment snapshot and private executor-local journal
now durably bind the exact assignment before later executor work. One bounded
application operation first commits an exact assignment claim, sends only that
request to `ClaimNext`, and atomically binds a matching response to an
assignment. Initial acquisition can use an empty unresolved journal; schema v11
also permits acquisition from a verified ready snapshot before workers start.
Existing pending requests are
authoritatively reconciled instead of being sent to `ClaimNext` again: the
controller returns the active assignment or atomically closes the identity and
returns a canonical receipt. Every current claim is bound to the controller
database and its derived assignment epoch. A committed restore publishes a new
epoch; delayed old-epoch `ClaimNext` requests are rejected, while reconciliation
can only close them with evidence naming both lineages. A matching tombstone
already present in the restored snapshot is confirmed for the current epoch
without changing its append-only ledger row. The executor admits only an
unchanged newly-leased
snapshot; already started or renewed authority fails closed for a separate
execution-reconciliation path. Queue-empty results are closed through that same
path; errors, response loss, and process restart preserve the exact request
until either outcome commits locally. A local
startup service can reconcile retained assignments against the current local
controller store and select one fixed worker lifecycle for every assignment
still active there. An internal one-assignment composition binds locally
resolved native or CNPG configuration to the canonical assignment, commits
`execution_started` before invoking the existing engine, and submits the exact
validated report through terminal intake. A construction-only factory now
places retained `leased` execution and retained `running` recovery under the
same durable startup supervisor. Running work is never sent back to the engine:
an exact terminal report from immutable history is retried through terminal intake, or the
replacement process sends no heartbeat and lets expiry quarantine the unknown
outcome. There is no scheduler, continuous assignment loop, admission into
running workers, authenticated remote intake, running-engine checkpoint resume, or
supported executor deployment. The local owner assembles the fixed batch but
does not establish those deployment guarantees.
For step 9, the in-process terminal-intake service validates an engine-produced
report, saves it to immutable local history, then records the same status and
content digest in the controller ledger. A bounded in-process sweep now commits
due lease-expiry events transactionally, and a serial worker performs immediate
and interval-driven bounded cycles. The caller still owns its goroutine,
restart, and supervision. Schema v6 now commits each accepted heartbeat and
its renewal event atomically; renewal duration is derived from the immutable
initial lease interval, while stable identity and contiguous per-claim sequence
make retries exact. The executor journal
retains one pending heartbeat until its exact receipt is acknowledged, so
response loss and executor restart preserve that identity and sequence. A
one-step delivery service now submits only that retained request and commits
only its exact controller receipt. A separate one-cycle service now calculates
an explicit bounded dispatch window, prepares with a known-deadline
compare-and-swap, and delegates one delivery attempt. It does not wait, retry in
the background, verify clock synchronization, distribute local timing settings,
or authenticate a transport. A separate blocking per-claim worker now invokes
that cycle immediately, polls no later than due time, requires explicit retry
classification, and applies bounded equal-jitter backoff. The worker itself
does not discover or own assignments, persist retry state, authenticate
transport, or supervise process restart. Retained assignments are reconciled
through a fully verified compact snapshot and bounded deterministic pages.
Every successfully verified unchanged pass stores one content-bound active or
inactive disposition for each retained claim. The current observer reads a
process-locked local controller store; it validates exact controller and lease
identity but does not provide remote authentication or a transaction shared
with the executor journal. A separate supervisor constructs one worker plan per
durable active disposition, rechecks active deadlines, atomically activates the
exact startup session, cancels peers on failure, and durably invalidates the
session after bounded shutdown. Leased authority selects completing engine
execution; running authority selects completing terminal reconstruction or
expiry quarantine and does not rerun the engine. Ready and supervising sessions
freeze assignment admission. Ready rejects new heartbeat writes, while
supervising permits them only for active claims. A shutdown timeout leaves the
session supervising and requires process termination before another open.
For resolved protocol-v3 claims, executor schema v7 now prepares one
deterministic outcome acknowledgement and controller schema v11 commits its
immutable receipt plus contiguous per-stream acknowledgement progress. The
bounded intake and delivery services preserve identity across loss and restart;
they do not authenticate transport or schedule retries. Controller schema v12
can separately advance a digest-confirmed retired prefix across at most 1,000
fully acknowledged positions after assignment authority has ended. Executor
schema v8 commits the resulting request-bound retired receipt under a distinct
on-disk discriminator. This is an explicit in-process administration boundary,
not an automatic retention loop, compaction mechanism, or deletion grant.
Ordered remote events, timing and retry configuration, clock qualification,
authenticated executor transport, continuous refill of running workers, automatic
executor epoch refresh, target-observed retained-running reconciliation, outer
process supervision, artifact blob transport, and availability state are not
implemented. A deployable loop across steps 5 through 8 and automatic execution and ownership
reconciliation in step 10 remain future controller behavior. The current fixed
batch proves local ordering and ownership only; it does not satisfy those
deployment gates.
Independently, schema v5 now gates assignment after controller restore and the
terminal-report reconciler proves only report availability;
the execution-state condition now has a typed fail-closed observer protocol,
and the owned-resource condition has a typed fail-closed observer protocol that
runs after execution state. Their production observers, authenticated
transport, and external enforcement remain open.
The exact boundaries are fixed in
[ADR 0006](adr/0006-durable-technical-run-admission.md) and
[ADR 0007](adr/0007-durable-attempt-queue-and-leases.md), with terminal
publication ordering in
[ADR 0008](adr/0008-durable-terminal-report-intake.md), post-restore admission
in [ADR 0009](adr/0009-post-restore-assignment-gate.md), and execution-authority
evidence in
[ADR 0010](adr/0010-post-restore-execution-authority-reconciliation.md), with
owned-resource evidence in
[ADR 0011](adr/0011-post-restore-owned-resource-reconciliation.md), and
idempotent heartbeat acceptance in
[ADR 0012](adr/0012-idempotent-heartbeat-intake.md), and executor-local
assignment and outbox durability in
[ADR 0013](adr/0013-durable-executor-assignment-and-heartbeat-outbox.md), and
executor principal binding in
[ADR 0014](adr/0014-executor-principal-to-lease-binding.md), and pending-request
delivery in
[ADR 0015](adr/0015-pending-heartbeat-delivery-boundary.md), and bounded
one-cycle scheduling in
[ADR 0016](adr/0016-bounded-heartbeat-scheduling-cycle.md), with lease-bound
renewal policy in
[ADR 0017](adr/0017-lease-bound-heartbeat-renewal-policy.md) and the bounded
per-claim worker in
[ADR 0018](adr/0018-bounded-heartbeat-worker.md). Durable startup disposition
and heartbeat-worker ownership are fixed in
[ADR 0019](adr/0019-durable-executor-startup-and-heartbeat-supervision.md). The
assigned-engine ordering and its pre-deployment limits are fixed in
[ADR 0020](adr/0020-assigned-engine-execution-boundary.md). Their fixed-batch
leased/running worker composition is fixed in
[ADR 0021](adr/0021-unified-startup-assignment-worker-ownership.md). The
retained-running terminal and expiry policy is fixed in
[ADR 0022](adr/0022-retained-running-terminal-reconstruction.md). Durable
assignment request acquisition is fixed in
[ADR 0023](adr/0023-durable-assignment-claim-acquisition.md), with
authoritative same-state claim resolution in
[ADR 0024](adr/0024-authoritative-assignment-claim-reconciliation.md), and
restore-lineage binding in
[ADR 0025](adr/0025-restore-lineage-bound-assignment-claims.md). The mandatory
acknowledgement and retirement boundary before claim-ledger compaction is fixed
in [ADR 0026](adr/0026-acknowledged-claim-retirement-before-compaction.md).
Enrollment, restore-safe sequencing, controller sequence enforcement, and the
implemented acknowledgement foundation are fixed in
[ADR 0027](adr/0027-epoch-bound-claim-stream-enrollment-state.md),
[ADR 0028](adr/0028-restore-safe-executor-claim-sequence.md),
[ADR 0029](adr/0029-sequenced-claim-stream-enforcement.md), and
[ADR 0030](adr/0030-durable-claim-outcome-acknowledgement.md).

## Controller State Model

The controller tracks two related lifecycles. A logical run is immutable work
created from one resolved plan. An attempt is one execution of that run.

```text
DrillRun: planned -> queued -> assigned -> active -> terminal
                                      \-> reconciliation_required

Attempt:  admitted -> starting -> running -> finalizing -> terminal
                         \-> lease_expired/unknown -> reconciling
```

Terminal attempt states reuse the engine's canonical `passed`, `failed`, and
`aborted` semantics. Controller-only states never create a technical recovery
verdict. `queued`, `assignment_failed`, `entitlement_rejected`,
`approval_required`, and `reconciliation_required` mean that no new passed
report may be inferred.

Minimum controller records are:

| Record | Immutable identity | Mutable state |
| --- | --- | --- |
| Inventory resource | resource ID plus revision | enabled/disabled state and labels through a new revision |
| Compiled run | run ID, plan/spec digest, resolved revisions | queue and scheduling status only |
| Attempt | run ID plus attempt ID | lease, executor, heartbeat, lifecycle summary, terminal reference |
| Lease | attempt ID plus fencing generation | holder, issued/renewed/expiry time, revocation state |
| Executor | executor ID and enrollment identity | capabilities, pool membership, health, drain/revocation state |
| Artifact reference | content digest, size, media type, class | retention and availability state |
| Audit event | sequence/ID and event payload | append-only; no update |
| Entitlement decision | decision ID, entitlement ID, domain ID, term | append-only admission result |

Schema v3 implements the immutable proof portion of the compiled-run row.
Schema v4 adds immutable attempt creation, append-only queue transitions,
idempotent lease claims, monotonic fencing, explicit pre-mutation start, and
fail-closed reconciliation state. The terminal-intake service composes schema
v4 with the existing immutable report store but does not add report payloads to
controller rows. Schema v5 adds a post-restore assignment gate with ordered
execution-state, owned-resource, and terminal-report requirements. The
terminal-report audit is implemented as the final condition. A typed
execution-state service can complete its condition only from complete,
post-restore authority observations; no production observer exists. The typed
owned-resource service then requires complete target coverage and exact absence
or external isolation for restored and post-snapshot owners. No production
target observer or isolation enforcement exists. Both conditions are pending
after restore and must complete in order before the report audit can run.
Schema v6 adds immutable, event-linked heartbeat receipts and a migration
boundary bound to the exact final legacy event, preserving earlier renewal
events without weakening later receipt requirements. New heartbeat sequences
are contiguous per claim and use controller time. New requests cannot supply
renewal duration: intake and scheduling derive it from the content-bound
initial lease interval. A separate one-cycle scheduling layer implements
bounded timing and stale-deadline rejection, and a blocking per-claim worker
adds explicit retry classification with bounded jittered backoff. These layers
do not implement approval, allowance, entitlement, executor enrollment,
timing/retry-policy distribution, clock qualification, authenticated transport,
engine execution, target-side fencing, or remote artifact transport.
Schema v7 serializes assignment claims against inactive or unassigned
resolutions. Schema v8 binds new requests and resolutions to the current
content-derived restore-lineage epoch. A stale `ClaimNext` cannot acquire work;
stale reconciliation can only close the retained identity. Legacy epoch-less
receipts remain verifiable history and cannot resolve a current request. Schema
v9 records epoch-bound claim-stream enrollment, schema v10 enforces the exact
next accepted stream position, and schema v11 retains exact outcome
acknowledgements plus contiguous acknowledgement progress. Schema v12 advances
a separate retired prefix only through an exact digest-confirmed plan over a
bounded, fully acknowledged, authority-inactive interval.
The separate executor journal implements local assignment and heartbeat
durability, payload-free diagnostics, verified online backup, and offline
replacement with a verified rollback artifact and explicit interrupted-restore
recovery. It also provides a fully verified startup snapshot, bounded pages of
exact retained assignments and pending heartbeats, and a final unchanged-state
recheck. Schema v3 adds one durable unresolved assignment request and retains
the exact assignment digest when that request produces an assignment. Schema
v4 can instead retain the controller's canonical non-assignment resolution
receipt. Schema v5 records the controller database and assignment epoch for
every current claim and assignment. Schema v6 adds journal-stream claim
sequencing and restore-safe high-water preservation. Schema v7 adds durable
claim-outcome acknowledgement requests and exact controller receipts. Schema
v8 records request-bound retired receipts under a distinct discriminator and
closes the exact pending claim without creating another acknowledgement.
Startup state introduced in schema v2 stores one complete content-bound
authority disposition set per generation. A local application service obtains
current controller
observations, and a separate supervisor owns all worker plans selected by the
committed active dispositions. The assembled factory selects completing
engine execution for retained `leased` authority and completing no-renewal
recovery for retained `running` authority under that same supervisor. A verified
backup-before-migrate primitive upgrades schema v1 through v11
transactionally. A pending epoch-less schema-v4 claim deliberately blocks the
v5 upgrade, and a pending unsequenced legacy claim blocks the v6 upgrade,
because missing protocol identity cannot be inferred. These remain internal
APIs: there is no operator CLI, packaged migration workflow, automatic retention
or compaction policy, remote observer, continuous assignment
loop or admission into running workers, automatic executor epoch refresh, retained-running
checkpoint resume, target reconciliation, or outer process supervisor.

Every mutation uses optimistic revision checks or a transaction. A scheduler
cannot overwrite a terminal engine result, reuse an attempt identity for another
spec, or reduce a lease fencing generation.

## Service Boundary

The first in-process API is organized by responsibility rather than transport:

- **Inventory** validates and versions sources, target pools, probe profiles,
  recovery policies, drill sets, executor pools, and non-secret references.
- **Planner** compiles immutable bounded plans using the existing planner.
- **Run admission** recompiles current inventory and atomically binds one exact
  planned run before any later queue or execution side effect.
- **Attempt dispatch** creates one try for an admitted run, queues it, acquires
  an idempotent lease for the oldest unblocked scope, and exposes explicit
  start, release, expiry, and reconciliation transitions.
- **Heartbeat intake** accepts stable request identity, contiguous per-claim
  sequence, and exact lease proof under controller-owned renewal policy.
- **Heartbeat delivery** submits one request already retained by the executor
  journal and commits only its exact controller receipt. Timing, retry policy,
  and transport remain outside this service.
- **Claim acknowledgement intake and delivery** bind a separately supplied
  principal to one exact resolved claim, commit an immutable controller receipt,
  and preserve pending delivery in the executor journal. They do not retire the
  claim, authenticate transport, schedule retries, or authorize execution.
- **Executor startup** reconciles every retained local assignment against a
  trusted authority observer and atomically commits one
  complete active or inactive disposition set for the exact startup generation.
- **Worker supervision** constructs and owns one bounded worker plan for every
  active startup disposition. Leased work completes through the existing
  engine; already running work reconstructs an exact terminal report or stops
  renewing and becomes reconciliation-required after controller expiry. Durable
  ownership is invalidated before a later startup pass can begin.
- **Terminal intake** binds one strict engine-produced report to the exact run,
  attempt, spec, and active lease; it saves the report before publishing the
  same status and content digest in controller state.
- **Restore reconciliation** verifies terminal references against the immutable
  report store and execution authorities against an independently complete
  observer snapshot. It records separate gate requirements and never treats
  either result as target-ownership proof.
- **Scheduler** evaluates schedules, approvals, allowance, concurrency, retry
  budget, and target capacity before queueing a run.
- **Assignment** acquires leases, selects a compatible executor, and issues one
  immutable attempt assignment.
- **Execution intake** accepts ordered events, operation summaries,
  bounded artifact references, and an engine-validated terminal report.
- **Reconciliation** handles expired leases, lost executors, and unknown mutation
  outcomes before retry or cleanup.
- **History/query** exposes immutable attempts, reports, comparisons, and exports.
- **Administration** manages identity, RBAC, retention, controller backup/restore,
  migrations, diagnostics, and audit.
- **Entitlement** provides an admission decision only; it does not participate in
  recovery evidence or terminal verdict construction.

No HTTP, gRPC, queue, or public Go package is selected until the in-process
interfaces and failure semantics have a real out-of-process consumer.

The implemented CP1 slices live under `internal/application`:
`nativedrill.Service` composes native provider/target/probe execution,
`cnpgverify.Service` composes managed CNPG execution, `fleetplan.Service`
compiles secret-free immutable plans, and `historyquery.Service` provides
bounded read-only local history queries. `executionintake.Service` validates
current producer events and terminal reports before durable local acceptance;
the history store still owns immutable ordering, retry idempotency, and
event/report agreement. `inventory.Service` validates one complete typed
secret-free fleet, derives content-bound revisions, and atomically replaces the
desired inventory through a generation compare-and-swap.
`runadmission.Service` recompiles that exact current inventory, verifies the
expected plan digest and run ID, and commits an immutable technical admission.
`attemptdispatch.Service` creates an attempt from that admission, derives its
mutation scope from stable target identities, and issues an idempotent fenced
assignment for the oldest unblocked queued attempt. Its bounded expiry sweep
records due lease events atomically, returns only pre-mutation work to the
queue, and leaves running work in `reconciliation_required`. A blocking worker
runs that sweep serially without owning process or goroutine lifecycle.
`heartbeatintake.Service` accepts untrusted heartbeat identity, sequence, and
lease proof without a duration field. The store derives renewal duration from
the immutable initial lease interval. Schema v6 atomically links each
accepted heartbeat receipt to its renewal event; exact retries return the
original receipt, sequence gaps and collisions fail closed, and post-restore
assignment blocking applies to both new and repeated delivery.
`heartbeatdelivery.Service` reads only an existing pending journal request,
submits it through a transport-neutral controller client, and acknowledges only
the receipt validated by the journal. Controller response loss followed by
executor restart resends the same identity and sequence. The service does not
prepare a heartbeat, own timing or backoff, authenticate a peer, or run a loop.
`heartbeatschedule.Service` evaluates one claim once using the lease-bound
renewal duration plus explicit lead-time, maximum-clock-skew, and
delivery-budget values. It gives existing
pending requests priority, prepares only while the journal deadline still
matches its decision, attempts late delivery without declaring lease loss, and
returns concurrent advancement as `state_changed`. It does not distribute or
negotiate controller policy, verify time synchronization, wait, retry, or own a
process lifecycle. The shared renewal rule is fixed in
[ADR 0017](adr/0017-lease-bound-heartbeat-renewal-policy.md).
The separate `heartbeatschedule.Worker` invokes that cycle immediately for one
already known claim, polls no later than the calculated due time, and applies
bounded equal-jitter backoff only to errors accepted by an explicit retry
classifier. It stops on non-retryable or persistent failure. The worker does
not discover or own assignments, persist retry state, authenticate transport,
start a goroutine, or supervise process restart. Its boundary is fixed in
[ADR 0018](adr/0018-bounded-heartbeat-worker.md).
`internal/executor.Journal` stores canonical assignment snapshots in a private,
process-locked SQLite database bound to one executor identity. It retains at
most one unresolved assignment request, admits only a matching assignment, and
keeps either the request-to-assignment binding or canonical controller evidence
that the exact claim has no active assignment. Current claims and assignment
snapshots carry the expected controller database and restore-lineage epoch; the
journal never rewrites that identity from later configuration. The acquisition
service separately requires each controller response to name its configured
current epoch. For admitted assignments the journal persists at most one
pending heartbeat per claim and advances the known
controller deadline only after validating the exact content-bound receipt.
Reopen verification checks claim resolution, canonical payloads, digest and
identity agreement, contiguous sequences, and the reconstructed
receipt/deadline chain. Schema v3 introduces the durable claim ledger and
schema v4 adds the non-assignment resolution state, while
schema v5 adds the epoch-bound claim protocol. Schema v6 adds the journal-stream
claim sequence and restore-safe high-water state. Schema v7 adds the
claim-outcome acknowledgement outbox and receipt ledger. Schema v8 adds a
distinct retired-receipt state that closes the exact pending claim without
creating another acknowledgement. Legacy resolved rows remain readable, while an
unresolved epoch-less or unsequenced legacy claim prevents the relevant
migration because missing authority state cannot be inferred. The
assignment epoch and stream boundaries are fixed in
[ADR 0025](adr/0025-restore-lineage-bound-assignment-claims.md) and
[ADR 0028](adr/0028-restore-safe-executor-claim-sequence.md). The
startup state introduced in schema v2 stores generation, controller identity,
complete observed authority dispositions, and durable worker-session phase.
`assignmentacquire.Service` sends `ClaimNext` only for one newly prepared claim
in an empty unresolved journal or, from schema v11, a verified ready snapshot
frozen into `acquiring`. It reconciles retained pending input to either
the same active assignment, a controller tombstone, or a request-bound retired
receipt. Only an unchanged newly-leased snapshot is admitted; already started
or renewed authority fails
closed for execution reconciliation. The service does not poll or admit work
into an active batch.
`claimackintake.Service` requires a principal supplied separately from the
request and commits only an acknowledgement matching an exact retained
controller outcome. `claimackdelivery.Service` reads one request already
prepared by the executor journal and commits only its exact controller receipt.
Both are bounded operations without transport authentication, scheduling,
background retry, authority transitions, or retention side effects.
`executorstartup.Service` obtains one point-in-time
observation for every retained assignment and commits only a complete result for
the unchanged executor snapshot. Its current `LocalObserver` reads the exact
attempt from a process-locked local controller store; it is not a
network-authentication boundary or a cross-store transaction.
`executorsupervisor.Supervisor` validates and constructs all active workers,
rechecks their authority deadlines, atomically claims the ready session, and
owns their common cancellation, bounded shutdown, and durable release. A
shutdown timeout requires process termination; closing and reopening the journal
inside that surviving process is unsupported and may overlap workers. It
distinguishes continuous workers, which must remain alive until cancellation,
from completing workers, which may return after durable terminal completion.
These components are local durable state and in-process services, not a sender,
remote transport, continuous assignment loop or admission into running workers, secret
resolver, target-fencing boundary, daemon, or service manager. Their original
startup boundary is fixed in
[ADR 0019](adr/0019-durable-executor-startup-and-heartbeat-supervision.md).
`executorrun.Service` proves one assignment's local ordering:
durable journal admission, exact resolver binding, heartbeat start, idempotent
`execution_started`, existing-engine invocation, strict report validation, and
terminal intake. `executorwork.Factory` now maps reconciled `leased` authority
to that completing execution worker and reconciled `running` authority to a
completing `executorrecovery` worker under the same durable supervisor session.
It never reruns an engine already recorded as running and never renews a lease
without a proven surviving engine owner. A terminally recorded
failed drill is lifecycle completion, not worker failure or a passed verdict.
The fixed batch still cannot admit assignments after its startup snapshot,
resume unknown running engine state, or reconcile the target and is not a daemon
or supported executor loop. These boundaries are fixed in
[ADR 0020](adr/0020-assigned-engine-execution-boundary.md) and
[ADR 0021](adr/0021-unified-startup-assignment-worker-ownership.md), with the
retained-running branch in
[ADR 0022](adr/0022-retained-running-terminal-reconstruction.md) and the
bounded initial acquisition boundary in
[ADR 0023](adr/0023-durable-assignment-claim-acquisition.md) and
[ADR 0024](adr/0024-authoritative-assignment-claim-reconciliation.md), with
restore-lineage binding in
[ADR 0025](adr/0025-restore-lineage-bound-assignment-claims.md).
The shared `executorprincipal` guard now makes principal binding explicit for
execution start, heartbeat acceptance, and terminal report acceptance. Each
service receives the separately supplied executor principal independently of
the untrusted operation payload and rejects a missing or different holder
before its durable operation boundary. No implemented component authenticates
or enrolls that principal.
`terminalintake.Service` validates a current engine report, binds it to the
durable attempt and exact lease proof, saves the complete report through the
immutable report store, and then commits its status and deterministic content
digest to the attempt ledger. Exact retries are idempotent across both writes;
a conflicting report or stale proof fails closed. The two stores are not one
transaction, so controller restore still requires report-availability
reconciliation before assignment resumes. Schema v5 now creates that durable
assignment gate before restore completion. `reportreconcile.Service` validates
every current terminal reference against the configured report reader and
completes only `terminal_reports`, after `execution_state` and
`owned_resources` are complete. `executionreconcile.Service` binds the exact
restore and controller subject to a complete external authority observation,
requires exact evidence for restored leases, accepts additional post-snapshot
leases, and rejects active, unknown, stale, incomplete, or racing state. No
production observer exists. `resourcereconcile.Service` then binds every
restored attempt that crossed the mutation boundary to its admitted target and
deterministic ownership identity. A complete external target observation must
also account for post-snapshot owners and prove each owner absent or externally
isolated; mutable, conflicting, unknown, missing, stale, incomplete, or racing
state fails closed. The store rechecks both subjects transactionally. No
production resource observer, authenticated transport, cleanup automation, or
target-side isolation enforcement exists, so the final report audit still
cannot resume assignment in a supported restored controller.
Recovery truth remains in the existing engines, plan truth remains in
`internal/planner`, durable history invariants remain in `internal/history`, and
mutable controller inventory, admission, attempt, queue, lease, heartbeat, and
terminal reference invariants remain in `internal/controllerstore`. Scheduling
and approval policy, heartbeat timing and retry configuration distribution,
clock qualification, authenticated transport, controller and executor process
lifecycle, continuous assignment polling and refill of running workers, unified
deployable engine ownership,
target-side fencing, a production execution observer,
independent artifact availability/transport state, write-side administration
beyond inventory, commercial entitlement, and a controller remain
unimplemented, so this is still only a partial CP1/CP2 result.

## Executor Assignment Protocol

The executor protocol requires assignments to contain only immutable,
secret-free execution intent:

- run/attempt identity and canonical spec digest;
- exact resolved inventory and policy/profile revisions;
- required engine and protocol range;
- execution pool, capability constraints, and target placement;
- lease identity, fencing generation, deadline, and retry budget;
- artifact/evidence class and retention requirements; and
- entitlement/approval decision references where required.

The implemented `attemptdispatch.AssignmentSnapshot` covers the current durable
admission, complete planned run, attempt and mutation scope, exact lease proof,
controller database identity, and assignment epoch. Future capability,
artifact-policy, and commercial-decision
fields remain promotion requirements rather than claimed wire fields.

The executor then:

1. establishes and verifies transport identity and local capability policy;
2. durably records the exact claim request before asking the controller for
   work;
3. verifies that the returned assignment matches the claim, schema, digest,
   lease generation, deadline, capabilities, and local admission policy;
4. atomically binds the claim and assignment before secret resolution or the
   first mutation;
5. resolves credential references from its own secret boundary;
6. invokes the engine in process with the immutable spec and attempt identity;
7. publishes ordered events and heartbeats without changing their identities;
8. publishes the engine-validated terminal report and final operation state; and
9. retains enough local state to reconcile or clean up after controller or
   network loss.

The current journal and bounded acquisition service implement claim preparation
and local admission for steps 2 and 4, plus exact heartbeat request/receipt
retention for step 7. The internal one-assignment service implements local
resolution binding and engine/terminal ordering for steps 5, 6, and 8. Step 3
has canonical assignment validation but not authenticated transport or
capability negotiation. These pieces do not implement transport identity,
production secret resolution, event or artifact transport, cleanup, target-side
fencing, admission into running workers, or a deployable process.

Duplicate delivery is idempotent only for the exact assignment and fencing
generation. A stale generation, changed digest, unknown protocol, missing local
secret, or incompatible capability is rejected before mutation. After lease
expiry the controller does not issue a replacement mutator until reconciliation
proves the former executor stopped or the target-specific fencing boundary makes
concurrent mutation impossible.

## Security And Data Boundary

Controller state never contains repository/database credentials, private keys,
arbitrary command environments, backup payloads, WAL, restored files or rows,
or raw custom-SQL output. Secret references are non-secret opaque names whose
values can be resolved only by the assigned executor.

The first controller is single-tenant but still requires authenticated users,
viewer/operator/approver/administrator/auditor roles, scoped execution pools,
append-only audit, and separation between controller administration and recovery
credentials. Remote executors require mutually authenticated enrollment,
rotation, revocation, drain, and replay protection.

The complete deployment and threat model is in
[security-architecture.md](security-architecture.md). Commercial admission is
specified separately in [entitlement.md](entitlement.md); entitlement failure
cannot become an engine verdict or block safe recovery and cleanup operations.

## Persistence Boundary

The minimum durable records are:

- immutable run spec and digest
- attempt identity, lease, executor, and heartbeat
- append-only run events
- terminal `pgdrill.report/v6`
- content-addressed or immutable artifact references with size, digest, media
  type, retention class, and redaction state

Large logs and manifests belong in an artifact store, not in controller rows or
event payloads. Reports retain bounded evidence summaries and references.

The daemon-free local history uses a private append-only directory store. It
proves identity, ordering, atomic immutable publication, strict inspection, and
crash-visible partial states without imposing a controller dependency on the
standalone engine. Its layout and limits are documented in
[history-format.md](history-format.md).

The first single-site controller uses an embedded transactional SQLite store
plus a separate artifact store under the one-controller, local-durable-disk,
backup, restore, migration, and promotion constraints in
[ADR 0005](adr/0005-single-site-controller-persistence.md). It does not repurpose
the local history layout and does not claim controller HA. A client/server state
store requires a later profile when multiple controller writers or active HA are
real requirements.

The internal store foundation now enforces a dedicated private directory, one
process owner, the accepted connection policy, schema identity, ordered
migrations, diagnostics, integrity checks, manifest-bound online snapshots,
verified backup-before-migrate upgrade, and offline replacement with a verified
rollback point and fail-closed interrupted-restore recovery. Its second schema
stores immutable inventory revisions and tombstones, monotonic generation
heads, and append-only change audit in one transaction. It is not wired to the
CLI. Its third schema stores immutable technical admissions with exact
inventory, input, plan, and spec binding. Its fourth schema stores immutable
attempts and lease claims, content-bound lifecycle events, a FIFO queue, and
globally monotonic fencing tokens. The typed terminal-intake application
service stores the complete validated report in the separate immutable history
store before publishing its status and digest to that ledger. Its fifth schema
publishes a fail-closed assignment gate after restore, and the typed
terminal-report reconciler can complete the final condition only after the
execution and ownership conditions are stable in order. It does not yet
implement schedules, approval or allowance policy, executor enrollment, or
controller process supervision. Its sixth schema atomically links stable,
sequence-checked heartbeat receipts to renewal events. Its seventh schema
serializes assignment claims against content-bound inactive or unassigned
claim tombstones. Its eighth schema binds new claim acquisition and resolution
to the derived restore lineage. Its ninth and tenth schemas persist
epoch-bound claim-stream enrollment and enforce exact sequenced acquisition.
Its eleventh schema records immutable outcome acknowledgements and advances
only a contiguous acknowledged prefix. Its twelfth schema advances a separate
digest-confirmed retired prefix over a bounded interval after every position is
acknowledged and any assignment authority has ended. A separate private
executor journal persists canonical assignments and pending heartbeat delivery,
reports bounded diagnostics, and creates manifest-bound verified online
snapshots. It also provides internal offline replacement with a verified
rollback point and fail-closed explicit recovery after interruption. Executor
schema v3 adds a durable assignment-claim ledger, and schema v4 retains either
its matching assignment or canonical controller resolution receipt. Schema v5
binds current claims to the controller database and assignment epoch. Schema v6
allocates stream-sequenced claims and preserves their high-water across verified
offline restore. Schema v7 adds a deterministic acknowledgement outbox and
immutable controller receipts for exact resolved outcomes. Schema v8 adds a
distinct request-bound retired receipt that closes an older pending claim;
startup state introduced in schema v2 provides durable generations and complete
content-bound authority dispositions. The current in-process observer reconciles
against a process-locked local controller store, and a separate supervisor atomically owns the
worker plans for all active dispositions. Leased authority selects the
completing assigned-engine lifecycle; running authority selects claim-bound
terminal reconstruction or no-renewal expiry quarantine without engine rerun.
Schema v1 through v11 upgrades require a verified retained backup before
transactional migration. An unresolved legacy claim must be reconciled before
the migration whose required identity it lacks. Operator CLI integration,
packaged upgrade orchestration, automatic claim compaction and other retention,
timing and retry configuration distribution, clock qualification, remote
authentication, continuous assignment
and refill of running workers, automatic epoch refresh,
target-observed retained-running reconciliation, checkpoint resume, and outer
process supervision remain open.
The pending-delivery service, bounded scheduling cycle, per-claim worker,
startup service, and fixed-batch worker supervisor connect the local durability
boundaries without satisfying the remote transport, deployable process, or
target-safety gates. Production
execution-observer integration, production target observation, target-enforced
fencing/isolation, resource cleanup automation, general upgrade orchestration,
remote report/artifact transport, and a controller service also remain open.

### Claim Retention Boundary

Claim resolutions are not ordinary log rows. An unassigned or inactive
resolution prevents a delayed exact claim from reaching the queue, while the
executor copy preserves the response needed after process or network loss.
For legacy claims, deleting the tombstone can reopen an already closed identity.
For sequenced claims, the materialized position prevents replay but cannot
replace the deleted exact outcome needed by an executor recovering from response
loss. Deleting protocol rows by age therefore remains unsupported.

[ADR 0026](adr/0026-acknowledged-claim-retirement-before-compaction.md)
therefore requires a monotonic claim stream, durable executor outcome
acknowledgement, a separate controller retirement watermark, and dependency-aware
digest-confirmed maintenance before compaction. Controller
schema v9 persists epoch-bound enrollment and revocation; executor schema v6
allocates a restore-safe monotonic sequence; controller schema v10 requires an
active enrollment and exact next position for new queue acquisition. Controller
schema v11 and executor schema v7 add exact outcome acknowledgement and
contiguous acknowledgement progress. Controller schema v12 and executor schema
v8 add the bounded retirement watermark, reject-before-queue semantics, and
request-bound executor closure defined by
[ADR 0031](adr/0031-digest-confirmed-claim-retirement-boundary.md). The earlier
stream prerequisites are defined by
[ADR 0027](adr/0027-epoch-bound-claim-stream-enrollment-state.md),
[ADR 0028](adr/0028-restore-safe-executor-claim-sequence.md), and
[ADR 0029](adr/0029-sequenced-claim-stream-enforcement.md), with acknowledgement
defined by [ADR 0030](adr/0030-durable-claim-outcome-acknowledgement.md). The
application boundary requires an independently supplied matching principal, but
does not authenticate it at a network boundary. The acknowledged prefix proves
receipt of exact outcomes only; an explicit exact retirement operation advances
the separate watermark only after authority checks pass. Retirement preserves
detailed controller rows and executor evidence. There is no supported operator
command, authenticated administration endpoint, background policy, or physical
compaction, so direct SQLite deletion remains unsupported and the executor
journal still fails closed at its 10,000-claim limit.

`Store.AssessClaimCompaction` now provides read-only dependency inventory for
at most 1,000 accepted positions from one fully verified transaction snapshot.
It identifies exact outcome and acknowledgement records, retirement-boundary
references, retained attempt/heartbeat history, current authority, and restore
subjects. A result with no per-claim retain reasons is still not a deletion
grant. The separate compacted-span schema, replacement verifier, rollback-backed
mutation, exact-retry checkpoint, and executor compaction remain open under
[ADR 0032](adr/0032-verified-claim-compaction-assessment.md).

Retirement-aware acknowledgement delivery closes an additional response-loss
case: an executor with a durable outcome but no acceptance receipt can commit
a distinct retired-position response after the controller retires its claim.
Schema v9 preserves that distinction in the journal. It is not an acceptance
of an unverified outcome, an acknowledgement of an acknowledgement, or permission
to delete history. See
[ADR 0033](adr/0033-retirement-aware-acknowledgement-delivery.md).

When a restored controller lacks both an outcome and a covering retirement
checkpoint, a distinct negative receipt can now complete acknowledgement
delivery after full same-snapshot verification and conflict checks. Executor
schema v10 preserves the original outcome and records the discrepancy separately;
diagnostics and the delivery result require reconciliation. This stops repeated
delivery without reconstructing missing history or proving an old process
stopped. The target and authority reconciliation workflow remains open. See
[ADR 0034](adr/0034-unavailable-claim-outcome-after-controller-restore.md).

## Operability Contract

"Low-touch" cannot mean that a customer depends on undocumented vendor access
or manual database edits. A self-hosted controller is supportable only when its
normal failure and maintenance paths are explicit, observable, and reversible.

The controller and executor design must provide:

- declarative desired state and idempotent reconciliation after restart;
- executor capability discovery and protocol/version negotiation before work is
  assigned, with unsupported combinations rejected rather than guessed;
- bounded queues, per-domain and per-pool concurrency, retry budgets, backoff,
  and dead-letter or operator-review states;
- lease fencing and heartbeat expiry so two executors cannot mutate the same
  target after a network partition or delayed retry;
- health, readiness, queue age, lease age, reconciliation lag, capacity, and
  terminal-failure signals with actionable reason codes;
- redacted self-diagnostics and a support bundle that does not include
  credentials, backup payloads, WAL, database rows, or raw custom-SQL output by
  default;
- transactional schema migrations, controller-state backup and restore, and a
  tested upgrade/rollback compatibility window;
- executor drain, certificate/key rotation, credential revocation, and orphaned
  attempt reconciliation without deleting unowned resources; and
- an append-only audit trail for desired-state changes, approvals, scheduling,
  cancellation, retry, entitlement decisions, and administrative access.

Autonomous operation does not remove the need for capacity planning, security
updates, backup of controller state, or an operator on-call boundary. It means
those responsibilities are documented and detectable without continuous
maintainer involvement. No support or availability objective should be sold
until restart, process loss, network partition, full queue, artifact-store
failure, controller restore, upgrade, rollback, and credential rotation have
repeatable retained tests.

## Interface Sequence

### Existing CLI

Keep direct one-run commands stable for cron, CI, Kubernetes Jobs, and incident
work. The engine must remain fully usable without a daemon.

### Planning And History CLI

Implemented read-only planning and local inspection commands:

```text
pgdrill plan validate -f fleet.yaml
pgdrill plan show -f fleet.yaml
pgdrill history list
pgdrill history show <run-id>
pgdrill attempt recover -f pgdrill.yaml \
  -run-id <run-id> -attempt-id <attempt-id> \
  -history-store <path>
```

`plan show` must display concrete expansion, placement, policy revisions, and
mutation count without resolving secret values or creating resources.
`history list/show` validates the on-disk store while exposing attempts, failed
stages, policy verdicts, evidence counts, artifact references, and lifecycle
events. Direct runs use history only when `-history-dir` is explicit.
`attempt recover` consumes the same immutable identity and local operation
journal, but remains a manual digest-confirmed cleanup path rather than a
scheduler or automatic retry loop.

### TUI

Add after local durable history. It should optimize operator workflows:
active attempts, failed stages, evidence links, comparisons, cancellation, and
safe rerun. It consumes the same planner and history APIs and contains no
orchestration logic.

### Web UI

Add only with a real multi-user controller. Its justification is RBAC, audit,
fleet history, approvals, and hosted operation, not visual polish alone. API
and CLI remain complete product surfaces.

## Repository And Module Decision

Keep the engine, planner, local store, controller, executor, CLI, and future TUI
in this repository and Go module while contracts change together. Use separate
commands and internal packages:

```text
cmd/pgdrill
cmd/pgdrill-controller
cmd/pgdrill-executor
internal/planner
internal/controlplane
internal/history
internal/executor
```

Move stable cross-process wire types to a versioned `api/` package only when an
out-of-process consumer exists. Do not expose `internal/model` as a public SDK
prematurely.

A separate module or repository becomes justified only when at least one of
these is real:

- independent compatibility and release cadence
- separate security or deployment boundary
- independent maintainers and ownership
- licensing or commercial distribution boundary
- external consumers that cannot upgrade with the engine

Different binaries, container images, or editions do not by themselves require
different repositories.

## Delivery Gates

Completed prerequisite: the engine now captures an internal immutable drill
spec with a canonical digest and explicit attempt identity. It remains internal
until an out-of-process consumer exists.

Completed prerequisite: engine mutations now have deterministic attempt-scoped
operation and ownership identities, durable intent checkpoints, target
reconciliation dispositions, and process-loss fault-injection coverage. This
engine-layer prerequisite does not provide controller leases, heartbeat
recovery, or automatic event-stream resume; schema v4 separately implements
the controller-side lease ledger without connecting it to execution.

Completed prerequisite: reports now carry bounded content-addressed artifact
references with exact size, media type, retention class, redaction state, and
evidence provenance. The local directory store proves atomic publication and
verified reads; it is not the future fleet artifact service.

Completed prerequisite: recovery assertions now live in the immutable drill
spec and produce typed fail-closed verdicts for RTO, RPO, backup age,
recovery-target satisfaction, and configured cleanup. Fleet policy references
are now resolved into immutable plan records and terminal history.

Completed prerequisite: every current provider and executable target path now
runs a reusable protocol conformance suite, including fresh-executor mutation
reconciliation. A strict versioned matrix separates fixture, controlled, and
field evidence; native real-repository entries remain an external gate.

Completed prerequisite: the planner now compiles strict typed fleet resources
into bounded deterministic engine specs with concrete target placement,
immutable revisions/digests, mutation count, and typed rejection records
without infrastructure access or secret resolution.

Completed prerequisite: the optional local history now persists immutable
run/spec/attempt identities, ordered idempotent events, terminal reports, and
bounded artifact references. It rejects unknown store versions and corrupted
identity/order instead of silently repairing them.

Completed prerequisite: the local store now has full verification plus
deterministic digest-confirmed retention. Incomplete/latest/audit-linked
attempts are protected by default, history deletion is resumable across
process-loss boundaries, and a frozen real `v0.3.0-alpha.1` store establishes
the first read-compatibility floor.

Completed prerequisite: the local directory artifact store now persists
immutable classification claims and last-observed state under lock. Full
verification resolves a complete history snapshot; garbage collection is
age-gated, dry-run/digest-confirmed, protects live/audit/legacy blobs, and
resumes across deterministic process-loss windows. This remains a local
single-host lifecycle, not the future fleet artifact service.

Completed prerequisite: every disposable native-provider and CNPG integration
drill now enables that store, reads the complete attempt back through the CLI,
requires a matching passed report and terminal event, and retains both bounded
views and the raw private store archive.

Completed prerequisite: current producers emit stable `v1` schema identifiers.
The frozen floor remains readable, and digest-confirmed copy migration
preserves its historical files byte-for-byte while publishing a separately
verified stable store. Actual child-process kills now cover migration, history
retention, and artifact GC publication boundaries.

Completed prerequisite: a disposable WAL-G drill is now killed at a
deterministic provider-mutation boundary after durable intent. The CLI
preserves incomplete history, requires exact digest and stopped-executor
confirmation, reconciles without replay, proves owned cleanup, and passes a new
attempt. This proves the single-host recovery primitive, not lease fencing.

Completed internal slice: terminal intake computes the deterministic identity
of a strict current engine report, binds it to the admitted run, attempt, spec,
and exact lease proof, persists the complete report first, and then commits the
same status and digest to the controller ledger. Exact retries and process loss
at either durable boundary are covered. This is not remote event intake,
artifact transport, target fencing, or a deployable controller.

Completed internal slice: schema v6 replaces non-idempotent renewal delivery
with immutable heartbeat receipts. One transaction validates the exact current
lease, exclusive deadline, stable heartbeat identity, and contiguous per-claim
sequence, then commits the renewal event and receipt. Controller configuration,
not executor input, selects duration. Exact and concurrent retries, sequence
conflicts, process loss on both sides of commit, migration from legacy renewal
history, backup verification, restore gating, corruption, and fuzz behavior are
covered. This intake slice does not schedule heartbeats, authenticate
transport, enroll executors, infer liveness, or provide a controller process.

Completed internal slice: execution start, heartbeat intake, and terminal report
intake now require a separately supplied executor principal
and bind it to the exact lease holder before durable operation state is read or
written. Missing or different identities fail without a lifecycle transition,
receipt, report write, or terminal reference. This guard does not authenticate a
peer, authorize an executor pool, or define a wire protocol.

Completed internal slice: a canonical executor assignment snapshot binds the
full durable admission, attempt, mutation scope, claim, holder, lease
generation, fencing token, and initial deadline. A private process-locked local
journal admits only the exact snapshot and keeps one heartbeat request pending
until the exact controller receipt is acknowledged. Actual child-process exits,
controller response loss followed by restart, concurrent retries, identity
collisions, corruption, and fuzz inputs are covered. Verified online backup and
offline restore preserve journal and executor identity, create a rollback
artifact before replacement, and require explicit recovery after an interrupted
operation. Bounded preparation timing, lease-bound renewal policy, and a
per-claim polling and retry worker are implemented separately. Lead/skew/budget
and retry-policy distribution, clock qualification, authenticated transport,
production secret resolution, target fencing, outer process supervision,
retention, and operator CLI integration remain open. Engine invocation now has
a separate one-assignment composition but is not owned by this journal
lifecycle.

Completed internal slice: a one-step heartbeat-delivery service reads only an
existing pending journal request, submits it through a controller-client
boundary, and records only the exact receipt accepted by the journal. It never
prepares the next sequence and performs no hidden retry. Real controller and
journal integration tests cover normal acceptance, rejection, invalid receipt,
controller response loss followed by executor restart, concurrent delivery,
and exact idempotent retry.

Completed internal slice: a one-cycle heartbeat scheduler reads assignment and
pending state from one local transaction, validates an explicit timing window,
and prepares only against the unchanged controller-known deadline before
delegating delivery. It returns wait, delivered-pending,
prepared-and-delivered, late diagnostics, or concurrent state change without
inferring lease loss. Clock synchronization checks, controller-policy
distribution, authenticated transport, and process lifecycle remain outside
this one-cycle service.

Completed internal slice: a blocking worker invokes that cycle immediately for
one already known claim. A successful `wait` result sleeps no later than the
calculated due time; other successful results use a bounded poll interval.
Retry requires an explicit classifier and uses equal-jitter exponential backoff
with a bounded consecutive-failure budget. Success resets retry state, context
cancellation is preserved, and duplicate `Run` calls on one worker are
rejected. The worker does not discover assignments, persist retry history,
authenticate transport, start its own goroutine, supervise process restart, or
infer liveness.

Completed internal slice: executor schema v3 persists one exact assignment
claim before it crosses the controller boundary. Controller schema v7 can
atomically return the already active assignment or close an exact inactive or
unassigned identity with a content-bound receipt. Executor schema v4 retains
that receipt as the alternative to assignment admission. The bounded
application operation sends `ClaimNext` only for a newly prepared claim;
queue-empty or previously pending input is reconciled to one of the two durable
outcomes. Controller response loss and executor restart converge without
reissuing an ambiguous claim. Direct assignment admission and startup
reconciliation are blocked while a claim is pending. The original schema v3–v10
boundary permitted preparation only in an empty `unresolved` journal. Schema v11
also allows a new claim from a verified ready snapshot, freezing it in
`acquiring` until the exact outcome commits. Retrospective admission
of a claim that already started or renewed is deliberately rejected. There is
no authenticated transport, claim-history compaction, or continuous polling in
this acquisition slice. The local owner invokes it explicitly before a batch.

Completed internal slice: controller schema v8 derives a stable assignment
epoch from the database identity and latest restore gate. Executor schema v5
persists that epoch and controller identity with each current claim, and current
assignment and resolution schemas carry the same boundary. A successful restore
changes the epoch before assignment can resume; gate completion leaves it
stable. Delayed old-epoch acquisition cannot lease post-restore work, while
reconciliation can only close the old identity. A tombstone already contained
in the restored snapshot is deterministically confirmed for the new epoch; its
stored ledger row is not rewritten. Failed and explicitly rolled back restores
retain the prior epoch. Legacy receipts remain historical only, and a pending
epoch-less executor claim blocks migration instead of receiving an inferred
lineage. Automatic executor refresh, transport authentication, and fleet
convergence remain open.

Completed internal slice: controller schema v9 stores explicit epoch-bound
enrollment and irreversible revocation for an executor journal stream. Executor
schema v6 allocates protocol-v3 claims from that stream's monotonic sequence and
preserves the greater verified high-water mark when restoring an older journal
snapshot. Controller schema v10 requires active matching enrollment for new
work, accepts an arbitrary positive first baseline, and then requires the exact
next position. It advances the position only with a durable lease or canonical
non-assignment resolution; empty queue observation alone consumes no position.
Assignment and resolution schema v3 carry the stream coordinates, while migrated
legacy outcomes remain readable but cannot authorize new legacy acquisition.
Exact epoch-aware committed outcomes remain retrievable after response loss,
revocation, or restore without becoming current cross-epoch authority. This
internal protocol does not authenticate a caller, stop work omitted by an older
executor snapshot, prove target ownership, compact history, or expose an
operator or network API.

Completed internal slice: executor schema v7 derives one deterministic
acknowledgement request only from an exact resolved protocol-v3 claim and keeps
it pending until the matching immutable controller receipt is durable. Controller
schema v11 verifies the retained assignment or resolution, accepts exact retries
after request or response loss, and advances a per-stream acknowledged prefix
only across contiguous positions. Out-of-order acknowledgements remain durable
without hiding gaps. The intake boundary requires a separately supplied matching
principal, and the one-step delivery boundary preserves the request across
executor restart. Neither boundary authenticates that principal, schedules or
retries delivery, ends execution authority, creates a retirement watermark, or
permits history deletion. Backup, older-snapshot restore, migration, diagnostics,
corruption checks, and canonical request and receipt parsing cover both stores.

Completed internal slice: controller schema v12 plans and applies one canonical
digest-confirmed retirement operation over at most 1,000 contiguous acknowledged
positions. It rejects any interval with active or uncertain assignment authority,
advances the stream watermark through compare-and-swap, rejects delayed claims
before detailed outcome or queue lookup, and returns an exact request-bound
retired receipt during reconciliation. Executor schema v8 stores that receipt
under a distinct on-disk discriminator and closes the pending request without
creating another acknowledgement. Exact and conflicting retries, corruption,
backup, older-snapshot restore, migration, process loss, diagnostics, and parser
fuzz cases cover both stores. The actor and digest fields are integrity metadata,
not authenticated authorization. No rows are deleted, and there is no supported
operator command, background retirement policy, or compaction workflow.

Completed internal slice: startup state introduced in executor schema v2
durably tracks startup generation, controller identity, reconciliation phase,
and one content-bound authority disposition for every retained assignment. The
startup service reads the exact
journal snapshot in bounded pages, obtains a trusted point-in-time observation
for every claim, and atomically commits only a
complete result for the unchanged executor snapshot. The current observer
validates exact attempt and lease identity in a process-locked local controller
store without mutating it. Controller observations and the executor commit are
separate transactions; a later controller transition is handled by exact
heartbeat validation, and no engine authority is inferred. A separate
supervisor constructs every selected worker plan, rechecks active authority
deadlines, and atomically changes the session from `ready` to `supervising`. It
cancels peers on failure, distinguishes expected completing exits from
continuous-worker loss, bounds shutdown, and releases durable ownership only
after every worker stops. Reopen invalidates prior executable process sessions;
schema v11 preserves only the non-executable acquiring snapshot and its pending
request until resolution. A shutdown timeout first requires process
termination; same-process close and reopen may overlap an old worker. Assignment
admission is frozen while the session is ready or supervising. Ready rejects new
heartbeat writes; supervising permits them only for active claims. This path
does not authenticate a remote peer, discover assignments after the fixed
startup snapshot, resume an already running engine, fence a target, or manage
daemon restart. Schema v1 through v11 upgrades use the internal verified
backup-before-migrate boundary. Startup and migration remain internal APIs;
offline inspection now has a CLI and bilingual runbook.

Completed internal slice: one transport-neutral operation now accepts an exact
assignment snapshot, commits it to the executor journal before local
configuration resolution, verifies every immutable inventory reference and the
remaining canonical native or CNPG execution intent, starts heartbeat
maintenance, commits the idempotent `execution_started` transition, invokes the
existing engine, and submits only its validated terminal report. Start response
loss, process loss around the start commit, intent drift, invalid journal and
controller responses, heartbeat failure, cancellation, malformed reports,
terminal mismatch, and bounded shutdown are covered. One construction-only
factory now places retained `leased` execution and retained `running`
recovery under the same durable startup owner. An exact retained report can be
published through claim-bound terminal intake; otherwise no replacement
heartbeat is sent and controller expiry moves the unknown outcome to
`reconciliation_required`. Process-loss integration tests prove that leased
work crosses `Start` before engine invocation and that running work is not
rerun. This path still does not poll new assignments, authenticate transport,
enforce fencing at the target, reconcile target state, or resume an engine after
process loss. It is therefore an integration foundation, not a deployable
executor.

Completed internal slice: schema v5 publishes a restore-identity-bound
assignment gate before an offline controller restore clears its recovery
marker. Claim, start, and renewal fail while any gate requirement is pending.
The typed execution-state service requires complete controller-database
authority coverage, exact safe dispositions for restored leases, and a
transactionally rechecked, quiescent controller subject; it also accounts for
leases absent from the restored snapshot. Retained `leased` or `running` state
must cross an explicit controller transition before completion, so a safe
observer response cannot re-expose an old exact claim. After execution state
is stable, the typed ownership service requires complete target coverage for
every restored mutation-boundary attempt and any post-snapshot owners. It
accepts only absent or externally isolated state and transactionally rechecks
the controller subject. After both are stable, the
terminal-report reconciler validates exact report availability and identity and
resolves only that final condition. Process-loss tests cover both sides of
requirement commit and restore-marker response loss. A production execution
observer, production target observer, and external fencing/isolation enforcement
remain open, so restored state still cannot assign work in a supported
deployment.

Completed operator slice: `pgdrill state inspect` verifies existing offline
controller/executor stores without creating files, changing schema, invalidating
startup, or repairing pending restore/SQLite journals. Text and versioned JSON
expose identities, restore requirements, counters, and paged pending/unavailable
outcome acknowledgements. Both requested sources must pass; they remain separate
snapshots, not automatic reconciliation or a readiness verdict. The
[runbook](public-en/operations/state-inspection.md) documents refusal handling
and the limits of metadata observations. Repair/migration/restore commands,
target-observed disagreement resolution, process lifecycle, and authenticated
administration remain open; see [ADR 0035](adr/0035-offline-state-inspection.md).

The remaining work is split into promotion packages:

The first local configuration integration is implemented: a private manifest
binds all six inventory references to a raw-SHA256-pinned native/CNPG
configuration. Resolution happens after durable assignment admission and does
not replace canonical intent checks. Real store/engine tests cover configuration
refusal and terminal publication of a preflight failure without target creation.
This closes file-based resolution for an in-process composition, not external
secret stores, live rotation, or a deployment installer.
See [executor configuration](executor-configuration.md).

Local output routing is also implemented: `NewLocalStores` supplies native/CNPG
engines with attempt-isolated mutable reports and the existing checkpoint,
artifact, and history stores. Only immutable history backs terminal recovery;
a working report cannot prove completion after process loss. Preparation rejects
storage/restore-directory overlap. Tests cover two real native preflight failures
for one configured logical run, concurrent report retries, corrupt or substituted
reports, and private-file/lock behavior. This is not restore acceptance, a daemon,
automatic retention, or target-side fencing.

The fixed-batch local owner is also implemented. It opens existing initialized
stores without bootstrap, holds both process locks, sweeps expired leases,
reconciles startup, and runs the existing leased/running workers with real
heartbeat delivery and immutable terminal history. Tests cover a real engine
preflight failure with heartbeat renewal, no-rerun restart, missing-history
expiry quarantine, changed configuration, pending acquisition, and process-lock
retention through unproven shutdown until process death. Continuous worker refill,
service installation, external process quiescence, and target reconciliation
remain open. Neither a nil batch return nor released OS locks prove recovery.

| Package | Scope | Exit evidence | State |
| --- | --- | --- | --- |
| CP0: engine contracts | Immutable spec, identity, operations, events, reports, policy, planner, local history/artifacts, manual interruption recovery | Existing stable schemas and retained engine gates | Implemented |
| CP1: in-process services | Inventory, planning, run admission, attempt dispatch, execution intake, query, and administration interfaces over existing contracts | Contract tests prove no second recovery state machine and no secret-bearing planner state | In progress: native/CNPG execution, fleet planning, typed versioned inventory, technical run admission, attempt dispatch, durable initial and ready-bound subsequent claim acquisition, canonical executor assignment, claim-outcome acknowledgement intake and delivery, digest-confirmed claim retirement, one-assignment engine composition, durable heartbeat intake, delivery, scheduling, per-claim workers, local startup reconciliation, fixed-batch leased/running worker ownership, retained-running terminal reconstruction and expiry quarantine, terminal report intake, executor-journal diagnostics, backup, restore, and internal upgrade, principal-to-holder binding, restore reconciliation boundaries, bounded history query, and local current-producer intake implemented; remaining service groups remain open |
| CP2: single-host controller | Embedded transactional store, versioned inventory, schedules, queues, concurrency, leases, heartbeat, fencing, local executor, cancellation, reconciliation | Process-loss, partition, queue, migration, backup/restore, rollback, and credential-rotation campaign | Store bootstrap, diagnostics, integrity verification, backup-before-migrate upgrades, offline recovery, post-restore assignment gate and restore-lineage-bound claims, epoch-bound claim-stream enrollment, sequenced assignment enforcement, durable claim-outcome acknowledgement, and bounded digest-confirmed claim retirement, inventory, run admission, attempt queue and leases, controller-side fencing, durable initial and ready-bound subsequent acquisition and authoritative claim resolution, durable heartbeat intake and executor outbox, bounded delivery/scheduling/workers, executor startup dispositions, fixed-batch leased execution and retained-running no-renewal recovery, one-assignment engine and terminal ordering, principal-to-holder binding, expiry sweeping, and restore subject rechecks implemented internally; authenticated identity establishment and transport binding, complete policy scheduling, continuous refill of running workers and post-restore enrollment administration, target-observed retained-running reconciliation, checkpoint or process reattachment, restore-safe process quiescence, timing and retry configuration distribution, clock qualification, process lifecycle, production observers, executor/target enforcement, cleanup/isolation, claim compaction and other journal retention, operator integration, and a controller service remain open |
| CP3: supported self-hosted single tenant | RBAC, approvals, audit, retention, notifications, support bundle, installation/upgrade/removal | Independent security review and two-operator repeatability without maintainer database edits | Planned |
| CP4: remote executors | mTLS enrollment, scoped pools, capability negotiation, drain/revocation, artifact policy, replay/fencing | Adversarial network campaign and proof that controller compromise does not expose recovery credentials or payload | Deferred |
| CP5: hosted metadata and multi-tenancy | Tenant identity/isolation, regional data inventory, privacy, service recovery, export/deletion, incident response | External review, tenant-isolation tests, service restore and termination rehearsal, reviewed data terms | Conditional |
| CP6: interfaces | Complete API/CLI, then TUI or web workflows for validated user needs | Real operators complete approval, diagnosis, comparison, cancellation, and rerun without orchestration logic in UI | Conditional |

No gate is satisfied by UI mockups or fixture-only provider tests.
