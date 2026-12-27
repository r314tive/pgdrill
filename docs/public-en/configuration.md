# Configuration

pgdrill accepts strict YAML or JSON. Unknown fields, extra documents, duplicate
JSON members, and inapplicable parameters are rejected before repository or
target access.

Durations are scalar values such as `30s`, `20m`, or `6h`; objects and lists
are rejected. Null and empty durations mean zero: operation timeouts use their
defaults, while optional RTO/RPO and backup-age limits are disabled. Set explicit
nonzero policy durations when these limits are required.

## Create a starter

```sh
pgdrill sample-config -provider pgbackrest -output ./pgdrill.yaml
```

Choose `wal-g` (the default), `barman`, `pgbackrest`, or `pg_probackup`.
`-output` creates a private file in an existing directory without overwriting
any existing path, including a symbolic link. Without it, or with `-output -`,
the command writes YAML to stdout. It does not run provider commands or create
a restore target. Check `sample-config -h`: older archives may lack these flags.

| Provider | Review these repository fields | Selected-backup validation |
| --- | --- | --- |
| `wal-g` | `provider.env.WALG_FILE_PREFIX` or provider-native settings | `wal_verify`, scope `selected_backup` |
| `barman` | `provider.config_path`, `provider.server` | Built-in modern `show-backup` identity/status check |
| `pgbackrest` | `provider.config_path`, `provider.stanza`, `provider.repo` | Selected-set `pgbackrest_verify` |
| `pg_probackup` | `provider.backup_dir`, `provider.instance` | `pg_probackup_validate` without skipping block validation |

The starters enable the selected-backup validation required by current native
drills. Barman also runs its standard `check` and `check-backup`; the starter
does not enable optional manifest generation or manifest verification. The
pgBackRest starter does not enable source-interacting `check`. Existing config
defaults are unchanged. These checks may read substantial repository data
during `run`, never during `sample-config`.

Replace the paths, `target.env.PGUSER` and `PGDATABASE` (both initially
`postgres`), probes and sample policy limits before execution. `select true`
only tests SQL execution, not application correctness. Relative paths resolve
from the process working directory, not the config file's directory. Prefer
absolute paths in scheduled jobs. A write failure can leave an incomplete
private file; inspect it before retrying. There is no automatic overwrite.

## Structure

```yaml
cluster:
  name: production-main

provider:
  type: wal-g
  timeout: 30m
  wal_verify:
    enabled: true
    scope: selected_backup
  env:
    WALG_FILE_PREFIX: /backups/postgresql/production-main

target:
  type: local
  work_dir: /var/lib/pgdrill/work/production-main
  remove_work_dir: true
  env:
    PGUSER: postgres
    PGDATABASE: postgres

restore:
  timeout: 6h
  verify_backup:
    enabled: false

recovery:
  target: latest

policy:
  maximum_rto: 2h
  maximum_backup_age: 24h
  require_recovery_target: true
  require_cleanup: true

probes:
  - type: pg_isready
    timeout: 10s
  - type: sql
    name: boolean_smoke
    query: "select true"
    expect_true: true
    timeout: 10s

report:
  format: json
  path: /var/lib/pgdrill/reports/production-main/current.json
```

This illustrates the structure; it is not a ready production config.

## Cluster

`cluster.name` is the stable logical identity of the source. Do not generate a
random name for every run: it is retained in evidence and history comparisons.

## Provider

`provider.type` selects one adapter: `wal-g`, `barman`, `pgbackrest`, or
`pg_probackup`. Provider-specific fields and executable paths are described in
[Providers](providers.md).

Do not place credentials in YAML. Use the environment, a mounted secret,
workload identity, or an existing provider credential file. Every variable
injected into the execution environment needs the narrowest practical scope.

## Backup selection and recovery target

Selection answers “which base backup starts recovery”; the recovery target
answers “at which point recovery must stop.”

The canonical model includes:

- `latest`;
- `immediate`;
- an RFC3339 timestamp with timezone;
- LSN;
- XID;
- a named restore point;
- optional timeline and inclusive parameters where applicable.

Local adapters validate target applicability before mutation. The CloudNativePG
path currently accepts plain `latest` only; it rejects other targets before
creating Kubernetes resources. Presence in the canonical model is not a field
compatibility claim for every provider and version combination.

PITR requires both a suitable base backup and a continuous, available WAL
chain. Catalog metadata alone does not prove that chain.

## Target

`pgdrill run` uses `target.type: local`. `work_dir` must be separate and
disposable. The local target checks ownership markers, symlinks, permissions,
and process identity. With `remove_work_dir: true` it also requires proven
removal of the owned work directory; with `false` the cleanup contract stops
PostgreSQL but may retain the directory for inspection.

CloudNativePG uses separate `target manifest` and `target verify` commands, not
local `run`. See [Restore targets](targets.md).

Local `run` replaces restored authentication rules with an attempt-owned HBA
that trusts loopback only. Set `target.env.PGUSER` and, when needed,
`target.env.PGDATABASE` to identities present in the restored cluster. The same
versioned connection URI is used by recovery proof and every built-in probe;
no password is required for this local trust path.

## Timeouts

Set per-operation deadlines instead of one unbounded external timeout:

- provider catalog and validation;
- restore;
- PostgreSQL startup;
- each probe;
- cleanup and finalization;
- a scheduler deadline longer than the internal lifecycle.

A timeout produces failed or aborted evidence. It does not allow the caller to
assume that an operation completed in the background.

## Probes

A minimum profile normally includes readiness and at least one data check.
Available probes include `pg_isready`, an SQL assertion, `pg_amcheck`, and
`pg_dump` profiles. Measure probe cost on representative volume.

## Policy

Policy turns observations into explicit verdicts:

- maximum RTO;
- maximum RPO;
- maximum backup age;
- required recovery-target proof;
- required cleanup proof.

A missing measurement is `unknown`, not an automatic `passed`.

## Report

The report path must be private, durable, and outside `work_dir`. Repeated runs
should use history or external immutable storage; otherwise `current.json`
replaces the previous terminal report.

## Validation before execution

```sh
pgdrill doctor -f /etc/pgdrill/cluster-a.yaml -format json
pgdrill catalog list -f /etc/pgdrill/cluster-a.yaml -format json
```

Do not treat successful YAML parsing as the only config gate: `doctor` also
checks semantic and executable-version contracts.
