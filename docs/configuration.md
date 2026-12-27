# Configuration

`pgdrill` accepts strict YAML or JSON. Unknown fields are rejected so a typo
cannot silently disable a provider check, probe, cleanup option, or deadline.
Exactly one document is required; concatenated JSON values, YAML document
streams, and trailing non-whitespace data are rejected. Config input is bounded
to 4 MiB before decoding. Durations use Go duration syntax such as `30s`,
`20m`, or `6h`, as scalar values. Objects and lists are invalid durations,
including collections tagged as YAML null. Null and empty scalar durations are
zero: operation timeouts use their defaults, while optional policy limits are
disabled. Use explicit nonzero policy durations to enforce RTO/RPO or backup age.

JSON input also rejects duplicate object members, invalid UTF-8, unpaired
UTF-16 surrogate escapes, excessive nesting, and case-folded aliases of
declared field names. Configuration keys must therefore use their documented
exact spelling.

## Provider Starters

```sh
pgdrill sample-config -provider pgbackrest -output ./pgdrill.yaml
```

The default provider is `wal-g`. All four starters use the same configuration
schema, local target, latest recovery, explicit sample policy, readiness and
SQL smoke probes, schema dump, and JSON report. They do not discover hosts,
install tools, create a backup, or run validation commands.

| Provider | Fields to replace | Selected-backup check in the starter |
| --- | --- | --- |
| `wal-g` | `env.WALG_FILE_PREFIX` or your provider-native repository settings | `wal_verify.enabled: true`, `scope: selected_backup` |
| `barman` | `config_path`, `server` | Built-in modern `show-backup` identity/status check, alongside `check` and `check-backup` |
| `pgbackrest` | `config_path`, `stanza`, `repo` | `pgbackrest_verify.enabled: true` |
| `pg_probackup` | `backup_dir`, `instance` | `pg_probackup_validate.enabled: true`, no block-validation bypass |

Barman manifest generation and optional manifest verification are not enabled.
The pgBackRest starter does not enable source-interacting `check`. Starter
settings do not change the defaults for existing configuration files.

`-output` exclusively creates a private file (Unix mode `0600`) in an existing,
operator-controlled directory. Existing destinations, including symbolic links,
are refused; there is no overwrite option. Without `-output`, or with
`-output -`, YAML is written to stdout. A write failure may leave a partial
private file; inspect it rather than assuming the command rolled it back. A
confirmation-output failure reports that creation already happened.

Review all source and target paths, `target.env.PGUSER` and `PGDATABASE`, probe
assertions, policy limits, and the report destination. Credentials remain
outside the generated YAML. Relative paths resolve from the process working
directory. The generated `select true` is a connectivity smoke check, not an
application recovery assertion. Check `sample-config -h` for the installed
version's options.

## Semantic Validation

Known field names are not sufficient for an executable config. Before any
native version command, repository access, restore, or Kubernetes resource
creation, pgdrill also validates:

- provider-specific required fields, including `provider.server` for Barman
  and `provider.backup_dir` for pg_probackup
- provider option enums such as `provider.pgbackrest_verify.output`
- WAL-G `wal_verify` scope and scope-specific target fields
- pgBackRest option dependencies: `pgbackrest_check.no_archive_mode_check`
  cannot be combined with `no_archive_check`, because pgBackRest requires
  archive checking to remain enabled for that mode check option
- pgBackRest selective verification requires pgBackRest `>=2.55.0` when
  `provider.pgbackrest_verify.enabled` is true; disabled verification does not
  impose that feature-specific minimum
- the `pg_verifybackup` profile and backup format
- required and type-specific probe fields, supported modes, and named args

Fields that a selected probe does not consume are rejected rather than
silently ignored. For example, SQL requires a non-empty `query` and optionally
accepts `expect_true`; `pg_isready` does not accept `query`, `expect_true`,
`mode`, or `args`; and `pg_amcheck`/`pg_dump` reject unknown modes and named
args. Probe presets are expanded before this validation and errors identify the
expanded probe index. See [probes.md](probes.md) for the difference between SQL
execution and a boolean result assertion.

`restore.verify_backup.profile: strict` adds `--exit-on-error`; it does not
select a JSON output mode because `pg_verifybackup --format` describes the
input backup layout, not its output. The optional `format` field accepts only
PostgreSQL's `p`, `plain`, `t`, and `tar` values. Omitting it retains the
PostgreSQL default. Text output is still retained as structured command
evidence.

The Kubernetes target-only path deliberately does not validate unused provider
settings because CNPG performs the restore and no provider adapter is invoked.
Its configured probe semantics are still validated before local `kubectl`
preflight. The PostgreSQL server executable and configured probe clients are
version-checked later inside the restored PostgreSQL pod, before database
probes. The passed `cnpg-instance-ready` check records the operator version
from the instance-pod annotation when CloudNativePG supplies it.
`pgdrill target verify` requires at least one post-restore probe and rejects an
empty set before preflight or Kubernetes mutation; the read-only
`target manifest` command does not require probes.

`pgdrill run` currently accepts only `target.type: local`. Kubernetes uses the
separate guarded `pgdrill target verify` lifecycle, and `container` is reserved
for a future target implementation. Config parsing retains all canonical target
types so target-specific commands can enforce their own execution contracts.

## Common Execution Fields

Provider identity and process settings are shared by the four native adapters:

| Field | Meaning |
| --- | --- |
| `provider.type` | Closed enum: `wal-g`, `barman`, `pgbackrest`, or `pg_probackup`. |
| `provider.binary` | Executable path. When omitted, the adapter uses its native command name from `PATH`; use an absolute trusted path in a deployment. |
| `provider.env` | Environment additions for provider processes. The current process environment is inherited. Keep credentials in the deployment secret mechanism instead of committed YAML. |
| `provider.work_dir` | Working directory for provider commands; it is not the disposable `target.work_dir`. |
| `provider.timeout` | Catalog and ordinary validation deadline; default `30m`. |
| `provider.redact_values` | Additional literal values scrubbed from diagnostics. The config containing those literals is itself sensitive; this is defense in depth, not a credential store. |

Provider-specific identity fields are deliberately explicit:

| Provider | Fields |
| --- | --- |
| WAL-G | Repository and credentials are supplied through WAL-G's environment/configuration. |
| Barman | `server` is required; `config_path` is passed as `--config`; `barman_profile` selects `modern_json` or the bounded legacy profile. |
| pgBackRest | `stanza` identifies the catalog/restore scope; optional `config_path` and `repo` become native `--config` and `--repo` options. |
| pg_probackup | `backup_dir` is required; `instance` narrows catalog identity and is checked against selected-backup metadata. |

## Native Passed-Report Validation Gate

Current full drills emit `pgdrill.report/v6`. A native run can reach `passed`
only when provider validation produces successful selected-backup command
proof. This is stricter than read-only catalog listing:

| Provider | Required full-drill validation proof |
| --- | --- |
| WAL-G | `wal_verify.enabled: true` with `scope: selected_backup`; `current_cluster` does not prove the selected backup. |
| Barman | The built-in successful `show-backup` identity/status check. |
| pgBackRest | `pgbackrest_verify.enabled: true`; `check` alone validates stanza/archive configuration, not the selected backup. |
| pg_probackup | `pg_probackup_validate.enabled: true`. |

If selected-backup validation is disabled, unavailable, skipped, or lacks
successful command evidence, `pgdrill run` fails at `catalog_validation`
before target preparation. It does not run a complete restore and then fail
only while writing the report. Read-only catalog commands remain available
without enabling an expensive validation command.

Local-target runtime fields are separate from provider settings:

| Field | Default | Meaning |
| --- | ---: | --- |
| `target.postgres_binary` | `postgres` | Server executable used for the restored instance. |
| `target.psql_binary` | `psql` | SQL client used for recovery proof. |
| `target.postgres_port` | `0` | Automatic loopback port; an explicit value must be `1..65535`. |
| `target.startup_timeout` | `30s` | Deadline for the local postmaster to report ready or standby. |
| `target.shutdown_timeout` | `10s` | Grace interval used by owned-process shutdown. |
| `target.env` | empty | Environment additions for local PostgreSQL and target-side commands. |
| `target.redact_values` | empty | Additional target/probe diagnostic redactions; the same sensitivity warning applies. |
| `target.remove_work_dir` | `false` | Delete and prove absence of the owned work directory during cleanup. Use `true` for recurring disposable drills. |

The local target replaces restored authentication rules with an attempt-owned
loopback-trust HBA. `target.env.PGUSER` and `target.env.PGDATABASE`, when set,
are encoded into the versioned connection URI shared by recovery proof and all
built-in probes. The role and database must exist in the restored cluster.
`PGPASSWORD` is neither required nor recommended for this local trust path.

## WAL-G wal-verify Scopes

`provider.wal_verify.scope` declares what a WAL-G integrity result is allowed
to prove. The default is `selected_backup`:

```yaml
provider:
  type: wal-g
  wal_verify:
    enabled: true
    scope: selected_backup
    checks:
      - integrity
```

This mode passes the selected WAL-G backup name and, when available, its
timeline/LSN boundary to `wal-g wal-verify`. It can run on a repository-only
executor and binds every resulting check to `scope: selected_backup` and the
selected provider backup ID. Doctor admits this command protocol only for
WAL-G `>=3.0.8,<4.0.0`.

An explicit `provider.wal_verify.backup_name` pins the selected provider ID.
A mismatch stops validation before invoking wal-verify. Omit the pin when
tracking the newest available backup. To choose a specific backup, use the
backup selection rule.

WAL-G 3.0.7 provides the older `current_cluster` protocol:

```yaml
provider:
  type: wal-g
  wal_verify:
    enabled: true
    scope: current_cluster
```

That mode runs `wal-g wal-verify --json <checks>` without selected-backup or
target flags. WAL-G derives its verification boundary from the PostgreSQL
source available through its `PG*` environment, so the executor must be able
to connect to that cluster. `backup_name`, `lsn`, and `timeline` are rejected
for this scope. The report records `scope: current_cluster`; the result is
therefore a source-cluster/repository check, not proof about the backup selected
by pgdrill for restore. Doctor admits this protocol only for WAL-G
`>=3.0.7,<4.0.0`.

These ranges are command-protocol gates. Only exact retained compatibility
cells are field observations. Doctor can check the binary without this
constraint when `wal_verify` is disabled. A native v6 drill requires the
selected-backup version profile before discovery, so disabling verification
or selecting `current_cluster` fails preflight.

## Barman CLI Profiles

The default Barman profile is `modern_json`. It retains the normal JSON
catalog, full provider-validation, and local restore path documented in
[adapters.md](adapters.md). Read-only preflight accepts this command protocol
only for Barman `>=3.12.0,<4.0.0`; 3.12 is the first release with the `restore`
command used by the adapter. This is a CLI protocol gate, not a claim that
every release in the range has completed a field drill. Exact observations are
listed in the generated README table and compatibility matrix.

`provider.barman_profile: legacy_2_4_recovery_only` is a deliberately narrower
compatibility profile for recovery-only Barman 2.4 installations whose CLI
uses text `list-backup` and `show-backup` output:

```yaml
provider:
  type: barman
  binary: /usr/bin/barman
  server: legacy-demo
  barman_profile: legacy_2_4_recovery_only
  barman_list_time_zone: UTC
```

`barman_list_time_zone` is required because the legacy `list-backup` display
timestamp has no timezone. pgdrill parses that value in the explicitly named
IANA timezone and normalizes it to UTC. Ambiguous fall-back timestamps and
nonexistent spring-forward timestamps fail closed instead of silently choosing
an offset. The field is rejected for the modern profile so a stale setting
cannot alter JSON timestamps.

Doctor admits the legacy profile's bounded command protocol only for Barman
`>=2.4.0,<2.5.0`. Versions outside that narrow line fail doctor or a run's
preflight; direct `catalog list` remains a read-only discovery command and
should be preceded by doctor when validating a deployment. A `pgdrill run` on
this profile still rejects native restore planning before target preparation,
so passing the version gate is not a full-drill compatibility claim.

The legacy recovery-only profile implements catalog discovery and validates
the selected backup's server, ID, and `DONE` status through text
`show-backup`. PostgreSQL version, PGDATA, WAL range, LSN range, timestamps,
and retention metadata are recorded as structured evidence without making a
stronger integrity claim. Discovery recognizes the exact short-form
`EMPTY`/`STARTED`/`FAILED` states and the optional `OBSOLETE` retention suffix
used by Barman 2.4 instead of rejecting the complete catalog. It records
`barman check` as skipped rather than converting an expected non-zero
recovery-only server check into a pass. Barman 2.4 has no `check-backup`, so
that check is also explicit `skipped` and selected-backup status is the
available validation boundary.

Manifest generation, `verify-backup`, `pg_verifybackup`, and native restore
planning are rejected for this profile. A full run therefore fails before
target preparation with a message requiring a bounded compatibility target.
The committed fixtures prove parsing and command construction only; they are
not a Barman 2.4, PostgreSQL 9.4, remote restore, WAL replay, or customer
compatibility claim.

The legacy profile remains a parser and metadata boundary. It is not a managed
restore target, does not execute an operator script, and must not be presented
as a Barman 2.4/PostgreSQL 9.4 recovery compatibility claim.

## Operation Deadlines

Every external command started from a loaded config has a bounded default.
Unset or zero durations select the default; negative durations are rejected.
Explicit positive values always take precedence.

| Config field | Default | Scope |
| --- | ---: | --- |
| `provider.timeout` | `30m` | Catalog discovery and ordinary provider checks |
| `restore.timeout` | `6h` | Physical restore command produced by any provider adapter |
| Enabled expensive provider validation timeout | `2h` | WAL-G WAL verify, Barman manifest/verify, pgBackRest verify, or pg_probackup validate |
| Enabled `provider.pgbackrest_check.timeout` | `30m` | pgBackRest archive/configuration check |
| Enabled `restore.verify_backup.timeout` | `2h` | `pg_verifybackup` over the restored data directory |
| `probes[].timeout` | `1h` | Each explicit probe or every probe expanded from a preset |
| `target.startup_timeout` | `30s` | PostgreSQL postmaster readiness for a local restored target |
| `target.shutdown_timeout` | `10s` | Graceful local PostgreSQL shutdown before forced termination |
| `target.kubernetes.command_timeout` | `2m` | One `kubectl` compatibility command |
| `target.kubernetes.wait_timeout` | `2h` | Overall CNPG readiness wait |
| `target.kubernetes.poll_interval` | `5s` | Delay between CNPG readiness polls |

`provider.timeout` and `restore.timeout` are deliberately separate. Catalog
commands should not inherit a multi-hour restore allowance, and a real restore
should not inherit a short catalog timeout. Provider-specific validation
timeouts override their defaults independently.

Local startup returns as soon as `postmaster.pid` reports `ready` or `standby`;
the configured timeout is a deadline, not a fixed delay. The required
post-restore probes remain the database-level recovery proof.

The Kubernetes poll interval must not exceed the overall wait timeout. The
per-command timeout is also required because an individual stuck `kubectl`
process would otherwise prevent the readiness loop from observing its own
deadline.

Example:

```yaml
provider:
  type: wal-g
  timeout: 10m

restore:
  timeout: 8h
  verify_backup:
    enabled: true
    timeout: 3h

probes:
  - preset: smoke
    timeout: 2m
  - type: amcheck
    timeout: 4h
```

Choose explicit values from measured repository size and drill history. A
timeout is an operational guard, not an RTO assertion; the report's measured
timestamps are the evidence used to evaluate RTO.

## Recovery Policy

The optional top-level `policy` block defines assertions, not command
deadlines:

```yaml
policy:
  maximum_rto: 2h
  maximum_rpo: 15m
  maximum_backup_age: 24h
  require_recovery_target: true
  require_cleanup: true
```

Use `maximum_rpo` only with a timestamp target aligned to whole microseconds.
For other targets a configured RPO remains unknown and blocks success.

Duration assertions are disabled when omitted and must be at least `1ms` when
set. Boolean requirements default to false. Disabled assertions remain visible
as `not_configured`; configured assertions fail closed on `unknown` evidence.
The exact measurement and cleanup semantics are documented in
[recovery-policy.md](recovery-policy.md).

## Kubernetes Target Ownership

The current Kubernetes transport accepts these connection and observation
settings:

| Field | Default | Meaning |
| --- | ---: | --- |
| `target.kubernetes.namespace` | current kubectl namespace | Namespace for source observations and the verify cluster; set it explicitly in automation. |
| `target.kubernetes.kubeconfig` | kubectl default | Optional kubeconfig path passed to every command. |
| `target.kubernetes.context` | kubectl current context | Optional explicit context passed to every command. |
| `target.kubernetes.kubectl_binary` | `kubectl` | Compatibility transport executable. |
| `target.kubernetes.command_timeout` / `target.kubernetes.wait_timeout` / `target.kubernetes.poll_interval` | `2m` / `2h` / `5s` | Per-command, whole-readiness, and polling bounds. |
| `target.kubernetes.cleanup_on_fail` | `false` | Attempt-owned cleanup after startup failure or an ambiguous started create. |
| `target.kubernetes.cleanup_pvc` | `false` | Explicitly delete and prove absence of remaining owned PVCs after Cluster deletion. |
| `target.kubernetes.capture_logs` | `false` | Collect bounded diagnostics on failure and destroy. |
| `target.kubernetes.events_tail` / `target.kubernetes.postgres_log_tail` | `0` | Native tail options; zero leaves the corresponding option unset. |

CNPG manifest resource settings are reviewable inputs, not inherited from the
source cluster:

| Field | Default | Meaning |
| --- | ---: | --- |
| `target.cnpg.source_cluster` | required | Source Cluster identity used for backup/image discovery and ownership labels. |
| `target.cnpg.verify_cluster_name` | derived | Optional explicit name; otherwise an attempt-scoped DNS-safe name is generated. |
| `target.cnpg.backup_name` / `target.cnpg.image_name` | required without `-discover` | Selected Backup resource and PostgreSQL image. |
| `target.cnpg.storage_size` / `target.cnpg.storage_class` | `10Gi` / unset | Verify-cluster PVC request and optional StorageClass. |
| `target.cnpg.cpu_request` / `target.cnpg.memory_request` | `200m` / `512Mi` | Explicit instance resource requests. |
| `target.cnpg.cpu_limit` / `target.cnpg.memory_limit` | unset | Optional instance limits. |
| `target.cnpg.node_label_key` / `target.cnpg.node_label_value` | unset | Optional one-entry node selector; both fields are required together. |

`pgdrill target verify` uses `kubectl create`, never `apply`, so an existing
`target.cnpg.verify_cluster_name` is not adopted. Every verification attempt
adds an attempt-derived ownership label to the CNPG `Cluster` and propagates it
to related objects through `spec.inheritedMetadata`. Cluster and PVC cleanup
uses that label selector in addition to idempotent delete flags; an unqualified
resource name is not sufficient authority for deletion.

`target.kubernetes.cleanup_on_fail` controls cleanup after startup failures and
ambiguous create outcomes. Once a verify cluster reaches Ready, teardown is
always attempted. `target.kubernetes.cleanup_pvc` controls pgdrill's explicit deletion and
absence proof for owned PVCs after Cluster deletion. Setting it to `false` is
not a PVC-retention guarantee: foreground Cluster deletion, CNPG behavior, and
Kubernetes garbage collection or storage policy can still remove dependent
PVCs.

CNPG target verification currently accepts only `recovery.target: latest`
without timeline or inclusive options. Other targets are rejected before
Kubernetes mutation rather than being silently restored as latest.

### CNPG Recovery Protocol

`target.cnpg.recovery_method` is a closed enum:

| Value | Required exact inputs without `-discover` | Generated recovery API |
| --- | --- | --- |
| `backup_resource` (default) | `target.cnpg.backup_name`, `target.cnpg.image_name` | `bootstrap.recovery.backup.name` |
| `plugin` | `target.cnpg.backup_name`, `target.cnpg.backup_id`, `target.cnpg.image_name`, `target.cnpg.plugin.object_store`, `target.cnpg.plugin.server_name` | `bootstrap.recovery.source`, exact `recoveryTarget.backupID`, and `externalClusters[].plugin` |

Plugin defaults are `target.cnpg.plugin.name: barman-cloud.cloudnative-pg.io`
and `target.cnpg.plugin.recovery_source: source`. With `-discover`, pgdrill can fill the backup
name/ID, image, object store, and server name from Kubernetes JSON. An explicit
`Cluster.spec.imageName` is preferred; the Pod fallback accepts one unique
`postgres` container image and fails closed when source Pods disagree. An explicit
backup ID is still compared with `Backup.status.backupId`; a mismatch fails
before target creation. Plugin-only fields are rejected in `backup_resource`
mode, and `target.cnpg.backup_id` cannot be supplied without
`target.cnpg.backup_name`.

The generated plugin verify cluster references the source object store only for
recovery. It does not enable a WAL-archiver plugin on the restored cluster.

## Local Work Directory

For `target.type: local`, `target.work_dir` must be missing or an empty real
directory when a drill starts. Validation is read-only and runs before native
tool preflight or backup repository access; `Prepare` repeats the check before
writing anything. The path is required for full local drills, and `pgdrill
doctor` applies the same read-only precondition check.

`target.postgres_port` is either `0` for automatic allocation or an explicit
port from 1 through 65535. Kubernetes evidence tail counts must be
non-negative; zero leaves the corresponding native tail option unset.

Set `target.remove_work_dir: true` for recurring automation. pgdrill writes a
deterministic attempt-scoped ownership marker and verifies the exact marker
before recursive cleanup. When removal is disabled, choose a fresh path for the
next drill or archive/remove the retained directory explicitly. Existing
non-empty paths, symlink work directories, mismatched markers, and file-step
paths that traverse symlinks are refused.

`report.path` must be outside the local work directory. Cleanup happens before
the final report write, so placing the report below `work_dir` would otherwise
recreate a directory that no longer has pgdrill's ownership marker. Existing
parent-directory symlinks are resolved for this boundary check, so an alias
cannot place the report back inside the restore directory.

Mutating CLI commands derive a durable checkpoint directory by appending
`.checkpoints` to `report.path`. Ordinary target mutations fail closed if their
intent cannot be persisted. The directory is intentionally separate from the
terminal report so executor loss still leaves reconciliation state. See
[operation-checkpoint-format.md](operation-checkpoint-format.md).

For an interrupted local attempt, the original config remains part of the
recovery authorization boundary. `pgdrill attempt recover` recomputes its
immutable spec digest and requires an exact match with the addressed incomplete
history attempt. Relative history, checkpoint, and work-directory paths are
rendered as absolute paths in the plan so apply scope cannot drift with the
working directory. The configured report path is also bound to the plan;
an exact terminal report published before a history-snapshot crash must be
repaired/imported rather than treated as an abandoned attempt. Recovery does
not replay a provider command; it requires a reviewed digest and explicit
confirmation that the original executor process group is stopped. See
[attempt-recovery.md](attempt-recovery.md).

CNPG target verification also derives `<report.path>.artifacts`. It stores the
exact generated manifest before `kubectl create` and links the content digest
from report evidence. Keep that sibling directory with the report when moving
or archiving a run. When `-history-dir` is enabled, that history store becomes
the explicit complete reference scope for `artifact verify` and `artifact gc`;
do not share one artifact directory with untracked reports. See
[artifact-format.md](artifact-format.md).
