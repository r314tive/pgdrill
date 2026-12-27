# Did a recent source transaction reach the restore?

A successful check establishes that a particular transaction committed on
the source was visible on the restored server and that the source sampled
its clock within the chosen age budget at drill start. It uses a receipt
kept outside the WAL archive. No connection to the primary is needed during
the restore or verification.

This check is opt-in. It supports a current native WAL-G report with a local
PostgreSQL target. Use PostgreSQL 13 or later with built-in
`pg_catalog.gen_random_uuid()`. Keep a trusted operator, source schema,
PostgreSQL binaries, SQL environment and unmodified evidence. The receipt is
an independent input, not a signature. A copied database can share a system
identifier. Establish the primary and archive lineage operationally.

## Issue a receipt

The two SQL files **write to the source**. Only the source operator should
run them, in a dedicated session pointed at the intended primary database.
The examples assume a trusted lab owner and normal libpq connection settings.
Use UTF-8 client encoding. The issuing role needs table access and permission
to call `pg_control_system()`. The target role needs read access.

1. Before the first eligible backup, install the [logged table](../examples/freshness/setup.sql)
   once. The script creates the `pgdrill` schema and fails if it already exists.
   Keep the table append-only, without triggers, rules or row transformations.
2. Before each drill, issue a new marker on the primary. Retain the output
   only if psql exits successfully. Use a fresh directory per attempt.

```sh
psql -X -qAt -f examples/freshness/setup.sql
```

```sh
psql -X -qAt -f examples/freshness/issue.sql > marker.json &&
  pgdrill marker probe -receipt marker.json > first-probe.yaml
```

[Issuance](../examples/freshness/issue.sql) inserts a random UUID and samples
`clock_timestamp()` inside the transaction. It prints the system identifier,
database, token and UTC timestamp only after commit. Keep the receipt and
its association with the intended drill independently. Do not recover it
from the report or substitute an older receipt. Retain the source row
through the recovery window. Each issuance adds one row and WAL.

## Restore and verify

Insert the YAML list item from `first-probe.yaml` **first** under `probes:`
in the drill configuration, before any other probe. Set the target database
to the source database. Keep the restore isolated from other writers. The
generated query is visible in the report, including the UUID. Never insert
the marker on the restored copy. Run the normal drill. In a routine positive
test allow the marker's WAL to reach the archive first. A drill against a
lagging standby may fail even when the base backup is recent.

For a passed drill, verify the recorded query against the original receipt.
Choose a limit and a defensible upper bound on the difference between the
source and drill clocks, including clock steps and measurement uncertainty.
These example values assume the difference is bounded by 100 milliseconds.

```sh
pgdrill report freshness -report-digest "$REPORT_DIGEST" -receipt marker.json -max-age 5m -max-clock-skew 100ms report.json
```

Set `REPORT_DIGEST` from the independently retained terminal decision for
this attempt. See [report identity](report-format.md#offline-proof-identity).
The source reference and terminal digest are both required.

The verifier checks the first required typed SQL assertion, including the
system identifier, database, token, exact time, local data directory and
runtime port. The endpoint is added to the same statement at execution.
Timestamp recovery also checks paused replay. A hidden or changed query
cannot establish the claim. Use the same resolved psql for recovery and the
probe. The report retains the typed assertion result without the raw row.

Only exit zero issues a `pgdrill.marker-proof/v1` JSON object with the
canonical report digest, attempt, evidence ID, receipt and age calculation.
The age is drill start minus source sample. The upper bound adds the supplied
clock uncertainty. Equality with the limit passes. A future sample, a
missing marker, an expired bound or insufficient evidence yields no proof.
An explicit zero skew assumes a shared clock. Without a credible clock
bound, do not claim a bounded age.

The marker proves visibility of one row. It cannot establish the latest
recoverable commit, continuity of other application data, or actual incident
loss. A missing row can also result from deletion or access problems.
The separate check leaves the report, history and [RPO policy](recovery-policy.md)
unchanged. A required `maximum_rpo` for `latest` still blocks success.
