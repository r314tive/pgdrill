# Adapters

Adapters should use existing PostgreSQL backup tools instead of reimplementing
their storage formats.

Catalog discovery and ordinary provider checks use `provider.timeout` while
the generated physical restore step uses `restore.timeout`. This prevents a
short catalog deadline from aborting a valid large restore and prevents a
multi-hour restore allowance from hiding a stuck catalog command. Expensive
provider checks retain their own nested timeout. Defaults and override rules
are documented in [configuration.md](configuration.md).

All implemented physical adapters can append the generic `pg_verifybackup`
step when `restore.verify_backup.enabled` is true. The `strict` profile adds
`--exit-on-error`. An explicit `format` selects the input backup layout and is
limited to PostgreSQL's `p`, `plain`, `t`, and `tar` values; it is not a JSON
output selector. Provider and restore-check semantics are rejected before
native preflight or repository access.

Adapter outputs are also validated after each call. A discovered catalog must
use the adapter provider and unique provider-scoped IDs. Selected backups must
come from that catalog, completed checks require terminal statuses, and restore
plans must match the selected backup, requested target, and recovery target.
Malformed output fails closed before target preparation; adapters cannot extend
the canonical enums implicitly.

Every implemented provider invokes the shared suite in
`internal/testkit/conformance`. It checks provider identity, canonical backup
IDs, temporal and WAL metadata, latest and exact selection, terminal validation
reports, evidence links, foreign-provider rejection, and restore plans for all
canonical recovery targets. Native command construction and parser edge cases
still require adapter-specific tests. Passing either test layer is fixture
evidence, not a native-version claim; those claims are tracked separately in
[`compatibility/matrix.yaml`](../compatibility/matrix.yaml).

## Canonical Recovery Targets

Provider adapters receive a validated canonical recovery target. Timestamp
targets must use RFC3339 with an explicit timezone. LSN targets use PostgreSQL
`X/Y` hexadecimal notation, XIDs are unsigned 32-bit decimal values, and
timelines are `latest`, `current`, or a positive decimal ID. `inclusive` is
valid only for timestamp, LSN, and XID targets.

For timestamp PITR, pgdrill selects the newest available backup whose
`finished_at` is known and strictly earlier than the target. Backups completed
at or after the target, and backups without a finish timestamp, are not treated
as eligible. Provider WAL checks and the real restore remain necessary; this
selection rule proves only that the base backup does not violate PostgreSQL's
minimum recovery stop point.

## WAL-G

Initial discovery command:

- `wal-g backup-list --detail --json`

Implemented normalization:

- provider ID: WAL-G backup name
- kind: `full` for `base_*`, `delta` for names containing `_D_`
- timestamps: `start_time`, `finish_time`, `last_modified`/`modified`/`time`
- WAL range: `wal_segment_backup_start`/WAL-G v3 `wal_file_name`, `start_lsn`,
  `finish_lsn`; WAL-G's numeric sentinel locations are converted to canonical
  PostgreSQL `X/Y` notation and the timeline is derived from a valid WAL
  segment name
- PostgreSQL version, hostname, data directory, permanence flag

Implemented restore planning:

- local target `wal-g backup-fetch <target-data-dir> <backup-name>` command step
- optional `pg_verifybackup` restore check against the restored data directory
  before recovery configuration is written
- newline-separated local target recovery configuration with `restore_command` using
  `wal-g wal-fetch "%f" "%p"`
- `recovery.signal` creation for archive recovery

Implemented provider validation:

- default `selected_backup` scope using optional
  `wal-g wal-verify --json --backup-name <backup-name> [--timeline <timeline>
  --lsn <lsn>] <checks>` on WAL-G `>=3.0.8,<4.0.0`
- selected-backup `timeline`, `lsn`, and check-list configuration; when both
  explicit values are absent, a complete selected-backup WAL range supplies
  the pair so validation can run on a repository-only executor without a local
  PostgreSQL source
- explicit legacy `current_cluster` scope using
  `wal-g wal-verify --json <checks>` on WAL-G `>=3.0.7,<4.0.0`; this requires
  the WAL-G executor to connect to the source PostgreSQL cluster and is
  recorded as a source-cluster/repository check rather than selected-backup
  proof
- JSON status mapping from `OK`, `WARNING`, and `FAILURE` into pgdrill checks
- scope, selected backup identity when applicable, version profile, and exact
  admitted version constraint retained in structured evidence
- disabled by default so pgdrill does not claim WAL continuity without explicit
  operator intent; a current full drill therefore stops at
  `catalog_validation` until selected-backup `wal-verify` is enabled

Initial value:

- catalog discovery
- latest restore drill
- opt-in WAL continuity check
- PITR smoke drill

### How a local drill identifies its source

Use one repository per native WAL-G drill. Set an absolute
`target.work_dir` and an absolute file prefix, for example
`provider.env.WALG_FILE_PREFIX: /backups/main`. For S3, set
`WALG_S3_PREFIX` and the endpoint and region for the selected service.
Use a prefix without embedded credentials. File, S3, GS, AZ and Swift
prefixes are recognized. Supply credentials separately.

At preparation, pgdrill captures the process environment and resolves the
provider executable and working directory. The same repository settings
apply to discovery, verification, backup fetch and the postmaster that
runs WAL fetch. A conflicting override in `target.env` fails preparation.
An inherited repository prefix and the public routing settings below become visible
in command evidence. Keep private values out of these selectors. A hidden
or ambiguous prefix, a repository configured only through a tool-specific
file, and multiple WAL-G storages cannot establish the required binding.

The spec stores `source.archive_digest`, a fingerprint of the public
repository selectors. A change to this field changes the attempt identity.
Retain the original executable, configuration and environment to recover
attempts created before the upgrade. Previously decided v3 through v5 reports can
still be delivered without running a new drill.

### WAL-G routing in report v6

Use a dedicated executor account with a stable home and no implicit
`.walg` or `.walg.*` file. Preparation checks the account home and
`HOME`. Configure storage through environment variables. Choose a single
`WALG_<backend>_PREFIX` or legacy `WALE_<backend>_PREFIX`. Use bare
names for the other storage settings. Prefixed overrides, extra storage
prefixes and failover storage are unsupported.

| Backend | Public settings and restrictions |
| --- | --- |
| FILE | Clean absolute path. Keep mounts and symlinks stable. |
| S3 | `s3://bucket/path`, optional `AWS_ENDPOINT`, `AWS_REGION`, `AWS_DEFAULT_REGION`, `AWS_S3_FORCE_PATH_STYLE`, `AWS_DUAL_STACK`, `AWS_USE_DUALSTACK_ENDPOINT`, `AWS_USE_FIPS_ENDPOINT`, `AWS_S3_USE_ARN_REGION` and `AWS_S3_US_EAST_1_REGIONAL_ENDPOINT`. Use a fixed endpoint. Dynamic endpoint sources, additional headers, SDK config loading and endpoint URL aliases are rejected. |
| GS | `gs://bucket/path` and optional `GCS_NORMALIZE_PREFIX`. False requires a path. The emulator is excluded because listing and object reads can use different hosts. |
| AZ | `az://container/path` and `AZURE_STORAGE_ACCOUNT`. Choose at most one of `AZURE_ENDPOINT_SUFFIX` and `AZURE_ENVIRONMENT_NAME`. Supported environments are AzurePublicCloud, AzureUSGovernmentCloud, AzureChinaCloud and AzureGermanCloud. |
| SWIFT | `swift://container/path`, public Keystone endpoint `ST_AUTH`, `ST_AUTH_VERSION` (2 or 3), `OS_TENANT_ID`, `OS_REGION_NAME` and optional `OS_ENDPOINT_TYPE` (public, internal or admin). Unset `OS_AUTH_URL`, which is redacted in evidence. Project names, direct storage URLs, alternate tokens, trusts and application credentials are unsupported. |

Use lowercase `true` or `false` for flags. Keep secrets out of public
endpoints, paths and labels. Supply credentials separately to the executor.
The identity covers configured routing inputs for WAL-G 3.0.8. The executor,
binary, DNS, service catalogs and storage operators remain trusted. A digest
cannot detect replacement of objects behind an unchanged route.

For a frozen FILE repository, [verify archive content](archive-content.md)
with an independently retained digest and a read-only Linux mount. The
content option rejects direct cloud routes.

For S3, the optional [versioned transfer profile](object-reads.md) binds an
independent inventory and checks bytes before handing them to WAL-G.

### Backup selection

Before preparing a target, pgdrill repeats the backup selection against
the complete retained JSON from discovery. Truncated output, duplicate
backup IDs and a missing or invalid selected `system_identifier` prevent
a pass. The catalog limit for retained command output is 1 MiB. The
normalized backup stores the identifier as decimal text to preserve all
64 bits.

Before user probes, pgdrill queries `pg_control_system()`, the data
directory and server port in the same SQL statement as the recovery
observation. The local verification role needs access to those values.
A mismatch fails the attempt and triggers normal cleanup. A v4 reader
rechecks these links against the retained evidence.

Two physical replicas can share a system identifier. Matching the configured
archive, backup name and cluster identity cannot establish byte-for-byte
provenance of mutable objects in storage. The drill assumes trusted tool
binaries, stable provider configuration and an intact report.

## Barman

Default discovery command:

- `barman --format json list-backups <server>`

The full `modern_json` local protocol is admitted by preflight for Barman
`>=3.12.0,<4.0.0`. The lower bound matches the `restore` command used by the
adapter; the upper bound prevents an unreviewed future major from being
accepted. This protocol range is distinct from the exact field-tested versions
published in the compatibility matrix.

An explicit `legacy_2_4_recovery_only` profile additionally implements:

- text `barman list-backup <server>` discovery with an operator-declared
  timezone for the otherwise unzoned completion timestamp, explicit mapping
  of `EMPTY`/`STARTED`/`FAILED` entries, and retained legacy retention state
- text `barman show-backup <server> <backup-id>` selected-backup validation
- explicit skipped results for the intentionally unasserted recovery-only
  server check and the unavailable Barman 2.4 `check-backup` command
- a fail-closed native restore-planning rejection until a bounded remote
  compatibility target owns the destructive lifecycle

Preflight admits that profile only for Barman `>=2.4.0,<2.5.0`.

Implemented normalization:

- provider ID: `<server>/<backup_id>`
- status: `DONE`, `WAITING_FOR_WALS`, `STARTED`/`RUNNING`, `FAILED`
- kind: `full`, `rsync`, and `snapshot` backup types normalize to canonical
  `full`; incremental and differential types retain their canonical kind, and
  a parent backup ID provides an incremental fallback
- timestamps: `begin_time`, `end_time`, `last_modified`, plus Barman epoch
  timestamp companions such as `end_time_timestamp`; parseable timestamp keys
  take precedence over human-readable local-time display fields
- WAL range: `begin_wal`, `end_wal`, `begin_xlog`/`begin_lsn`,
  `end_xlog`/`end_lsn`
- PostgreSQL version, PGDATA directory, keep/permanence metadata; native
  `retention_status` is preserved, and only `KEEP:FULL` or `KEEP:STANDALONE`
  elevates that field to canonical permanence

Implemented restore planning:

- local target `barman restore --get-wal <server> <backup-id>
  <target-data-dir>` command step
- PITR flags mapped from the canonical recovery target:
  `--target-time`, `--target-lsn`, `--target-xid`, `--target-name`,
  `--target-tli`, `--exclusive`, and `--target-action pause`
- optional `pg_verifybackup` restore check against the restored data directory
  before PostgreSQL startup
- a pgdrill-owned, quoted, newline-separated `barman get-wal`
  `restore_command` appended after the restore step, so PostgreSQL archive
  recovery does not depend on whether a Barman release generated a direct
  command or a local `sudo -u` wrapper

Implemented provider validation:

- `barman check <server>`
- `barman check-backup <server> <backup-id>`
- `barman --format json show-backup <server> <backup-id>` for selected-backup
  evidence and normalized attributes; validation requires the returned server
  and backup ID to match the request and the status to normalize to available
- both the server-keyed Barman 3.19 JSON envelope and the legacy flat fixture
  shape are parsed; ambiguous server envelopes and conflicting top-level versus
  `base_backup_information` values fail validation
- optional `barman verify-backup <server> <backup-id>` for manifest-level
  provider verification when `provider.barman_verify_backup.enabled` is true
- optional `barman generate-manifest <server> <backup-id>` before
  `verify-backup` when `provider.barman_generate_manifest.enabled` is true
- repeated validation accepts Barman's exact "backup_manifest already exists"
  exit only when `verify-backup` is enabled and subsequently succeeds; an
  existing but unverified manifest remains a failed provider check
- command evidence and structured exit status for all provider checks

Modern validation is not repository-read-only: `check-backup` saves backup
status, and enabled manifest generation writes the manifest into the backup.
`check` also evaluates the configured PostgreSQL/SSH endpoints. This is native
Barman behavior, distinct from catalog discovery and owned-target cleanup.
The execution identity needs explicitly approved metadata, lock, log and
endpoint access; disabling optional manifest generation does not remove
`check-backup` writes. See the upstream [check reference](https://docs.pgbarman.org/release/3.13.2/user_guide/commands.html#barman-check)
and [backup status behavior](https://docs.pgbarman.org/release/3.10.1/#check-backup).

The legacy profile does not reinterpret a failing recovery-only `barman check`
as success. Its selected-backup proof is the parsed `show-backup` identity and
terminal `DONE` status. It rejects manifest generation, `verify-backup`, and
`pg_verifybackup` because those are not part of the declared Barman 2.4 /
PostgreSQL 9.4 boundary. Sanitized legacy text fixtures do not establish a
completed restore or native-version compatibility cell.

Both modern `list-backups` and legacy `list-backup` commands are valid Barman
discovery proof. The provider-scoped selected backup remains `<server>/<id>`;
`show-backup` binds its separate server and raw backup ID back to that canonical
identity before it can satisfy the v3 catalog role.

The legacy profile remains read-only and parser-scoped. A future managed
compatibility target would require typed ownership, WAL input, recovery-state,
and cleanup contracts before it could automate any destructive operation.

Initial value:

- backup chain discovery
- provider-side backup readiness checks
- local restore drill

## pgBackRest

Initial discovery command:

- `pgbackrest info --output=json`

Implemented normalization:

- provider ID: `<stanza>/<backup-label>`
- status: available only when stanza `status.code` is explicitly zero and the
  backup entry explicitly reports `error: false`; missing or contradictory
  status proof is failed closed
- kind: `full`, `differential`, `incremental`
- timestamps from `timestamp.start` and `timestamp.stop`
- WAL range from `archive.start`, `archive.stop`, `lsn.start`, and `lsn.stop`
- PostgreSQL version and system identifier from the stanza `db` metadata
- backup chain metadata from `prior` and `reference-total`

Implemented provider validation:

- optional `pgbackrest check` when `provider.pgbackrest_check.enabled` is true
- optional command flags for `--no-archive-check`,
  `--no-archive-mode-check`, and `--archive-timeout=<seconds>`
- `--no-archive-check` and `--no-archive-mode-check` are individually
  supported but rejected together before preflight because pgBackRest does not
  accept the mode-check option after archive checking is disabled
- disabled by default because `pgbackrest check` validates archive
  configuration and may force PostgreSQL WAL/archive activity on the checked
  host
- disabling the archive check does not guarantee repository-only operation;
  when the configured stanza points to PostgreSQL, use a source-side check or
  leave this validation disabled on an isolated restore runner
- optional `pgbackrest verify --set=<backup-label> --output=text` when
  `provider.pgbackrest_verify.enabled` is true; because selected-backup
  verification was added in pgBackRest 2.55, preflight requires `>=2.55.0`
  only for this enabled feature
- optional verify flags for `output`, `verbose`, `timeout`, and
  `redact_values`
- disabled by default because `pgbackrest verify` reads repository backup and
  archive files and may be expensive on large backup sets; `pgbackrest check`
  alone is not selected-backup proof, so a current full drill stops at
  `catalog_validation` unless `pgbackrest verify --set` is enabled and passes

Implemented restore planning:

- local target `pgbackrest restore --set=<backup-label>
  --pg1-path=<target-data-dir> --reset-pg1-host` command step; resetting a
  configured remote `pg1-host` is mandatory for the local restore target
- stanza validation from adapter config and catalog-derived provider IDs
- PITR flags mapped from the canonical recovery target: `--type=time`,
  `--type=lsn`, `--type=xid`, `--type=name`, `--type=immediate`,
  `--target=<value>`, `--target-timeline=<timeline>`,
  `--target-exclusive`, and `--target-action=pause`
- canonical RFC3339 timestamps are converted to PostgreSQL's space-separated
  UTC timestamp form before pgBackRest writes `recovery_target_time`
- optional `pg_verifybackup` restore check when `restore.verify_backup.enabled`
  is true and the restored data directory contains a PostgreSQL backup
  manifest
- `restore.verify_backup.profile: strict` enables `--exit-on-error`

Initial value:

- repository verification
- restore drill with provider evidence
- PITR target profiles

## pg_probackup

Initial discovery command:

- `pg_probackup show -B <backup-dir> [--instance=<instance>] --format=json`

Implemented normalization:

- provider ID: `<instance>/<backup-id>`
- status: `OK` and `DONE` are available; running/merge/delete states are
  transitional; `CORRUPT` and `ORPHAN` are invalid; `ERROR` is failed
- kind: `FULL` is full, `DELTA` is delta, and `PAGE`/`PTRACK` are incremental
  while the native mode remains in metadata
- timestamps: `start-time`, `end-time`, and `end-validation-time`
- WAL range: `start-lsn`, `stop-lsn`, and `current-tli`
- PostgreSQL and pg_probackup versions, compression, checksum, size, and
  recovery metadata
- `primary_conninfo` is deliberately excluded from normalized metadata

Implemented provider validation:

- optional `pg_probackup validate -B <backup-dir> --instance=<instance>
  -i <backup-id>` when `provider.pg_probackup_validate.enabled` is true
- canonical recovery target options are passed to validation, proving the
  selected backup chain against the same target intended for restore
- optional full WAL archive validation, block-validation skipping, thread
  count, timeout, and redaction controls
- disabled by default because explicit validation can be expensive; the
  restore command still retains pg_probackup's default pre-restore validation,
  but a current full drill stops at `catalog_validation` unless explicit
  selected-backup `validate` is enabled and passes

Native validation creates locks in the selected backup chain and can persist
backup status and other validation metadata. This includes the validation
performed by the native restore command. Read access sufficient for `show`
is therefore not sufficient for a full drill. Provision the required scoped
writes with the repository owner; pgdrill neither changes ownership to obtain
them nor rolls back these native writes during target cleanup.

Implemented restore planning:

- local target `pg_probackup restore -B <backup-dir> --instance=<instance>
  -i <backup-id> -D <target-data-dir>` command step
- instance consistency checks across configuration, canonical cluster name,
  and provider-scoped backup ID
- PITR flags mapped from the canonical recovery target:
  `--recovery-target=latest|immediate`, `--recovery-target-time`,
  `--recovery-target-lsn`, `--recovery-target-xid`,
  `--recovery-target-name`, `--recovery-target-timeline`,
  `--recovery-target-inclusive`, and `--recovery-target-action=pause`
- canonical RFC3339 timestamps are converted to PostgreSQL's space-separated
  UTC timestamp form before validation or restore; pg_probackup 2.x accepts
  only whole-second targets, so fractional timestamps fail before mutation
- optional `pg_verifybackup` restore check against the restored data directory
  before PostgreSQL startup

Initial value:

- backup-chain discovery
- opt-in native checksum and WAL validation
- local restore drill with PITR evidence
