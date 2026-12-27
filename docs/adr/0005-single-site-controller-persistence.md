# ADR 0005: Single-Site Controller Persistence

- Status: accepted; inventory, run-admission, backup, migration, offline restore, and post-restore gate foundation in implementation
- Date: 2026-08-25

## Context

The CP2 controller needs transactions across inventory revisions, compiled runs,
attempts, leases, executor state, audit events, and artifact references. The
existing append-only local history is intentionally optimized for one standalone
engine process and immutable attempt evidence. Extending that directory format
with mutable queues, compare-and-swap inventory, lease fencing, and schema
migrations would create another database without database recovery semantics.

The first supported controller profile is one customer-hosted controller in one
administrative domain. Its write rate is small, its state is local to the
controller process, and requiring a separately operated PostgreSQL cluster would
raise the installation and recovery burden before controller HA is a supported
feature.

## Decision

The first CP2 controller will use an embedded SQLite database for transactional
metadata and a separate artifact store for large immutable content. SQLite is a
controller implementation detail, not a public query interface. The standalone
engine and its existing local history remain usable without SQLite or a
controller.

The initial implementation pins
[`github.com/ncruces/go-sqlite3`](https://github.com/ncruces/go-sqlite3)
v0.35.3. It is a no-CGO Go driver, embeds SQLite 3.53.4, exposes the SQLite
Online Backup API through `database/sql`, requires the project's existing Go
1.25 floor, and is distributed under the MIT license. Its runtime support
modules currently include `go-sqlite3-wasm/v3` v3.2.35304 under MIT-0 and
`julianday` v1.0.0 under MIT. This selection is version-specific and must be
requalified on every update.

### Supported Deployment Boundary

The embedded-store profile has all of these constraints:

- exactly one active controller process owns the database;
- the database and its journal live on a durable local filesystem on the same
  host as the controller;
- NFS, SMB, object-storage mounts, distributed filesystems, and ephemeral
  container filesystems are unsupported database locations;
- no operator, executor, or external client opens the database directly; and
- controller HA, shared-disk failover, and concurrent controller writers are not
  claimed.

The controller must fail startup when it cannot prove an exclusive process
lock, supported schema, required filesystem permissions, and configured
durability settings. An orchestration platform may restart the one controller,
but it must not run overlapping replicas against the same database.

SQLite is intended for device-local, low-writer-concurrency application state;
its own guidance recommends a client/server database when data is separated
from the application or many writers cannot serialize. See
[Appropriate Uses For SQLite](https://www.sqlite.org/whentouse.html).

### Journal And Connection Policy

The initial profile uses rollback journaling with:

- `journal_mode=DELETE`;
- `synchronous=EXTRA`;
- `foreign_keys=ON`;
- `trusted_schema=OFF`; and
- one bounded application connection for ordinary reads and writes.

Startup reads back and validates the effective settings instead of assuming a
pragma succeeded. Transactions remain short and contain no provider calls,
artifact uploads, network requests, or engine execution.

WAL mode is not part of the initial profile. It adds checkpoint operation,
additional persistent files, and a larger backup and recovery surface without a
demonstrated CP2 concurrency need. A later WAL profile requires a separate
decision, a pinned SQLite release containing the WAL-reset correction, explicit
checkpoint behavior, and crash and backup campaigns. SQLite documents the
tradeoffs and the corrected versions in
[Write-Ahead Logging](https://www.sqlite.org/wal.html).

### State And Transaction Invariants

Controller state is normalized rather than stored as editable fleet documents:

- each inventory resource revision is immutable and identified by resource
  kind, stable ID, and revision;
- current resource heads and tombstones change only in a transaction that also
  advances a monotonic inventory generation;
- a multi-resource change uses an expected-generation compare-and-swap and
  validates the complete resulting inventory before commit;
- plan compilation reads one consistent inventory generation and records its
  digest plus every resolved resource revision;
- technical run admission recompiles the current inventory and publishes one
  immutable planned run with its inventory, input, plan, and spec digests before
  later queue or execution side effects;
- compiled run inputs, attempt identities, terminal engine reports, and audit
  events are immutable;
- queue, attempt, and executor transitions use expected revisions;
- a lease fencing generation only increases, and every heartbeat, cancellation,
  event intake, and terminal update must match the active attempt, holder, and
  generation; and
- lease expiry changes controller state but never proves that a previous
  executor stopped mutating infrastructure. Reassignment still requires the
  engine's target-specific ownership and reconciliation boundary.

One transaction publishes each state transition and its audit event. A
controller crash therefore cannot expose a successful mutation without its
corresponding audit record or advance a resource head without its immutable
revision.

Online store verification reads SQLite integrity, foreign-key state, and all
controller-domain invariants from one serializable transaction snapshot.
Concurrent controller mutations wait for that verification transaction instead
of producing a mixed logical view.

Canonical terminal reports are bounded and retained through a separate
immutable report store. The controller attempt row retains only the terminal
status and report content digest. Raw logs, large manifests, artifact blobs,
and unbounded evidence stay outside controller rows; bounded artifact
references remain in the report. Independent controller artifact availability
and retention state remains future work.

### Migration And Compatibility

Schema changes use ordered migrations embedded in the controller binary and a
dedicated schema metadata table. The controller refuses unknown newer schemas,
partially applied migration state, and an unsupported upgrade path.

Every state-changing upgrade requires a verified pre-upgrade backup. The
internal upgrade primitive now locks the store, validates the older supported
schema, publishes and re-verifies that snapshot, then applies pending migrations
in one transaction. A failed backup prevents migration; process loss before the
commit leaves the older schema recoverable. There is no in-place downgrade;
rollback means stopping the controller, restoring the compatible pre-upgrade
snapshot with the previous binary, and starting that binary. The supported
release-to-release migration and rollback window must be published before the
controller leaves preview.

### Backup, Restore, And Verification

Copying an open database file is not a supported backup procedure. A live
controller backup uses the SQLite Online Backup API to create a consistent new
snapshot. SQLite documents that API and its snapshot behavior in
[SQLite Backup API](https://www.sqlite.org/backup.html).

A completed controller backup contains:

- the database snapshot;
- a manifest with schema version, controller build, creation time, database
  identity, byte size, and SHA-256 digest; and
- a successful integrity check performed against the snapshot.

The backup is published only after the snapshot and manifest are durably written
and the destination directory is synchronized. An interrupted backup remains
incomplete and is never selected automatically. Publication uses same-directory
hard links so an existing artifact name cannot be replaced; the backup
destination must support that local-filesystem operation.

Restore is an offline administrative operation. The storage primitive verifies
the manifest, digest, integrity, database identity, and schema compatibility;
creates a verified rollback point; closes the database; and replaces the state
file only behind a durable recovery marker. Normal store startup fails closed
while that marker exists. If replacement is interrupted, an administrator must
explicitly commit the verified source state or restore the rollback point. A
copied database file without its manifest is diagnostic input, not a supported
restore point.

Recovery-marker publication uses a same-directory hard link so an existing
marker cannot be replaced. The controller state filesystem must support that
operation; failure occurs before database replacement.

Schema v5 now publishes a durable post-restore assignment gate before the
recovery marker is removed. Claim, start, and renewal remain blocked until its
execution-state, owned-resource, and terminal-report requirements complete in
that order. Their typed in-process reconciliation protocols are implemented;
production observers, authenticated transport, and external executor/target
enforcement remain open. No executor work may be assigned before the complete
gate closes. The decisions are recorded in
[ADR 0009](0009-post-restore-assignment-gate.md),
[ADR 0010](0010-post-restore-execution-authority-reconciliation.md), and
[ADR 0011](0011-post-restore-owned-resource-reconciliation.md).

### Driver And Release Gate

The selected driver may support the internal store foundation before a
controller binary is shipped. The exact driver and embedded SQLite version must
pass all of these gates before that binary is released:

- license, notice, vulnerability, and dependency-chain review;
- Linux, macOS, Windows, amd64, and arm64 release builds without weakening the
  existing toolchain floor;
- reliable per-connection initialization and read-back of required settings;
- Online Backup API support or an equally reviewed consistent-snapshot API;
- transaction, lock, busy, disk-full, I/O-error, corruption, and cancellation
  tests; and
- deterministic migration, backup, restore, and rollback tests using retained
  fixtures from every supported controller schema.

The linked SQLite library version is reported by controller diagnostics and
included in release evidence. Dependency updates repeat the store crash and
recovery campaign.

The current foundation implements a private directory, exclusive process lock,
rollback-journal connection policy, schema identity and ordered migration
records, diagnostics, integrity verification, and manifest-bound Online Backup
API snapshots. Schema upgrade from the internal first schema requires a verified
pre-upgrade backup and commits the next schema transactionally. The second
schema implements immutable content-bound inventory revisions, revision
ancestry, tombstones, monotonic generation compare-and-swap, and one append-only
change event in the same transaction as every new head set. The typed inventory
service derives revisions, rejects caller-assigned revision claims, validates
the complete secret-free planner fleet before commit, and rejects stale
generations. Process-loss tests cover both sides of the inventory and migration
commit boundaries. The third schema implements an append-only technical
run-admission ledger. Its application service recompiles current inventory,
requires the expected plan digest and run ID, and commits one canonical planned
run before side effects. Exact retry, conflict, corruption, process-loss,
schema-v2 migration, and backup/restore tests cover that boundary. The semantic
decision is recorded in
[ADR 0006](0006-durable-technical-run-admission.md).

The fourth schema implements immutable attempt and lease identities,
append-only queue transitions, monotonic fencing tokens, and explicit
reconciliation-required state. Exact claim retry, process-loss, migration,
corruption, expiry, stale-proof, and scope-exclusion tests cover the persistence
boundary. A bounded transactional expiry sweep now records due lease events in
deadline order, remains available while restore blocks assignment, and leaves
running attempts in `reconciliation_required`. Concurrent and repeated sweeps
converge without duplicate transitions. A serial application worker invokes
the sweep immediately and in bounded cycles; its caller retains goroutine,
restart, and supervision ownership. Its semantics are recorded in
[ADR 0007](0007-durable-attempt-queue-and-leases.md).

The sixth schema adds immutable heartbeat receipts linked one-to-one with new
lease-renewal events. It records a migration boundary so schema-v5 renewal
history remains valid, binding the boundary sequence to the content identity of
its exact final legacy event. It then requires stable identity and contiguous
per-claim sequence for every later renewal. Boundary, receipt, event, lease,
time, and expiry-chain verification are part of store and backup integrity
checks. Its semantics are recorded in
[ADR 0012](0012-idempotent-heartbeat-intake.md).

The terminal-intake application service validates and persists the complete
current engine report before publishing its status and deterministic content
digest to schema v4. The report store and controller database are separate
durability domains, so their ordered idempotent writes do not imply an atomic
backup or restore. Its semantics are recorded in
[ADR 0008](0008-durable-terminal-report-intake.md).

The fifth schema records a post-restore assignment gate with ordered
execution-state, owned-resource, and terminal-report requirements. Its exact
database, generation, and restore identity prevents stale completion when a
snapshot rewind reuses an earlier local generation. Offline restore publishes a
new gate before clearing its recovery marker. The internal terminal-report
reconciliation service runs after execution state and owned resources are
stable, verifies exact report availability and identity, then completes the
final requirement against a transactionally rechecked controller subject
digest. Claim, start, and renewal remain blocked until all requirements
complete. Its semantics are recorded in
[ADR 0009](0009-post-restore-assignment-gate.md). The store also exposes a
canonical retained-authority subject and transactionally rechecks it for the
typed execution-state service defined in
[ADR 0010](0010-post-restore-execution-authority-reconciliation.md). It exposes
and rechecks the mutation-boundary attempt subject used by the typed ownership
service defined in
[ADR 0011](0011-post-restore-owned-resource-reconciliation.md).

The foundation also implements offline source verification, a pre-replacement
rollback snapshot, atomic platform replacement, a durable fail-closed marker,
explicit commit or rollback recovery, and cleanup of owned restore temporaries.
It is not connected to the standalone CLI. Post-restore controller
production execution and target observation, scheduler loop, heartbeat
production and transport, executor/target fencing and isolation enforcement,
resource cleanup automation,
and the controller process remain separate implementation and promotion gates.

## Consequences

### Positive

- The first controller remains a single deployable service without requiring a
  second database server.
- SQL transactions, constraints, and consistent queries fit inventory, queue,
  lease, and audit invariants better than ad hoc files.
- The database can be backed up and restored with a supported application-level
  procedure.
- The storage boundary is explicit enough to test and to replace later without
  changing engine recovery contracts.

### Costs

- The initial controller has no HA claim and stops scheduling while its host or
  store is unavailable.
- Local durable storage, controller backup retention, and restore rehearsal are
  customer operational responsibilities.
- A future PostgreSQL-backed or replicated controller requires a new store
  implementation and compatibility campaign.
- The embedded SQLite dependency becomes part of release, vulnerability, and
  cross-platform maintenance.

## Rejected Alternatives

### Extend The Filesystem History Store

Rejected because mutable inventory heads, queues, leases, fencing generations,
and cross-record audit need transactions and migrations. Implementing them over
files would duplicate database recovery logic.

### Require PostgreSQL For The First Controller

Rejected for the first single-site profile because it adds another service,
credentials, backup policy, upgrade path, and recovery dependency before HA or
concurrent-writer demand is proven. PostgreSQL remains the expected option when
the controller requires active HA, several writers, or an externally managed
state service.

### Start In WAL Mode

Rejected until measured controller workload needs concurrent readers and a
writer. The rollback-journal profile has fewer moving parts and avoids
checkpoint and multi-file recovery semantics in the first implementation.

### Use A Schemaless Embedded Key-Value Store

Rejected because controller invariants span inventory, plans, attempts, leases,
artifacts, and audit records. Moving joins, constraints, and migrations into Go
would not reduce the correctness surface.

## Promotion Criteria

The embedded store cannot leave preview until retained tests demonstrate:

1. inventory compare-and-swap, immutable revision binding, and technical run
   admission (implemented internally; retained release fixtures and
   controller-level use remain open);
2. queue and lease transitions, fencing, expiry, and restart reconciliation;
3. process kill at every transaction and migration boundary;
4. full disk, read-only filesystem, I/O failure, lock contention, malformed
   database, and integrity-check failure behavior;
5. live backup, offline restore, wrong-database rejection, and recovery from an
   interrupted backup or restore;
6. upgrade and rollback across the published compatibility window; and
7. restoration of a controller snapshot followed by safe reconciliation before
   any new assignment.

Promotion to a multi-controller or HA profile requires a separate persistence
decision and cannot reuse this profile's single-process assumptions.
