# Report Format

`pgdrill` writes one JSON object per drill. The object is the durable boundary
between the execution engine and CLI, metrics, future TUI, or future web
consumers.

## Schema Version

New drills write the following schema.

```text
pgdrill.report/v6
```

Every new report includes `schema_version`. The reader applies the contract
of the recorded generation and rejects unknown versions.

| Report schema | What the reader verifies |
| --- | --- |
| `pgdrill.report/v6` | [Backend-specific WAL-G routing](adapters.md) in discovery, validation, restore and the archive digest, plus all v5 checks. |
| `pgdrill.report/v5` | Exact microsecond PITR targets and RPO independent of backup timestamps, plus all v4 checks. |
| `pgdrill.report/v4` | Historical RPO rules and the link between the selected WAL-G backup and the restored local PostgreSQL instance for a native pass. |
| `pgdrill.report/v3` | The previous producer checks, including the assurance ledger, build identity and recovery policy. A historical pass carries no v4 backup identity guarantee. |
| `pgdrill.report/v2` | Recovery proof, required probes, completed operations, policy recomputation in whole milliseconds, nested schemas, timestamps and failure details. This format predates the assurance ledger. |
| `pgdrill.report/v1`, `pgdrill.report/v1alpha1` | The original structural checks. Readers treat an absent version as `v1alpha1`. |

History import preserves the recorded schema. A committed v3, v4 or v5 decision can
still be [delivered](attempt-recovery.md#terminal-publication) using its
original report bytes and digest. Run a new drill to obtain v6 evidence.

The public JSON reader may ignore unknown optional fields within `v6`.
Removing fields, changing their type or meaning, or adding a required proof
requires a new schema version.

### Optional archive content evidence

For a pinned native WAL-G FILE drill, v6 binds the expected archive-tree/v1
digest in `spec.source.archive_content_digest`. The separate `archive_digest`
continues to identify the route. A recovery claim requires the content digest
in both discovery and PostgreSQL launch attributes, together with the same
FILE profile on retained archive commands. A failed attempt can carry the
expected value without proving it. Use [report archive](archive-content.md)
to compare a pass with an independently retained reference. Upgrade readers
before enabling this field because it changes the canonical spec digest.

### Local timestamp evidence

New local timestamp runs add `pitr_stop_format=local-timestamp/v1` and
`pitr_start_key` to the launch and recovery observation evidence. The
observation retains only the matched pair of startup messages in
`pitr_stop_events`. The reader verifies their order, common startup PID,
transaction time and link to a successful start operation in this attempt.
Typed SQL assertions must refer to the same start. The WAL-G selected-backup
command retains its own scope and provider ID for comparison with the check.

The reader still recognizes v3 reports without timestamp extensions. The CLI identifies
missing stop evidence and legacy boolean assertions without rewriting the
original verdict. Earlier readers that accept the nested schemas may ignore
the new guarantees. Removing all optional markers can make a report
indistinguishable from an old one. Preserve the original trusted artifacts.

### Structural validation

Schema recognition is not the only read gate. Current reports are validated for
canonical enum values, required identity and timestamps, timestamp ordering,
provider-scoped backup identity, valid WAL LSN/timeline values, terminal status
coherence, unique evidence/artifact IDs, and resolvable check, failure, and
artifact evidence links.
Readers reject a JSON document larger than 64 MiB before decoding it, and
producers refuse to write a document that their own readers cannot accept.
When a canonical drill spec is present, readers also recompute its digest and
reject non-canonical values or disagreement with report cluster, provider,
target, recovery target, or exact backup selection.
Unknown JSON fields remain forward-compatible, but a recognized schema with
contradictory contents is rejected rather than trusted.

## Canonical Object

The top-level object is `model.DrillResult` and contains:

- schema version, executing pgdrill build identity, logical drill ID, attempt
  ID, and configured cluster name when present
- the secret-free immutable drill spec and its canonical `sha256:` digest
- provider and selected backup, when provider discovery selected the input
- restore target and recovery target
- start and finish timestamps
- final drill status
- structured failure stage, message, and related evidence IDs for failed or
  aborted drills
- normalized checks and evidence records
- bounded immutable artifact references linked from evidence
- bounded terminal mutation operation records with deterministic keys,
  checkpoint state, and reconciliation status
- a versioned recovery-policy evaluation with typed limits, observations,
  evidence bases, and fail-closed verdicts

Target-only drills may have an empty `provider` and `backup.provider`. Consumers
must not infer a provider from the restore target or a CNPG `Backup` reference.

Current producers always write `attempt_id`, `spec_digest`, and `spec`. Readers
continue to accept reports created before these additive fields existed. If any
spec identity field is present, the complete identity must be coherent. The
spec digest excludes logical run and attempt IDs, so another attempt of the same
run retains the same digest. See [drill-spec-format.md](drill-spec-format.md).

The optional `operations` array contains additive
`pgdrill.operation-checkpoint/v1` records. Each operation key is a
canonical SHA-256 digest over the logical run, attempt, spec digest, lifecycle
stage, operation kind, name, and ordinal. New producers reject duplicate keys,
cross-attempt identities, non-terminal operation states, and a `passed` report
containing any operation that did not succeed. Older reports without operation
records remain readable. See
[operation-checkpoint-format.md](operation-checkpoint-format.md).

The optional `artifacts` array contains additive
`pgdrill.artifact-reference/v1` records. IDs are exact content digests;
payloads remain outside the report. Evidence links them through
`artifact_ids`, and every artifact must have provenance. See
[artifact-format.md](artifact-format.md).

**Upgrade report and history readers before writers.** A v5 report with
a configured RTO and completed proof carries the nested schema
`pgdrill.recovery-policy-evaluation/v2` and `recovery_elapsed_nanos`.
The reader also accepts this combination in v3 and v4 reports. Historical
readers preserve calendar-based RTO when the elapsed timer is absent.
A v5 writer or reader rejects that fallback for a completed proof with a
configured RTO. Without completed proof or without an RTO requirement,
the current evaluation uses `pgdrill.recovery-policy-evaluation/v1`. Disabled assertions are `not_configured`, never synthetic passes.
Reports with a configured spec policy require a matching evaluation, and a
passed report cannot contain required `failed` or `unknown` verdicts. See
[recovery-policy.md](recovery-policy.md).

The writer and reader enforce the following obligations for current
passed reports. Each has exactly one `build_identity` runtime
proof whose `version` equals `pgdrill_version`. The accepted identity is the
exact development default `pgdrill 0.0.0 (unknown, unknown)` or the
`version.String()` form `pgdrill <version> (<lowercase-hex-commit>[-dirty],
<RFC3339-date>)`; placeholders such as `x` are not build identities.

A native drill must retain the selected backup and the complete versioned
`pgdrill.assurance-proof/v1` ledger:

- one passed `provider_version` check backed by a successful `version` command
  for the provider's native tool. The normalized check version and bound
  evidence version must both equal the version derived from that command's
  retained redacted stdout/stderr;
- `backup_discovery` command proof from WAL-G `backup-list`, Barman
  `list-backups` or legacy `list-backup`, pgBackRest `info`, or pg_probackup
  `show`;
- a passed `catalog_validation` check and successful provider command bound to
  the selected provider backup: selected-backup WAL-G `wal-verify`, Barman
  `show-backup`, pgBackRest `verify --set`, or pg_probackup `validate`;
- `restore_execution` target command or file proof for every successful
  restore-step checkpoint; and
- `postgres_start` target runtime proof for the exact PostgreSQL-start
  checkpoint.

For native WAL-G recovery claims, v6 binds one direct `--version` command
to its check and to the `backup-list` executable, resolved path and working
directory. The engine and the reader derive the version from the retained
output and apply the v6 `wal_verify.selected_backup` range
(`>=3.0.8,<4.0.0`). The check must record this profile, range and normalized
version. Replay does not consult the reader's installed WAL-G. Matching
paths cannot prove that the file contents stayed unchanged. Earlier report
schemas retain their own version checks.

WAL-G selected-backup validation requires a complete retained
`wal-verify --json` result within the 1 MiB command evidence limit. The
request, selected backup, native statuses and linked checks must agree.
The engine also checks the planned and observed `backup-fetch` arguments
before PostgreSQL startup. An obscured subject cannot prove a fetch.
Some earlier v3 reports with truncated WAL-G previews are rejected even
when the old writer accepted them. Before upgrading a shared store, verify
its history and outstanding deliveries with the new reader on a copy.
Keep the original reader and artifacts for historical inspection. Do not
edit a report to make it validate.

Restore and start records retain the provider, selected report backup, target
source, target operation, and checkpoint name. Their collection and command
intervals must fall within that successful checkpoint, so one stale or reused
record cannot prove another operation. Only qualifying records receive proof
roles; unrelated diagnostics remain ordinary evidence. Managed reports retain
their target-specific claim profile and the canonical build identity, and
reject native assurance roles rather than synthesizing them. Every probe
descriptor in the canonical spec must be represented by at least one passed
check carrying the exact `probe_name` attribute and at least one resolvable
evidence reference, and a passed report cannot introduce a probe not declared
by that spec. Current producers also bind `probe_type` to every new probe
evidence record. Existing `v3` reports without that additive attribute remain
readable, but a present value must match the canonical probe descriptor.
Evidence owned by an assurance role or a non-probe check cannot also prove a
probe, and evidence cannot be shared by distinct probe descriptors. A native
report requires the ordered prepare, one or more restore, PostgreSQL start, and
cleanup graph; a managed report requires managed start and cleanup. Every
retained operation must have succeeded. Policy machine fields are recomputed
from the retained backup, recovery target, operation checkpoints, and
timestamps; diagnostic message wording is deliberately not part of that
identity check.

Since v5 the presence of `recovery_proven_at` requires the same evidence through
start and all required probes even if the attempt later failed or was aborted.
A failed cleanup or an interruption before its checkpoint can coexist with
successful recovery. A successful local cleanup checkpoint cannot contradict
a retained shutdown failure or refusal unless a subsequent reconciliation
confirms completion of that same operation. Retaining the work directory
can be a successful outcome.

Execution and v5/v6 validation require a successful command for pg_dump and
pg_amcheck. For pg_isready the last retained attempt must succeed. Earlier
retained attempts must be retryable. Command intervals must follow attempt
order without overlap, including the last attempt after truncation.
SQL assertions require the bool-v1 command shape and output metadata. For
Kubernetes the recorded command includes the CNPG pod exec arguments.
A redacted statement cannot establish which predicate ran. The separate
[source marker verifier](source-marker.md) requires the full expected query.

The assurance attribute namespace is core-owned. Component outputs cannot
pre-label evidence or checks with `pgdrill.proof_schema`,
`pgdrill.proof_role`, `pgdrill.provider`, `pgdrill.backup_id`, or
`pgdrill.operation`; core adds those attributes only after the stage-specific
binding succeeds. Every external evidence/check/operation payload is deep
snapshotted at ingress, check references must resolve inside that snapshot,
and its chronology must satisfy
`run.started_at <= command.started_at <= command.finished_at <=
evidence.collected_at <= ingress_observed_at`. Invalid external output fails
the current stage before it can authorize the next normal target mutation.

Command evidence contains redacted arguments, environment values, output, and a
structured exit status. `path` is the configured executable name or path;
`resolved_path`, when present, is the executable selected by the operating
system's process runner. Bare command names are resolved through `PATH`; an
explicit path can remain explicit. Raw command output is available only to
in-process adapters while a command is being normalized and must not be
reconstructed from the durable report.

Probe invocations automatically treat the complete runtime PostgreSQL
connection string as sensitive. Reports retain separate target runtime
attributes such as host and port while replacing the connection argument and
any repeated occurrences in command output or errors.

Command capture is bounded per stdout/stderr stream. The in-process raw limit is
64 MiB; exceeding it returns an operation error so parsers never consume a
partial catalog or status document. Durable `stdout` and `stderr` are redacted
previews capped at 1 MiB each. `stdout_bytes`/`stderr_bytes` record observed byte
counts and `stdout_truncated`/`stderr_truncated` make either preview or raw
truncation explicit. A successful native exit can therefore coexist with a
failed capture contract; consumers must not use `exit_status.success` alone as
the drill verdict.

Canonical reports are also capacity-bounded before persistence and after
loading: at most 4,096 checks, 4,096 evidence records, 1,024 operation
checkpoints, 4,096 command arguments, and 4,096 command environment entries.
Each durable command output preview must be valid UTF-8 and no larger than
1 MiB. These limits keep otherwise schema-valid input from turning report
validation into an unbounded allocation or iteration boundary.

For newly produced reports, operation timestamps, command execution
timestamps, and evidence collection timestamps must remain inside the report
interval. A command must finish no later than the evidence record that captures
it, and `duration_millis` must equal the whole-millisecond timestamp interval.
`recovery_proven_at` cannot precede the successful PostgreSQL/managed-target
start checkpoint or evidence referenced by a passing required probe. These
checks are writer obligations; the reader keeps the documented pre-GA
compatibility boundary for immutable historical reports.

Native recovery proof records a strict
`pgdrill.recovery-observation/v2` JSON observation in command evidence. For
targeted recovery, v2 distinguishes an actual replay state of `paused` from a
mere pause request and rejects already-promoted recovery; plain `latest`
requires completed, unpaused recovery. Consumers should use the resulting
typed recovery check and policy verdict rather than parsing the internal SQL
observation directly.

Long CNPG readiness waits retain each distinct raw command state without
duplicating unchanged snapshots on every poll. Compacted records expose
`poll_observations`, `poll_first_observed_at`, and `poll_last_observed_at` in
their attributes, so consumers can distinguish one observation from a stable
state seen repeatedly over a time range.

The structured exit status distinguishes successful execution, ordinary
non-zero exit codes, timeouts, cancellation, and failure to start. Consumers
should use `timed_out` and `canceled` instead of matching platform-specific
error strings. Cancellation observed before the final
decision turns a candidate success into `aborted`. The last context check
follows private staging and precedes the detached journal commit. Cancellation
inside a public report sink cannot revise that decision.

Terminal event delivery is not allowed to revise an already materialized
report status. If exact retries cannot confirm acceptance, finalization returns
an error and leaves the report and event payload status identical; the event
may already be present at the sink or the stream may remain explicitly
incomplete.

The JSON file sink writes a private temporary file, syncs it, atomically
replaces the configured report path, and syncs the parent directory. Newly
created report directories and files are owner-only by default. Replacing a
final symlink does not follow it; existing parent-directory aliases remain an
operator-controlled path choice. Producer validation runs before the sink
creates the report directory, so an invalid in-memory report cannot replace a
previous valid artifact. Every sink invocation receives a deep clone, so a
callback cannot mutate the already validated terminal candidate or a later
retry. Engines also validate the complete terminal candidate when no report
sink is configured. A candidate rejected after the lifecycle has started is
quarantined into a minimal canonical `failed/report_write` result: immutable
spec/build identity is retained, policy is recomputed over cleared facts, and
untrusted component checks, evidence, artifacts, backup, and operations are
discarded. A delivery error leaves the committed verdict intact and returns
an error. Use [publication repair](attempt-recovery.md#terminal-publication)
to restore a missing file or finish history delivery.

## Failure Contract

New failed and aborted reports include a `failure` object:

```json
{
  "stage": "backup_selection",
  "message": "select backup: no eligible backup",
  "evidence_ids": ["wal-g:backup-list:..."]
}
```

`stage` is the machine-readable contract. Current stages are:

- `request_validation`
- `preflight`
- `backup_discovery`
- `backup_selection`
- `catalog_validation`
- `restore_planning`
- `target_preparation`
- `restore_execution`
- `postgres_start`
- `probe_execution`
- `target_discovery`
- `target_start`
- `target_cleanup`
- `policy_evaluation`
- `report_write`

`message` is diagnostic text and may change; consumers must not parse it. The
optional `evidence_ids` list links records already present in top-level
`evidence`. Legacy reports can have `status: failed` or `status: aborted`
without `failure`; readers preserve compatibility and metrics expose their
failure stage as `unknown`. New failed and aborted reports are rejected at the
producer boundary if structured failure details are absent.

Prometheus output includes one `pgdrill_failure_info` sample with a bounded
`stage` label. Successful reports use `stage="none"`; the diagnostic message is
never used as a metric label. Missing or unrecognized stage values are exported
as `stage="unknown"`.

Prometheus samples include the configured cluster name as a `cluster` label.
Legacy reports or configs without `cluster.name` use `cluster="unknown"`; the
drill ID is deliberately not a label because it would create an unbounded time
series for every execution.

When a report contains a selected backup, metrics expose its bounded kind and
status plus provider-reported start/finish timestamps. Backup age is emitted
only when finish time is present and no later than drill start:

- `pgdrill_selected_backup_info`
- `pgdrill_selected_backup_started_timestamp_seconds`
- `pgdrill_selected_backup_finished_timestamp_seconds`
- `pgdrill_selected_backup_age_seconds`

Backup IDs are deliberately excluded from labels. Reports without a selected
backup emit descriptors but no selected-backup sample. A target-only report can
carry an explicitly supplied backup identity; in that case it emits the sample
with unavailable classifications normalized to `unknown`, without implying
provider discovery or restore proof.

Mutation checkpoints are exported through `pgdrill_operations_total`, grouped
only by bounded `kind`, `state`, and `reconciled` labels plus cluster and
provider. Operation names, keys, run IDs, and attempt IDs are deliberately not
metric labels.

Artifact metrics expose count and total bytes grouped only by bounded retention
and redaction classifications. Artifact IDs, URIs, and media types are not
metric labels.

Policy metrics expose verdict information and typed duration or boolean values.
Only finite assertion, verdict-status, and evidence-basis values become labels;
messages and run-specific identities do not.

All Prometheus samples are projections of one validated terminal report. They
do not scrape the source PostgreSQL server, preserve arbitrary SQL values, or
compare source monitoring with restored state. Use explicit probes for
recovery predicates and an external monitoring system for time-series
collection and comparison.

Canonical enum labels are bounded as well. Unknown provider, target, recovery
target, probe, check-status, evidence-kind, operation, artifact-classification,
or failure-stage values export as `unknown` rather than creating arbitrary
metric series. Check names and cluster names remain operator-defined labels and
should come from stable configuration.

## Consumer Rules

- Check `schema_version` before interpreting the object.
- Use normalized `status`, checks, and structured command exit status rather
  than parsing human-readable messages.
- Treat omitted optional fields and additional unknown fields as compatible
  within `v1`.
- Preserve the source report when deriving metrics or presentation views.

`pgdrill report show` and `pgdrill report metrics` use the same reader and
therefore enforce this compatibility policy consistently.

## Versioned S3 transfers

The optional v6 source field `object_inventory_digest` pins the inventory.
`object_reads` records key, version ID, size, SHA-256 and transfer times.
`object_reads_digest` binds their order and multiplicity to the run, attempt
and spec. A failed attempt can retain the pin without a completed observation.
Use [report objects](object-reads.md) to compare a passed report with the
original inventory and either the original receipt or the terminal digest.

## Offline proof identity

At the end of the run retain the **report_digest** from the trusted terminal
decision outside the writable report store. For example, inspect the JSON
[reconciliation plan](attempt-recovery.md#terminal-publication) under operator
control. Check the run, attempt and spec, successful status and completed
delivery. Use the report digest, not the plan digest. Record it before handing
the report to another party. A fresh hash of a file under review cannot tell
you which candidate the journal chose.

Supply this value as `-report-digest sha256:<64 lowercase hex digits>` for
`report archive` and `report freshness`, alongside the independent archive
digest or source marker. For `report objects` the original object receipt
can supply the terminal reference instead. Inventory alone no longer suffices.
Empty or repeated evidence options are usage errors.

All three checks require the exact current writer bytes, including whitespace
and final newline. The same strict decoder checks staged decisions during
redelivery under their original schema. Compatible inspection via `report show`
does not verify a terminal digest. Digests provide no issuer authentication.
Protect the source reference and the terminal reference independently.
