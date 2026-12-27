# Operation Checkpoint Format

`pgdrill` executes one immutable attempt and records every target mutation
independently from the terminal report. The internal checkpoint schema is:

```text
pgdrill.operation-checkpoint/v1
```

Current producers emit the stable identifier. The Go type remains under
`internal/`, and the JSON files are local executor recovery state rather than a
distributed wire API.

## Identity

An attempt identity contains the logical run ID, attempt ID, and immutable drill
spec digest. It deterministically derives:

- one opaque 128-bit ownership ID used by local and CNPG targets
- one SHA-256 operation key for each stage, kind, name, and ordinal

Operation names are bounded and secret-free. Restore-step keys depend on the
canonical attempt and stable step identity; they never hash resolved secret
values. Distinct attempts never share ownership or operation keys even when
they use the same drill spec.

Current mutation kinds are:

- `target_prepare`
- `restore_step`
- `postgres_start`
- `managed_target_start`
- `target_cleanup`

## Admission and ownership

The executor calls `TryBegin` once per operation key. The store checks for an
existing record and publishes the intent under one exclusive lock. An ordinary
mutation needs an empty prior state and a nil error. Only a live owner
with cleanup authority may attempt bounded cleanup on an intent I/O
error. The attempt still fails. A duplicate never grants this exception.
[ADR 0036](adr/0036-attempt-decision-and-delivery.md) distinguishes this
case from recovery after process exit.

An identical intent already on disk belongs to an earlier admission.
A write can fail after publication. Retrying an idempotent `Save` cannot
establish permission.

A separate nonblocking lock covers the attempt from before the first event
through cleanup and report publication. Reconciliation and recovery acquire
the same lock. Inspection takes only the short checkpoint data lock. The
directory store keeps a stable sibling `<attempt-directory>.owner/.lock`.
Its presence alone says nothing about liveness. Never unlink it during use.

These guarantees require cooperating executors sharing one memory store or
one private filesystem root with working advisory locks. External mutations
and filesystem writes cannot commit together. After a crash, inspect the
target before drawing conclusions about an outstanding intent.

## Attempt execution state

The directory store keeps one private `execution.json` beside the owner
lock. New attempts use `pgdrill.execution/v3`. Versions 1 and 2 remain readable. Its identity, mode, phase,
last stage, failure flag and terminal status form a single snapshot. The
executor compares the previous snapshot under the checkpoint lock, writes
and syncs a temporary file, renames it and syncs the directory. A stale
writer or invalid transition fails before replacement. Only the current
snapshot is retained. Operation records and history supply the details.

| Phase | Durable meaning |
| --- | --- |
| `claimed` | Identity reserved before the first event, even with no operations |
| `stage_running` | Stage admitted, its callback might not have started |
| `stage_completed` | Stage returned and event delivery was attempted. Failure survives cleanup |
| `publishing` | No confirmed verdict. Do not select a staged file |
| `decided` | Immutable verdict and exact source committed before public delivery |
| `reported` | Final result accepted by the configured report sink, terminal event unconfirmed |
| `finished` | Engine sinks acknowledged delivery. The CLI history copy may still be missing |

Native execution validates the request and runs preflight, backup discovery,
selection, catalog validation, restore planning, preparation, restore and
PostgreSQL start. Managed execution validates the request, optionally runs
preflight, discovers the target and starts it. Both paths then run probes,
cleanup and policy evaluation in order. Only completion of policy evaluation
without a prior failure permits a passing verdict. After failure the only
remaining stage is cleanup when the engine owns a target. Early failures can
proceed directly to publication of a failed or aborted result.

If a cursor write fails, ordinary execution stops. An owned target still
gets a bounded cleanup attempt. The executor leaves the uncertain snapshot
alone and returns an error. A crash can leave a sink ahead of the snapshot.
A missing optional sink carries no delivery obligation. In particular,
`reported` alone cannot establish that an external report file exists.
The in-memory implementation loses all state on process exit.

## Terminal delivery proof

The executor writes the validated report to a private, immutable file at
`<journal>/<attempt-digest>.delivery/<report-sha256-hex>.json` using a
synced temporary file and an atomic hard link. The filesystem must support
hard links and directory sync. Keep this directory with the journal. History
retention does not prune it. Budget one bounded report per attempt and a
second candidate if cancellation arrives during staging.

The writer validates the current schema, encodes the candidate once and
strictly checks the encoded document before staging it. A candidate owns
its bytes and the digest and size derived from them. The final cancellation
check precedes the detached transition to `decided`. Only `Decide` may
make this transition. Under the journal writer lock the store verifies
attempt identity, mode, status, schema, size and digest against the selected
candidate and compares the stored bytes in full. It syncs the delivery directory and the
operation journal before replacing the cursor. A missing or invalid candidate
leaves the attempt at `publishing`, even if another valid candidate exists.
The store confirms the replacement by syncing the cursor's parent directory.

Only the committed snapshot selects a file. An uncertain commit stops delivery
until inspection. Later cancellation or sink failure cannot change the verdict.
A failed delivery returns an error even for a passing drill.
All later transitions preserve the decision fields.

- `report_digest` and `report_size_bytes` describe the exact bytes from
  `report.WriteJSON`. Version 2 used compact typed JSON and requires the
  original public report for repair.
- For failed and aborted results, `failure_journal_digest` binds SHA-256
  of compact typed JSON for the durable operation list in journal order.
  This permits delivery of a quarantined report that omits rejected facts.
  Passing reports require exact operation equality during repair.
- Event fields are absent without a configured event sink.
- `event_prefix_digest` starts with an empty string. For each accepted event
  before `run_finished`, hash the previous digest string followed by the
  marshaled event. Each digest string uses `sha256:` and lowercase hex.
  A retried event advances this chain only once.
- `terminal_sequence`, `terminal_time` (UTC RFC3339Nano) and
  `terminal_message` bind the remaining fields of the current
  `run_finished` event. An omitted message is empty. The execution identity
  and verdict supply the other values.

These checks assume trusted private storage. A digest detects disagreement
between records and does not authenticate a writer. Keep the whole root
private, including the terminal message. A v1 snapshot or a v2 snapshot
without delivery proof cannot authorize [publication repair](attempt-recovery.md#terminal-publication).
Do not run older binaries against newer attempts.

## Operation state machine

Before an ordinary mutation, the engine must durably save an `intent` record.
The callback is not invoked if the store cannot accept it. The terminal states
are:

- `succeeded`: completion was returned or independently proven
- `failed`: reconciliation proved the operation was not applied
- `unknown`: ownership or completion could not be proved safely

Only `intent -> terminal` and `unknown -> succeeded|failed` transitions are
accepted. A `failed` checkpoint is valid only with its reconciliation marker;
direct mutation errors remain `unknown` until target observation proves a
terminal result. Operation identity and `started_at` are immutable, timestamps cannot
move backwards, and a terminal state cannot regress. Exact duplicate writes are
idempotent. A published `succeeded` or `failed` outcome cannot otherwise be
rewritten, except to promote its reconciliation marker from false to true after
independent proof. The marker never regresses, while repeated `unknown` records
may retain newer bounded reconciliation diagnostics. Reusing an operation key
does not authorize command replay: an existing checkpoint requires explicit
attempt reconciliation.

Only the executor that entered native preparation or successfully started
a managed target may use the cleanup fallback. A duplicate checkpoint never
permits fallback. Target ownership checks still apply. Cleanup runs through a bounded detached
finalization context if its initial checkpoint write fails, because journal
availability must not prevent deletion of already owned resources. That attempt
cannot finish as passed, and the engine retries checkpoint persistence through
the detached context.

## Reconciliation

Targets return one bounded disposition after read-only observation:

- `completed`: target state proves the operation completed
- `not_applied`: target state proves the operation did not complete
- `unknown`: evidence is insufficient
- `conflict`: observed ownership belongs to another resource or attempt

The local target proves preparation with its exact private ownership marker
and proves restore steps with bounded, private, synced operation receipts under
`.pgdrill-operations`. A PostgreSQL-start receipt is accepted only when its
data and log paths remain inside the owned mode-`0700` work directory and a
matching `postmaster.pid` names the same data directory and a live process.
Missing or invalid receipts after a possibly started command remain `unknown`.

The CNPG target queries `Cluster` objects by the attempt ownership label. A
matching Ready instance proves managed startup; no match proves the create was
not applied; another name is a conflict. Reconciliation never calls `create`.
Cleanup observation uses the same selector.

`core.ReconcileAttempt` classifies orphaned `intent` and `unknown` records
without replaying mutation commands. `pgdrill attempt recover` exposes the
guarded local-target flow: it validates the immutable history/config identity,
produces a digest-bound plan, requires explicit stopped-executor confirmation,
reconciles source operations by observation, and runs a deterministic cleanup
operation with exact ownership and post-cleanup proof. The incomplete history
attempt remains immutable, and subsequent execution must use a new attempt ID.
See [attempt-recovery.md](attempt-recovery.md).

This local flow does not resume lifecycle event sequence numbers, acquire a
lease, fence a live executor, or make a drill policy decision. A future
controller must add lease and heartbeat semantics around the same engine
protocol rather than replaying commands.

## Local Persistence

CLI mutation checkpoints are stored below:

```text
<report.path>.checkpoints/<attempt-digest>/<operation-digest>.json
```

Directories are owner-only. Each file is bounded to 64 KiB, validated strictly,
written through a private temporary file, synced, atomically renamed, and
protected by an attempt-scoped advisory lock. Read-only `Load` and `List` do
not create missing attempt state. Store roots, attempt directories, lock files,
and checkpoint final paths reject symlinks or non-real objects before use.
Checkpoint messages are bounded protocol diagnostics and do not copy raw
command errors or command payloads.

The terminal report contains the final bounded operation records. Checkpoint
directories remain separate so an executor crash before report persistence
still leaves reconciliation state. Optional local history retains the lifecycle
record separately; incomplete attempts are protected by default retention.
