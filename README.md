# pgdrill

**PostgreSQL recovery drills for WAL-G, pgBackRest, Barman and pg_probackup.**

Which backup did we restore? How far did PostgreSQL replay WAL? How long
did it take, and what did the application actually see?

I built pgdrill because I want the next DBA on call to be able to check
my answer. The report keeps the selected backup, recovery observations,
SQL results, timings and cleanup outcome together.

Try one case. A table has 100 rows at backup time. Two transactions add
rows 101 and 102. Restore to a timestamp between their commits. PostgreSQL
will accept connections even if you stop a transaction early. The test
has to find row 101 and exclude row 102.

[Engine code](internal/core/engine.go) · [Architecture](docs/architecture.md) · [Getting started](docs/getting-started.md) · [Русский](docs/public/index.md) · [English](docs/public-en/index.md) · [License](LICENSING.md)

## Read a real result

From a Git checkout with Git, Make and the Go version in [`.go-version`](.go-version):

```sh
make build
./bin/pgdrill report show examples/pitr-report.json
```

The [recorded report](examples/pitr-report.json) comes from an
[earlier drill](docs/release.md#verified-alpha32) with PostgreSQL 18.4
and WAL-G 3.0.8. Reading it requires no server or backup credentials.

```text
Status       passed
Provider     wal-g
Checks       12 passed, 0 failed, 0 warnings, 0 skipped
Policy       5 passed, 0 failed, 0 unknown, 0 not configured
```

`passed` describes this backup, recovery point, test environment, probe set
and policy. It is not a production RTO guarantee or evidence about backups
that were never restored. See [the report field guide](docs/public-en/evidence.md).

## Run the demo

Start local Docker on Linux or macOS and run from the checkout:

```sh
make demo
```

The demo builds pgdrill, downloads the pinned PostgreSQL image and WAL-G
binary if needed, and generates its own data. It opens no ports and the
restore container has no network access. No cloud account or existing
PostgreSQL instance is needed. The command prints the directory under
`.cache/demo/` containing the reports and log.

Compare `pitr-report.txt` and `negative-report.txt`. Both restores reach the
same point and accept connections. The second requires row 102, which is not
present at that point. The SQL check fails, the report records the failure,
and pgdrill still cleans up its target. The demo command succeeds only if
that rejection and cleanup happen as expected. It also checks a
[reconciled retry after interruption](demo/README.md).

For an existing release binary without Go or the checkout, use the
[archive rehearsal](docs/public-en/local-demo.md).

## Follow a drill through the code

What happens if the process dies after staging a private report but before
committing the verdict? [The crash test](internal/core/crash_test.go)
exits a subprocess at each boundary. Compare `staged` with `before-report`.
Both leave a private file, but only one permits
[delivery](internal/application/publication/service.go).

```sh
go test -count=1 -v -run '^TestExecutionProcessExit$' ./internal/core
```

[Walk through the engine](docs/architecture.md) from backup selection to the
SQL assertion and the final decision. Run tests from the source checkout.

If the executor dies during WAL replay, the postmaster can outlive it.
[Workspace ownership](docs/attempt-recovery.md#local-workspace-ownership)
explains why a second attempt must wait and what an operator still has to verify.

## Check your own backup

1. Check [compatibility](docs/compatibility.md) for your exact backup provider,
   PostgreSQL version, platform and recovery target.
2. Build the checkout or verify a matching [release archive](docs/public-en/installation.md).
   Read the `LICENSE` bundled with the executable.
3. Prepare an isolated host, a dedicated identity and an unused restore
   directory. Use `pgdrill sample-config -provider wal-g` to print a starter
   YAML file. Review repository permissions, PostgreSQL binaries, probe SQL,
   recovery policy and cleanup before use.
4. Follow the [first drill](docs/public-en/first-drill.md). Run `pgdrill doctor`
   for preflight, then `pgdrill catalog list` to inspect the available
   backups. Only `pgdrill run` starts the local restore. Read the exit status
   and the report together; a preflight failure can leave an older report on
   disk.

Never use the source data directory, backup repository or a shared path as
`target.work_dir`. Give the execution identity only the permissions documented
for your [provider and target](docs/operator-guide.md#deployment-boundary).
Drills use configured checks and bounded, redacted command evidence. Review
evidence before sharing. Missing required proof fails the policy.

## Status and compatibility

This is pre-1.0 software. Use an isolated target and a disposable copy
of your data for the first drill. Build from this checkout with `make build`.

[Download v0.3.0-alpha.34](https://github.com/r314tive/pgdrill/releases/tag/v0.3.0-alpha.34)
and [verify the signatures](docs/release.md#distribution-status), or install the CLI with Go.

```sh
go install github.com/r314tive/pgdrill/cmd/pgdrill@latest
```

For a reproducible version selection, replace `@latest` with `@v0.3.0-alpha.34`.

The standalone CLI does not require the internal controller or a hosted
service. See the [v1.0 release contract](docs/v1.0-release-contract.md)
for criteria beyond a successful demo.

<details>
<summary>Observed provider and target versions</summary>

This table summarizes retained `field` observations from
[the compatibility registry](compatibility/matrix.yaml). The columns are
aggregates, not a cross-product or a supported version range. Read the
individual cells for topology, storage, platform, emulation and version
constraints. WAL-G 3.0.7 is historical only; selected-backup WAL verification
for current canonical passed reports starts at 3.0.8.

<!-- compatibility-summary:start -->
| Adapter or target | Exact implementation versions | Exact PostgreSQL versions | Platforms | Recovery targets | Field points | Last observed |
| --- | --- | --- | --- | --- | ---: | --- |
| WAL-G provider | `3.0.7`, `3.0.8` | `14.23`, `15.18`, `16.14`, `17.10`, `18.3`, `18.4` | `linux/amd64`, `linux/arm64` | `latest`, `timestamp` | 32 | 2026-08-12 |
| Barman provider | `3.13.3`, `3.19.1` | `17.10`, `18.3`, `18.4` | `linux/amd64`, `linux/arm64` | `latest`, `timestamp` | 15 | 2026-08-12 |
| pgBackRest provider | `2.55.1`, `2.58.0`, `2.59.0` | `17.10`, `18.3`, `18.4` | `linux/amd64`, `linux/arm64` | `latest`, `timestamp` | 17 | 2026-08-12 |
| pg_probackup provider | `2.5.15`, `2.5.16` | `17.10`, `18.3`, `18.4` | `linux/amd64`, `linux/arm64` | `latest`, `timestamp` | 15 | 2026-08-12 |
| CloudNativePG target | `1.26.0`, `1.26.3`, `1.29.2` | `15.13`, `15.17` | `linux/amd64`, `linux/arm64` | `latest` | 3 | 2026-07-28 |
<!-- compatibility-summary:end -->

</details>

## Guides

| Need | Read |
| --- | --- |
| Local restores, CloudNativePG and permissions | [Operator guide](docs/operator-guide.md), [configuration](docs/configuration.md) |
| Repeat drills and handle interruptions | [Scheduling](docs/public-en/operations/scheduling.md), [troubleshooting](docs/public-en/operations/troubleshooting.md) |
| Verify versioned S3 transfers during restore | [Object reads](docs/object-reads.md) |
| Check a WAL-G FILE snapshot against an independent digest | [Archive content](docs/archive-content.md) |
| Verify a committed source marker after restore | [Marker workflow](docs/source-marker.md) |
| Integrate JSON evidence and policy | [Report format](docs/report-format.md), [recovery policy](docs/recovery-policy.md) |
| Understand execution boundaries | [Architecture](docs/architecture.md), [assurance](docs/assurance-boundary.md) |
| Develop, test or report a problem | [Contributing](CONTRIBUTING.md), [support](SUPPORT.md), [security](SECURITY.md) |

See the [documentation index](docs/README.md) for capacity planning, upgrades
and maintainer workflows. From a checkout, run `make check` for the local
quality gate and `make help` for additional tests.

## License and maintainer

Copyright 2026 [Ilmar Yunusov](mailto:tanswis42@gmail.com) ·
[Apache License 2.0](LICENSE) · [Notices](NOTICE)

Commercial use, client services and redistribution are permitted under
Apache-2.0. See [license history](LICENSING.md) for older copies, including
the alpha.32 archive and image.
