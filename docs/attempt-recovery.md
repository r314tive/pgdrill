# Interrupted Attempt Recovery

`pgdrill attempt recover` reconciles and cleans up one interrupted local drill
without replaying its provider mutation or inventing a terminal report. It is a
manual single-host recovery protocol for attempts that have durable lifecycle
events and operation checkpoints but no terminal report.

Planning can inspect a live attempt. Applying a plan requires exclusive
ownership and rechecks the digest after acquiring the lock. If the attempt
is busy, stop and verify the executor status. Never delete the lock file.
Keep the explicit stopped-executor check even after a crash because external
processes can outlive their parent. Do not mix executor versions on one
active journal root. Older binaries do not participate in this lock.

Inspect the [execution snapshot](operation-checkpoint-format.md#attempt-execution-state)
alongside history and the operation records. A reserved identity stays spent
even if the process died before the first event. With no operation intent
there is no target mutation to reconcile through this command. Use a fresh
attempt ID. A stage in progress gives no proof of an external effect.

Planning and applying target recovery both refuse a snapshot at `publishing`,
`decided`, `reported` or `finished`. Check the actual report and terminal history for
the same attempt before drawing conclusions. A lost acknowledgement can
leave either sink ahead. Do not replay the drill or fabricate a terminal
event. Recovery of earlier stages keeps the original execution snapshot,
with cleanup proof recorded separately in the recovery checkpoint and
result. Legacy attempts without a snapshot still use the existing history
and operation checks. Retain the whole journal root including owner
directories. Removing a snapshot can destroy the only early admission record.

## Terminal publication

Use `attempt reconcile` to check the delivery of a result already decided by
the executor. This command works on the original journal, report and history
files. It never runs provider commands, SQL or cleanup. It requires the exact
run and attempt IDs, even when a report path is reused by later attempts.

```sh
pgdrill attempt reconcile \
  -run-id nightly-main -attempt-id nightly-main-1 \
  -report /var/lib/pgdrill/main.json \
  -history-store /var/lib/pgdrill/history -format json
```

The default journal path is the report path with `.checkpoints` appended.
Use `-checkpoint-dir` to select the original journal explicitly. For a v3
attempt without history, replace `-history-store` and its argument with
`-spec-digest` and the original SHA-256 spec identifier. An acknowledged
event prefix always requires the original history.

Keep the report, history, checkpoints, artifacts and disposable work directory
at disjoint paths. Use private directories whose parents are under operator
control. Avoid parent traversal after a named component such as
`link/../result.json`. A hard link into the staged report or history cannot
serve as a separate public copy.

Inspect the plan, then repeat with `-confirm` and its digest. Apply checks
paths, decision and actions under attempt ownership. Inspect again after
an interruption. Stale plans are rejected.

Inspection compares existing immutable history identities, spec, terminal
event, report and summary against the bytes that the writer would persist. Even a
formatting-only difference conflicts with redelivery. Resolve that conflict
before attempting to restore the public copy. If the report exists but its
derived summary is missing, `repair_history_summary` is part of the plan and
its digest. Saving a missing report already includes creating its summary.

Inspection shows what is visible. Only a successful apply confirms durable
delivery. The executor checks the selected report and syncs its directory
and the operation journal before committing its decision. Apply confirms the
operation journal and cursor directories under the attempt lock before making
external changes. Even with no proposed changes, apply rechecks
durability of matching projections. If a sync fails, preserve the complete
journal, fix the storage failure, inspect again and retry the confirmed plan.
A failure before a decision can leave the attempt at `publishing`. In that
case there is no authorized verdict to deliver.

| Observation | Action |
| --- | --- |
| `publishing`, missing proof, damaged source or conflicting records | Preserve evidence and stop |
| v3 decision and absent public file | Restore a separate copy without replacing an existing file |
| Another attempt owns the path | Preserve it and repair eligible history from the committed source |
| Exact prefix lacks the pending terminal event | Append its original sequence, time and payload |
| Exact terminal event present, history copy absent | Save the validated report |
| Exact history report present, summary absent | Rebuild the summary from the same events and report |
| Delivery confirmed | Finish the journal |

If `superseded_by_digest` is present and the phase is still `decided`,
public delivery remains unconfirmed even with no proposed actions. Select a
free `-report` path and pass the original `-checkpoint-dir` to finish.
Version 2 still requires the original report and a journaled terminal proof.
Delivery repair is operator driven. No background worker retries it.

## Target recovery

The target must bind to the confirmed attempt, working directory and
removal policy. Recovery checks the operation set and live ownership before
destruction. A mismatch blocks cleanup. An unknown provider outcome alone
does not invalidate independent ownership proof. Readiness requires both
the working directory and its quarantine to be absent. A retry confirms any
visible cleanup checkpoint before acting and syncs the parent of the missing
directory before acknowledging absence.

When the journal contains a PostgreSQL start, including a completed start,
the local target requires the matching launch receipt for `work_dir/data`
before removing a remaining directory or quarantine. A missing receipt,
a remaining `postmaster.pid` or uncertain process identity blocks automatic
removal. Preserve the journal and the directory for investigation. Never
manufacture a receipt or remove a PID file to satisfy the check.

Current schemas are:

```text
pgdrill.attempt-recovery-plan/v1
pgdrill.attempt-recovery-result/v1
```

The command currently supports `target.type: local`. CloudNativePG recovery
remains target-owned inside a running attempt; abandoned managed attempts need
a future lease-aware controller protocol.

## Preconditions

Before planning, retain the original:

- configuration file
- logical run ID and attempt ID
- explicit history store
- checkpoint store, normally `<report.path>.checkpoints`
- configured terminal report path
- local restore work directory and its ownership marker

Before applying, stop the original executor and every process belonging to
the attempt. On Unix the local postmaster starts in its own process group.
A child that creates a new session can escape both group checks. Use an
isolated container or supervised cgroup for the whole attempt and verify
that no processes remain before passing `-confirm-executor-stopped`.
Killing the pgdrill parent alone leaves this unproven.

The flag records an operator assertion. Keep external supervision even
when the following local checks succeed.

### Local workspace ownership

A native execution and a confirmed recovery both need exclusive access
to the workspace. The journal separately locks the attempt identity.
Changing the run ID, attempt ID or journal location cannot bypass the
workspace lock. Planning remains read-only. A busy target fails immediately
before reconciliation or cleanup. Stop the remaining processes and inspect
the plan again before retrying.

For a workspace named `restore`, keep its sibling `restore.pgdrill.lock`
in place permanently. Removing or replacing a locked file can create two
independent owners. The file may exist without a live owner. If parents
are missing, execution locks each missing component before creating it.
Recovery locks the first missing component while checking absence and
leaves those directories absent.

Use disjoint workspaces on one local filesystem with working advisory
locks. Control the parent directories and reserve the lock names across
all jobs. Do not mount the same workspace under different parents, nest
one workspace inside another, or change the directory tree externally
during execution or recovery.

On Unix, commands and the postmaster inherit an open descriptor. Killing
the executor leaves the workspace locked while any holder retains that
descriptor. This does not terminate children. Programs can close inherited
descriptors, older binaries do not participate, and Windows only locks
the executor and recovery processes. An available lock alone cannot prove
that all descendants exited. The external stop check remains required.

## Plan And Apply

Planning is read-only:

```sh
pgdrill attempt recover \
  -f /etc/pgdrill/main.yaml \
  -run-id nightly-main \
  -attempt-id nightly-main-1 \
  -history-store /var/lib/pgdrill/history
```

Use `-format json` for the complete machine-readable plan. Review the absolute
history, checkpoint, report, and target paths; attempt and spec identity;
checkpoint counts; cleanup operation; and plan digest.

Apply only the exact reviewed digest:

```sh
pgdrill attempt recover \
  -f /etc/pgdrill/main.yaml \
  -run-id nightly-main \
  -attempt-id nightly-main-1 \
  -history-store /var/lib/pgdrill/history \
  -confirm sha256:<plan-digest> \
  -confirm-executor-stopped
```

Use `-checkpoint-dir` only when the interrupted run used a checkpoint location
other than the one derived from `report.path`. `-history-store` is always
explicit; the command does not use history environment/default-path fallback
for destructive recovery.

The CLI refuses recovery when:

- the addressed history attempt is missing
- the current config digest differs from the recorded immutable spec digest
- the attempt has no lifecycle events or already has a terminal report
- the configured report path contains a valid terminal report for the same
  run, attempt, and spec, or contains an unreadable/invalid report
- the target is not local
- durable operation checkpoints are absent, malformed, foreign, or conflicting
- history, checkpoint, or target paths are not absolute canonical paths
- the apply digest is missing, malformed, or stale
- stopped-executor confirmation is absent

An active recovered PostgreSQL process is signalled only through an
identity-bound operating-system handle. This is implemented with Linux
`pidfd` and a creation-time-validated Windows process handle. On macOS and
other platforms without an equivalent primitive, apply leaves the attempt
unresolved and preserves its work directory; it never falls back to signalling
the retained numeric PID.

## Digest Scope

The plan digest binds:

- schema and digest domain
- immutable run, attempt, and spec identity
- absolute history and checkpoint stores
- absolute configured report path
- local target and recovery target
- cleanup policy
- every source operation identity
- the deterministic recovery-cleanup operation

Checkpoint state, timestamps, diagnostics, and the recovery-cleanup checkpoint
itself are deliberately excluded. Reconciliation may move `intent` to
`unknown`, or cleanup may persist its own intent, without changing the
reviewed scope. Adding, removing, or changing a source operation changes the
digest and rejects stale confirmation.

## Recovery Semantics

Apply performs these steps:

1. Rebuild and verify the exact plan under the current checkpoint snapshot.
2. Bind a fresh in-process target object to the original immutable attempt.
3. Reconcile unfinished source operations by observation only, then verify
   that the exact planned operation set is still present. Provider commands
   are never replayed.
4. Persist a deterministic cleanup intent.
5. Reconcile the cleanup state and require the exact attempt ownership marker.
6. Destroy only the proven-owned target when cleanup is still required.
7. Reconcile again and persist successful cleanup only after absence is proven.

Unknown provider mutation stays `unknown`. That is expected after a process is
killed between durable intent and a provider receipt. Recovery can therefore
return:

```text
source_reconciliation_complete: false
target_ready_for_retry: true
```

This means provider completion was not reconstructed, but exact owned cleanup
was proven and a new attempt can start safely. It does not retroactively turn
the interrupted attempt into a pass or a fail.

Ownership conflicts, missing or forged markers, symlink targets, invalid target
protocol output, checkpoint write failures, and unproven post-cleanup state
fail closed. Technical reconciliation errors are returned as command failures
even when the result can report that cleanup itself succeeded.

## History And Retry

Recovery never rewrites events, publishes a terminal report, or deletes the
incomplete history attempt. The interrupted attempt remains immutable evidence
of process loss and is protected from default history retention.

After `target_ready_for_retry: true`, run the same immutable spec with a new
attempt ID:

```sh
pgdrill run \
  -f /etc/pgdrill/main.yaml \
  -run-id nightly-main \
  -attempt-id nightly-main-2 \
  -history-dir /var/lib/pgdrill/history
```

Never reuse the interrupted attempt ID. Existing operation keys are a
reconciliation boundary, not permission to replay mutations.

When `target.remove_work_dir` is false, recovery may prove a retained stopped
target but reports `target_ready_for_retry: false`; the configured path is not
empty and must not be reused.

## Verification Boundary

The disposable WAL-G integration gate starts a real drill in its own Unix
process group, blocks at `backup-fetch` after durable restore intent, sends
`SIGKILL` to the group, and requires:

- incomplete history with no terminal report
- retained owned target and unresolved restore operation
- rejection of confirmed cleanup while the blocked provider holds the lock
- digest-confirmed recovery and proven owned cleanup after the provider exits
- immutable preservation of the interrupted attempt
- a fully passed clean retry under a new attempt ID

This proves the local protocol against one controlled provider boundary. It is
not a distributed fencing mechanism or a compatibility claim for every
provider, repository, platform, or process supervisor.
