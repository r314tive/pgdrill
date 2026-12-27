# Providers

A provider adapter reads metadata and builds a restore plan without changing
the provider's native backup format.

## Common fields

| Field | Purpose |
| --- | --- |
| `provider.type` | `wal-g`, `barman`, `pgbackrest`, or `pg_probackup`. |
| `provider.binary` | Trusted executable; when omitted, the native name is resolved through `PATH`. Use an absolute path in a deployment. |
| `provider.env` | Additional provider-process environment. Prefer the deployment secret mechanism for credentials. |
| `provider.work_dir` | Process working directory; this is not the disposable `target.work_dir`. |
| `provider.timeout` | Catalog and ordinary-check deadline; default `30m`. |
| `provider.redact_values` | Additional literal redactions. A config containing those values is sensitive and is not a credential store. |

Provider identity uses dedicated fields: `server` and optional `config_path`
for Barman; `stanza`, optional `config_path`, and `repo` for pgBackRest; and a
required `backup_dir` plus optional `instance` for pg_probackup.

## WAL-G

The adapter lists backups with `backup-list --detail --json`. WAL-G reads
credentials and the repository location from its environment.

For a full recovery drill enable `provider.wal_verify.enabled` and set
`provider.wal_verify.scope` to `selected_backup`. WAL verification is off
by default. Without it, a full drill stops at `catalog_validation` before
preparing the restore directory.

The `current_cluster` scope checks WAL relative to the current source
cluster. It cannot establish WAL continuity for the selected backup.

## Barman

- profile: `modern_json`;
- catalog and selected-backup validation use JSON-capable commands;
- the restore plan uses the modern `barman restore` protocol;
- `provider.server` is a required immutable identity.

Protocol admission and field validation are distinct: an admitted command
range does not mean that every version in that range passed a real drill.

Expensive `barman generate-manifest` and `verify-backup` operations are enabled
separately through `provider.barman_generate_manifest.enabled` and
`provider.barman_verify_backup.enabled`; both default to `false`.

Modern validation always invokes `check`, `check-backup`, then `show-backup`.
`check` can contact the PostgreSQL and SSH endpoints in Barman's configuration.
`check-backup` persists backup status; it is not read-only catalog discovery.
When enabled, `generate-manifest` also writes into the selected backup.
Review these permissions with the repository owner before running a drill.
See [Barman checks](https://docs.pgbarman.org/release/3.13.2/user_guide/commands.html#barman-check)
and [backup status updates](https://docs.pgbarman.org/release/3.10.1/#check-backup).

## pgBackRest

- catalog and metadata: `info --output=json`;
- provider validation may use `check` with explicit options;
- the restore plan maps the canonical recovery target into pgBackRest;
- stanza and repository options must belong to the deployment under test.

`provider.pgbackrest_check.enabled` and `provider.pgbackrest_verify.enabled`
default to `false`: these commands may read substantial repository data, and
`check` can interact with source PostgreSQL in some configurations.
When `pgbackrest_verify` is enabled, preflight requires pgBackRest `>=2.55.0`
because only this feature uses selective `verify --set`.

## pg_probackup

- catalog: JSON `show` output;
- instance and backup directory are part of provider identity;
- restore and validation use native pg_probackup commands;
- version and topology claims are limited to retained compatibility cells.

Full selected-chain validation is enabled with
`provider.pg_probackup_validate.enabled`; the default is `false`. WAL
validation, block-validation skipping, and thread count remain explicit
options in that section.

Native `validate` needs to create backup lock files and update backup metadata,
including status, for the selected chain. A read-only catalog mount can allow
`show` but fail validation. Coordinate these writes with the repository owner;
do not disable selected-chain validation or change repository ownership just
to bypass a permissions error. Native restore can also perform validation.

## Common rules

1. Configure an absolute trusted path to the provider binary.
2. Do not replace native version output with a wrapper.
3. Run `doctor` under the same identity and environment as scheduled runs.
4. Catalog discovery must be read-only with respect to source data.
5. Provider success does not replace PostgreSQL probes or cleanup evidence.
6. Do not mix credentials or repository paths from different clusters in one
   config.

Catalog access does not establish permission to run every provider operation.
Separate backup/WAL payload access from provider metadata, lock, log and cache
paths. The [deployment boundary](operations/deployment.md) applies to all of
them; pgdrill does not provision these permissions or roll back native metadata
changes during target cleanup.
