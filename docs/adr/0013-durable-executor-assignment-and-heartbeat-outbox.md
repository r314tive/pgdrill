# ADR 0013: Durable Executor Assignment And Heartbeat Outbox

- Status: accepted; schema-v2 journal, verified upgrade, durable startup
  disposition, backup, and offline restore implemented internally
- Date: 2026-08-28
- Last updated: 2026-09-01

## Context

[ADR 0012](0012-idempotent-heartbeat-intake.md) makes controller heartbeat
acceptance exactly idempotent only when the sender preserves the same heartbeat
identity, sequence, and lease proof across retries. Keeping that request only in
memory is insufficient. If the controller commits a renewal but its response is
lost, an executor restart must resend the old request rather than create the
next sequence. Otherwise the missing sequence fails closed, or a newly invented
identity could make delivery depend on process timing.

The assignment itself has an earlier durability boundary. An executor must not
resolve secrets or mutate a restore target from an assignment that it cannot
later identify after process loss. The locally retained record must bind the
exact admitted run, attempt, mutation scope, claim, holder, lease generation,
fencing token, and initial deadline. It must remain separate from controller
queue state and from engine recovery evidence.

## Decision

`attemptdispatch.AssignmentSnapshot` is the canonical secret-free assignment
accepted by the executor. The current internal schema binds:

- the immutable run admission and complete planned run;
- attempt identity, number, creation and assignment event sequences;
- deterministic mutation scope;
- claim, lease, holder, generation, fencing token, issue time, and initial
  controller deadline; and
- a content digest over canonical JSON.

Only a newly leased, non-terminal attempt can be snapshotted. The snapshot
revalidates the planned run and its stored payload digest, derives the mutation
scope again, checks admission, attempt, and lease agreement, and rejects an
assignment observed after execution has started. The snapshot is an internal
durability format, not a public network schema.

`internal/executor.Journal` owns one private, process-locked SQLite database per
executor identity. Admission is idempotent only for the exact assignment digest
and claim. Reusing the claim or assignment content with different immutable
input fails closed.

For each admitted claim, the journal permits at most one unacknowledged
heartbeat. Preparing a heartbeat first commits a random stable identity and the
next contiguous sequence, then returns the request. A retry before
acknowledgement returns the same request. The sender may transmit only that
durable request.

Acknowledgement requires the exact controller receipt. The journal checks the
heartbeat identity, sequence, complete lease proof, controller duration and
timestamp arithmetic, prior known deadline, renewed deadline, event sequence,
and receipt content identity before committing it. The acknowledged receipt
advances the assignment's known controller deadline. An exact response retry is
idempotent; different receipt content fails closed.

The controller clock remains authoritative. Local admission and creation times
are diagnostic journal times and do not extend authority or prove executor
liveness.

The journal exposes payload-free operator diagnostics: journal and executor
identity, schema and SQLite versions, effective durability settings, and bounded
assignment and heartbeat counts. Diagnostics do not replace full verification.

An online backup uses SQLite's backup API to create a transactionally consistent
snapshot outside the live journal directory. The snapshot is fully verified,
hashed, and published with a strict manifest containing its journal identity,
executor identity, schema, build, size, and SHA-256 digest. The database is
published first and the manifest last; only the manifest marks a completed
artifact. Independent verification opens the database read-only, checks the
digest before and after inspection, and revalidates all journal invariants.

Offline restore requires the configured executor identity and accepts only a
completed backup with the same journal identity, executor identity, and current
schema. It takes the exclusive journal lock, creates and verifies a rollback
backup outside the state directory, closes SQLite, rejects sidecars, and writes
a durable pending marker before atomic replacement. Normal journal startup
fails closed while that marker exists, including when the marker itself is
malformed. If replacement becomes uncertain, restore either proves the previous
state unchanged, restores the verified rollback artifact, or leaves the marker
for an explicit `commit` or `rollback` recovery decision. Recovery is
idempotent and revalidates the selected state before removing the marker.

The executor startup lifecycle captures one read-only snapshot before enabling
heartbeat delivery. The same protocol is a prerequisite, but not an
authorization decision, for any future secret resolution or engine mutation.
Snapshot creation fully verifies SQLite, journal identity, canonical
assignments, heartbeat ordering, and receipt chains in one serializable
transaction. Its digest binds journal identity and creation time, assignment
identity and local admission time, the last controller-known deadline,
heartbeat sequence heads, and the exact pending heartbeat identity and creation
time.

Assignments are then read in deterministic, opaque-cursor pages. A page is
limited to 128 assignments and 16 MiB of canonical assignment payload. Every
page first proves that the compact journal state still matches the captured
digest, then revalidates each returned assignment and its complete heartbeat
chain in the same transaction. Repeating the same page is idempotent. A final
full verification proves that the complete current journal is valid and its
compact startup state still matches the snapshot. Assignment and heartbeat
state must remain unchanged between snapshot creation and disposition commit.

Schema v2 uses this read protocol inside a durable startup session. The current
in-process reconciler obtains point-in-time controller-store observations,
records one content-bound active or inactive disposition for every assignment,
and grants a bounded supervisor exclusive ownership of one fixed worker plan
per active claim. Leased authority selects assigned engine execution; running
authority selects claim-bound terminal reconstruction or no-renewal expiry
quarantine without engine rerun. A later `Open` invalidates the prior session
and requires a new pass. After an uncooperative
worker shutdown, the caller must terminate the process before reopening;
closing and reopening in the surviving process may overlap workers. The local
observer does not authenticate a remote peer, observe target state, apply
target fencing, or itself authorize engine mutation. The lifecycle and its
limits are fixed in
[ADR 0019](0019-durable-executor-startup-and-heartbeat-supervision.md) and
[ADR 0021](0021-unified-startup-assignment-worker-ownership.md), with retained
running recovery in
[ADR 0022](0022-retained-running-terminal-reconstruction.md).

Schema v1 is a supported upgrade source but cannot be opened for normal use.
The internal upgrade primitive takes the exclusive lock, publishes and
independently verifies a pre-upgrade backup, applies the v1 to v2 migration in
one transaction, and fully verifies the result. Backup verification accepts
supported schema-v1 and schema-v2 artifacts; offline restore remains
current-schema-only. There is no operator-facing upgrade command or runbook.

The separate one-step delivery service defined in
[ADR 0015](0015-pending-heartbeat-delivery-boundary.md) reads an already pending
request, submits it through a controller client, and commits only the exact
receipt. It does not prepare a heartbeat, select its due time, retry in the
background, or authenticate a transport.

The bounded scheduling cycle in
[ADR 0016](0016-bounded-heartbeat-scheduling-cycle.md) reads assignment and
pending state from one transaction and uses a known-deadline compare-and-swap
before preparation. That application layer does not change this journal's
authority or process-lifecycle boundary.

The one-assignment engine composition in
[ADR 0020](0020-assigned-engine-execution-boundary.md) now commits this journal
record before resolving executor-local configuration. The fixed-batch worker
composition in [ADR 0021](0021-unified-startup-assignment-worker-ownership.md)
uses this journal's startup session without changing its state machine. Neither
decision satisfies target-fencing, transport, dynamic-assignment, or
process-lifecycle promotion gates.

## Failure And Retry Semantics

- Process loss before assignment commit leaves no admitted assignment and
  therefore permits no heartbeat or mutation.
- Process loss after assignment commit returns the exact retained assignment on
  retry.
- Process loss before heartbeat preparation commit leaves no request.
- Process loss after preparation commit makes retry return the same identity and
  sequence.
- Response loss after controller acceptance leaves the heartbeat pending; after
  restart the same request is sent again and controller intake returns the
  original receipt.
- Process loss after acknowledgement commit permits preparation of the next
  sequence.
- A malformed, conflicting, reordered, or deadline-discontinuous receipt does
  not advance local state.
- SQLite, foreign-key, canonical-payload, digest, sequence, receipt-chain, and
  metadata corruption fail journal verification and reopen.
- Process loss before backup manifest publication does not produce a completed
  backup. A database file without its matching manifest is not accepted.
- Snapshot corruption or disagreement between a completed manifest and its
  database makes independent backup verification fail closed.
- Process loss before pending-marker publication leaves the live journal
  unchanged; a later restore removes only owned temporary files.
- Process loss after marker publication blocks normal startup. Explicit commit
  installs or accepts only the marker-bound source; explicit rollback installs
  or accepts only the prior state or marker-bound rollback artifact.
- A source changed after marker publication is rejected before replacement. An
  uncertain replacement or rollback never clears the marker unless the selected
  journal is fully verified.
- Assignment admission, heartbeat preparation, or acknowledgement after a
  startup snapshot makes the next page or final recheck fail with an explicit
  changed-state result.
- A page retry against an unchanged snapshot returns the same ordered records
  and pending request. Corruption in a selected assignment or receipt chain
  fails the page; the final full recheck detects corruption outside previously
  read pages.
- Delivery failure leaves the same request pending. Response loss followed by
  executor restart and retry submits the same identity and sequence; successful
  acknowledgement advances the local deadline exactly once.
- Incomplete, stale, replayed, mismatched, or concurrently changed startup
  input publishes no dispositions. Controller observations remain individual
  point-in-time reads; they are not a transaction shared with the executor
  journal. Every process reopen invalidates prior `ready` or `supervising`
  ownership before another pass.
- Ready and supervising sessions reject new assignment admission, and ready
  sessions reject new heartbeat writes. Full verification requires the durable
  dispositions to cover every retained assignment.
- Concurrent startup activation permits one owner. An uncooperative worker
  shutdown leaves durable ownership active until process restart rather than
  allowing overlapping supervision.
- Schema upgrade failure before commit leaves schema v1 and its verified backup
  retryable. Failure after commit leaves schema v2 subject to full reopen
  verification.

## Security Boundary

The journal binds assignments to its configured executor identity and stores no
repository credential, database password, private key, backup payload, WAL,
restored row, raw custom-SQL output, or engine verdict. Its private filesystem
permissions and process lock protect against accidental concurrent use; they do
not protect against a privileged host administrator or a compromised executor
process.

The journal authenticates neither the controller nor a network peer. The
controller application boundary now requires a separately supplied executor
principal for start, heartbeat, and terminal intake and binds it to the lease
holder as specified by
[ADR 0014](0014-executor-principal-to-lease-binding.md). Future transport must
authenticate both endpoints, supply that principal independently of request
content, preserve canonical assignment and heartbeat bytes, enforce request
bounds, and reject replay outside the current claim. Journal backup digests
detect snapshot corruption and manifest/database disagreement. They do not
authenticate a coordinated replacement of both files, and are not signatures,
encryption, or proof of origin. Backup storage access, replication, retention,
and deletion remain operator responsibilities. The restore marker provides a
local crash barrier, not artifact authenticity or protection from a privileged
host actor that can replace the journal, marker, and backup artifacts together.
The startup state digest is likewise a local consistency identity, not a
signature, peer authentication result, lease renewal, liveness proof, or target
fence.

## Explicit Non-Goals

This decision does not implement:

- remote assignment polling, a deployable executor loop, or engine invocation;
- authenticated remote controller or target reconciliation;
- heartbeat timing, backoff, network transport, mTLS, enrollment, or revocation;
- controller start, release, cancellation, terminal report, or event delivery;
- target-side fencing, secret resolution, cleanup, or reconciliation;
- controller or executor process supervision and service installation;
- journal retention, multi-process sharing, or an operator CLI/service
  lifecycle for backup, upgrade, restore, or supervision; or
- a recovery claim, policy verdict, or alternate recovery lifecycle.

## Consequences

### Positive

- Network response loss and executor restart cannot silently change heartbeat
  identity or skip a sequence.
- Assignment admission precedes any later executor integration point that may
  resolve secrets or mutate a target.
- An executor lifecycle can enumerate exact retained work in bounded memory,
  preserve an existing pending heartbeat, and detect concurrent journal change
  before enabling later lifecycle phases.
- A transport-neutral delivery step now preserves the durable outbox identity
  through controller response loss without coupling it to heartbeat timing.
- Deadline compare-and-swap prevents a concurrent scheduling decision from
  preparing a new request against stale locally known controller state.
- Controller queue state and engine recovery truth remain outside the executor
  journal.
- The local known-deadline chain is independently reconstructable and
  verifiable.
- Operators can inspect bounded journal health, produce a consistent backup
  without stopping the current process, and use an internal fail-closed restore
  primitive with a verified rollback point.

### Costs

- Every executor needs a private durable state directory and lifecycle
  management for another SQLite database.
- Heartbeat delivery is intentionally serialized per claim; a missing response
  blocks later sequences until the exact request is resolved.
- The journal does not make a stale executor harmless. Target and executor
  fencing must still reject obsolete authority before every mutation.
- The current durable startup decision trusts an in-process controller-store
  observer and grants fixed-batch worker ownership only. A leased worker still
  requires current controller `Start`; remote authentication, target
  observation, target-side fencing, checkpoint resume, and retained-running
  target reconciliation remain separate work.
- Backup, upgrade, and restore do not define retention, off-host replication,
  artifact authenticity, or an operator procedure. Supported operation still
  requires CLI/service integration and process supervision.

## Promotion Criteria

Before a heartbeat sender or executor-managed mutation is enabled:

1. restart and response-loss tests over the implemented one-step delivery must
   remain green, and the same campaign must pass through the future real
   transport;
2. authenticated transport must bind the controller and executor identities and
   preserve assignment and heartbeat identity unchanged;
3. executor start must retain the implemented durable startup session and
   heartbeat supervision while adding authenticated remote controller and target
   observations before any secret resolution or engine mutation;
4. stale fencing tokens and elapsed authority must be rejected at the executor
   and target boundaries before every mutation;
5. the implemented backup, schema upgrade, restore, and diagnostics primitives
   must be complemented by retention and tested operator procedures;
   and
6. process supervision must surface journal, sender, intake, and expiry failures
   without hidden retry loops.
