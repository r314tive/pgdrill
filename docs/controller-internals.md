# Controller and executor internals

A standalone [drill](architecture.md) needs no scheduler, lease or external
controller. This page maps the internal Go services for assigned work.
The public CLI exposes a subset, including planning and offline inspection.
The services below do not constitute a deployed control plane.

| Question | Start here |
| --- | --- |
| Where does an assignment come from? | [Planning](#planning-and-local-history) and [admission](#inventory-and-admission) |
| Who may run it after a restore? | [Dispatch](#dispatch-and-claim-sequencing) and [reconciliation](#terminal-intake-and-reconciliation) |
| What if the reply was lost? | [Retirement](#claim-retirement) and [acquisition](#acquiring-an-assignment) |
| How does a live worker keep its lease? | [Heartbeat delivery](#heartbeat-delivery-and-scheduling) and [supervision](#startup-and-supervision) |
| Which operation calls the engine? | [Assigned execution](#assigned-execution) |

See the [design decisions](README.md#architecture-and-project-direction)
for the alternatives considered and the [executor configuration](executor-configuration.md)
for local setup. The [roadmap](control-plane-roadmap.md) describes proposed work.

## Planning and local history

`internal/planner` is a pure compiler above the single-attempt engine. It
normalizes one `pgdrill.fleet/v1` inventory, expands exact selectors,
places sources onto explicitly compatible targets within capacity, and emits
canonical engine specs under deterministic logical run IDs. It does not resolve
execution credentials or call engine adapters. The resulting plan includes
resource revisions that a future executor must verify before execution.

`internal/application/fleetplan` exposes that compiler as a typed in-process
use case for the CLI and future local consumers. Placement rejections remain
structured plan data; the service does not reinterpret them as scheduler or
commercial admission decisions.

`internal/application/historyquery` exposes bounded read-only list and exact
run/attempt queries over the validating local history reader. It does not write,
verify, migrate, prune, or administer the store.

`internal/application/executionintake` validates lifecycle events and terminal
reports produced by the current engine before passing them to durable local
history. Immutable event identity, ordering, exact-retry idempotency, and
terminal event/report agreement remain history-store invariants. Historical
report import stays on a separate reader-compatibility path. The intake service
does not construct events, reports, policy verdicts, or recovery claims.

## Inventory and admission

`internal/application/inventory` owns one complete typed controller inventory
generation. It normalizes and validates the existing secret-free planner model,
derives immutable revisions from canonical resource content and revision
ancestry, and submits the full desired set through an expected-generation
compare-and-swap. `internal/controllerstore` commits revisions, tombstones,
heads, the generation counter, and one append-only audit event in the same
transaction. Invalid references, caller-assigned revisions, stale generations,
non-canonical stored payloads, and broken revision/audit relationships fail
closed. This remains an internal single-site persistence use case; it does not
schedule, assign, or execute a drill.

`internal/application/runadmission` owns technical admission of one exact
planner run. It reloads the typed current inventory, recompiles the complete
plan, requires the expected inventory generation and plan digest, finds the
requested run, and atomically publishes its canonical payload and
input/plan/spec digests through `internal/controllerstore`. Exact retries return
the original immutable record even after inventory advances; conflicting reuse
or a new stale request fails closed. This record is not commercial entitlement,
operator approval, queue state, an attempt, assignment, lease, execution, or a
recovery verdict. The boundary is fixed in
[ADR 0006](adr/0006-durable-technical-run-admission.md).

## Dispatch and claim sequencing

`internal/application/attemptdispatch` creates one execution attempt from an
existing durable admission and derives its exclusive mutation scope from the
admitted target identities. It atomically claims the oldest unblocked queued
attempt with a caller-supplied idempotency identity and returns the exact full
secret-free admission plus lease proof. `AssignmentSnapshot` converts that
result into canonical executor input bound to the admitted run, attempt,
mutation scope, claim, holder, lease generation, fencing token, and initial
deadline. Lease generation and fencing tokens only increase. An executor must
commit `execution_started` before its first mutation; expiry after that point
enters `reconciliation_required` instead of retrying. The store reconstructs
state from immutable events and rejects stale proof, illegal transitions,
duplicate active runs, and duplicate mutation-scope owners. A bounded
transactional sweep orders due leases by deadline and records their expiry
events atomically. It can run while restore blocks new assignment, and repeated
execution after uncertain commit converges without duplicating a transition. A
serial in-process worker runs an immediate pass and bounded drain cycles, but
leaves its goroutine, restart, and supervision to the caller. Schema v7 also
serializes exact claim
reconciliation with assignment: an active claim returns its existing attempt;
an inactive or never-assigned claim commits a content-bound tombstone before a
delayed same-state `ClaimNext` can acquire work. Schema v8 derives an
assignment epoch from the database identity and latest restore gate. Current
requests and receipts name that epoch, so delayed pre-restore acquisition
cannot obtain post-restore work and stale reconciliation can only close its
retained identity. A tombstone already present in the restored snapshot is
confirmed for the current epoch without rewriting its append-only ledger row.
Schema v9 adds a separate epoch-bound enrollment ledger for the durable
executor journal stream identity. Explicit enrollment and revocation append
content-bound operator events; restore leaves earlier enrollment historical and
requires a new enrollment after reconciliation. Schema v10 requires that active
enrollment and the exact next stream position before a new claim can acquire
queue work. The accepted position advances atomically with a reproducible lease
or non-assignment resolution. Schema v11 accepts a content-bound
acknowledgement only for that exact retained outcome and advances a materialized
acknowledged prefix only across contiguous positions. Schema v12 adds a
separate retired prefix. An exact digest-confirmed administrative plan advances
it by at most 1,000 acknowledged positions, and assignment-producing claims
must first lose active or uncertain authority. Delayed requests at or below the
prefix are rejected before detailed outcome and queue lookup; reconciliation
returns a canonical request-bound retired receipt. These checks do not
authenticate the executor principal. Neither acknowledgement nor retirement
permits history deletion. This remains an internal controller-side protocol: no
controller process, scheduler loop, executor transport, target-enforced fencing,
automatic reconciliation, or engine invocation exists in this package. The
attempt and lease boundary is fixed in
[ADR 0007](adr/0007-durable-attempt-queue-and-leases.md) and
[ADR 0024](adr/0024-authoritative-assignment-claim-reconciliation.md), with the
restore-lineage extension in
[ADR 0025](adr/0025-restore-lineage-bound-assignment-claims.md). Safe deletion of
that claim history is deliberately absent: acknowledgement and retirement do
not prove that dependent attempts, reports, artifacts, audit events, or
executor records may be removed. Authenticated administration and
dependency-aware compaction remain required by
[ADR 0026](adr/0026-acknowledged-claim-retirement-before-compaction.md). The
enrollment persistence boundary is fixed in
[ADR 0027](adr/0027-epoch-bound-claim-stream-enrollment-state.md), executor
sequence restore behavior in
[ADR 0028](adr/0028-restore-safe-executor-claim-sequence.md), and controller
enforcement in
[ADR 0029](adr/0029-sequenced-claim-stream-enforcement.md), with durable outcome
acknowledgement in
[ADR 0030](adr/0030-durable-claim-outcome-acknowledgement.md), followed by the
retirement boundary in
[ADR 0031](adr/0031-digest-confirmed-claim-retirement-boundary.md).

## Claim retirement

`Store.AssessClaimCompaction` inventories dependencies of one bounded accepted
claim interval without changing the database. Open, `Verify`, upgrade
verification, and this assessment share the complete current-schema verifier;
the assessment reads dependencies in that same verified snapshot. Its digest
binds identities, protocol positions, enrollment, restore gate, and retained
reference sets, but is not an apply token. Empty retain reasons do not bypass
the missing compacted-span protocol or independent attempt/report/artifact
retention. See [ADR 0032](adr/0032-verified-claim-compaction-assessment.md).

A lost acknowledgement response can leave the executor's outcome outbox pending
after the controller retires its position. The controller now returns a distinct
request-bound retirement receipt before detailed acknowledgement lookup.
Executor schema v9 can persist that closure without asserting outcome acceptance
or changing the original claim. Exact local receipts remain immutable; a closed
outbox is not redelivered. This removes a protocol obstacle to compaction, but
does not delete anything or authenticate a peer. See
[ADR 0033](adr/0033-retirement-aware-acknowledgement-delivery.md).

A restored controller can instead lack both the outcome and its retirement
checkpoint. After full same-snapshot verification and identity-conflict checks,
it can return a distinct unavailable-outcome receipt bound to a different,
content-validated restored epoch. Executor schema v10 stops delivery while
retaining the outcome and visible reconciliation-required state. This does not
assert acceptance, change authority, or prove a target stopped. See
[ADR 0034](adr/0034-unavailable-claim-outcome-after-controller-restore.md).

## Offline inspection

`pgdrill state inspect` exposes offline controller and executor metadata through
`internal/application/stateinspect`. Separate read-only store entry points
verify historical schemas without initialization or startup invalidation. A
shared existing process lock and rollback-journal file guard prevent supported
owners from writing during inspection; SQLite sidecars and pending restore
markers are refused rather than repaired. Each source is verified and hashed
in its own read transaction. The result includes stored attention conditions
and bounded outstanding acknowledgements, not cross-domain agreement, target
safety, or execution authority. See
[ADR 0035](adr/0035-offline-state-inspection.md) and the
[operator procedure](public-en/operations/state-inspection.md).

## Heartbeat intake

`internal/application/heartbeatintake` is the typed renewal boundary for an
active controller lease. The caller supplies a stable heartbeat identity,
contiguous per-claim sequence, and exact lease proof. The store derives renewal
duration from the immutable initial lease interval already covered by
`lease_id`; request and service configuration cannot override it. Schema v6
commits one `lease_renewed` event and one content-bound receipt in the same
transaction. Exact response-loss retries return the original receipt without
extending twice, while identity reuse, sequence reuse or gaps, stale proof, the
exclusive deadline, and a pending post-restore gate fail closed. A receipt
records historical acceptance and does
not prove that the executor is currently alive or that the lease is still
valid. This is an in-process intake service, not an authenticated transport,
heartbeat sender or collector, executor registry, or controller process. The
boundary is fixed in
[ADR 0012](adr/0012-idempotent-heartbeat-intake.md) and
[ADR 0017](adr/0017-lease-bound-heartbeat-renewal-policy.md).

## Executor storage

`internal/executor` provides the corresponding local durability boundary. One
private, process-locked SQLite journal binds a configured executor identity to
canonical assignment snapshots. Schema v3 first retains one exact unresolved
assignment-claim request and binds a matching assignment in the same
transaction that initializes heartbeat state. Schema v4 can instead resolve
the request with a canonical content-bound controller receipt proving that the
exact claim has no active assignment in the current controller state. Schema v5
binds current claims and assignment snapshots to the controller database and
restore-lineage epoch. A pending epoch-less legacy claim blocks migration
because its lineage cannot be inferred. Schema v6 allocates every new claim from
the journal stream's monotonic sequence and preserves the greater verified
high-water mark when an older journal snapshot is restored. A pending
unsequenced legacy claim blocks that migration rather than receiving inferred
stream coordinates. Both outcomes remain as causal evidence. For each
admitted claim the journal retains at most one pending heartbeat request,
returns the same identity and sequence until the exact controller receipt is
acknowledged, and advances the known controller deadline only after validating
that receipt. Schema v7 separately derives and retains one deterministic
claim-outcome acknowledgement request only after the exact assignment or
controller resolution is durable, then commits only its matching immutable
controller receipt. Schema v8 gives a request-bound retired receipt its own
on-disk discriminator and closes an older restored pending request without
creating another acknowledgement. Reopen verification reconstructs
claim-to-assignment binding, assignment digests, heartbeat sequence, receipt
identity, deadline continuity, claim acknowledgement identity and outcome
binding, and one generation-bound startup session with a content-bound active
or inactive disposition per retained claim. Normal open refuses older schemas; the
internal upgrade primitive first publishes and verifies a pre-upgrade backup,
then migrates transactionally and verifies the result. There is no
operator-facing upgrade command. This package does not poll a controller,
authenticate a transport, invoke the engine, resolve secrets, enforce target
fencing, or produce a recovery verdict. The durability boundaries are fixed in
[ADR 0013](adr/0013-durable-executor-assignment-and-heartbeat-outbox.md) and
[ADR 0023](adr/0023-durable-assignment-claim-acquisition.md) and
[ADR 0024](adr/0024-authoritative-assignment-claim-reconciliation.md), with
[ADR 0025](adr/0025-restore-lineage-bound-assignment-claims.md) and
[ADR 0028](adr/0028-restore-safe-executor-claim-sequence.md). High-water
preservation prevents sequence reuse; it does not prove that work omitted by an
older restored snapshot stopped or that its target is safe. Outcome
acknowledgement is implemented under
[ADR 0030](adr/0030-durable-claim-outcome-acknowledgement.md), and retired
request closure is implemented under
[ADR 0031](adr/0031-digest-confirmed-claim-retirement-boundary.md). The retained
claim history still cannot be pruned safely;
[ADR 0026](adr/0026-acknowledged-claim-retirement-before-compaction.md) defines
the remaining compaction boundary.

## Acquiring an assignment

`internal/application/assignmentacquire` composes that local claim outbox with
one controller claim and reconciliation boundary. It sends `ClaimNext` only
for a newly committed request. A request retained after an error, response
loss, or restart is reconciled instead: the controller returns its active
assignment, atomically tombstones the claim and returns a canonical resolution,
or returns a request-bound receipt when the stream position is already retired.
Queue-empty results are reconciled before the bounded call completes.
The receipt must match the configured controller database identity, configured
current epoch, retained claim epoch, stream position, and exact request before
local commit. New work also requires active stream enrollment and the exact next
controller position. A returned assignment is admitted only while it
still represents the original newly leased snapshot; start or renewal before
local admission fails closed for a separate execution-reconciliation path. The
implementation can acquire only the first
assignment for an empty journal in the `unresolved` startup phase. It does not
poll, authenticate a transport, admit work into an active fixed batch,
establish executor identity, or run the engine. Claim-history compaction and
automatic epoch refresh remain open. The boundary is fixed in
[ADR 0023](adr/0023-durable-assignment-claim-acquisition.md) and
[ADR 0024](adr/0024-authoritative-assignment-claim-reconciliation.md), with
[ADR 0025](adr/0025-restore-lineage-bound-assignment-claims.md) and
[ADR 0029](adr/0029-sequenced-claim-stream-enforcement.md). Retired-request
closure is fixed in
[ADR 0031](adr/0031-digest-confirmed-claim-retirement-boundary.md); physical
compaction remains constrained by
[ADR 0026](adr/0026-acknowledged-claim-retirement-before-compaction.md).

`internal/application/claimackintake` binds an independently supplied executor
principal to the retained acknowledgement holder before the controller store
accepts the exact request. `internal/application/claimackdelivery` transports
one acknowledgement already prepared in the executor journal and commits only
the exact controller receipt accepted by that journal. Acceptance, retirement,
and restore disagreement remain distinct; the last also sets
`ReconciliationRequired` in the delivery result. Request loss, response
loss, and executor restart therefore preserve one operation identity. Neither
package authenticates a transport, prepares work on a schedule, retries in a
loop, retires a claim, or authorizes target mutation. Their persistence and
application boundary is fixed in
[ADR 0030](adr/0030-durable-claim-outcome-acknowledgement.md).

## Heartbeat delivery and scheduling

`internal/application/heartbeatdelivery` connects those two durable boundaries
for one already pending request. It reads the request from the executor journal,
submits it through a controller-client interface, and records only the receipt
accepted by the journal. It neither prepares a heartbeat nor owns timing,
backoff, transport authentication, or process supervision. Controller response
loss followed by executor restart therefore retries the same identity and
sequence. The boundary is fixed in
[ADR 0015](adr/0015-pending-heartbeat-delivery-boundary.md).

`internal/application/heartbeatschedule` evaluates one bounded scheduling cycle
for one executor claim. It calculates a dispatch window from the controller
lease's immutable initial interval plus explicit lead-time, clock-skew, and
delivery-budget assumptions. The executor journal returns assignment and
pending state from one transaction and prepares a new sequence only while the
known deadline remains unchanged. Existing pending work takes priority,
concurrent advancement returns `state_changed`, and local lateness does not
become lease-loss evidence. The service does not wait, retry, distribute local
timing configuration, qualify clocks, authenticate a transport, or own process
lifecycle. The boundary is fixed in
[ADR 0016](adr/0016-bounded-heartbeat-scheduling-cycle.md).

The same package provides a separate blocking `Worker` whose construction binds
one already known claim. It invokes the cycle immediately, polls no later than
its calculated due time, requires an explicit retry classifier, applies bounded
equal-jitter backoff, resets retry state after success, and stops on
non-retryable or persistent failure. It owns no goroutine, assignment discovery,
durable retry history, authenticated transport, process restart, or liveness
inference. The worker boundary is fixed in
[ADR 0018](adr/0018-bounded-heartbeat-worker.md).

## Startup and supervision

`internal/application/executorstartup` turns the verified executor snapshot
into a complete durable startup decision. A random session and monotonic
generation bind each authority observation to the exact controller database and
retained assignment. Missing, stale, replayed, duplicate, mismatched, expired,
deadline-regressing, or concurrently changed journal state publishes no
dispositions. The current `LocalObserver` reads a process-locked local controller
store and maps exact leased/running authority to active, and
released/expired/terminal/superseded/absent authority to inactive. It neither
mutates controller state nor authenticates a remote peer. Its observations are
individual point-in-time reads, not an atomic controller snapshot shared with
the executor transaction. A later controller transition is rejected by the
next heartbeat intake; the stored disposition does not authorize engine or
target mutation. A pending controller restore-reconciliation gate rejects the
startup pass before attempt observation.

`internal/application/executorsupervisor` discovers only durable active
dispositions, constructs every bounded worker plan before activation, and
rechecks every active deadline before atomically granting one process ownership
of the complete ready session. A continuous worker must remain alive until
cancellation; a completing worker may return nil after durable completion.
Normal completion does not cancel peers. Parent cancellation or the first
worker failure cancels the remaining set, and deterministic typed failures are
returned after shutdown. Successful shutdown durably invalidates the session so
restart requires a new authority pass. The ready and supervising phases reject
new assignment admission. The ready phase rejects new heartbeat writes; the
supervising phase permits them only for active claims. A worker that ignores
cancellation leaves the session supervising rather than permitting overlap.
The caller must then terminate the process and must not close and reopen the
journal in that surviving process. The startup and original heartbeat ownership
boundary is fixed in
[ADR 0019](adr/0019-durable-executor-startup-and-heartbeat-supervision.md).

## Assigned execution

`internal/application/executorrun` provides the first transport-neutral
composition for one already supplied assignment. It commits the canonical
assignment to the executor journal before local configuration resolution,
requires the resolved native or CNPG intent to match the assigned canonical
spec, starts heartbeat maintenance, commits the idempotent controller
`execution_started` boundary, invokes the existing engine, and sends only a
validated current-producer report through terminal intake. Invalid intent,
failed start, malformed report, and mismatched terminal response fail closed.
Cancellation still permits bounded publication of a valid terminal report.
A delivery error can accompany a committed pass. The assigned runner
preserves the report and error but withholds that report from controller
terminal intake. A valid failed or aborted report can still reach intake
alongside an engine error. A durable controller commit and an incomplete
execution return have distinct outcomes.

Deployment still requires assignment discovery, authenticated transport,
target-side fencing and process recovery. The original boundary is recorded in
[ADR 0020](adr/0020-assigned-engine-execution-boundary.md).

The [executor-local file resolver](executor-configuration.md) selects a private,
SHA256-pinned engine configuration by all six exact inventory references. It
reads only the manifest at construction and only the selected configuration
during resolution after journal admission. It does not replace the canonical
intent check, authenticate assignments, or provide external secret-store or
live-rotation support.

`executorrun.NewLocalStores` composes the existing checkpoint, artifact, and
history stores with attempt-isolated working reports. Its engine preparer
checks storage/restore-directory separation and supplies explicit stores instead
of using `config.report.path`. Working reports remain replaceable during engine
finalization; only immutable history backs terminal intake and retained-running
recovery. Construction creates no files and owns no process or target authority.
The layout and crash boundary are described in
[executor configuration](executor-configuration.md#local-output-storage).

`internal/application/executorwork` unifies those two internal lifecycles under
one durable startup session. Exact active `leased` authority creates a
completing `executorrun` worker; exact active `running` authority creates a
completing `executorrecovery` worker and never reruns the engine. Every worker
starts after atomic supervisor activation. A leased worker still revalidates
current authority through controller `Start` before engine mutation, so the
historical startup observation is not a mutation grant. A validated failed or
aborted terminal report is normal worker completion, not a passed recovery
verdict. A heartbeat shutdown timeout remains fatal even after terminal commit.
The session owns one fixed startup batch: dynamic assignment admission,
automatic resume of running engines, target fencing, process management, and
remote transport remain open. This composition is fixed in
[ADR 0021](adr/0021-unified-startup-assignment-worker-ownership.md).

`internal/application/executorrecovery` handles the process-loss window for a
retained `running` assignment without manufacturing liveness. It first searches
local immutable history for the exact engine report. When present, it retries
the normal terminal intake and requires the terminal event, historical lease,
status, and report digest to belong to the original claim. When absent, it does
not renew the lease: early controller expiry returns a bounded wait result, and
expiry at the controller deadline moves the unknown outcome to
`reconciliation_required`. A concurrent terminal commit, expiry, requeue, or
replacement lease is accepted only after an exact reread. The worker uses an
explicit retry classifier and bounded equal-jitter backoff. It does not inspect
or mutate the target, resume the engine, clean up, release, or requeue. This
boundary is fixed in
[ADR 0022](adr/0022-retained-running-terminal-reconstruction.md).

## Terminal intake and reconciliation

`internal/application/terminalintake` is the typed completion boundary between
an engine-produced terminal report, the immutable report store, and the
controller attempt ledger. It validates the current producer contract,
computes the identity of the deterministic report bytes, binds run, attempt,
spec, status, and exact lease proof, saves the complete report first, and then
publishes the same status and digest to controller state. Exact response-loss
retries are idempotent; conflicting content and stale lease proof fail closed.
The report store and controller database remain separate durability domains,
so restore reconciliation must verify that every terminal reference still has
its report. This package is not an executor transport, event stream, artifact
blob service, or verdict producer. The ordering and failure windows are fixed
in [ADR 0008](adr/0008-durable-terminal-report-intake.md).

`internal/application/executionreconcile` implements the typed execution-state
portion of post-restore reconciliation. The controller store snapshots every
retained leased, running, or reconciliation-required authority and binds it to
a canonical subject digest. A trusted observer must independently enumerate
the complete controller-database scope, including work issued after the backup,
and provide exact evidence that each authority is stopped or externally
revoked. Active, unknown, missing, mismatched, stale, or incomplete observation
fails closed. Safe observer evidence is not a controller transition: retained
`leased` or `running` state must first become released, expired, or terminal.
`reconciliation_required` remains unclaimable and scope-blocking until its
separate attempt reconciliation. The completion transaction recomputes the
controller subject and enforces this quiescence invariant, so closing the gate
cannot expose an old exact claim retry. There is no production observer,
executor registry, transport authentication, or target-side fencing
implementation, so this is an internal protocol and service foundation. The
boundary is fixed in
[ADR 0010](adr/0010-post-restore-execution-authority-reconciliation.md).

`internal/application/resourcereconcile` implements the typed owned-resource
portion of post-restore reconciliation. It runs only after execution authority
is reconciled. The controller store snapshots every restored attempt that
crossed `execution_started`; the service resolves its immutable admitted target
and deterministic engine ownership identity. A trusted observer must enumerate
the complete controller-database target scope, including post-snapshot owners
absent from the restored database. Exact `absent` observations are safe;
retained resources are safe only when the observer proves external `isolated`
semantics that prevent both stale mutation and collision with a new assignment.
Mutable, conflicting, unknown, missing, stale, duplicate, incomplete, or racing
state fails closed. The service is read-only and does not clean or quarantine a
target. There is no production observer, authenticated transport, or external
isolation enforcement. The boundary is fixed in
[ADR 0011](adr/0011-post-restore-owned-resource-reconciliation.md).

`internal/application/reportreconcile` implements the terminal-report portion
of post-restore reconciliation. Controller schema v5 publishes a new durable
assignment gate before a successful offline restore clears its recovery marker.
The gate separates terminal-report availability, execution state, and owned
resources; claim, start, and renewal remain blocked until all three are proven.
After execution state and owned resources are reconciled in that order, the
service reads a bounded deterministic terminal-reference snapshot, loads and
validates each immutable report, compares run/attempt/spec/status/digest, and
completes only `terminal_reports`. The store transaction rechecks the
terminal-reference subject digest to reject a concurrent terminal transition.
Missing or divergent reports leave the gate pending. The service does not
establish execution or ownership safety; once those separately evidenced
requirements are complete, a successful final report audit closes the gate.
Production execution and resource observers and target-side enforcement are
not implemented. The gate boundary is fixed in
[ADR 0009](adr/0009-post-restore-assignment-gate.md).

The planner, local history, controller inventory, technical run admission,
attempt dispatch, heartbeat intake/delivery/scheduling, terminal intake, and restore-gate
reconciliation remain in this repository and module
because they evolve with engine identity and report contracts. These
application services are not an out-of-process API, scheduler, lease service,
or alternate orchestration path. Cross-process public types remain deferred
until an actual controller/executor consumer exists.
