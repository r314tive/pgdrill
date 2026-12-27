# Integration Tests

This tree contains reproducible developer tests that execute real external
tools. It is intentionally separate from both product code and presentation
infrastructure:

- `internal/**` tests exercise Go contracts, fixtures, and controlled fakes.
- `test/integration/**` creates disposable local systems and proves real tool
  interoperability.
- `demo/**` provisions an operator-facing environment for a technical session.
- `compatibility/evidence/**` retains reviewed observations that support an
  exact compatibility claim.

An integration pass is not automatically compatibility evidence. Promote a
result only after binding it to a clean release-candidate commit, reviewing the
scope and artifacts, and updating the compatibility matrix deliberately.

The optional [systemd lifecycle rehearsal](scheduling/README.md) tests the
archive's recurring-operation examples in a separate disposable KinD node.
It covers invocation identity, stale reports after early failure, overlapping
triggers, cancellation, deadlines and retry. It is not included in the normal
provider matrix and does not establish native-host scheduling compatibility.

The tests may download pinned public tool artifacts and container images during
preparation. The actual drill runs without external network access whenever the
provider permits it. The WAL-G S3 profile uses only a disposable internal
Docker network between PostgreSQL, WAL-G, MinIO, and MinIO Client containers.
The WAL-G binary does not depend on the PostgreSQL major, so its exact
version/OS/architecture asset uses a shared cache below the WAL-G cache root.
Every reuse is verified against its pinned SHA-256 before the binary is mounted
into a drill, and a multi-major matrix downloads that upstream asset at most
once.

Host-side release-candidate binding, Docker isolation defaults, and artifact
checksumming live in `lib/runtime.sh`. Provider setup, backup semantics,
restore commands, and acceptance assertions stay in their scenario directory.
`lib/history.sh` performs only CLI-level acceptance: every successful scenario
requires a readable full attempt, a terminal `run_finished` event, a passed
terminal report, the exact expected attempt count, a clean full-store
`history verify`, and an inspectable archive of the private local history
store. The artifact-producing CNPG scenario additionally requires a clean
full-blob `artifact verify` against that history scope and a future-cutoff GC
plan with zero candidates.

By default, a clean checkout produces and executes a deterministic release
archive from `HEAD`. Native scenarios can instead consume an existing Linux
archive by setting all of:

- `PGDRILL_INTEGRATION_RELEASE_ARCHIVE`
- `PGDRILL_INTEGRATION_RELEASE_ARCHIVE_SHA256`
- `PGDRILL_INTEGRATION_VERSION`
- `PGDRILL_INTEGRATION_COMMIT`

For source-built runs, the build and the `go` entry in `runtime.txt` use the
same toolchain selected from `.go-version`. The Go entry describes the build
toolchain's host platform; `build_target` identifies the tested binary's
platform. Supplied-archive runs record `go=not-used-supplied-release-archive`
and do not invoke Go. This entry is not a substitute for verifying the
archive's provenance and binary build metadata.

The runtime rejects an archive whose filename, architecture, checksum, version,
or full commit binding is inconsistent. The operator-facing wrapper for this
mode is documented under [demo/local](../../demo/local/README.md).

Native scenarios target the Docker daemon architecture by default. Set
`PGDRILL_INTEGRATION_TARGET_ARCH=amd64` or `arm64` to exercise another
architecture when the daemon has the corresponding emulation support. The
harness builds and runs every binary and provider image for that exact target
and records both the daemon architecture and `build_target` in `runtime.txt`.
An immutable platform-specific base-image manifest is selected and locally
verified before `--pull never` execution.
An emulated observation proves functional interoperability at that
Linux/architecture point; it is not native-hardware performance or RTO
evidence.

Native provider scenarios use PostgreSQL 18.4 by default. The harness also
retains exact fail-closed profiles for every PostgreSQL major supported by the
upstream project as of this harness revision, plus PostgreSQL 18.3 for
historical evidence reproduction:

```sh
PGDRILL_INTEGRATION_POSTGRES_VERSION=14.23 make test-integration-walg
PGDRILL_INTEGRATION_POSTGRES_VERSION=17.10 make test-integration-barman
```

`PGDRILL_INTEGRATION_POSTGRES_VERSION` accepts exactly `14.23`, `15.18`,
`16.14`, `17.10`, `18.3`, or `18.4`. Every provider checks the actual server
and client versions inside the container before repository mutation.
Alternate PostgreSQL and provider versions use separate cache subtrees so
their artifacts and latest-run pointers cannot overwrite the default profile.

The provider harnesses accept only these exact native tool versions:

| Provider | Default | Additional pinned profiles |
| --- | --- | --- |
| WAL-G | `3.0.8` | none |
| Barman | `3.19.1` | `3.13.3` on PostgreSQL 14-17 |
| pgBackRest | `2.59.0` | `2.55.1`, `2.58.0` |
| pg_probackup | `2.5.16` | `2.5.15` on PostgreSQL 14-17 |

Use the bounded matrix targets instead of constructing ad hoc combinations:

```sh
make test-integration-current-matrix
make test-integration-postgresql-current-majors
make test-integration-provider-versions
make test-integration-compatibility-matrix
```

The full matrix contains 12 unique positive recovery cells. It requires a clean worktree by
default, continues after an individual cell failure, and writes per-cell logs,
metadata, and `summary.tsv` under `.cache/integration/matrix/`. Set
`PGDRILL_INTEGRATION_REQUIRE_CLEAN=false` only for local harness development;
that output is ineligible for retained compatibility evidence. List cells
without Docker execution with
`test/integration/native-matrix.sh --list <scope>`.

[`native-matrix.tsv`](native-matrix.tsv) is the single structured definition
for the runner, shell regression tests, and retained-evidence importer. A
matrix change must update this file rather than duplicating cells in shell or
Go. A successful CI artifact is still temporary test output until
`make compatibility-retain-native` validates its exact metadata and reports,
copies the bounded evidence subset, and updates the reviewed matrix.

Current scenarios:

- [WAL-G with filesystem or S3-compatible storage to a local PostgreSQL target](walg/README.md)
- [Barman to a local PostgreSQL target](barman/README.md)
- [pgBackRest to a local PostgreSQL target](pgbackrest/README.md)
- [pg_probackup to a local PostgreSQL target](pgprobackup/README.md)
- [CloudNativePG to a disposable KinD target](cnpg/README.md)
- A pinned CentOS 7 userspace smoke of the generated Linux amd64 archive and
  read-only legacy Barman handoff (`make legacy-el7-smoke`). This guards binary
  portability only; it is not a Barman 2.4, PostgreSQL 9.4, or restore claim.

Every native-provider scenario proves latest recovery with post-backup WAL
replay and inclusive timestamp PITR with a transaction on each side of the
requested boundary. These disposable observations remain narrower than
retained compatibility claims.
