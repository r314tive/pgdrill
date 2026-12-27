# Product overview

## Problem

A successful backup job proves only that one backup operation completed under
the provider's rules. It does not prove all of the following:

- the selected backup is readable now;
- the required WAL is available through the requested recovery point;
- restore commands are compatible with the current versions;
- PostgreSQL starts after restoration;
- the restored data passes agreed checks;
- recovery satisfies the stated RTO and RPO;
- a temporary target is cleaned up without affecting unowned resources.

pgdrill turns these questions into one bounded, repeatable recovery drill with
a machine-readable result.

## Model

| Component | Responsibility |
| --- | --- |
| Provider adapter | Reads the catalog, validates the selected backup, and builds a provider-specific restore plan. |
| Restore target | Owns disposable storage and the restored PostgreSQL runtime. |
| Recovery target | Defines `latest`, timestamp, LSN, XID, or another supported stop point. |
| Probe | Checks readiness, an SQL assertion, amcheck, or dump behavior on the restored database. |
| Recovery policy | Compares evidence with RTO, RPO, backup-age, recovery-target, and cleanup requirements. |
| Evidence sink | Persists the terminal report, command evidence, checkpoints, and optional history. |

Providers remain at the system boundary. Core does not interpret a provider's
internal backup format or transfer data in place of WAL-G, Barman, pgBackRest,
or pg_probackup.

## Execution modes

### Full local drill

`pgdrill run` supports `target.type: local`. It selects a backup, restores it
into an attempt-owned directory, starts PostgreSQL, proves the recovery target,
runs probes and configured cleanup, then evaluates policy.

### CloudNativePG verification

Kubernetes verification uses the separate `pgdrill target verify` command.
Resources are created only after explicit `-confirm-create`, carry ownership
labels, and pass through a guarded cleanup lifecycle. This is not the same
execution path as local `run`.

## Meaning of passed

`passed` applies only to the facts of one attempt:

- one backup ID;
- one recovery point;
- exact provider, PostgreSQL, and pgdrill versions;
- one restore target and its capacity;
- one probe set and policy;
- one execution time.

It does not mean that every backup is recoverable, that a production RTO is
guaranteed, or that the whole application is correct. See
[Recovery claim](concepts/recovery-claim.md).

## Out of scope

- creating backups or a WAL archive;
- provider retention;
- repairing a damaged backup;
- automatically changing production PostgreSQL;
- generic remote-shell orchestration;
- storing customer credentials;
- a persistent scheduler or hosted control plane in the current engine;
- guarantees about data not covered by an explicit probe.
