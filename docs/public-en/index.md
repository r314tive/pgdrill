# pgdrill

Which backup did we restore? Where did replay stop? How long did it take?
What data did the application see?

The demo commits rows 101 and 102 after the backup, then restores to a
timestamp between the commits. PostgreSQL can accept connections even
when replay stops early. SQL must find row 101 and exclude row 102.

This is pre-1.0 software. [Build the CLI](installation.md) and try
`make demo` in an isolated environment.

## Choose your path

<div class="grid cards" markdown>

-   :material-database-check-outline: **I am running pgdrill for the first time**

    ---

    Prepare an isolated restore target, run preflight, select a backup, perform
    a physical restore, and inspect the report.

    [:octicons-arrow-right-24: Run a first drill](first-drill.md)

-   :material-transit-connection-variant: **I am checking compatibility**

    ---

    Match the PostgreSQL version, backup provider, platform, and recovery target
    to the exact observations behind the current claims.

    [:octicons-arrow-right-24: Open the matrix](reference/compatibility.md)

-   :material-shield-check-outline: **I operate the deployment**

    ---

    Define permissions, capacity, scheduling, retention evidence, monitoring,
    and interrupted-attempt recovery.

    [:octicons-arrow-right-24: Open the operator guide](operations/deployment.md)

</div>

## What pgdrill does

```text
backup catalog -> deterministic selection -> disposable restore
               -> PostgreSQL start -> recovery proof + probes
               -> configured cleanup -> policy -> validated evidence
```

pgdrill orchestrates existing tools:

- WAL-G;
- Barman;
- pgBackRest;
- pg_probackup;
- `pg_verifybackup`, `pg_isready`, `pg_amcheck`, `pg_dump`, and SQL probes;
- CloudNativePG restore verification through a separate guarded lifecycle.

It does not create a proprietary backup format, replace retention, or treat a
file's presence or a successful backup-tool exit code as proof of
recoverability.

## Shortest safe path

1. Verify the checksum and `pgdrill version`.
2. Prepare a dedicated identity and disposable target.
3. Create and review a [provider-specific configuration](configuration.md).
4. Run `pgdrill doctor`.
5. Run `pgdrill catalog list`.
6. Record the recovery claim and cleanup boundary before `pgdrill run`.
7. After the run, inspect the terminal report as well as the process exit code.

## Where restoration runs

The engine runs inside the selected infrastructure boundary. Backup data and
the restored PostgreSQL instance do not need to be sent to an external control
plane. The current engine is CLI-first and does not require SaaS or a web UI.

## Core documents

| Task | Document |
| --- | --- |
| Understand the product boundary | [Overview](overview.md) |
| Install and verify the binary | [Installation](installation.md) |
| Run the first drill | [First drill](first-drill.md) |
| Configure a provider, target, and policy | [Configuration](configuration.md) |
| State a defensible recovery claim | [Recovery claim](concepts/recovery-claim.md) |
| Inspect reports and evidence | [Reports and evidence](evidence.md) |
| Diagnose a stopped run | [Troubleshooting](operations/troubleshooting.md) |
| Check a version boundary | [Compatibility](reference/compatibility.md) |
