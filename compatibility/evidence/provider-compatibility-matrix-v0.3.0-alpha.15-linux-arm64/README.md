# Provider compatibility matrix / pgdrill v0.3.0-alpha.15 / Linux arm64

## Validated Scope

On 2026-08-12, a clean checkout of pgdrill `v0.3.0-alpha.15` at commit
`86edac84934de470e71234dde2390359099c82cf` completed all 13 pinned native
Linux arm64 compatibility cells. The candidate archive was built with the
repository-pinned Go 1.26.5 toolchain and has SHA-256
`d3da5c5590880c48005b83b7179e514f1c4c9aeb73d48c9394d919c27339fc50`.

Every cell created a checksummed PostgreSQL cluster and a real full backup,
committed and archived a post-backup transaction, restored the backup, replayed
that transaction, and passed readiness, SQL, `pg_amcheck`, schema-only
`pg_dump`, policy, and owned-cleanup checks. Every cell also created a later
transaction and proved an inclusive timestamp recovery retained the boundary
transaction while excluding the later one.

The campaign exercised:

- WAL-G 3.0.8 with PostgreSQL 14.23, 15.18, 16.14, 17.10, and 18.4;
- WAL-G 3.0.7 with PostgreSQL 17.10 using `wal_verify.current_cluster`;
- Barman 3.13.3 and 3.19.1 with PostgreSQL 17.10 and 18.4 respectively;
- pgBackRest 2.55.1 and 2.58.0 with PostgreSQL 17.10, plus 2.59.0 with 18.4;
- pg_probackup 2.5.15 and 2.5.16 with PostgreSQL 17.10 and 18.4 respectively.

WAL-G cells additionally killed an in-progress drill, reconciled the owned
target from durable checkpoints, and completed a clean retry. Barman cells
proved provider-native catalog and backup checks, generated and verified the
PostgreSQL backup manifest, and used pgdrill's explicit `get-wal` recovery
handoff. pgBackRest cells passed `check` and `verify`; pg_probackup cells passed
native backup and WAL validation.

Retained files:

- `metadata.txt`: campaign scope, clean-tree state, commit, toolchain, and result
- `summary.tsv`: all 13 exact cells and their exit statuses
- `<cell>/report.json`: passed latest-recovery terminal report
- `<cell>/pitr-report.json`: passed timestamp-PITR terminal report
- `<cell>/runtime.txt`: archive, binary, image, architecture, and tool identities
- `<cell>/source-state.txt`: source transaction, WAL, and backup boundaries
- WAL-G `<cell>/killed-report.json`, `recovery-plan.json`, and
  `recovery-result.json`: interrupted-attempt reconciliation evidence
- `SHA256SUMS`: checksums for every other retained file in this bundle

This is functional evidence from disposable, network-isolated, local
repositories on one native Linux arm64 Docker daemon. It does not establish
cloud/object storage, remote repositories, incremental or differential backup
modes, tablespaces, non-timestamp PITR targets, cross-major restore, native
Linux amd64 behavior, production scale/RTO, or customer readiness. Provider
versions between the exact observed points are not implied. The candidate
archive was checksummed but was not a published or signed release asset.
