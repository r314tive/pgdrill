# Local Barman Integration Drill

This test creates a real PostgreSQL source, a Barman local-rsync repository,
and a separate pgdrill local restore target in one disposable Linux container.
Barman 3.19.1 and PostgreSQL 18.4 are the defaults. Barman 3.13.3 and
additional exact PostgreSQL profiles are available for bounded compatibility
checks. It is a developer compatibility gate, not an operator demo or a
production topology claim.

The scenario:

1. initializes a checksummed source cluster with file archiving and installs
   `amcheck` before the backup;
2. inserts 100 rows and takes a real Barman local-rsync full backup;
3. commits row 101 only after the base backup and archives its WAL segment;
4. runs `pgdrill doctor` and catalog discovery;
5. requires Barman `check`, `check-backup`, `show-backup`,
   `generate-manifest`, and `verify-backup` checks;
6. runs `barman restore --get-wal` into an independent target, appends a
   pgdrill-owned direct `barman get-wal` recovery command, and starts the target
   on another port;
7. requires readiness, the 101-row WAL sentinel, `pg_amcheck`, schema dump,
   recovery policy, and owned cleanup to pass;
8. records an exact timestamp, commits row 102 after it, archives that WAL,
   and requires a second restore to retain row 101 while excluding row 102.

## Run

Prerequisites are Docker, Git, and the Go toolchain pinned by `.go-version`.

```sh
make test-integration-barman
PGDRILL_INTEGRATION_POSTGRES_VERSION=17.10 make test-integration-barman
PGDRILL_INTEGRATION_BARMAN_VERSION=3.13.3 \
  PGDRILL_INTEGRATION_POSTGRES_VERSION=17.10 \
  make test-integration-barman
```

The first preparation builds a provider runtime from the immutable PostgreSQL
base in `Dockerfile` and exact Barman, python3-barman, and rsync package
versions. That image build uses the configured Debian and PGDG repositories.
The resulting definition hash and image ID are recorded. The actual drill has
no network, runs as UID 999 with all Linux capabilities dropped and a read-only
root filesystem, and uses disposable tmpfs state.

Each run writes latest and timestamp-PITR reports, doctor/catalog output,
PostgreSQL and Barman logs, package and runtime inventories, operation
checkpoints, the validated history attempt/list/full-verification views, an
archive of the raw private history store, and recursive checksums under the
ignored `.cache/integration/barman/runs/<timestamp>/` directory. Alternate
PostgreSQL and Barman versions use isolated cache subtrees. An explicit
`PGDRILL_INTEGRATION_BARMAN_IMAGE` override must already exist locally; the
runtime still refuses unexpected Barman or PostgreSQL versions and records the
override.

A dirty source tree uses a direct developer binary with `dirty` version and
commit metadata. A clean tree builds one deterministic release archive,
extracts the exact archived binary, and records both archive and binary
SHA-256 values. Only a reviewed clean-candidate run can be promoted into
`compatibility/evidence`.

Supported target architectures are `linux/amd64` and `linux/arm64`. By
default the target matches the Docker daemon; `PGDRILL_INTEGRATION_TARGET_ARCH`
selects an explicit architecture when Docker emulation is available.
`PGDRILL_INTEGRATION_VERSION` binds a clean candidate version.
`PGDRILL_INTEGRATION_POSTGRES_VERSION` accepts `14.23`, `15.18`, `16.14`,
`17.10`, `18.3`, or `18.4`. `PGDRILL_INTEGRATION_BARMAN_VERSION` accepts
`3.13.3` or `3.19.1`; the older profile fails closed on PostgreSQL 18.

## Scope Boundary

This test covers one same-host local-rsync full backup, file-based WAL
archiving, latest recovery, inclusive timestamp PITR with a proved
before/after transaction boundary, and one container boundary. It does not
establish SSH/remote-server behavior, streaming archiving, cloud storage,
incremental backups, other PITR targets, multi-host isolation, production RTO,
or customer readiness.
