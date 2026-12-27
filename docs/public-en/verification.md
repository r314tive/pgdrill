# Probes and recovery policy

## Why both layers exist

A probe obtains a fact from restored PostgreSQL. Policy decides whether the
available facts satisfy the recovery claim. A successful `pg_isready` does not
replace data checks, and a fast restore does not prove the requested recovery
point.

## Probes

### pg_isready

Checks whether the restored server accepts a PostgreSQL connection. This is
readiness, not a content check.

### SQL

An SQL probe runs a bounded query. With `expect_true: true`, the result must be
PostgreSQL boolean true, not merely a successfully executed statement.

Useful pilot assertions include:

- an expected schema or table exists;
- a control row is present;
- a business invariant returns true;
- a replayed marker matches an expected test fixture.

Do not expose sensitive row contents in query output or evidence.

### pg_amcheck

Checks the selected structural scope. It may be expensive on large volumes.
Set mode and timeout explicitly, and do not claim coverage for objects outside
the probe's scope.

### pg_dump

A schema or profile dump checks logical access to the catalog and selected
scope. It is not a full logical backup of the restored cluster when the config
selects schema mode only.

## Policy verdicts

| Verdict | Meaning |
| --- | --- |
| `passed` | Retained observations prove the requirement. |
| `failed` | An observation contradicts the requirement. |
| `unknown` | Required evidence is insufficient. |
| `not_configured` | The requirement was not part of this claim. |

A required `failed` or `unknown` verdict makes the terminal result unacceptable.

## Limits

- `maximum_rto`: time to the defined usable-recovery boundary;
- `maximum_rpo`: evidence-sensitive recovery-point distance;
- `maximum_backup_age`: age of the selected base backup;
- `require_recovery_target`: required proof of the requested point;
- `require_cleanup`: required completion of the configured cleanup contract.

After recovery proof, RPO measures the distance from the requested timestamp
to drill start. Specify a whole number of microseconds. For other targets,
including `latest` and `immediate`, a configured RPO is `unknown` and blocks
success. A recent backup can come from a lagging standby.

The cleanup verdict follows target configuration. For example,
`remove_work_dir: false` may validly retain a stopped local work directory;
policy proves the configured contract, not unconditional directory absence.

## Designing a probe profile

1. Start with readiness and one inexpensive data assertion.
2. Add amcheck or dump checks only after measuring their cost.
3. Distinguish required and diagnostic checks in the documented claim.
4. Use the same profile for comparable runs.
5. Any probe change alters the result's meaning and requires a new config
   revision.
