# ADR 0037 — Bind recovery evidence to one backup and one PostgreSQL launch

Implemented for native drills. The worked example uses WAL-G and local
timestamp PITR. Other providers have their own proof requirements.

## Decision

Keep orchestration in [the engine](../../internal/core/engine.go), command
construction in the adapter and tool-specific proof rules in
`internal/evidence`. Validate facts before they authorize the next operation.
Recheck the facts retained by a passing report. A reader can verify the
backup identity in the saved fetch arguments. Only the live engine has the
original plan to compare against the fetch destination.

## A counterexample at each boundary

The [demo configuration](../../test/integration/walg/pgdrill-pitr.yaml.tmpl)
enables `provider.wal_verify` with scope `selected_backup`. Verification is
off by default. Leaving it disabled or selecting `current_cluster` cannot
supply the evidence required for a full native WAL-G drill.

| Observation | Ambiguity | Required evidence |
| --- | --- | --- |
| WAL-G exits successfully | The selected backup may differ from the subject of verification, or a native check may have failed. | Match the backup name, complete `wal-verify` JSON, statuses and linked checks before target preparation. |
| The plan names the selected backup | An executor may have fetched another backup into the same directory. | Compare the actual `backup-fetch` arguments with the selected subject and data directory before PostgreSQL starts. |
| PostgreSQL accepts connections and replay is paused | A manual pause can stop replay early. | For local timestamp PITR, bind the stop record, final pause and SQL observation to the same launch. |
| A SQL client exits with code zero | The query could have returned false, null or multiple rows. | For a local timestamp boolean assertion require one true boolean result. Bind the assertion to the launch and check paused replay in the same statement. |
| A reader sees equal UTC timestamps | The wall clock may have moved backwards. | Compare the configured RTO with monotonic elapsed time captured at proof completion. |

### Why copy adapter responses immediately?

A target returns arguments naming the wrong backup. During reconciliation
it reuses the same slice and writes the expected name into it. If the engine
kept that slice, an incorrect fetch would appear valid.

[The regression test](../../internal/core/snapshot_test.go) returns the wrong
arguments and then overwrites them. [The executor](../../internal/core/operations.go)
copies the result before handing control to another callback, including a
checkpoint save. The attempted restore fails, cleanup runs and PostgreSQL
never starts. An adapter must keep its response stable during the copy.
Copying cannot authenticate a dishonest adapter.

### Why use both the startup log and SQL?

Consider two committed transactions with a requested timestamp between
them. The first inserts row 101 and the second inserts row 102.

```text
base backup ends    commit 101    requested stop    commit 102
       |                 |               |               |
       +-----------------+---------------+---------------+--- WAL
```

For an inclusive target the first excluded commit or abort must be later
than the requested time. For an exclusive target equality is allowed.
The [startup tests](../../internal/evidence/pitr/stop_test.go) reject
out-of-order lines and a stop and pause from different startup processes.
The recovery observation then checks the applied settings and actual paused
state before user probes run.

The [demo](../../demo/README.md) checks the visible data on both sides
of the boundary. Its negative control asks for row 102 and must fail even
though the server accepts connections. A visible row alone cannot establish
the reason for the stop. Likewise a valid stop cannot establish application
correctness without an application assertion.

The [historical alpha.32 example](../../examples/pitr-report.json) predates
the launch markers. A reader can accept an older v3 report while reporting
[missing stop evidence](../report-format.md#local-timestamp-evidence). It
cannot add that guarantee retroactively. Keep the original trusted artifacts.

The stop-message check is specific to local timestamp recovery. For LSN,
XID and named restore points, matching settings and paused replay alone
cannot identify the cause of the pause. See [recovery target semantics](../recovery-policy.md#recovery-target).

### Why record a duration as well as UTC?

In `TestRTOUsesElapsedTimeWhenWallClockRegresses` the start and proof
timestamps compare equal after a clock correction. At least five milliseconds
elapsed against a one millisecond limit. Subtracting the timestamps would
give a false pass. The process samples monotonic time through the successful
probe boundary. Cleanup and publication happen afterwards.

A completed proof with configured RTO uses
`pgdrill.recovery-policy-evaluation/v2` inside report v4. Readers also
accept this elapsed-time measurement inside report v3. Without proof a
configured RTO is unknown. A reader can verify the calculation from the saved
interval but cannot recreate the sample from UTC. Upgrade readers first.
The [report format](../report-format.md) also explains why older, truncated
WAL-G previews can fail validation.

## Reproduce the counterexamples

From a source checkout, run the focused Go tests. No database is required.

```sh
go test -count=1 -run '^Test(EngineRejectsConflictingWALVerifyBeforeMutation|EngineRejectsFetchMismatchBeforeStartingPostgres|ReconcileCannotRewriteReturnedCommand|RTOUsesElapsedTimeWhenWallClockRegresses)$' ./internal/core
go test -count=1 -run '^TestTimestampStop$' ./internal/evidence/pitr
go test -count=1 -run '^TestTimestampAssertionRequiresPausedReplayInSameStatement$' ./internal/probes/sql
go test -count=1 -run '^TestNativeProbeCannotPrecedeRecoveryObservation$' ./internal/report
```

Use [the checkout demo](../../README.md#run-the-demo) for a real PostgreSQL
restore. A passing drill covers the selected backup, target, toolchain and
configured probes. It cannot certify all future restores or an incident RTO.
