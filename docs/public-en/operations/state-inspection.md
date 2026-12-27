# Controller and executor diagnostics

`pgdrill state inspect` reads existing controller and executor metadata. It is
for integrations using these stores, not a prerequisite for a local recovery
drill. The controller and executor remain an integration foundation: this
command does not provide a daemon, scheduler, authenticated API, or deployment
installer. A normal `pgdrill run` does not create these stores; inspect its
report and [history](scheduling.md) instead.

This command is included in `v0.3.0-alpha.32` and absent from `v0.3.0-alpha.29`.
See [installation](../installation.md) for the exact build identity and
distribution boundary. Renaming an older binary does not add schema support.

## Before inspection

1. Identify the actual state directories used by the integration. There is no
   default controller or executor path. Use absolute local paths, not `PGDATA`,
   a backup directory, or the engine's history directory.
2. Stop the process owning each requested store through that integration's
   shutdown procedure. Do not kill a PostgreSQL process merely to read metadata.
   Store-lock release alone does not prove that child processes or targets stopped.
   An integration reporting unproven worker shutdown must terminate its owning
   process before reopening state; do not bypass this by deleting lock files.
3. Run as the store owner. Roots and files must retain their private permissions
   (`0700` directories and `0600` files on Unix, private ACLs on Windows).
   Do not broaden permissions, recreate lock files, or repair state to make
   inspection pass.

The controller directory must already contain `controller.db` and
`.controller.lock`. The executor directory must already contain `executor.db`
and `.executor.lock`. The locks are held in shared mode during inspection;
normal owners hold them exclusively. Two simultaneous inspectors may coexist.

## Run

Replace these example paths with the integration's real directories. Either
source can be omitted.

```sh
pgdrill state inspect \
  -controller /var/lib/pgdrill/controller \
  -executor /var/lib/pgdrill/executor \
  -timeout 30s
```

For structured output:

```sh
pgdrill state inspect \
  -executor /var/lib/pgdrill/executor \
  -format json -limit 100
```

Inspection performs SQLite integrity, foreign-key, schema, migration-metadata,
and domain verification before returning data. The entire source is verified,
not just the requested acknowledgement page. It also hashes the full database
file while retaining the read transaction. Cost grows with retained state; the
page limit bounds output, not verification time or memory. Increase the timeout
only after ruling out a still-running owner. This is not a monitoring poll.

Controller schemas 1–12 and executor schemas 1–11 are accepted without
migration. Fields not represented by a historical schema are omitted. An
absent field is not evidence of an empty or healthy subsystem.

## Interpret the result

The JSON envelope is `pgdrill.state-inspection/v1`. It contains the requested
`controller` and/or `executor` object and an `attention` array.

| Field or condition | Meaning |
| --- | --- |
| `database_id`, `journal_id`, `executor_id` | Stored identities for correlation. Not authentication. |
| `state_schema` | On-disk schema read without upgrade. |
| `source_sha256` | SHA-256 of that database file during the verified read. Not a signature or approval token. |
| Controller `assignment_epoch` | Current content-bound assignment epoch, where the schema has restore-gate state. |
| `restore_gate` | Latest stored restore boundary, its completion time if any, and ordered requirements. No gate in a historical schema does not establish readiness. |
| Controller `attempts` | Counts of stored states, not observations of live processes. |
| Executor `startup` | Stored phase and generation, preserved by inspection. `acquiring` retains a pending assignment request and cannot authorize workers. Even `supervising` does not prove that a process is alive. |
| `pending_heartbeats`, pending claim, pending acknowledgements | Durable unfinished work or delivery. Pending alone is not a recovery failure. |
| `unavailable_after_restore` | A different restored controller epoch could not substantiate the executor's retained outcome. Its delivery is closed, but the disagreement still requires investigation. |

`attention` currently reports `restore_gate_pending`,
`attempt_reconciliation_required`, and `outcome_unavailable_after_restore`, with
a scope and count. An empty array means none of these stored conditions was
found. It is not an all-clear for execution, PostgreSQL, or cleanup.

An unavailable-outcome item includes the original database, epoch, stream,
claim sequence, acknowledgement and outcome digest, plus the negative receipt
and its controller epoch. These identify what must be compared; the command
does not clear the condition, resend work, or infer which snapshot is newer.

When both sources are requested, they are verified **separately and sequentially**.
The report does not prove that they are a matching pair, mutually consistent,
or observed at the same instant. If either source fails, no partial report is
written. Assignment configuration, raw evidence, SQL output, and operator
free-text reasons are not included. Treat IDs and operational metadata as
internal information when sharing the report.

## More than one page

`executor.acknowledgements.items` contains only pending and unavailable outcomes,
ordered by claim ID. Accepted and retired receipts are excluded. Counts cover
the whole snapshot, not just the page.

If `next_after_claim_id` is present, pass its exact value as `-after-claim` on
the next call, keeping the same executor path and page size. Continue until it
is absent. Each call takes a new snapshot. Compare `source_sha256` across pages
and restart the export if it changes; pages are not an atomic export or a
cross-store reconciliation proof.

## Refusals and next actions

| Failure | Action |
| --- | --- |
| Lock wait or deadline exceeded | Check the owning process and its shutdown status. Do not remove its lock. |
| Missing directory, database, or lock | Verify the path and integration's installation/restore state. The inspector intentionally does not initialize it. |
| Pending restore marker | Preserve the marker and rollback artifacts. Complete the integration's existing restore recovery procedure before inspection. |
| SQLite `-journal`, `-wal`, or `-shm` sidecar, or WAL-format header | Preserve all files together. Inspection will not replay, checkpoint, or delete them. Use the owning component's recovery procedure; do not delete a sidecar to bypass this check. |
| Unsupported schema | Use a build that supports that exact schema. No automatic downgrade or migration occurs. |
| Invalid permissions, symlink, changed path, or corruption | Preserve the state and collect the error for investigation. Do not edit rows or widen access to obtain a successful report. |

Exit `0` means all requested metadata passed verification and output succeeded,
even when attention is required. Exit `1` is inspection/output failure,
including its deadline; `2` is invalid usage; `130` is interruption.

No provider commands, PostgreSQL connections, engine execution, target
observations, mutation, restore, cleanup, entitlement decisions, or network
requests are performed. The command supplies diagnostic facts, not permission
to restart or delete anything.
