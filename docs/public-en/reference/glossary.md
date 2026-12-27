# Glossary

**Artifact**
A large evidence object stored by content digest.

**Attempt**
One physical execution of a logical run, with a unique attempt ID.

**Backup catalog**
A normalized list of backup metadata read by a provider adapter.

**Cleanup proof**
Evidence that the configured cleanup contract completed. Under delete policy
this includes absence of the owned target; a retention policy may preserve a
stopped target.

**Drill**
An actual backup restore into a disposable target, followed by checks and a
report.

**Evidence**
Structured facts such as identities, commands, timings, observations, probes,
policy verdicts, and cleanup state.

**Field observation**
A retained real drill for one exact version and topology cell.

**LSN**
PostgreSQL Log Sequence Number, a position in the WAL stream.

**PITR**
Point-in-time recovery to a requested timestamp, LSN, or XID.

**Probe**
A check against restored PostgreSQL: readiness, SQL assertion, amcheck, or
dump.

**Provider**
An existing backup system such as WAL-G, Barman, pgBackRest, or pg_probackup.

**Recovery claim**
The precise statement that an attempt must prove.

**Recovery policy**
Requirements for RTO, RPO, backup age, recovery target, and cleanup.

**Recovery target**
The point recovery must reach, such as latest, timestamp, LSN, or XID.

**Restore target**
The isolated environment in which recovered PostgreSQL is created.

**RPO**
Allowed data loss relative to an agreed reference point.

**RTO**
Allowed time to an agreed usable-recovery boundary.

**Run**
A logical check that may have multiple attempts or retries.

**Terminal report**
The final validated JSON result of an attempt. A missing report is not success.

**Unknown**
A status where required evidence is insufficient for either pass or failure.

**WAL**
PostgreSQL Write-Ahead Log, required for crash recovery and PITR.
