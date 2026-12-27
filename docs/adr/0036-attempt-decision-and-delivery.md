# ADR 0036 — Commit one verdict before delivering the report

Implemented for the directory journal and `pgdrill.execution/v3`.

## Failure that drove the decision

Consider a process that has prepared a passing report and then receives
cancellation. If the private JSON alone authorized delivery, recovery could
publish a pass that the engine had already discarded. Conversely, after a
commit the public write may succeed and its acknowledgement may be lost.
Treating that error as a new drill failure would yield two verdicts for
one restore.

The journal therefore records a **single decision**. Publication can be
retried independently. The operator can observe a delivery error alongside
a passing recovery result.

## Three different kinds of authority

| Authority | How the caller obtains it | Scope |
| --- | --- | --- |
| Own the attempt | `AcquireAttempt`, inspect existing checkpoints, reserve a fresh cursor for execution | Serialize live execution, delivery repair and abandoned-target recovery on one journal root |
| Invoke an ordinary mutation | `TryBegin` returns no prior state and no error for the operation key | Invoke that callback once under the current owner |
| Deliver a verdict | Confirm a committed cursor and its matching private report | Reproduce the selected report and any pending terminal event |

A fresh attempt is reserved before its first event. `BeginOperation` binds
target parameters and may not perform the effect. Two callers could both
successfully save identical intent bytes. For that reason a successful
idempotent `Save` cannot authorize a callback. See
[admission](../../internal/core/journal.go) and [invocation](../../internal/core/operations.go).

The tool and the journal cannot commit together. A lost process may have
stopped before calling the tool, halfway through it or after it succeeded.
An unresolved intent never authorizes replay. Inspect external state under
the [recovery protocol](../attempt-recovery.md). A fresh drill gets a new
attempt ID.

## Decision and delivery order

The [transition validator](../../internal/model/execution.go) checks the
edge from the previous cursor as well as the next state. For a native drill
with a public sink and local history, the engine follows this sequence.

```text
claimed → (stage_running → stage_completed)* → publishing
                                                │
                                      stage candidate bytes
                                      sample cancellation
                                                │
                                             decided
                                                │
                                      write public report
                                                │
                                             reported
                                                │
                                      append run_finished
                                                │
                                             finished
                                                │
                                      CLI saves history copy
```

The diagram shows the usual path. A failure can skip ordinary stages. A
failure flag survives cleanup. Missing optional sinks incur no delivery
obligation. The terminal event is a history record, never a cursor phase.

[Finalization](../../internal/core/lifecycle.go) validates the candidate and
stages it by digest. Cancellation observed at the last sample can still
replace a passing candidate with an aborted one. The detached compare-and-swap
to `decided` selects the exact digest, size and verdict. With events enabled
it binds the prefix and terminal payload. A non-passing decision also binds
the recorded operation set. A lost acknowledgement stops the writer until
the durable state is inspected. No later transition can select another file.

The report candidate (`report.Candidate`) owns a single canonical
encoding. Both journal implementations check the selected bytes under
the same lock as the cursor change. The local file sink and CLI history
writer reuse that encoding. A structured callback gets a separate view.
On restart the process has no trusted in-memory candidate. It must check
the stored bytes against the decision, strictly decode the report and
reproduce its canonical encoding under the recorded schema.

## What a restart can infer

These are actual cut points in [TestExecutionProcessExit](../../internal/core/crash_test.go).
Each child exits without running deferred functions. The parent reopens
the same stores. The fixture has a public sink and an event stream, with
no competing writer.

| Last point reached | Cursor seen by parent | Expected action |
| --- | --- | --- |
| Private file staged | `publishing` | Preserve it. Neither publication repair nor abandoned-target recovery is authorized. |
| Decision written, public file absent | `decided` | Restore the selected report, append the terminal event and save history. |
| Public write returned, cursor unchanged | `decided` | Verify the existing file. Continue delivery without replacing it. |
| Public delivery acknowledged | `reported` | Append the missing terminal event and save history. |
| Terminal event already appended | `reported` | Verify the exact event. Save history without appending a duplicate. |
| Engine completed before the CLI saved history | `finished` | Restore the missing history report. |

After repair, the test compares the public bytes and the canonical history
report with the original digest and size. It also checks the terminal event
and every decision field, repeats reconciliation and refuses another engine
run under the original identity.

## Why observation is insufficient

A rename or link can make a file visible before its directory sync succeeds.
[Reconcile](../../internal/application/publication/service.go) inspects a
proposed plan, takes ownership for a confirmed apply, reconstructs the plan
and rejects a stale digest. It confirms the operation and decision directories
before changing external state. Existing copies need confirmation even when
the plan shows no new writes. A persistent sync error must keep returning
an error. A read-only inspection has no such durability guarantee.

If another attempt owns the public path, preserve it. Recovery may complete
eligible history independently. An unacknowledged public delivery still at
`decided` needs a free destination and the original journal. Conflicting
bytes for the same attempt, an invalid prefix or an unavailable decision
require investigation. Choosing the newest file by mtime would lose these
distinctions. No background worker retries the plan.

## Cleanup is a separate decision

A live executor that invoked native preparation, or received a successful
managed start, can attempt bounded cleanup on an intent I/O failure. It
retains the error and cannot pass. A duplicate operation grants no such
authority. The target still checks its own ownership. A managed target is
responsible for its own ambiguous or failed start.

A replacement process has no live-owner exception. Require the exact plan,
an externally stopped executor and confirmation of cleanup intent before
removal. After a possible PostgreSQL launch, a remaining directory with a
missing or mismatched receipt must survive. Killing the parent PID alone
cannot exclude a child in a new session. See the [operator prerequisites](../attempt-recovery.md#preconditions).

## Reproduce the counterexamples

Run from the checkout. The tests inject errors or use synthetic adapters and
local files. They do not simulate a power failure.

```sh
go test -count=1 -v -run '^TestExecutionProcessExit$' ./internal/core
go test -count=1 -run '^Test(TryBeginAcrossProcesses|DecisionRequiresDirectoryBarriers|DecisionRequiresSelectedCandidate)$' ./internal/checkpoint
go test -count=1 -run '^Test(DecisionStagingBoundary|DecisionCancellationDuringPublicWrite|PublicationRepairsHistoryAfterPathReuse|CleanupAdmissionFailureRequiresOwnership|RecoveryConfirmsVisibleCleanupBeforeRetry)$' ./internal/core
go test -count=1 -run '^TestSaveReportConfirmsTerminalDirectory$' ./internal/history
go test -count=1 -run '^TestRecoveryRequiresBoundPostgresReceipt$' ./internal/targets/local
```

The [staging tests](../../internal/core/decision_test.go) cover cancellation
and a missing acknowledgement separately. The [checkpoint format](../operation-checkpoint-format.md)
describes the on-disk files and reader compatibility.
