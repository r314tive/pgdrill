# Recovery claim

A recovery claim is the precise statement that one restore attempt must prove.

## Canonical statement

> Backup `<provider-scoped-id>` for cluster `<cluster>` was restored into
> isolated target `<target>` through `<recovery-point>`. Restored PostgreSQL
> `<version>` passed `<required probes>`, policy limits `<limits>` were
> satisfied, and owned cleanup was proven. The result applies to attempt
> `<attempt-id>` at `<timestamp>`.

## Required parts

| Part | Example |
| --- | --- |
| Source | `barman:main/20260818T010001` |
| Selection | explicit backup ID or `latest_available` |
| Recovery point | latest, timestamp, LSN, or XID |
| Target | isolated local worker or owned CNPG verify cluster |
| Checks | readiness, SQL assertion, amcheck, schema dump |
| Limits | RTO 2h, RPO 15m, backup age 24h |
| Cleanup | completed configured cleanup contract; for delete policy, absence of the owned target |
| Identity | pgdrill version, commit, run ID, attempt ID, config digest |

## A recovery claim is not a backup claim

A backup catalog, checksum, or provider `check` may contribute evidence, but it
does not replace a physical restore and PostgreSQL startup. Likewise, startup
without data probes does not prove the required data properties.

## Recovery point

For `latest`, the report must show the point actually observed after replay.
Timestamp, LSN, and XID targets require evidence that the requested target was
reached, not merely that a recovery setting existed.

If WAL ends before the agreed point, the result must fail with an explicit
reason. “No more WAL is currently available” may be an operational stop
condition; it is not automatically a successful recovery target.

## RTO and RPO

- RTO is measured at a defined lifecycle boundary on one target.
- RPO requires comparable source or reference and recovered points.
- backup age is not RPO.
- demo volume does not establish a production performance claim.

## Defensible result wording

Acceptable:

> On 18 August, backup X was restored through timestamp Y on worker Z; probes
> A/B/C and cleanup passed, with measured RTO N.

Not acceptable:

> Every customer backup is guaranteed recoverable and production RTO is N.

Expanding the claim requires representative repeated drills and separate
evidence for each version, topology, and storage cell.
