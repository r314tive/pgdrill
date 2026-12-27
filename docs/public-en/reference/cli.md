# CLI reference

The current command surface is listed below. This is a command overview, not a
complete flag reference; use `pgdrill <command> -h` as the authoritative help
for the installed version.

<!-- public-cli-surface:start -->
```text
pgdrill run
pgdrill doctor
pgdrill version
pgdrill sample-config
pgdrill explain
pgdrill catalog list
pgdrill barman legacy-handoff
pgdrill target manifest
pgdrill target verify
pgdrill plan validate
pgdrill plan show
pgdrill history list
pgdrill history show
pgdrill history import
pgdrill history verify
pgdrill history migrate
pgdrill history prune
pgdrill artifact verify
pgdrill artifact gc
pgdrill attempt reconcile
pgdrill attempt recover
pgdrill state inspect
pgdrill archive digest
pgdrill archive snapshot
pgdrill marker probe
pgdrill report show
pgdrill report archive
pgdrill report objects
pgdrill report freshness
pgdrill report metrics
```
<!-- public-cli-surface:end -->

## Common conventions

- config commands accept `-f` and `-config` aliases; the planner accepts `-f`
  and `-file` for the fleet file;
- durations use Go syntax such as `15s`, `20m`, and `6h`;
- JSON is intended for automation and text for operator review;
- exit `0` means the command completed successfully, but drill automation must
  also validate the terminal report;
- exit `1` means an operational, validation, or recovery failure;
- exit `2` means invalid CLI usage;
- exit `130` means interruption or a canceled context.

## state inspect

```text
pgdrill state inspect \
  [-controller <absolute-state-directory>] \
  [-executor <absolute-journal-directory>] \
  [-format text|json] [-timeout 30s] \
  [-limit 100] [-after-claim <claim-id>]
```

Reads existing offline control-plane metadata without creating, migrating, or
repairing state. At least one source is required. Paging flags require
`-executor`; the limit is 1–1000. The timeout covers the whole inspection,
including lock wait. Its expiry returns `1`; interruption returns `130`.
Exit `0` means the inspected metadata passed verification, not that PostgreSQL
is recoverable or a target is safe. See the
[diagnostic procedure](../operations/state-inspection.md) for prerequisites,
output semantics, and refusal handling. This is not needed for a normal CLI
drill and does not install or start a controller.

## version, sample-config, and explain

```text
pgdrill version
pgdrill sample-config [-provider wal-g|barman|pgbackrest|pg_probackup] [-output <new-file>]
pgdrill explain
```

`version` prints version plus its embedded commit and date. `explain`
summarizes the canonical model. `sample-config` defaults to WAL-G and writes
YAML to stdout. `-output` creates a private file (Unix mode `0600`) in an
existing directory, refusing any existing destination, including symbolic
links. `-output -` keeps stdout output. No command here accesses a backup
repository or creates a restore target.

The starters enable selected-backup validation, not every optional check; see
[configuration](../configuration.md). Review paths, role/database, checks and
limits before `doctor`. Write failures may leave an incomplete private file.
A failure to print confirmation after creation does not remove the file and
is reported explicitly. Check `sample-config -h` on older builds for flag
availability.

## run

```text
pgdrill run -f <config> \
  [-run-id <logical-id>] \
  [-attempt-id <unique-id>] \
  [-history-dir <path>]
```

Executes a local physical drill. This command mutates the restore target.
Without explicit IDs, each invocation receives a new run and attempt identity.
Configuration/preparation errors can occur before an attempt is created;
they do not replace an earlier report or create a new history record. Correlate
the summary and report identities before accepting a scheduled result. See
[scheduling](../operations/scheduling.md).

## doctor

```text
pgdrill doctor -f <config> [-format text|json] [-timeout 15s]
```

Validates config and executable versions. It does not read the backup catalog
or create a target.

Text output identifies the scope and the next inspection step. For a local
target, successful preflight is followed by catalog review, not an automatic
restore. For Kubernetes, client checks do not establish cluster access or
validate recovery resources. Failed tool checks require reviewing executable
paths, permissions and admitted versions before repeating preflight.

## catalog list

```text
pgdrill catalog list -f <config> [-format text|json] [-evidence]
```

Reads and validates the provider catalog without selecting a backup or starting
a restore. Invalid `-format` is rejected before configuration loading or
provider access. Text output includes the listed/available counts and the
discovery-only scope; a valid empty catalog is a successful discovery, not a
successful recovery.

`-evidence` adds command evidence to successful JSON output. Discovery or
catalog-validation failures leave stdout empty and write the original error
plus diagnostic guidance to stderr, even with `-format json -evidence`. No
partial catalog or failure JSON object is emitted. Exit codes remain `0` for
successful output, `1` for failure, `2` for usage errors and `130` for interrupted
discovery. See [catalog troubleshooting](../operations/troubleshooting.md).

## barman legacy-handoff

```text
pgdrill barman legacy-handoff \
  -recovery-info <path> \
  [-format text|json]
```

Read-only parser for one regular `.barman-recover.info` file. It does not run
Barman, SSH, unzip, or restore.

## target manifest

```text
pgdrill target manifest -f <config> \
  [-drill-id <id>] \
  [-discover]
```

Renders CNPG manifests without creating resources. `-discover` permits
read-only discovery of missing backup and image values through `kubectl`.

## target verify

```text
pgdrill target verify -f <config> \
  -confirm-create \
  [-drill-id <id>] \
  [-attempt-id <id>] \
  [-discover] \
  [-history-dir <path>]
```

Creates ownership-scoped Kubernetes resources and applies the configured
cleanup policy. Mutation is blocked without `-confirm-create`.

## plan

```text
pgdrill plan validate -f <fleet.yaml>
pgdrill plan show -f <fleet.yaml> [-format text|json]
```

The daemon-free planner only validates inventory and compiles an immutable
plan. It does not execute a restore.

## history

```text
pgdrill history list -store <path> [-limit 50] [-format text|json]
pgdrill history show -store <path> [-attempt-id <id>] [-format text|json] <run-id>
pgdrill history import -store <path> <report.json>
pgdrill history verify -store <path> [-format text|json]
```

`import` reads and validates a terminal report before storing it in history. It
does not execute a restore or overwrite an existing attempt.

`list` returns a bounded newest-first list, not every scheduler invocation.
An empty history does not prove successful scheduling. `show -attempt-id`
selects an exact attempt; its text interpretation uses the same recorded
status and policy as `report show`. A successful read does not mean the stored
drill passed. Invalid list/show formats are rejected before store access.

`list` and `show` read saved state, not executor liveness. When a run uses
`-history-dir`, `show` can display stage events before the terminal report is
stored. A long command may produce no new event until its stage completes.
A missing report is not proof of recovery or cleanup, including when the last
event says `run_finished` with status `passed`.

When a terminal report is present, each attempt includes its build, provider,
backup, target, recovery request and proof time. The policy table includes
required flags, limits and observations, with the same basis and message as
`report show`. Absent values stay absent; no evidence is copied between attempts.

Migration from the documented pre-GA store is also two-phase:

```text
pgdrill history migrate -store <legacy-path> \
  -destination <stable-path> \
  [-confirm sha256:<digest>] \
  [-format text|json]
```

Without `-confirm`, the command builds a copy-on-migrate plan. The source store
remains unchanged rollback state.

Pruning is two-phase:

```text
pgdrill history prune -store <path> \
  -before <RFC3339> \
  [-keep-latest 1] \
  [-include-audit] \
  [-confirm sha256:<digest>] \
  [-format text|json]
```

Without `-confirm`, the command prints a plan and deletes nothing.

## artifact

```text
pgdrill artifact verify \
  -store <path> \
  -history-store <path> \
  [-uri-base <relative-base>] \
  [-format text|json]
```

```text
pgdrill artifact gc \
  -store <path> \
  -history-store <path> \
  -before <RFC3339> \
  [-uri-base <relative-base>] \
  [-include-audit] \
  [-include-legacy] \
  [-include-temporary] \
  [-confirm sha256:<digest>] \
  [-format text|json]
```

GC without `-confirm` is a read-only plan.

## attempt reconcile

```text
pgdrill attempt reconcile -report <report.json> \
  -run-id <id> -attempt-id <id> -history-store <path> \
  [-checkpoint-dir <path>] [-confirm sha256:<digest>] [-format text|json]
```

Inspect a delivery plan, then repeat with `-confirm` and its digest.
For a v3 attempt without history, replace `-history-store <path>` with
`-spec-digest sha256:<digest>`. The journal can restore a missing file,
append the original terminal event and complete history. It preserves any
existing file. If another attempt owns the path and the phase is `decided`,
use a free report path with the original `-checkpoint-dir`. Version 2
requires the original report. Recovery never repeats database operations.

## attempt recover

```text
pgdrill attempt recover -f <config> \
  -run-id <id> \
  -attempt-id <id> \
  -history-store <path> \
  [-history-dir <same-path>] \
  [-checkpoint-dir <path>] \
  [-confirm-executor-stopped] \
  [-confirm sha256:<digest>] \
  [-format text|json]
```

The first invocation builds a plan. Apply requires its exact digest and an
explicit assertion that the original executor is stopped.

## report

```text
pgdrill report show [-format text|json] <report.json>
pgdrill report metrics [-format prometheus] <report.json>
```

The consumer validates report schema and consistency before rendering a human
view or metrics.

For `history` commands, `-store` may be omitted. The path resolves from
`PGDRILL_HISTORY_DIR`, then `XDG_STATE_HOME`, then
`~/.local/state/pgdrill/history`. Pass an explicit `-store` in operational
automation. `attempt recover` always requires an explicit `-history-store`;
`-history-dir` is an alias and, when both are supplied, must identify the same
path.


## Archive content

```text
pgdrill archive digest -source DIR
pgdrill archive snapshot -source DIR -destination DIR -digest SHA256 -max-bytes N
pgdrill report archive -report-digest SHA256 -digest SHA256 REPORT
```

Use a complete, isolated WAL-G FILE snapshot on a read-only Linux mount. Set `provider.archive_content_digest` to the trusted digest retained outside the archive. The report check requires a passed drill with matching observations.

## Source marker verification

```text
pgdrill marker probe -receipt FILE
pgdrill report freshness -report-digest SHA256 -receipt FILE -max-age DURATION -max-clock-skew DURATION REPORT
```

Retain the source receipt after commit outside the archive. Add the generated
SQL as the first probe. For a passed local WAL-G drill the second command
matches the recorded assertion to that receipt. The age at drill start plus
the supplied clock difference bound must fit the limit. The proof covers one
record and leaves the RPO verdict unchanged.

### S3 VersionId

```text
pgdrill run -f drill.yaml -object-inventory inventory.json -object-receipt receipt.json
pgdrill report objects -inventory inventory.json (-receipt receipt.json | -report-digest SHA256) report.json
```

Set `provider.object_inventory_digest` to the independently retained SHA-256
of the inventory and specify `provider.env.WALG_S3_PREFIX`. Use a private
network namespace. The local gateway on port 18765 has no authentication.
The upstream must accept unsigned versioned GETs or use a trusted relay.
The receipt covers complete transfers, including repeats.


Proof commands require an independently retained terminal report digest
(`sha256:` and 64 lowercase hex digits). For objects, supply either the
original receipt or that digest. The digest mode regenerates the receipt.
Retain the decision independently at completion. Hashing the file under
review cannot establish that it was the chosen report. Even formatting
changes invalidate verification. Keep the source reference separately.
