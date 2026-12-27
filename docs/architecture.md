# How pgdrill decides a restore passed

A client can connect to PostgreSQL after an operator pauses WAL replay too
early. A recovery test must answer two more questions. Did PostgreSQL stop
at the requested point? Does the application see the expected data?

Follow one local WAL-G drill. The base backup has 100 rows. The source
commits row 101, records a timestamp, then commits row 102. A correct
restore to that timestamp exposes 101 and excludes 102. The [demo](../demo/README.md)
also runs a probe that deliberately asks for 102. Both servers accept
connections. Only the first drill passes.

## Read the code

| Start here | Question to follow through the call |
| --- | --- |
| [Engine.Run](../internal/core/engine.go) | Which checks can reject the selected backup before the target is touched? |
| [Provider and target interfaces](../internal/core/interfaces.go) | Who supplies a plan, who executes a step and who observes the result? |
| [claimFreshAttempt](../internal/core/journal.go) and [operationExecutor.Execute](../internal/core/operations.go) | What prevents a second executor from repeating a mutation? |
| [runLifecycle.finish](../internal/core/lifecycle.go) and [Execution.ValidateAfter](../internal/model/execution.go) | At which write does cancellation lose the ability to change the verdict? |
| [publication.Reconcile](../internal/application/publication/service.go) | What may be repaired after the process exits? |
| [TestExecutionProcessExit](../internal/core/crash_test.go) | Which files and events should survive each interruption? |

Run this from a source checkout with the Go toolchain in [`.go-version`](../.go-version).
The test uses synthetic adapters, subprocesses and real local directories.
It needs neither a running PostgreSQL instance nor Docker.

```sh
go test -count=1 -v -run '^TestExecutionProcessExit$' ./internal/core
```

Look at the `staged` and `before-report` subtests. In both, a private report
exists and the public file is missing. **Only the second can be delivered.**
Between those two exits, the engine committed the digest and verdict in the
attempt journal. [ADR 0036](adr/0036-attempt-decision-and-delivery.md)
explains why this write is decisive.

## From configuration to SQL

```text
pgdrill run
  cmd/pgdrill → application/nativedrill → core.Engine.Run
      │                                      │
      │                               select and validate backup
      │                               plan and execute restore
      │                               start PostgreSQL in isolation
      │                               verify recovery, run probes
      │                               clean up, evaluate policy
      │                                      │
      │                               commit verdict, deliver report
      │                                      │
      └── persistHistory (if configured) ←───┘
```

1. **Bind the request.** The CLI loads configuration. The application assembles
   the source, target, preflight, probes and stores and freezes the
   [drill spec](drill-spec-format.md). A run can have several attempts.
   A retry keeps the spec digest and takes a fresh attempt ID. Configuration
   errors before the engine runs can leave a previous public report in place.
2. **Claim the attempt.** A standalone native drill creates a journal next to
   the configured report at `<report.path>.checkpoints`. The engine acquires
   exclusive ownership before emitting events. `-history-dir` adds a separate
   event stream and report store. Omitting history leaves the journal active.
3. **Choose the backup.** Preflight checks the target and required tools.
   The source supplies a catalog, the engine selects an eligible member and
   the validator checks the selection. For timestamp PITR the base backup
   must have finished strictly before the target. An eligible timestamp
   alone says nothing about missing WAL.
4. **Restore.** A planner describes the steps. The target owns the work
   directory, writes files and invokes commands. Each ordinary mutation must
   win `TryBegin` before the engine invokes it. The engine compares WAL-G's
   observed fetch with the selected backup and planned data directory before
   starting PostgreSQL. [ADR 0037](adr/0037-recovery-evidence.md) follows the
   evidence through a mismatch and a reused command buffer.
5. **Observe.** Local timestamp PITR ties startup messages to the launch,
   checks the recovery settings and replay state, then runs the configured
   probes. The SQL assertion checks paused replay in the same statement.
   The [pause controls](../internal/evidence/pitr/stop_test.go) exercise a
   manual pause, different startup processes and a reversed message order.
6. **Measure and finalize.** Successful probes stop the RTO measurement.
   Cleanup and [policy evaluation](recovery-policy.md) still affect the final
   outcome. A required unknown verdict blocks success. The engine validates
   the result before committing it and delivering copies.

The sequence above describes the successful native path. Failure can skip
later stages. A target that acquired resources may still need cleanup.

## What survives a crash

| Store | What it tells you | What it cannot establish alone |
| --- | --- | --- |
| [Operation checkpoints](operation-checkpoint-format.md) | Intent and the last recorded outcome for a single mutation | Whether an interrupted command changed external state |
| Execution cursor and private report | Once confirmed, one decision and its exact report bytes for this attempt | Whether every reader received a copy |
| Public JSON file | A readable [report](report-format.md) with its own attempt identity | Whether it belongs to the most recent invocation |
| [History](history-format.md) | Ordered [events](run-event-format.md) and, when saved, the terminal report | Authority to invent a verdict for an unfinished attempt |

Use [attempt recovery](attempt-recovery.md) to choose between observing and
cleaning up an abandoned local target, delivering an existing decision, or
stopping for inspection. Neither repair path reruns the original restore.
Files, advisory locks and directory syncs assume one cooperating host and
a filesystem that implements the required semantics. The test above kills
a process. It cannot certify power-loss behavior of a storage device.

## Where the boundaries change

- **Managed recovery.** `internal/application/cnpgverify` supplies a
  `ManagedDrillResolver` and a `ManagedRestoreTarget`. The operator performs
  the physical restore. The target handles an ambiguous or failed `Start`.
  After a successful start the engine owns the call to `Destroy`.
  `ManagedEngine` shares probe, lifecycle and publication rules with native
  execution. Local abandoned-attempt cleanup does not extend to CNPG.
- **Assigned work.** [Controller and executor internals](controller-internals.md)
  describe claims, leases and heartbeat delivery. Standalone execution uses
  none of those services. A local attempt lock cannot fence a remote worker.
- **New adapters.** See the [adapter guide](adapters.md), [restore targets](restore-targets.md)
  and [probe contracts](probes.md). A conformance test checks protocol behavior.
  Real combinations of tools and platforms have separate
  [compatibility evidence](compatibility.md).

## Identity and selection

Every native or managed engine attempt receives an immutable internal
`pgdrill.drill-spec/v1` snapshot. It records execution mode, safe
source/target/profile references and revisions, canonical backup-selection
intent, target and recovery semantics, and the ordered resolved probe profile.
`internal/runspec` owns normalized canonical JSON and a `sha256:` digest without
exposing mutable backing maps or slices. Run and attempt IDs are intentionally
outside the digest. Retries of one logical run preserve the spec digest while
using distinct attempt IDs. The format remains internal until an out-of-process
consumer justifies a public type under `api/`.

`internal/application/runinput` derives inline component revisions from the
normalized CLI configuration. Sensitive environment values and explicitly
redacted literals are replaced before hashing, so credential rotation does not
leak into or perturb run identity. Non-secret repository, target and
probe semantics do. Reports contain only refs, revisions, and the canonical spec, not
the fingerprint input or resolved secret values.

Recovery targets are normalized and validated before repository access. A
timestamp target is an RFC3339 value with an explicit timezone. LSN, XID,
timeline, value, and inclusive semantics are checked in the canonical
model before planning. For timestamp PITR,
the `latest_available` selection strategy considers only available backups with a known
`finished_at` strictly before the requested stop time. This enforces
PostgreSQL's base-backup stop-point boundary without pretending that catalog
metadata alone proves WAL continuity. `backup_id` selection uses a canonical
catalog ID and enforces the same availability and timestamp boundary. Arbitrary
selector implementations are not part of `DrillRequest`, so selection intent
has a deterministic encoding. Within `latest_available`, candidates sort by
descending effective timestamp (`finished_at`, then `started_at`, then
`last_modified_at`). Equal effective timestamps, including two missing
timestamps, use ascending canonical provider-scoped backup ID as the final
tie-break, so provider enumeration order cannot change selection.

## Extending the engine

`BackupSource`, `BackupCatalogValidator` and `RestorePlanner` can be separate
objects. Current adapters implement the composite `BackupProvider`.
The engine binds discovery, validation and planning to the same provider
and selected catalog object. Normalized identifiers preserve the provider
scope.

```text
wal-g:<backup-name>
barman:<server>/<backup-id>
pgbackrest:<stanza>/<backup-label>
pg_probackup:<instance>/<backup-id>
```

A restore plan needs a runtime data directory and at least one command or
file step. A check such as `pg_verifybackup` runs on restored files before
startup. A probe runs against a running server. Every configured probe
must return checks, and a full drill must have at least one probe.

Keep raw output inside the adapter. `internal/command` captures bounded
stdout and stderr for parsing and rejects raw overflow. The report retains
redacted previews, byte counts and truncation flags. Preserve evidence IDs
through [report validation](report-format.md). Put large classified payloads
in the [artifact store](artifact-format.md). Its garbage collector checks
history references independently of history retention.

The [assurance boundary](assurance-boundary.md) describes what consumers can
infer. The [original engine decision](adr/0001-engine-v0.2-and-control-plane-boundary.md)
records an earlier implementation stage. Use the source links above for
the current Go interfaces.
