# Recovery drill demos

## Run from a checkout

On Linux or macOS with Git, Make, the Go toolchain and local Docker running:

```sh
make demo
```

The script uses the WAL-G filesystem integration harness. It builds from the
checkout, obtains the pinned dependencies and creates synthetic data in a
disposable container. It accepts only a Docker Unix socket and ignores
`PGDRILL_INTEGRATION_*` environment overrides. It needs no cloud or database
credentials. The restore container has no network access or published ports.

The path printed at the end contains reports, logs and checksums for this run.
Read them in this order:

1. `report.txt`: the base backup had 100 rows; replay of archived WAL adds
   row 101.
2. `pitr-report.txt`: the requested point is between commits for rows 101
   and 102. The SQL probe sees row 101 and does not see row 102.
3. `negative-report.txt`: the same point is reached and PostgreSQL accepts
   connections, but a check requires row 102. The engine exits 1, retains
   the failed report and completes cleanup. This is an expected part of
   the demo; an unrelated failure makes the demo itself fail.
4. `retry-report.txt`: after a controlled interruption during backup fetch,
   attempt reconciliation cleans owned restore files and attempt 2 passes.

The [sample PITR report](../examples/pitr-report.json) is a byte-for-byte copy
of `native/current-walg-pg18.4/pitr-report.json` in the
[alpha.32 evidence archive](../docs/release.md#verified-alpha32). It records a
separate run under the [v3 report contract](../docs/report-format.md#schema-version).
You can inspect it without Docker. A new run from this checkout writes v4.

## Rehearse a release archive

See the [local rehearsal guide](local/README.md) to use a verified release
archive instead of building from source.

## What The Demo Proves

- pgdrill discovers a real backup through the provider's native catalog.
- The provider validates the WAL chain selected for recovery.
- A disposable PostgreSQL target is restored and started independently from
  the source.
- A row committed only after the base backup is recovered from archived WAL.
- Readiness, SQL, `pg_amcheck`, and schema-dump probes execute against the
  restored server.
- The result retains exact versions, commands, timings, checks, operation
  checkpoints, policy verdicts, and cleanup evidence.

## What It Does Not Prove

- Production readiness, availability, or a customer-approved RTO/RPO.
- Compatibility outside the exact versions, storage backend, platform, and
  recovery target exercised by the run.
- Yandex Object Storage, encryption or incremental backups.
- Application correctness beyond the explicit probes in the drill spec.
- A hosted control plane, tenant isolation, RBAC administration, or a web UI.

## Demo Shape

The initial hosted baseline provides independent
[WAL-G and pgBackRest profiles on isolated Yandex Cloud VMs](yandex-cloud/README.md).
It deliberately keeps the engine and the demo infrastructure separate: the
engine remains an ordinary CLI artifact, while Terraform and shell scripts
only provision and adapt the disposable environment.

The [local release-artifact rehearsals](local/README.md) run the same core
recovery claim through network-isolated WAL-G or pgBackRest integration
environments. Both profiles prove latest recovery and a timestamp boundary
between two archived transactions. The pgBackRest profile additionally
requires `check` and selected-set `verify`. Use them for presenter practice
and as fallback proof of the exact candidate or release binary, but label the
result as local Docker evidence rather than publication, hosted, or customer
compatibility.

A useful 25-minute session is:

1. Show the source/repository/runner boundaries and exact component inventory.
2. Show 100 rows at base-backup time and the separately archived row 101.
3. Run read-only `pgdrill doctor`, then the complete restore drill.
4. Inspect checks, RTO/RPO evidence, failure stage, bounded redacted command
   evidence, and target cleanup in the JSON report.
5. Map the same workflow to one concrete customer backup topology.

Do not spend the session walking through source code or presenting future UI
mockups. The report and the restored-data assertion are the product proof.

## Repository Boundary

Demo infrastructure is deliberately not a test framework or an engine package:

- `test/integration` runs fast, disposable developer interoperability checks on
  one host;
- `demo` contains access, topology, facilitation, and teardown material for a
  technical session;
- `compatibility/evidence` retains reviewed exact-version observations;
- `internal` and `cmd` contain the Go control plane and do not import any of
  these environment definitions.

The matching local provider integration drill should pass before provisioning
a hosted demo, but it cannot prove VM isolation, administrator access
controls, NFS permissions, or cloud networking.

## Health Check Boundary

A conventional PostgreSQL health check assesses the currently running system:
configuration, capacity, security, query behavior, and operational risks.
pgdrill answers a narrower question that those observations cannot prove:
whether an existing backup can actually be restored to a required point and
pass explicit post-restore checks.

The useful integration boundary is therefore:

- health check identifies backup policy, topology, critical databases, and
  application invariants;
- pgdrill turns those requirements into executable recovery policy and probes;
- the drill report becomes evidence and a remediation input for the health
  check or follow-up audit.
