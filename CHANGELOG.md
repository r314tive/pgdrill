# Changelog

All notable changes to `pgdrill` should be recorded in this file.

The project follows Semantic Versioning before `v1.0.0` with a stricter rule:
breaking changes to CLI flags, report JSON, or the canonical model must be
called out explicitly even while the major version is `0`.

## [Unreleased]

## [0.3.0-alpha.34] - 2026-12-27

### Installation

- `pgdrill version` now shows the Go module version after
  `go install github.com/r314tive/pgdrill/cmd/pgdrill@v0.3.0-alpha.34`.
  Signed binaries still print the release tag, commit and build date.
  The build identity stored in reports is unchanged.
- Verify this release against `r314tive/pgdrill` and the
  [release workflow](https://github.com/r314tive/pgdrill/blob/v0.3.0-alpha.34/.github/workflows/release.yml).
  The container remains at `ghcr.io/r314tive/pgdrill-public:v0.3.0-alpha.34`.
  Only alpha.33 uses the former signing repository `r314tive/pgdrill-public`.

## [0.3.0-alpha.33] - 2026-12-27

### First public source release

Run `make demo` to restore PostgreSQL with WAL-G, check both sides of a
transaction boundary, and see an intentionally wrong SQL assertion fail.
The demo also interrupts a restore and retries it with a new attempt ID.

- Bind the selected backup, PostgreSQL system identifier and recovery
  observations in report v6. New reports use stricter evidence checks.
  Consumers that assume the previous schema must handle the new version.
- Require independent references when verifying object reads and source
  markers. Backup age no longer substitutes for a measured RPO.
- Persist one canonical report per decision. Repair interrupted delivery
  from that decision without rerunning SQL or changing the verdict.
- Exclude competing executions and recovery on the same local workspace.
  On Unix, children that retain the inherited lock also block cleanup
  after the executor exits. Operators must still verify process shutdown.
- Reject empty or repeated configuration paths. Supply one of `-f` or
  `-config` once. Previously the short flag could silently take precedence.
- License this source and new builds under Apache-2.0. Earlier releases
  below retain their original terms and identifiers.

## [0.3.0-alpha.32] - 2026-09-09

This candidate includes the previously unpublished alpha.30 and alpha.31
changes: provider-specific setup, clearer preflight/catalog/report/history
diagnostics, recurring-operation examples, bilingual archive-only instructions,
and the v3 assurance-ledger producer and restore-isolation fixes. The product
remains a standalone pre-1.0 CLI; controller/executor components are internal
foundations, not a deployable service. Detailed changes remain in the sections
below. This build requires its own exact-source and publication verification.

### Fixed

- OCI provenance verification now reads BuildKit's SLSA v1 effective arguments
  from `externalParameters.request.args`, in addition to previously supported
  layouts. Ambiguous argument locations and case-folded schema keys are rejected.
  A captured BuildKit v0.32.2 fixture and negative tests retain exact version, commit, timestamp,
  epoch and pinned-base checks. The release workflow pins Buildx v0.37.0 and
  the BuildKit v0.32.2 image digest for verification and publication alike.

## [0.3.0-alpha.31] - 2026-09-09

Candidate only: the annotated tag exists, but publication stopped at OCI
provenance verification before signing or publishing release assets or an image.

This prerelease incorporates the previously unpublished alpha.30 fixes,
including the v3 assurance-ledger report producer, owned-restore isolation,
and stricter OCI provenance verification. Historical report readers remain
available. Controller and executor components remain internal foundations,
not a deployable service; the operator-facing product remains the standalone CLI.

### Added

- History text distinguishes retained stage events from a terminal report and
  states that it does not check executor liveness. Bilingual first-drill
  instructions cover observation from a second session and foreground
  cancellation. Tests read immutable history during an actual preflight and
  reject a finished event without a report as recovery proof.
- History text now shows each reported attempt's build, provider, selected
  backup, target, recovery request and proof time. Report and history views
  share the policy table, including required flags, limits and observations.
  Recovery summaries retain explicit timeline and inclusivity settings.
  Bilingual troubleshooting explains insufficient temporal and cleanup
  evidence without changing verdicts, JSON contracts or recovery policy.

- Added matching systemd service, timer and cron-trigger examples with separate
  execution/stop budgets, and bilingual instructions for invocation correlation,
  pause, retention, upgrade and removal. Cron triggers the same service rather
  than creating a second execution environment. Early run preparation failures
  now explain that previous reports/history do not describe the failed
  invocation. History text makes the recorded-attempt scope explicit and shares
  report interpretation; JSON contracts are unchanged. History list/show reject
  invalid formats before store access. Tests cover distinct preflight-failure
  attempts, immutable history, unchanged prior reports, empty history and
  executable-example parity. These are operator integration examples, not a
  new scheduler or a claim of live systemd deployment validation.
- Added `sample-config -provider` for WAL-G, Barman, pgBackRest and
  pg_probackup, with provider-specific selected-backup validation. Added
  `-output` to exclusively create a private configuration file without
  overwriting files or following destination symlinks. Standard output remains
  the default. Updated the bilingual setup path and product experience roadmap.
  Newly generated starters enable the validation required by current reports
  and use an explicit `postgres` role/database, which must be reviewed against
  the backup. Existing configuration defaults and report schemas are unchanged.
- Added scope and next-step guidance to text `doctor` results. Failed tool
  checks no longer describe every incompatible version as an unavailable
  executable. Preflight check attributes now include configuration references
  and an observed failure reason, including start, timeout, cancellation,
  capture-limit, command and version-gate failures. Shared executable checks
  retain all configuration references without running the tool again. Text
  guidance and RU/EN troubleshooting document the same reasons, including
  the explicit-probe versus preset path boundary. Existing schemas, check
  statuses, version gates and exit codes are unchanged.
- Added a shared text interpretation to run and report summaries: recorded
  outcome, attempt-only scope, explicitly unconfigured policies and the stored
  cleanup-policy verdict. Older report schemas are labeled as historical rather
  than current-engine proof. No verdict is promoted or replaced, no filesystem
  state is inferred, and compatible report JSON remains unchanged.
- Added catalog summaries that distinguish provider availability metadata from
  recovery proof, plus empty-catalog guidance. Discovery failures now explain
  observed start, timeout, interruption, capture-limit, command or catalog
  rejection outcomes using existing evidence, without automatic retries.
  Failed-command detail is redacted and bounded; failure output remains on
  stderr with no partial JSON catalog. Invalid output formats are rejected
  before provider access. Corrected disabled WAL-G and pg_probackup validation
  messages to describe the missing required check, not promise continuation.
- Added bounded assignment acquisition before a local executor batch. A verified
  ready journal can retain the next request without replacing its identity or
  sequence. The non-executable `acquiring` phase survives response/process loss
  and backup/restore; assignment or resolution commits invalidate the frozen
  snapshot atomically. Tests cover subsequent attempts, capacity refusal,
  activation races, crash boundaries, corruption, and populated v10 upgrade.
  This does not add continuous worker refill, a daemon, or automatic enrollment.
- Added an internal fixed-batch local executor owner using existing controller,
  journal, engine, heartbeat, and immutable history services. It opens only
  initialized state, holds both process locks, checks identity and storage
  boundaries, and refuses to release locks after unproven shutdown. Tests cover
  real preflight failure with heartbeat renewal, retained-running expiry,
  restart without engine rerun, and killed-process lock recovery. It does not
  add a CLI, scheduler, continuous worker refill, or target-side fencing.
- Added an internal local-output composition for assigned native/CNPG engines.
  Working reports are isolated by complete attempt identity and remain
  replaceable during finalization; immutable history alone backs terminal
  recovery. Existing checkpoint and artifact stores are reused. Preparation
  rejects storage/restore-directory overlap, including existing path aliases.
  Concurrent retry, corruption, private-file, lock-deadline, and two-attempt
  native preflight tests cover the composition. Standalone output paths and
  persisted schemas are unchanged; this does not add a daemon or target fencing.
- Added executor-local file configuration bindings for exact immutable inventory
  references. A private JSON manifest pins each native/CNPG configuration by
  SHA256; only the selected file is read after durable assignment admission.
  Changed bytes, missing references, unsafe files, and invalid configuration
  fail before execution start. This is an internal integration component, not
  an executor daemon or external secret-store integration.
- Added `pgdrill state inspect` for verified offline controller and executor
  diagnostics in text or JSON. It reads historical schemas without upgrade,
  preserves startup and restore state, and pages pending or unavailable outcome
  acknowledgements without exposing assignment payloads. Missing files, active
  owners, SQLite sidecars, pending restore markers, and invalid state fail
  inspection. A valid report is not a recovery or target-safety verdict.
- Added distinct unavailable-outcome acknowledgement completion after controller
  restore. Only a different, content-bound restored epoch and a fully verified
  snapshot without conflicting outcome identities permit this negative receipt.
  Executor schema v10 preserves the original outcome and records visible
  reconciliation-required state instead of retrying delivery indefinitely.
  Existing acceptance and retirement receipts remain immutable. This does not
  reconcile target state, advance acknowledgement progress, or grant authority.
- Added retirement-aware claim-outcome acknowledgement delivery. A controller
  response lost before retirement can now close the executor outbox through a
  distinct request-bound retirement receipt, without pretending that a removed
  detailed outcome was accepted. Executor schema v9 preserves historical
  acknowledgements and discriminates the two receipt kinds; exact retry,
  process-loss, backup/restore, populated v7/v8 upgrade, corruption, and
  canonical parser tests cover the boundary. This does not compact history,
  grant execution authority, or add an authenticated transport or daemon.
- Added internal read-only claim-compaction assessment over at most 1,000
  accepted stream positions. It verifies the full database and reads exact
  outcome, acknowledgement, retirement-boundary, attempt-event, heartbeat, and
  restore-subject dependencies from the same snapshot. Content-bound results
  distinguish gaps, retained authority, and independent lifecycle protection;
  they are not deletion plans or approval tokens. Physical controller and
  executor compaction remain unimplemented.
- Added a digest-confirmed claim-retirement boundary as an internal protocol
  foundation. Controller schema v12 advances a monotonic retired prefix only
  across an exact contiguous acknowledged interval whose assignment authority
  has ended, records an immutable attributed checkpoint, and rejects delayed
  requests below the prefix before detailed outcome or queue lookup. Plans are
  canonical, stale-state-sensitive, and limited to 1,000 positions. Executor
  schema v8 records the exact request-bound retired receipt under a distinct
  discriminator so a restored pending request can close without acquiring new
  work. Backup, restore, upgrade, diagnostics, canonical parsing, corruption,
  causal-time, process-loss, and cross-store tests cover the boundary. This
  does not delete claim history, compact dependent records, authenticate or
  authorize a transport, expose an operator command, or provide unattended
  retirement.
- Added durable claim-outcome acknowledgement as an internal protocol
  foundation. Controller schema v11 validates acknowledgements against exact
  retained protocol-v3 assignments or non-assignment resolutions, returns
  immutable receipts, and advances only a contiguous per-stream acknowledged
  prefix. Executor schema v7 prepares one deterministic acknowledgement only
  after the exact outcome is durable and commits only the matching controller
  receipt. Principal-bound intake and one-step delivery services preserve the
  operation across request loss, response loss, restart, reordering, and exact
  concurrent retry. Backup, restore, migration, diagnostics, corruption, and
  canonical parser tests cover both stores. Acknowledgement itself does not
  authenticate a transport, end lease authority, advance the separate
  retirement boundary, permit compaction, or provide an unattended delivery
  process.
- Added the internal transactional store foundation for the future single-site
  controller. It pins a no-CGO SQLite 3.53.4 driver, enforces a private local
  directory and exclusive process lock, reads back rollback-journal durability
  settings, initializes and validates schema identity and migration metadata,
  reports diagnostics, performs integrity and domain checks from one transaction
  snapshot, and publishes verified manifest-bound online snapshots without
  replacing existing artifacts. Its
  offline restore primitive verifies the source, creates a rollback point,
  replaces state behind a durable fail-closed recovery marker, and supports
  explicit commit or rollback after interruption. A second schema adds
  content-bound immutable inventory revisions, tombstones, monotonic
  generation compare-and-swap, and one append-only audit event per committed
  replacement. Supported schema upgrades now require and retain a verified
  pre-upgrade snapshot before a transactional migration. The typed inventory
  service derives revisions itself and validates the complete secret-free
  planner fleet before commit. A third schema adds an append-only technical
  run-admission ledger. The admission service recompiles the exact current
  inventory, requires the expected generation and plan digest, and atomically
  binds one planned run and its input/plan/spec digests before any execution
  side effect. Exact retries return the original record; conflicting identity
  reuse and stale new admissions fail closed. A fourth schema adds immutable
  attempts and lease claims, append-only lifecycle events, FIFO queue order,
  globally monotonic fencing tokens, and fail-closed reconciliation-required
  state after a running lease expires. The typed attempt-dispatch service
  derives mutation scope from the admitted target, makes claim retries exact,
  and returns secret-free assignment intent. A fifth schema publishes a new
  restore-identity-bound assignment gate before an offline restore clears its
  recovery marker. Claim, execution start, and lease renewal remain blocked
  until execution-state, owned-resource, and terminal-report requirements
  complete in that order. After the external conditions are stable, the typed
  terminal-report reconciler validates every controller reference against the
  immutable report store, transactionally rechecks the subject digest, and
  completes the final requirement. A sixth schema adds immutable heartbeat
  receipts linked transactionally to lease-renewal events, with an explicit
  migration boundary bound to the exact final legacy event. A seventh schema
  adds content-bound inactive and unassigned claim resolutions serialized with
  assignment acquisition. An eighth schema binds new assignment claims and
  resolution receipts to a content-derived controller restore-lineage epoch.
  A successful restore changes the epoch before assignment resumes; gate
  completion leaves it stable. Delayed pre-restore `ClaimNext` requests cannot
  acquire post-restore work and may only be reconciled closed. These internals are
  not wired into a supported controller or executor process. A ninth schema
  adds an epoch-bound executor claim-stream enrollment ledger with immutable
  content-bound operator events, exact enrollment and revocation retries,
  permanent same-epoch revocation, stable stream-to-executor binding, bounded
  retention, restore-lineage invalidation, diagnostics, and full
  backup/restore/migration verification. A tenth schema adds materialized
  accepted stream positions and carries stream coordinates through leases and
  claim resolutions. New queue acquisition requires an active matching
  enrollment and either the first positive baseline or the exact next sequence;
  the position advances atomically with a reproducible lease or non-assignment
  resolution. Exact epoch-aware committed outcomes remain retrievable after
  response loss or revocation. A retained active schema-v9 lease remains retrievable through
  the canonical assignment-v2 representation, while legacy requests cannot
  acquire new queue work. An eleventh schema stores exact outcome
  acknowledgements and contiguous acknowledged prefixes. A twelfth schema
  stores digest-confirmed retirement checkpoints and per-stream retired
  prefixes. These checks do not authenticate a peer. Scheduler policy,
  authenticated transport, claim-history compaction,
  post-startup dynamic assignment and a deployable polling loop,
  target-observed retained-running
  reconciliation, checkpoint resume, production observers, executor/target
  fencing and isolation enforcement, resource cleanup automation,
  authorization, commercial entitlement, and the controller service remain
  unimplemented.
- Added a shared application-layer executor principal guard. Execution start,
  heartbeat intake, terminal report intake, and claim-outcome acknowledgement
  intake now require an executor
  principal supplied separately from the lease proof and reject a missing or
  different holder before their durable operation boundary.
  This does not implement peer authentication, enrollment, authorization, or a
  network protocol.
- Added a typed post-restore execution-state reconciliation boundary. The
  controller store produces a bounded canonical subject for every retained
  leased, running, or reconciliation-required authority and transactionally
  rechecks it at completion. The application service requires complete
  independently current coverage for the controller database, exact evidence
  for restored leases, and safe `stopped` or `revoked` dispositions; it also
  accounts for leases absent from the restored snapshot. Missing, active,
  unknown, stale, duplicate, mismatched, or racing observations fail closed.
  Observation timestamps are bounded to a five-minute freshness window and a
  five-minute maximum future clock skew.
  Observer evidence alone cannot retire a durable assignment: completion also
  requires every retained `leased` or `running` attempt to cross an explicit
  release, expiry, or terminal transition. This prevents the restored exact
  claim path from returning an old assignment after the gate closes, while
  `reconciliation_required` remains unclaimable and scope-blocking until its
  separate reconciliation.
  This is an in-process protocol foundation: no production observer,
  authenticated executor transport, credential revocation, or target-enforced
  fencing is implemented.
- Added a typed post-restore owned-resource reconciliation boundary with strict
  `execution_state`, `owned_resources`, `terminal_reports` ordering. The
  controller store snapshots every restored attempt that crossed
  `execution_started` and transactionally rechecks that bounded subject. The
  application service resolves immutable admitted targets and deterministic
  ownership identities, requires complete independently current target
  coverage including post-snapshot owners, and accepts only exact absence or
  externally enforced isolation. Missing, mutable, conflicting, unknown,
  stale, malformed, duplicate, incomplete, or racing observations fail closed.
  This is a read-only in-process protocol foundation: no production target
  observer, authenticated transport, cleanup automation, quarantine mechanism,
  or external isolation enforcement is implemented.
- Added a bounded transactional lease-expiry sweep to the internal attempt
  dispatch service. One pass observes the controller clock once, orders due
  leases by deadline and immutable creation identity, and commits a limited
  batch of append-only expiry events atomically. Pre-mutation attempts return to
  the queue; running attempts enter `reconciliation_required` and remain
  scope-blocking. A repeated pass after uncertain commit converges to a no-op,
  while an exact retry of one expiry returns the existing transition and rejects
  conflicting attribution. Process-loss, concurrent-sweep, deadline-boundary,
  restore-gate, corruption, and fuzz tests cover the new path. This is an
  in-process use case, not heartbeat collection or a background controller.
- Added a serial in-process expiry worker over the transactional lease sweep.
  It runs one immediate pass, drains at most a configured number of bounded
  batches per cycle, waits on a context-aware interval, and stops on the first
  store or wait error so failure remains visible to its caller. The worker does
  not create a goroutine, collect heartbeats, retry hidden failures, or provide
  controller process supervision. Deterministic lifecycle, batch-cap, error,
  cancellation, and real-store integration tests cover the worker boundary.
- Added typed idempotent heartbeat intake over controller schema v6. The
  request supplies only a stable heartbeat identity, contiguous per-claim
  sequence, and exact lease proof. The store derives renewal duration from the
  immutable initial lease interval already covered by `lease_id`; neither the
  executor nor a parallel intake configuration can override it. One
  serializable transaction commits the `lease_renewed` event and a content-bound
  receipt. Exact or concurrent retries return the original receipt without
  extending twice, while identity/sequence collisions, gaps, stale proof,
  deadline expiry, and post-restore assignment gates fail closed.
  Migration preserves schema-v5 renewal events behind a boundary containing the
  sequence and content identity of the exact final legacy event. Process-loss,
  migration, backup, corruption, deadline, gate,
  concurrency, lease-policy, and fuzz tests cover the path. Historical
  schema-v6 receipts retain their originally applied duration; new heartbeats
  use the lease-bound interval without a schema migration. This intake boundary
  does not schedule heartbeats, authenticate transport, infer executor
  liveness, enforce fencing at the target, or provide a controller process.
- Added executor schema v3 through v6 plus a bounded, transport-neutral assignment
  acquisition and reconciliation service. The executor commits one exact claim
  before a first `ClaimNext`. A retained pending or queue-empty claim is not
  sent to `ClaimNext` again: controller schema v7 either returns its active
  assignment or serializes a content-bound inactive or unassigned tombstone.
  Executor schema v4 atomically retains the matching canonical assignment or
  controller receipt. Schema v5 binds current claims to the controller database
  and assignment epoch; current assignment and receipt schemas carry the same
  identity. Schema v6 allocates monotonic claim-stream positions and preserves
  the greater verified high-water mark when an older journal snapshot is
  restored, preventing sequence reuse without claiming that omitted work has
  stopped. Conflicting or malformed outcomes, direct-admission bypass,
  startup with a pending claim, receipts from another controller, and
  retrospective admission after execution start or lease renewal fail closed.
  Verified backup, schema-v2-through-v6 upgrade, corruption, collision,
  concurrent retry and transaction ordering, process-termination commit
  boundaries, assignment and receipt response-loss, restart, fuzz, and
  cross-store integration tests cover the path. Legacy resolved claims remain
  readable, but a pending claim blocks any migration that would have to invent
  its missing epoch or stream position. Preparation is limited to the first assignment in an
  empty `unresolved` journal. This is not a polling loop,
  post-startup dynamic admission, authenticated transport, automatic epoch
  refresh, target fencing, process supervisor, or deployable executor.
- Added a canonical secret-free executor assignment snapshot and a private,
  process-locked executor journal. The snapshot binds the complete admitted run,
  attempt, deterministic mutation scope, claim, holder, lease generation,
  fencing token, and initial controller deadline. The journal admits exact
  assignments idempotently and retains at most one pending heartbeat per claim
  until the exact content-bound controller receipt is acknowledged. Process and
  response loss therefore preserve heartbeat identity and contiguous sequence;
  receipt validation reconstructs the controller deadline chain before local
  state advances. Child-process exit, controller integration, concurrent retry,
  collision, corruption, and fuzz tests cover the boundary. Continuous
  assignment polling, heartbeat policy distribution, authenticated transport,
  engine invocation, secret resolution, target-enforced fencing, process
  supervision, and recovery verdict construction remain unimplemented.
- Added a transport-neutral, one-step pending-heartbeat delivery service. It
  reads only a request already committed in the executor journal, submits the
  exact identity, sequence, and lease proof through a controller-client
  boundary, and records only the receipt accepted by the journal. Controller
  rejection and invalid receipts leave the request pending. Real journal and
  controller integration tests cover successful acceptance, response loss
  followed by executor restart, concurrent exact delivery, idempotent retry,
  and the no-pending boundary. The service does not prepare heartbeats, own
  timing or backoff, authenticate a transport, infer liveness, or run a
  supervised loop.
- Added a bounded one-cycle heartbeat scheduling service. Explicit controller
  lease timestamps provide renewal duration, while renewal lead time, maximum
  clock skew, and delivery budget define a validated local dispatch window.
  The executor journal now reads the
  assignment deadline and pending request from one transaction and prepares a
  new sequence only when that known deadline is unchanged. Existing pending
  requests retain priority, stale concurrent decisions return `state_changed`,
  and late local observations still defer lease authority to the controller.
  Storage-failure, deadline-race, concurrent preparation, timing-boundary,
  cancellation, and delivery-failure tests cover the new path. This service
  does not run a goroutine, distribute local timing assumptions, verify clock
  synchronization, retry in the background, authenticate transport, infer
  liveness, or provide a deployable executor.
- Malformed controller receipts presented to the executor are now classified
  as heartbeat conflicts before they can advance the durable known deadline.
  Corrupt receipts already retained in the journal remain a separate durable
  corruption failure.
- Added a blocking per-claim heartbeat worker over the bounded scheduling
  cycle. Construction binds one claim for the worker lifetime. It executes
  immediately, polls no later than the calculated due time,
  requires an explicit retry classifier, applies bounded equal-jitter
  exponential backoff, resets retry state after success, rejects concurrent
  use of one worker, and returns typed non-retryable or persistent failures.
  Cancellation remains cancellation, and the worker never creates heartbeat
  identity or infers lease loss. Assignment discovery, durable retry history,
  authenticated transport, process restart policy, and a deployable executor
  remain unimplemented.
- Added payload-free executor-journal diagnostics, manifest-bound online
  backups, and an internal offline restore primitive. Each backup uses SQLite's
  online backup API, private filesystem objects,
  manifest-last publication, source identity binding, full journal verification,
  and SHA-256 checks before publication. Independent verification opens the
  snapshot read-only, strictly decodes the manifest, validates every journal
  invariant, and rehashes the file to detect concurrent change. Publication
  collisions and partial failures fail without overwriting existing artifacts.
  Offline restore requires the configured executor identity and an exact
  journal identity match, creates and verifies a rollback backup before
  replacement, and blocks normal startup behind a durable marker until an
  interrupted operation is explicitly committed or rolled back. Source change,
  uncertain replacement, failed automatic rollback, missing live state, and
  real process-exit paths are covered. Upgrading an internal schema-v1 through
  schema-v4 journal to schema v5 takes the exclusive lock, creates and
  independently verifies a retained pre-migration backup, applies all required
  migrations in one transaction, and fully verifies the result. Failures before
  commit preserve a retryable source journal; failures after commit leave a
  verifiable v5 journal. The digest is an integrity check, not a signature.
  Operator migration and restore commands, backup retention, off-host
  replication, and artifact authentication remain unimplemented.
- Added executor schema v2 with durable startup reconciliation and
  assignment-owned heartbeat supervision. Every successful open invalidates
  prior process ownership and requires a new startup generation. A complete
  pass binds the controller database, random session, exact retained assignment,
  attempt, lease identity and generation, holder, fencing token, event sequence,
  observation time, and deadline into one canonical active or inactive
  disposition per claim. Missing, duplicate, stale, replayed, mismatched,
  deadline-regressing, corrupt, or concurrently changed journal state fails
  closed. Ready and supervising sessions reject new assignment admission, ready
  sessions reject new heartbeat writes, supervising sessions permit heartbeat
  mutation only for active claims, and full verification requires one
  disposition for every retained assignment. Verification also rejects
  heartbeat advancement that is impossible while a session is ready or for an
  inactive disposition. Payload-free diagnostics expose only startup
  generation, phase, and aggregate disposition counts. The current observer
  reads a process-locked local controller store and rejects a pending controller
  restore-reconciliation gate; it is not a remote authentication protocol or a
  transaction spanning controller and executor state. A later controller
  transition remains subject to exact validation by heartbeat intake. A
  separate supervisor constructs every selected worker plan, rechecks
  active deadlines before atomic activation, runs one worker per active claim,
  distinguishes continuous workers from expected completing workers, cancels
  peers on failure, bounds shutdown, and releases durable ownership only after
  every worker stops. An uncooperative worker deliberately leaves the
  session supervising for outer process termination. The caller must not close
  and reopen the journal in the same surviving process after that timeout:
  only process termination proves that the old worker can no longer act.
  Assignment polling, post-startup dynamic admission, retained-running
  checkpoint resume and target reconciliation, target mutation fencing, daemon
  lifecycle, and operator integration remain unimplemented.
- Added a transport-neutral one-assignment engine composition. It commits the
  canonical assignment to the executor journal before local configuration
  resolution, validates exact immutable inventory references and canonical
  native or CNPG execution intent, starts heartbeat maintenance, commits the
  controller `execution_started` boundary, invokes the existing engine, and
  publishes only its validated report through terminal intake. Native and CNPG
  application services now expose construction-only preparation methods, and
  controller start is exactly idempotent while the original lease remains
  current. Real journal/controller/history integration, process loss around the
  start commit, intent drift, failure ordering, cancellation, heartbeat exit,
  invalid report, terminal mismatch, and bounded shutdown are covered. This is
  an internal integration foundation: assignment polling, authenticated
  transport, production secret resolution, target-side fencing, and
  target-observed checkpoint or process-reattachment semantics remain open. The
  result now distinguishes a fully validated durable terminal commit from an
  incomplete return. A
  `passed` report returned with an engine error is contradictory and is withheld
  from terminal publication.
- Added one construction-only startup worker factory that places retained
  `leased` execution and retained `running` recovery under the same durable
  supervisor session. Leased work uses the existing assigned execution service
  and must still commit current controller `execution_started` before engine
  mutation. Running work never reruns the engine. A validated terminal report,
  including `failed` or `aborted`, is expected completing-worker lifecycle
  success without changing its verdict; missing terminal state and worker
  failure cancel peers. Heartbeat shutdown timeout remains fatal after terminal
  commit. Cross-store process-reopen tests cover both authority states. This is
  a fixed startup batch, not post-startup dynamic assignment, automatic engine
  resume, target fencing, or a deployable executor.
- Added retained-running restart recovery without false liveness. The
  replacement worker publishes an already persisted exact report through the
  normal terminal-intake boundary; otherwise it sends no heartbeat and asks the
  controller to expire the attempt until controller time moves the unknown
  outcome to `reconciliation_required`. It never invokes the engine, releases,
  requeues, inspects the target, or performs cleanup. Explicit retry
  classification, bounded jittered backoff, terminal-response-loss, concurrent
  expiry, authority-change, report-divergence, and process-reopen tests cover the
  boundary. Exact terminal retries now also verify that the latest terminal
  event belongs to the original claim, preventing a historical claim from
  accepting a replacement claim's terminal state.
- Registered all executor-journal fuzz targets and the owned-resource observer
  fuzz target in `make fuzz`, including the new canonical startup-observation
  round trip.
- Added deterministic content identity for current engine reports and a typed
  terminal-intake service. It binds the report to the durable run, attempt,
  spec, and exact active lease; saves the complete report through the immutable
  report store; and only then commits the same status and digest to the
  controller ledger. Exact retries survive uncertain report-store and
  controller commits, while conflicting content and stale lease proof fail
  closed. This is an in-process durability boundary, not a remote executor or
  artifact transport.
- Added a typed local execution-intake service that validates current producer
  lifecycle events and terminal reports before durable acceptance. Immutable
  identity, ordering, retry idempotency, and event/report agreement remain
  enforced by the existing history store.
- Added typed in-process services for secret-free fleet compilation and
  bounded read-only history queries. The services reuse the existing planner
  and validating history reader without introducing scheduling, admission,
  persistence, transport, or another recovery state machine.
- Added a typed native-drill application service that composes validated
  configuration, provider, target, probes, preflight, immutable run input,
  evidence, events, and checkpoints independently of the CLI. Direct callers
  may inject durable stores without requiring a report file.
- Added a dated product evidence register that separates implemented pgdrill
  facts, vendor-stated competitor capabilities, engineering inference,
  commercial hypotheses, and Russian regulatory decision triggers.
- Added security architecture for standalone, self-hosted controller, hybrid
  metadata, and regulated deployment profiles; a bounded technical pilot
  acceptance template; and an offline commercial entitlement safety contract.
- Recorded accepted decisions to build a single-tenant self-hosted controller
  before hosted multi-tenancy and to enforce future commercial entitlement only
  at safe admission boundaries for new licensed work.

### Changed

- Executor on-disk schema advances from v10 to v11 for acquisition state. A
  verified backup-before-migrate upgrade is required before mutating older
  journals; older builds reject v11. Offline inspection now accepts executor
  schemas v1 through v11 and may return startup phase `acquiring`. Controller
  schema v12, assignment protocol v3, and engine report formats are unchanged.
- Replaced deployment-specific CNPG names in versioned examples, fixtures,
  documentation, and retained environment metadata with neutral or explicitly
  redacted identifiers. Release and support payloads no longer carry those
  environment-derived namespace, cluster, or kube-context names.
- Revalidated the competitive position against current direct, cloud,
  provider-native, and backup-platform alternatives; narrowed the product
  thesis to heterogeneous self-managed estates; and added a deployment
  classification record that gates data flow, supplier access, regulated
  claims, and pilot approval.
- Routed native and managed CNPG local history event and terminal-report writes
  through the execution-intake service. Historical report import remains a
  separate reader-compatibility path.
- Moved `plan validate`, `plan show`, `history list`, and `history show`
  use-case wiring behind the application services while preserving their
  existing output, error, and exit behavior.
- Reduced the `run` CLI handler to argument/configuration handling, local
  history persistence, result rendering, and exit-code mapping while preserving
  its existing command behavior.
- Updated the dated competitive register with Databasus and a WAL-G fork as
  maintainer-stated alternatives, and corrected the Russian regulatory map for
  FSTEC Orders 117, 137, 240, and 230 plus the 2026-09-01 effect of Federal Law
  568-FZ.
- Defined acknowledged assignment-claim retirement as a prerequisite for any
  claim-ledger compaction. Current claim tombstones remain protocol state and
  must not be deleted by age or row count.
- Extended the Russian regulatory register with the state-system remote-service
  boundary in Government Resolution No. 1024, the 2026-09-11 effective date and
  scope of FSB Order No. 321, and the distinction between software-registry
  qualification and information-security certification.
- Added restore-drill and BackupDrill to the dated competitive evidence and
  made commoditization, operator-effort measurement, and explicit pilot
  win/loss reasons part of the commercial response.
- Refined the commercial and control-plane roadmaps with concrete trust, data,
  state, executor assignment, expiry, recovery, ownership, and promotion gates.
- Removed development branch names from the retained remediation report in
  favor of exact immutable commits.
- Release archives now exclude records under `docs/internal`; engineering
  audit history remains in the repository without becoming customer payload.

### Fixed

- Corrected deployment permissions: native Barman and pg_probackup validation
  can write provider metadata, and catalog read access alone is insufficient.
  Provider starters now warn about these operations. RU/EN instructions align
  config ownership, systemd environment-file readers and provider write paths
  without granting broader privileges or weakening validation.
- First-drill instructions now set the execution account's working directory
  explicitly and save catalog output under its private report directory.
  Both languages distinguish an empty redirected file from a valid catalog
  and require matching the report/history attempt to the actual invocation.
- Source-built integration inventories now use the same pinned Go toolchain
  as the build instead of reporting an unrelated host default. A mismatched
  or unavailable toolchain fails inventory capture. Supplied-archive runs
  remain independent of Go; historical evidence is unchanged.

- Demo rehearsals now verify the finalized result of their own invocation
  rather than a shared latest-run pointer. Version-specific runs cannot report
  stale default-version evidence, and missing completion fails even when an
  earlier report passed. Supplied-archive runs print a retained report path
  without suggesting a source checkout or Go installation.

- Archive-only demo and integration inventories no longer execute an unrelated
  host Go toolchain. A missing or broken Go installation cannot invalidate an
  otherwise successful supplied-binary drill; source-built runs still require
  successful toolchain identification.

- Packaged demo runtime validation now preserves an out-of-root archive
  rejection even when a valid rehearsal entry was already found. Demo and
  integration archive inputs require a complete 40- or 64-character commit.
  The archive-only walkthrough is available in both documentation locales,
  runs Linux binaries only inside Docker, and no longer derives trust from
  executing the downloaded file or advertises a stale release.

- Corrected documentation that advertised the unpublished alpha.30 candidate
  as a downloadable release. Installation now distinguishes historical
  distribution from current source, requires an approved archive identity,
  and stops before extraction on invalid checksums. Both locales describe the
  same verification path. Documentation tests restrict concrete download links
  to reviewed published versions and exercise failure cases in the shell steps.
- Reconciled the original control-plane ADR with the implemented internal
  services, recorded the later exact-source aggregate gates, and corrected the
  Windows CI scope without extending any deployment or support claim.

- Supervisor cancellation no longer discards independent failures joined with
  a context error. Nested heartbeat shutdown timeouts now preserve the durable
  supervising session instead of releasing ownership while a component may
  still be running. Both paths have regression tests, including real stores
  and terminal history.
- YAML durations now reject objects and sequences instead of silently treating
  them as zero. This prevents malformed RTO, RPO, backup-age, and timeout fields
  from disabling limits or selecting defaults. YAML serialization now preserves
  durations as scalars. Previously accepted non-scalar duration input is now a
  configuration error; valid scalar and null/empty input is unchanged.
- Controller-store open now rejects corrupt acknowledgement and retirement
  state, including missing materialized positions and altered checkpoints.
  Open, explicit verification, upgrade verification, and maintenance assessment
  share the same complete current-schema checks. SQLite orphan detection
  preserves the typed domain diagnosis instead of replacing it with a generic
  integrity error.
- Closed the internal controller-rollback replay gap for assignment claims.
  `ClaimNext` now requires the current restore-lineage epoch; a delayed
  pre-restore request cannot acquire post-restore work, and reconciliation can
  only close its original epoch-bound identity. A matching epoch-aware
  tombstone already present in the restored snapshot is confirmed for the
  current epoch without rewriting its ledger row. Current executor claims
  reject epoch-less historical receipts and stale configured controller epochs
  rather than treating them as a match.
- Normal controller-store open now verifies the complete assignment-claim
  resolution ledger, matching explicit verification, backup, restore, and
  upgrade paths. Corrupt resolution identity, ordering, request binding, lease,
  or authority-ending event state therefore fails before the store is returned.
- Managed CNPG verification now normalizes and validates target configuration
  at the application boundary before constructing stores or invoking
  `kubectl`. Programmatic callers therefore receive the same fail-closed
  duration, numeric, recovery, and report validation as file-backed CLI calls.
- CNPG post-restore preflight now merges identical tool-version requirements
  after adding its PostgreSQL and recovery-proof checks. A shared `psql`
  binary is invoked once while retaining every dependent component and
  redaction value in the resulting evidence.
- Coverage verification no longer depends on incidental timing windows while
  `postmaster.pid` changes or a recovery-proof polling deadline expires.
  Descriptor replacement and cancellation during the observation wait now
  have deterministic tests; runtime behavior is unchanged.
- Heartbeat supervision now treats a peer worker that returns `nil` after
  cancellation as a graceful shutdown. The triggering worker still reports an
  unexpected `nil` return as a typed failure, while sibling cancellation no
  longer creates a misleading cascade of worker-exited errors.
- OCI container builds now write inside a private temporary directory and publish
  the final archive atomically only after BuildKit returns a non-empty result
  accepted by the OCI verifier. Failed, interrupted, or rejected builds no
  longer leave a file at the configured container output path.
- OCI image documentation directories now retain search permission, and the
  native container smoke gate reads every bundled license and notice as the
  numeric unprivileged runtime identity.
- Release artifact construction now rejects host-local user-home, workstation
  temporary, and private-workspace paths in packaged support files. Two
  historical CNPG reports retain their original technical evidence with only
  the local workspace prefix normalized and their checksum manifests updated.
- Attempt pagination now exposes and advances by the immutable creation-event
  sequence instead of the latest lifecycle sequence, so later lease or start
  events cannot cause a client to skip attempts created between pages.
- Controller backup verification now validates inventory and run-admission
  metadata against the actual snapshot schema instead of the current binary
  schema. This preserves verified backup-before-migrate upgrades from schema v2
  or v3 without weakening migration or snapshot checks.
- Local PostgreSQL startup now treats a Linux process that disappears while
  `/proc/<pid>/stat` is being read as an early startup exit, preserving the
  structured exit evidence and redacted PostgreSQL log instead of reporting an
  internal process-identity inspection error.
- Current report validation now derives the provider version from retained
  command output and requires both version attributes to match it. Probe
  evidence is bound to its name and type and cannot reuse assurance or
  non-probe evidence; retained `v3` reports without the additive `probe_type`
  attribute remain readable. Version normalization remains bounded valid
  UTF-8 at its truncation boundary.
- Failed operation checkpoints now require completed reconciliation, and an
  attempt-recovery result can claim an already-clean target only with proven
  successful cleanup.
- OCI verification now binds SLSA build arguments and the pinned base-image
  material to the exact release inputs and requires the SPDX inventory to
  include the pgdrill package.

## [0.3.0-alpha.30] - 2026-08-24

### Changed

- The current producer report schema is now `pgdrill.report/v3`. Native
  `passed` reports require a versioned assurance ledger that binds the
  executing pgdrill build, provider version, backup discovery, selected-backup
  validation, restore execution, and PostgreSQL start evidence. Existing `v2`
  reports remain readable under their original strict contract; `v1` and
  `v1alpha1` retain their documented compatibility contracts.
- Local and GitHub Actions OCI builds now record an explicit BuildKit builder
  identity. OCI verification therefore rejects older attestations whose SLSA
  predicate has an empty builder identity, including the previously published
  `v0.3.0-alpha.29` image archive.

### Fixed

- Run-event publication now retries one immutable payload after uncertain
  acceptance, reconciles pending start and stage events before allocating the
  next sequence, and never rewrites a terminal report to contradict a
  potentially accepted terminal event. Cancellation is checked through the
  final `passed` commit boundary for native and managed drills.
- Latest-backup selection uses canonical backup ID as the final timestamp
  tie-break; duration policies compare exact durations while serializing
  positive sub-millisecond observations with safe ceiling semantics; malformed
  restore-step names are rejected before target mutation.
- New report directory chains use durable parent-directory synchronization,
  and invalid first history events are rejected before creating an empty
  attempt.
- CNPG discovery and cleanup now distinguish absent objects from API failures,
  tolerate a proven concurrent deletion, reject replacement identities,
  choose fallback images independently of Pod list order, and reject missing
  or null Kubernetes `items` envelopes.
- pgBackRest selective verification now requires version 2.55 or newer only
  when enabled. Barman preserves exact native retention status and recognizes
  only `KEEP:FULL` and `KEEP:STANDALONE` as permanent backups.
- Release publication is no-clobber and transactional: it preflights all final
  paths, publishes the checksum manifest last, supports byte-identical retries,
  rolls back only transaction-owned links, and synchronizes the output
  directory.
- OCI verification now validates structural SPDX and SLSA predicate content,
  reports an index digest that identifies the exact verified index, and bounds
  compressed size, expanded size, per-entry size, aggregate bytes, entry count,
  and special archive entries.
- Successful informational and history-import commands now return an error
  when their stdout result cannot be written; history import distinguishes a
  persisted mutation from a failed confirmation write.
- Current v3 report validation rejects duplicate restore operation names, so
  one name-bound execution proof cannot satisfy multiple distinct restore
  checkpoints. Historical v2 reader compatibility is unchanged.
- OCI verification now binds each release binary to the expected version,
  full commit, and normalized build date. The container gate also reproduces
  the complete release archive set from an exact clean source checkout before
  BuildKit, preventing stale binaries from being relabeled as a newer build.
- Official archives and OCI images now include the license and patent notices
  for the Go runtime, `golang.org/x/sys`, and `gopkg.in/yaml.v3`. Release tests
  bind those notices to the pinned toolchain and runtime module versions so a
  dependency update cannot silently omit a required attribution review.
- The positive native compatibility campaign no longer treats WAL-G 3.0.7
  `current_cluster` verification as selected-backup evidence. Current
  candidate evidence starts at WAL-G 3.0.8; older 3.0.7 field observations
  remain historical and explicitly narrower.
- Local restore startup now overrides inherited PostgreSQL paths, listeners,
  replication settings, executable recovery hooks, background workers,
  preload/JIT libraries, TLS hooks, authentication files, and external
  logging/PID destinations. Attempt-owned HBA and identity files prevent
  restored LDAP, RADIUS, PAM, and include rules from running during probes.
  Every built-in local probe uses a versioned persisted connection identity
  that clears role/database preload settings and temporary tablespace
  selection. Provider `restore_command` remains active for WAL recovery;
  documentation now states the residual OS/container isolation requirement
  explicitly.
- Local startup now derives version-specific settings from the restored
  `PG_VERSION`: PostgreSQL 12–15 clear `promote_trigger_file`, while 16 and
  newer omit the removed parameter. Missing, malformed, or pre-12 version
  files fail before postmaster launch, and the observed major is recorded in
  runtime evidence.
- Recovery-target observation now schema-qualifies every PostgreSQL system
  function with `pg_catalog`, preventing a restored database or role
  `search_path` from substituting user-schema functions in recovery evidence.

## [0.3.0-alpha.29] - 2026-08-19

### Changed

- Public installation instructions now reference the exact
  `v0.3.0-alpha.29` archives and checksum manifest.
- Release signing now pins Cosign `v3.1.3`; this includes the corrected
  Sigstore bundle signing path from `v3.1.2` and the subsequent legacy-bundle
  verification hardening from `v3.1.3`.
- Release workflows now pin `docker/setup-buildx-action` `v4.3.0`, which uses
  the supported Node.js 24 action runtime.

### Fixed

- OCI signing and verification now select the Sigstore bundle format
  explicitly and retry bounded registry reads after publishing the signature.
  A missing or identity-mismatched signature still fails the release before a
  GitHub Release is created.

## [0.3.0-alpha.28] - 2026-08-19

### Changed

- Public installation instructions now reference the exact
  `v0.3.0-alpha.28` archives and checksum manifest.

### Fixed

- The checksum manifest covering all release archives, the release-wide SPDX
  SBOM, and the published OCI digest now use pinned Cosign keyless signatures
  that are verified against the exact GitHub Actions workflow, tag ref,
  repository, source commit, and trigger.
  This preserves fail-closed signing while the source repository is private
  without depending on GitHub Artifact Attestation storage, which is not
  available to user-owned private repositories outside Enterprise Cloud.

## [0.3.0-alpha.27] - 2026-08-19

### Changed

- Public installation instructions now reference the exact
  `v0.3.0-alpha.27` archives and checksum manifest.

### Fixed

- OCI release verification now accepts both the transitional in-toto
  `Statement/v0.1` envelope emitted by older BuildKit releases and the stable
  `Statement/v1` envelope emitted by current releases. Subject digests,
  predicate annotations, SPDX presence, and SLSA provenance remain mandatory.

## [0.3.0-alpha.26] - 2026-08-19

### Added

- Equivalent Russian and English operator documentation now covers
  installation, first-drill execution, configuration, recovery claims,
  providers, targets, probes, evidence, scheduling, interruption recovery,
  troubleshooting, CLI usage, compatibility, support, and licensing. An exact
  manifest binds every public route to reviewed repository fact sources; tests
  enforce locale route, heading, executable-example, asset, CLI, and
  compatibility-summary parity. The strict static build publishes only the
  allowlisted source trees and theme overrides, so it does not expose the
  private repository, internal evidence, or commercial documents. A separate
  CI job installs the pinned documentation toolchain and verifies both locale
  builds without publishing them.
- Public installation instructions now identify one exact prerelease and four
  versioned platform archives, verify the aggregate SHA-256 manifest, and keep
  provider CLIs and PostgreSQL tools outside the distribution contract.
- Release-candidate checks now run the generated Linux amd64 archive in pinned
  CentOS 7 userspace for `version` and a bounded read-only metadata parse. This
  smoke proves archive portability only, not provider or restore compatibility.
- A bounded legacy Barman metadata utility validates retained catalog and
  `.barman-recover.info` input without running Barman, an operator script, SSH,
  archive extraction, PostgreSQL, or cleanup. It is excluded from the recovery
  compatibility matrix, and `pgdrill run` rejects the recovery-only profile.
- A commercial-readiness roadmap now separates the standalone engine from
  subscription mechanics, a future self-hosted control plane, ownership
  hygiene, and customer-specific compliance work. It explicitly rejects a
  network-dependent kill switch and does not turn the current prerelease into
  a regulatory or certification claim.
- A standalone `SUPPORT.md` now defines the pre-1.0 evaluation, commercial
  contact, evidence, and no-SLA boundaries. It is included in deterministic
  release archives and linked from the user and contributor documentation.

### Changed

- Provider-specific evaluation handoff material and its bespoke compact
  distribution were removed from the public manual and release tooling. Legacy
  metadata inspection remains a bounded CLI utility with an explicit no-restore
  boundary in the compatibility reference.

### Fixed

- The archive-only demo rehearsal now shadows both Git and Go with failing
  fixtures instead of assuming that system directories contain no Go binary.
  This keeps the no-source-toolchain assertion effective across GitHub runner
  images without making the test depend on their preinstalled `PATH`.
- The pinned release compiler and release, compatibility, and security
  workflows now use Go 1.26.6, which includes standard-library security fixes
  absent from the previous 1.26.5 pin.
- Legacy Barman `show-backup` validation now rejects malformed WAL segments,
  inconsistent timelines, and descending LSN ranges instead of recording those
  values as apparently valid selected-backup metadata.
- Deterministic Linux archives now carry the versioned runtime scripts required
  by the local rehearsal. With a supplied archive, the rehearsal verifies and
  extracts that artifact instead of silently requiring a source checkout, Git,
  or a Go toolchain; regression coverage includes absent Git/Go and macOS Bash
  3.2 empty-array behavior.

## [0.3.0-alpha.25] - 2026-08-13

### Fixed

- Checkpoint stores now reject reconciliation-marker regression and arbitrary
  rewrites of published `intent`, `succeeded`, and `failed` records while
  retaining exact idempotent retries, repeated `unknown` diagnostics, and the
  one-way promotion that records independent reconciliation proof.
- A repeated owned-target cleanup now preserves a previously recorded
  reconciliation marker when the next destroy attempt fails, rather than
  attempting an invalid marker regression while retaining the new diagnostic.
- History summary indexes now reject impossible timestamps, event/lifecycle
  combinations, report-derived metadata without a report, and evidence or
  blocking-policy counts outside the canonical report contract before
  `history list` trusts the lightweight index.
- Stress campaigns now expose a finite `STRESS_TIMEOUT` instead of inheriting
  the Go test driver's ten-minute ceiling, and semantic fuzz targets reject
  inputs above 256 KiB while resetting an isolated repository-local fuzz cache
  before each campaign. Extended torture runs therefore remain bounded without
  mistaking accumulated random corpus, oversized mutations, or a scaled
  repetition count for an engine deadlock.
- Release source inspection, toolchain discovery, and cross-build diagnostics
  now bound both stdout and stderr instead of allowing a failing external
  command to grow the release process in memory without limit; an overflowing
  child process is terminated rather than left to stream until its timeout.
- Compatibility matrix readers now enforce a 4 MiB input limit before YAML
  parsing; both compatibility CLIs use the bounded reader for user-selected
  matrix paths.
- Native compatibility evidence readers now re-check the opened file and bound
  the stream itself. Matrix references reject symlinks and oversized anchored
  Go or Markdown files instead of accepting a path outside the declared root.
- Aggregate Go coverage now canonicalizes duplicate `-coverpkg=./...` profile
  fragments before enforcing the statement floor, preserving a raw profile for
  inspection and counting each source block once regardless of how many test
  binaries exercised it.

## [0.3.0-alpha.24] - 2026-08-12

### Fixed

- Native WAL-G compatibility matrices now reuse one checksum-verified binary
  per exact version, operating system, and architecture across PostgreSQL
  cells. The first download retains bounded retries, so a transient upstream
  release outage no longer invalidates later cells after the immutable runtime
  was already fetched successfully.

- CNPG integration evidence now records an absent host Kubernetes context as
  the explicit value `none`. Artifact finalization rejects empty values,
  malformed records, duplicate keys, and empty runtime inventories before
  producing a checksum manifest, preventing a green workflow from uploading
  evidence that the exact-candidate importer cannot consume.
- Candidate artifact verification is now bound to the report's exact canonical
  reference set instead of confusing its reference-index digest with a blob
  digest.
- Finalized integration artifacts now retain empty container-owned store locks
  as local runtime state while excluding them from manifests and transport.
  Nonempty locks and every other hidden path are rejected, so all transported
  files remain checksummed without weakening private engine file permissions;
  traversal and per-file hashing failures now also fail closed.
- Native evidence import now verifies every retained report, runtime inventory,
  source state, and WAL-G recovery record against its run manifest before
  constructing the standalone candidate overlay.
- The candidate release runbook now verifies GitHub's SHA-256 digest over each
  downloaded artifact ZIP before extraction and internal manifest validation.

### Added

- A strict supplemental exact-candidate campaign and importer for WAL-G 3.0.8
  S3-compatible recovery on PostgreSQL 18.4 and CNPG 1.29.2 with Barman Cloud
  Plugin 0.13.0 on PostgreSQL 15.17. The full Linux amd64 workflow now emits
  separate native and supplemental artifacts; one fail-closed packaging command
  checks their shared version, commit, platform, toolchain, checksums, runtime
  identities, recovery semantics, durable stores, and owned cleanup before
  producing a combined standalone matrix and audit.
- A fail-closed native compatibility evidence importer backed by one shared
  13-cell TSV definition. It validates clean campaign metadata, exact
  version/commit/platform/toolchain identity, complete latest/PITR reports,
  runtime inventories, bounded regular files, and existing exact protocol
  templates before retaining a minimal checksummed bundle and adding sorted
  field entries. Provenance validation binds the GitHub run URL, artifact run
  ID, architecture, semantic pgdrill version, and campaign metadata.
- An exact-candidate compatibility audit in text or JSON form. It filters on
  both full commit and version, reports provider/target coverage, detects the
  automated `v1.0` PostgreSQL-major, Linux amd64, latest/PITR, WAL-G S3, and
  CNPG plugin gaps, and keeps publication, independent review, repeated runs,
  and external pilot as explicit manual gates.
- A standalone native candidate-evidence packager that avoids the immutable
  commit self-reference problem. It emits bundle-relative references, a
  validated matrix, text and JSON audits, and checksums while leaving WAL-G
  S3, CNPG, publication, signing, and independent verification visibly open.
- The native compatibility workflow now accepts an explicit candidate version
  instead of always embedding `v0.0.0-integration`, allowing remote native
  reports to match the exact prerelease build identity under review.
- Retained native Linux amd64 evidence for all 13 provider matrix cells from
  `v0.0.0-integration` commit `b88ac851f47b3e2869c165ac6b418aeabfac9cf4`.
  Twenty-six latest/timestamp field points cover WAL-G 3.0.7/3.0.8, Barman
  3.13.3/3.19.1, pgBackRest 2.55.1/2.58.0/2.59.0, pg_probackup 2.5.15/2.5.16,
  and the exact declared PostgreSQL 14.23 through 18.4 cells without promoting
  the CI run into a published, remote-storage, performance, or customer claim.
- Native evidence import now rejects impossible campaign time ranges and any
  extra runtime inventory outside the exact declared matrix. WAL-G recovery
  evidence is semantically validated across its canonical plan digest,
  recovery result, unresolved mutation, owned cleanup, and clean retry report.

- A pinned `staticcheck` gate in the deterministic local and release checks,
  plus a separately version-pinned `govulncheck` command and scheduled
  least-privilege GitHub workflow. The vulnerability scan remains outside the
  reproducible candidate gate because it depends on a changing external
  database.
- Regression coverage for partial-probe capacity failures, history-path
  precedence, immutable history byte accounting, release support-file modes,
  OCI platform formatting, legacy tar regular-file acceptance, local receipt
  temporary names, and platform process-ID bounds.
- Explicit WAL-G `wal_verify` scopes: the default `selected_backup` protocol is
  admitted for `>=3.0.8,<4.0.0`, while the legacy `current_cluster` protocol is
  admitted for `>=3.0.7,<4.0.0`. Doctor and drill evidence retain the effective
  scope, exact version constraint, and selected backup identity only when that
  protocol actually binds the check to it.
- A clean-candidate native compatibility matrix with 13 unique cells: current
  WAL-G, Barman, pgBackRest, and pg_probackup releases on PostgreSQL 18.4;
  WAL-G across exact PostgreSQL 14.23 through 18.4 profiles; and pinned
  previous provider releases on PostgreSQL 17.10. The runner continues after
  cell failures and retains aggregate metadata, per-cell logs, exit status,
  and duration without turning an unreviewed harness pass into a support claim.
- Retained exact `v0.3.0-alpha.15` native Linux arm64 evidence from a clean
  13/13 compatibility campaign built with the pinned Go 1.26.5 toolchain.
  Twenty-two new field points cover latest and timestamp recovery for WAL-G 3.0.8
  on PostgreSQL 14.23, 15.18, 16.14, and 18.4; WAL-G 3.0.7, Barman 3.13.3,
  pgBackRest 2.55.1, and pg_probackup 2.5.15 on PostgreSQL 17.10; and current
  Barman, pgBackRest, and pg_probackup versions on PostgreSQL 18.4. Previously
  retained WAL-G 3.0.8 and pgBackRest 2.58.0 PostgreSQL 17.10 points were
  rechecked without duplicating their matrix claims.
- Exact provider-version selectors and isolated caches for WAL-G 3.0.7/3.0.8,
  Barman 3.13.3/3.19.1, pgBackRest 2.55.1/2.58.0/2.59.0, and pg_probackup
  2.5.15/2.5.16, plus immutable PostgreSQL 14.23, 15.18, 16.14, and 18.4
  profiles alongside the retained 17.10 and historical 18.3 profiles.
- Explicit SQL boolean assertions through `probes[].expect_true`. Assertion
  mode requires exactly one PostgreSQL `true` value, fails closed on false,
  empty, multiple, or truncated output, and suppresses the result value from
  durable evidence while retaining structured execution metadata.
- Bounded selected-backup Prometheus metrics for kind, status,
  provider-reported timestamps, and finish-time age at drill start. Backup IDs
  remain outside metric labels and invalid negative ages are omitted.
- An evidence-led assurance boundary and sizing protocol that distinguish one
  observed drill from source identity, arbitrary format/version support,
  large-volume capacity, and customer RTO/RPO guarantees.
- An explicit fixture-backed Barman `legacy_2_4_recovery_only` profile with
  strict text `list-backup`/`show-backup` parsing, declared timezone handling,
  selected-backup `DONE` validation, and fail-closed rejection of unavailable
  checks and native restore planning. This is a bounded parser/control-surface
  addition, not yet a Barman 2.4/PostgreSQL 9.4 compatibility claim.
- Barman profile-aware doctor gates: the full JSON/restore protocol is bounded
  to `>=3.12.0,<4.0.0`, while the legacy recovery-only parser is bounded to
  `>=2.4.0,<2.5.0`. The normalized version and applied constraint are retained
  in preflight evidence without presenting the protocol range as field proof.
- A generated README compatibility summary now aggregates only exact retained
  field cells across provider or target versions, PostgreSQL versions,
  platforms, and recovery targets. Fixture and controlled evidence are
  excluded, and a deterministic check prevents documentation drift.
- A native Windows CI lane now compiles the complete Go test graph and executes
  focused file-lock/DACL and identity-bound recovered-process tests. This
  strengthens the existing cross-build boundary without presenting the
  POSIX-oriented provider drill suite as Windows runtime support.
- A documentation index, first-drill getting-started guide, and recurring
  operator guide that separate user workflows from protocol, contributor,
  demo, and roadmap material.
- Uncached repository and packaged Markdown link validation in the normal
  `make check` gate, plus explicit `make docs-check`, `make help`, and bounded
  `make clean` targets.
- Self-contained release documentation under its canonical repository paths,
  with build-time validation that rejects broken links in the packaged
  documentation and excludes local Terraform state, plans, provider caches,
  and variable files.
- A bounded-access Yandex Cloud participant runbook covering SSH and
  ProxyJump setup, WAL-G and pgBackRest inspection and execution, recovery
  claim interpretation, stop conditions, and operator escalation boundaries.
- Explicit hosted-demo report semantics: each immutable run-specific report is
  authoritative, while the provider's atomic `current` copy exposes the latest
  structurally valid terminal outcome, including failures.
- A Terraform-managed reserved public IPv4 for the Yandex Cloud runner, so
  planned VM stops and starts preserve participant SSH destinations.
- Local exact-release-artifact pgBackRest rehearsal and an isolated
  three-VM Yandex Cloud pgBackRest demo profile alongside the existing WAL-G
  path. Both require a real full backup, post-backup WAL replay, native
  provider validation, structural probes, policy evaluation, report identity,
  and owned cleanup while provider discovery, validation, and restore logic
  remain in Go.
- Retained exact `v0.3.0-dev` field evidence for two consecutive pgBackRest
  2.58.0 latest-recovery drills against PostgreSQL 18.4 on Yandex Cloud Linux
  amd64. The owner-operated NFS topology binds both passed reports to commit
  `92e8bfcc82165d4ad11a80dbda90790bdc4d0b7d` and archive SHA-256
  `f3b1404d3404d689aa16a0f85060af077b6055e372efbfb2c9fecb39fb662552`,
  two source-side native checks, selected-set verification, distinct
  post-backup WAL segments, all five required policy verdicts, operation
  checkpoints, and owned cleanup. The repository-only runner records
  `pgbackrest check` as skipped because that command requires PostgreSQL-host
  access; this is a topology observation, not a published-release, customer,
  cloud-support, or production-RTO claim.
- Retained exact `v0.3.0-dev` field evidence for two consecutive WAL-G 3.0.8
  latest-recovery drills against PostgreSQL 18.4 on Yandex Cloud Linux amd64.
  The owner-operated three-VM NFS topology binds both passed reports to one
  candidate archive and commit, post-backup WAL replay, authenticated probes,
  required policy verdicts, operation checkpoints, cleanup, endpoint-free
  infrastructure inventory, and explicit customer-access limitations.
- A fail-closed second PostgreSQL-major integration profile: all four native
  provider drills now run against either the default PostgreSQL 18.3 or pinned
  PostgreSQL 17.10 platform manifests, with isolated caches, exact runtime
  inventory, dynamic server/client discovery, and one aggregate
  `test-integration-postgresql-17` gate. The pg_probackup profile additionally
  verifies the official PostgreSQL 17.10 source digest and applies its
  PostgreSQL 18 compatibility patch only to the PostgreSQL 18 build.
- Retained exact `v0.3.0-alpha.14` Linux arm64 field evidence for WAL-G 3.0.8,
  Barman 3.19.1, pgBackRest 2.58.0, and pg_probackup 2.5.16 latest and
  timestamp recovery against PostgreSQL 17.10. All eight matrix points bind
  passed reports to one clean commit, a Go 1.26.5-built candidate archive,
  provider-native validation, SQL recovery boundaries, and checksummed raw
  evidence.
- A second real WAL-G 3.0.8 integration profile backed by pinned MinIO and
  MinIO Client platform manifests on a private Docker network, with
  execution-bound S3 credentials, latest and timestamp recovery, WAL
  validation, process-loss reconciliation, retained object inventory,
  credential-leak rejection, and explicit harness cleanup proof.
- Retained exact `v0.3.0-alpha.12` Linux arm64 field evidence for WAL-G 3.0.8
  latest and timestamp recovery against single-node MinIO, plus
  capability-specific matrix validation of the S3 execution path and typed
  storage runtime inventory.
- Real Barman 3.19.1, pgBackRest 2.58.0, and pg_probackup 2.5.16 timestamp-PITR
  integration paths with exact pre/post-target transactions, native WAL
  retrieval, independent reports, durable history verification, policy
  assertions, structural probes, and owned cleanup.
- Retained exact `v0.3.0-alpha.8` field evidence for those three native
  timestamp-PITR paths, plus capability-specific matrix validation that
  requires a passed SQL boundary probe, attached evidence, recovery proof,
  and all five required policy verdicts.
- An explicit `PGDRILL_INTEGRATION_TARGET_ARCH` override for native-provider
  gates, with strict architecture validation and separate Docker-daemon versus
  Linux build-target inventory for reviewed cross-architecture observations.
- Typed compatibility `runtime_inventory` evidence that binds cross-architecture
  claims to the executed platform, container architecture, exact candidate
  archive, checksum, version, and commit.
- Typed CNPG Barman Cloud Plugin recovery with exact Barman backup-ID binding,
  read-only `externalClusters[].plugin` manifests, source plugin/ObjectStore
  discovery, selected-Backup method and plugin validation, fixture-driven JSON
  parsing, and structured plugin identity/version evidence.
- A checksum- and digest-pinned CNPG 1.29.2 / Barman Cloud Plugin 0.13.0 live
  KinD drill with real MinIO backup, post-backup WAL replay, recovery probes,
  policy evaluation, artifact/history verification, and ownership-scoped
  cleanup.
- A narrow compatibility evidence cell for the exact clean
  `v0.3.0-alpha.6`/CNPG 1.29.2/Barman Cloud Plugin 0.13.0/PostgreSQL 15.17
  Linux arm64 candidate observation, with a content-addressed recovery
  manifest and capability-specific matrix validation.
- An explicit `target.cnpg.recovery_method` protocol with strict
  `backup_resource`/`plugin` configuration validation and a runnable plugin
  target example.
- A minimal non-root `linux/amd64` and `linux/arm64` OCI distribution assembled
  only from the exact checksummed Linux release archives, with a digest-pinned
  Debian runtime base, digest-pinned BuildKit Syft scanner, immutable OCI
  labels, an archive-allowlisted Docker context, and no bundled provider
  toolchain.
- A Go OCI-layout verifier that checks content-addressed blobs, the exact
  platform set, non-root runtime configuration, version/commit/base labels,
  per-platform binary equality with the release archives, and attached SPDX
  SBOM plus SLSA provenance statements.
- Tag-workflow generation of a release-wide SPDX 2.3 SBOM, signed
  GitHub/Sigstore SBOM and build-provenance bundles, a multi-architecture GHCR
  image, signed image provenance, digest-bound image smoke verification, and
  release assets describing the immutable image reference.
- Stable `v1` schema identifiers for newly produced reports, drill specs, run
  events, operation checkpoints, policy evaluations, artifact references and
  local stores, fleet/plan documents, compatibility matrices, doctor output,
  local history envelopes, and interrupted-attempt recovery plans/results.
- `pgdrill attempt recover` with read-only planning, absolute path scope,
  immutable history/config identity checks, deterministic cleanup operations,
  exact digest confirmation, an explicit stopped-executor assertion,
  terminal-report collision checks, observation-only source reconciliation,
  ownership-guarded local cleanup, post-cleanup proof, structured unresolved
  outcomes, and idempotent retry.
- A real WAL-G process-loss gate that blocks after durable `backup-fetch`
  intent, sends `SIGKILL` to the complete drill process group, retains the
  incomplete attempt, applies digest-confirmed owned-target recovery, and
  requires a fully passed new attempt without rewriting the interrupted
  history.
- `pgdrill history migrate` with deterministic dry-run planning, exact digest
  confirmation, strict source-tree hashing, a previously absent destination,
  private staging, byte-preserved historical records, stable migration
  provenance, complete destination verification, atomic publication, and
  idempotent retry.
- Frozen-floor migration tests proving that the exact `v0.3.0-alpha.1` source
  remains unchanged, every retained file under `runs/` is copied byte-for-byte,
  interrupted copies can restart, stale plans fail, and the stable destination
  accepts new stable logical runs and attempts.
- Actual child-process kill tests at post-rename/pre-progress boundaries for
  history retention and artifact GC. Full verification exposes the interrupted
  maintenance state, and an exact retry completes it without identity drift or
  orphaned data.
- Retained exact `v0.2.0-rc.2` field evidence for WAL-G 3.0.8 timestamp PITR
  with PostgreSQL 18.3 on Linux arm64, including a proven before/after
  transaction boundary and published-archive identity.
- A strict daemon-free `pgdrill.fleet/v1` planner with typed sources,
  target pools, probe profiles, recovery policies, and drill sets; exact
  ID/label selectors; deterministic capacity-aware placement; bounded
  expansion; immutable revisions and digests; mutation counts; and structured
  compatibility rejections.
- `pgdrill plan validate` and `pgdrill plan show` text/JSON surfaces that
  compile plans without secret resolution, repository access, or
  infrastructure mutation, plus a runnable fleet example.
- A private `pgdrill.history-store/v1` local directory store with
  versioned metadata, immutable run/spec/attempt identity, append-only
  idempotent events, terminal report snapshots, strict integrity reads,
  bounded immutable list indexes, atomic publication, and cross-process
  locking.
- `pgdrill history list`, `history show`, and `history import` commands, plus
  opt-in `-history-dir` event/report persistence for native and CNPG drills.
- `pgdrill history verify` for full decoding and integrity validation of every
  retained spec, event, report, summary relationship, artifact reference, and
  resumable retention state.
- A deterministic `history prune` plan/apply protocol with an RFC3339 cutoff,
  per-run latest-attempt protection, audit-artifact protection, exact digest
  confirmation, stale-plan rejection, exclusive locking, atomic same-store
  moves, durable progress markers, and process-loss resume. Dry-run is the
  default and artifact blobs are never deleted.
- A frozen private-history archive from the exact `v0.3.0-alpha.1` WAL-G
  rehearsal at commit `0b8358cde90abfcf6b96964ce7ecd6443dbfb1c3`,
  establishing the first explicit pre-GA read-compatibility fixture.
- A versioned local artifact-store metadata and immutable claim layer that
  preserves every observed retention/redaction classification for a
  content-addressed blob and refreshes last-observed state on deduplicated use.
- `pgdrill artifact verify` for full blob hashing, claim/layout validation,
  complete locked-history reference resolution, and interrupted-GC
  maintenance reporting.
- A dry-run/digest-confirmed `pgdrill artifact gc` protocol with a strict age
  cutoff, live-reference protection, default audit/legacy/temporary
  protection, stale-scope rejection, same-store trash, durable progress, and
  deterministic process-loss resume.
- Failure, corruption, schema-version, permissions, idempotency, concurrent
  retry, canceled-run, planner determinism, capacity, and expansion-bound tests
  for the new planner and history contracts.
- History-backed acceptance in every disposable provider and CNPG integration
  drill, including strict full-record reads, terminal-event/report assertions,
  bounded list views, and an archived raw store in the checksummed artifact
  set.
- Unix process-group cancellation and platform process termination with
  bounded inherited-pipe waiting in the command runner, preventing a timed-out
  provider subprocess from holding evidence capture open indefinitely and
  preventing Unix descendants from outliving the attempt.
- Native Go fuzz targets for provider JSON, configuration, canonical specs,
  reports, fleet plans, compatibility matrices, command evidence, and
  canonical validators, plus reproducible coverage, stress, and aggregate
  torture gates for development review.

### Changed

- The active release roadmap now defines explicit alpha, beta, RC, `v0.3.0`,
  and `v1.0.0` entry gates while preserving the feature freeze and keeping
  control-plane/UI work behind engine release evidence.
- Fuzz campaigns now use an explicit four-worker default, configurable through
  `FUZZ_PARALLEL`, instead of scaling implicitly to host CPU count and risking
  resource-driven campaign termination.
- Exact compatibility-matrix execution now fails before Docker when the active
  Go toolchain differs from `.go-version`, records the toolchain in campaign
  metadata, and is regression-tested through both direct-script and Makefile
  entry points.
- The `smoke` probe preset now evaluates a boolean SQL assertion instead of
  accepting successful `psql` execution without checking its result.
- Release checks now verify downloaded module content, enforce aggregate test
  coverage with a raised 75% floor, and retain coverage as a release gate
  rather than an optional local-only signal.
- Current source and future release artifacts are now licensed under the
  standard PolyForm Noncommercial License 1.0.0, with separate commercial
  licensing available from the copyright owner. The Apache-2.0 grant for
  repository history and releases through commit `1f394e0` is preserved and
  documented explicitly; release archives and OCI metadata carry the new
  license boundary without rewriting historical artifacts.
- The local demo rehearsal now accepts either a clean local release candidate
  or a published archive and labels the result as local Docker evidence without
  implying publication.
- Native provider adapters now share exact evidence, alias, duration, and map
  helpers; native and managed engines share result, preflight, attempt, and
  policy lifecycle scaffolding. Provider-specific parsing semantics and
  persistence state machines remain explicit.
- Artifact inventory uses one type-constrained unique-sort implementation for
  media types, retention classes, and redaction states without changing
  canonical ordering.
- Native targeted recovery now configures `recovery_target_action=pause` and
  accepts attainment only when PostgreSQL proves an actual paused replay state;
  a pending pause request or an already-promoted server fails closed. Plain
  `latest` recovery must complete without a pause.
- Provider discovery preserves canonical backup identity under redaction.
  Configured redaction values that occur in provider IDs, other canonical
  backup fields, check/evidence identifiers, probe names, or structured
  attribute keys now reject the observation instead of silently changing its
  meaning; only diagnostic values are rewritten.
- Redaction cardinality and byte limits are checked before matcher
  construction, command environment names cannot contain configured secret
  values, and custom runners can retain the invocation redaction contract for
  adapter normalization. `Result.WithRedactValues` now re-sanitizes every
  durable command-evidence field while preserving raw in-process parser input;
  structurally invalid redaction sets erase durable text instead of emitting a
  replacement that can itself contain the configured literal.
- Canonical native and managed drill specifications, CNPG target manifests,
  and discovered CNPG resource identity now reject configured redaction
  literals that would alter immutable intent instead of hashing or applying
  sanitized identities.
- Provider parsers now reject conflicting canonical aliases for backup
  identity, timestamps, WAL boundaries, timelines, and PostgreSQL versions.
  WAL-G verification, preflight expansion, configured probes, and retained
  `pg_isready` retry evidence are bounded before they can overflow a report.
- Coverage runs now use `-coverpkg=./...`, attributing shared conformance and
  integration execution to the production packages under test while retaining
  the rule that coverage without behavioral assertions is not correctness
  evidence.
- Config loading is bounded to 4 MiB and accepts exactly one JSON or YAML
  document. Barman, pgBackRest, and pg_probackup JSON readers likewise reject
  concatenated or trailing values, while WAL-G and Barman discovery reject
  scalar roots instead of treating malformed output as an empty catalog.
- Shared JSON decoding now rejects duplicate object members, invalid UTF-8,
  unpaired UTF-16 surrogate escapes, excessive nesting, and case-folded
  aliases of declared struct fields while retaining exact unknown-field
  policy at each call site.
- Durable command output normalizes invalid byte sequences to valid UTF-8
  before evidence truncation; raw in-memory adapter output remains unchanged.
- Command execution uses one inherited-environment snapshot for both the child
  process and redaction, redacts inherited sensitive variables, and never
  exposes an unredacted process error through `errors.Unwrap`.
- Checkpoint recovery now requires private root, attempt, lock, and journal
  permissions and binds every opened journal file to its pre-open filesystem
  identity before trusting persisted state.
- Artifact, checkpoint, history, retention, migration, and GC paths open
  persisted state and lock files through private no-follow descriptors. History
  writes stop while maintenance is pending, and interrupted artifact GC
  recovers every durable publication prefix without widening deletion scope.
- Policy verdict validation now rejects contradictory status/evidence-basis
  pairs and observations attached to bases that did not measure a duration.
- Canonical report capacity limits now cover checks, evidence records,
  operations, command arguments, command environment entries, and the
  documented 1 MiB durable output previews at both engine and reader
  boundaries.
- Newly produced passed reports bind every required probe descriptor to at
  least one passed check, require the selected backup for native drills,
  recompute policy verdicts from retained facts, and bound operation, command,
  and evidence timestamps to the report interval.
- Local target recovery binds a retained PostgreSQL PID to its operating-system
  process creation identity before signalling or deleting owned state, closing
  the PID-reuse ambiguity. CNPG cleanup records success only after both the
  owned Cluster and its owned PVCs are observed absent.
- Canonical SHA-256 validation now accepts only lowercase hexadecimal digests,
  and artifact GC, history retention, migration, and full-store verification
  reject persisted counts, byte totals, reference totals, and maintenance
  states that exceed their documented store or report capacity.
- Local restore preparation now establishes a private mode `0700` work
  directory before publishing ownership. Recovery accepts only bounded,
  private, identity-matching operation receipts whose PostgreSQL data and log
  paths remain inside that owned directory.
- The repository now retains the canonical historical Apache-2.0 license text
  and a separate project `NOTICE`; deterministic release archives and OCI
  images include both alongside the current license boundary.
- pg_probackup timestamp targets now fail before repository access unless they
  use the provider's whole-second precision; accepted RFC3339 values are
  converted to the native space-separated UTC representation.
- CNPG documentation now reflects the current 1.29.2 deprecation schedule
  (in-tree Barman Cloud removal in 1.31.0) and keeps plugin manifest support
  separate from an unproven live compatibility claim.
- The clean-tree aggregate release-candidate gate now constructs and verifies a
  non-published multi-architecture OCI layout after deterministic archive
  generation, then runs the native non-root image entrypoint and verifies exact
  version/commit output. GitHub release publication waits for both the verified
  archive bundle and the separately permissioned GHCR image job.
- Current producers emit only stable schema identifiers. Readers retain the
  documented `v1alpha1` report/spec/event/operation/policy/artifact-reference
  and `v0.3.0-alpha.1` history compatibility needed for immutable pre-GA
  evidence.
- A legacy `pgdrill.history-store/v1alpha1` store is read-only in the stable
  writer. Migration is deliberately copy-on-migrate rather than an in-place
  rewrite because the drill-spec schema participates in canonical identity
  digests; the untouched source is the rollback copy. Migrated alpha logical
  runs are immutable and closed to new attempts.
- New artifact stores and claims use stable identifiers. The untagged
  `v1alpha1` artifact-store generation remains readable but is not a declared
  write-compatibility floor.
- The local history remains optional so direct single-run execution has no new
  availability dependency; when configured, event delivery is fail-closed and
  terminal history persistence survives a canceled operation through the
  existing bounded finalization context.
- History writes now enforce collection and aggregate-byte limits before
  publication, terminal reports require a complete terminal event stream when
  events exist, indexed lists verify their event/report file set and aggregate
  bounds, list fallback performs the same terminal consistency checks as full
  reads, and addressed `history show -attempt-id` reads no unrelated reports.
- Disposable provider and CNPG drills now run a full `history verify` after
  indexed/list assertions and retain both text and JSON verification results
  before archiving the private store.
- The disposable CNPG drill now also hashes its generated-manifest artifact,
  resolves it from retained history, requires a clean artifact verification,
  and proves that a future-cutoff GC dry run cannot select the live blob.
- Artifact directory reads and writes now use a cross-process store lock.
  Successful publication persists immutable classification claims before
  returning and updates the blob observation time so concurrent GC cannot
  treat a reused old digest as stale.
- Plan validation now binds deterministic run IDs to every component
  reference, revision, the canonical spec, and fleet identity instead of
  trusting a self-consistent outer plan digest.
- Command environments now replace inherited variables by name instead of
  emitting duplicate entries whose interpretation differs between child
  runtimes.
- Advisory checkpoint/history locking and local-target process control now use
  explicit platform implementations, and the normal check gate cross-compiles
  Windows amd64 so the documented build portability boundary remains enforced.
- Checkpoint `Load` and `List` are now read-only for absent attempts. Existing
  checkpoint roots, attempt directories, and advisory-lock files reject
  symlinks or non-real filesystem objects before recovery state is trusted.
- Canonical run and attempt identities now share a 512-byte, valid-UTF-8,
  control-character-free validation rule across operations, events, reports,
  and local history; explicit values are never silently normalized, and long
  valid run IDs receive bounded deterministic derived attempt IDs.
- Text report and history renderers now neutralize control and Unicode format
  characters from diagnostic fields before writing terminal-oriented output.
- Report readers and writers now reject JSON documents larger than 64 MiB,
  aligning standalone reports and history import with the history bound.
- Run-event diagnostics now enforce UTF-8, message/attribute byte limits, and
  an attribute-count bound in the canonical model; emitters safely bound
  arbitrary error strings before delivery.
- Control-plane documentation now distinguishes the implemented local
  planner/history foundation from deferred schedules, leases, remote
  executors, TUI, and web UI.
- CNPG scope documentation now treats the Barman Cloud Plugin as a separate
  implementation and evidence gate instead of extrapolating the exact
  `barmanObjectStore` 1.26.3 result beyond that deprecated API.
- Development builds now default to `v0.3.0-dev`; the new planner/history
  surface will start a `v0.3.0` prerelease train instead of changing the
  published Engine v0.2 release candidate in place.

### Fixed

- `security-check` now verifies the exact pinned release toolchain before
  scanning. This prevents an older local standard library from producing a
  misleading vulnerability result for the release compiler recorded by the
  project.
- Release and compatibility validation now share one semantic-version parser;
  malformed build identities cannot enter matrix output, candidate audits, or
  generated evidence notes.
- Rootless provider integration containers now publish their owned evidence
  directories read-only to the host before exit. Native Linux compatibility
  runs can therefore checksum and upload nested checkpoint artifacts without
  weakening the rootless drill itself or making retained files writable.
- Probe failures now preserve a partial-report capacity error in the
  synthesized failure check instead of silently retaining only the provider
  error. WAL-G recovery configuration also checks each target-setting
  construction error in its own branch rather than relying on a shadow-prone
  shared error variable.
- Local PostgreSQL shutdown evidence now reports `kill_failed` when the forced
  kill call itself fails instead of incorrectly claiming that the process was
  killed. Fault tests cover recovered-process graceful timeout and failed-kill
  behavior.
- Release support-file materialization now maps only the two admitted Git modes
  to `os.FileMode`, and Darwin process identity rejects process IDs outside the
  kernel field range before conversion. Windows process identity applies the
  same checked conversion before passing a PID to WinAPI.
- Barman local restores now append a quoted, pgdrill-owned direct `get-wal`
  recovery command after `barman restore`, normalizing the differing generated
  handoffs observed in Barman 3.13.3 and 3.19.1. WAL-G and Barman recovery
  blocks are newline-separated from restored `postgresql.auto.conf` content,
  and control characters cannot be injected through command values.
- The Barman integration drill seeds one archived WAL segment before backup so
  the initial server check has the same valid archive prerequisite on both
  Barman 3.13.3 and 3.19.1.
- Artifact GC, history retention, and history migration retries now repeat
  directory durability barriers after a prior `fsync` error even when the
  directory, immutable marker, removed path, or published migration
  destination is already visible. Failure-injection tests cover creation,
  immutable publication, deletion, and copy-migration publication boundaries;
  absent-path retries also preserve the existing macOS root-alias allowance
  while continuing to reject nested symbolic-link parents.
- OCI packaging now uses the selected release archive directory as its
  allowlisted Docker build context. Local and CI image builds therefore honor
  a custom `DISTDIR` instead of checking archives there and then looking only
  under the repository-local `dist/` path.
- Release artifact construction now fails unless the source is a clean
  checkout whose `HEAD` exactly matches the embedded full commit. This closes
  a mixed-snapshot failure mode where a worktree binary could be packaged with
  support files read from a different Git index state. The same invariant is
  checked again immediately before completed archives are published.
- Release support archives now include the Barman 2.4 conformance test source
  referenced by the compatibility matrix, preserving self-contained evidence
  links in the packaged documentation.
- The Barman 2.4 text catalog parser now handles the actual short-form
  `EMPTY`, `STARTED`, and `FAILED` records plus optional legacy retention
  status, and validates human-readable size fields instead of rejecting a
  legitimate mixed-state catalog or accepting malformed size data. Unzoned
  completion timestamps now reject DST gaps and ambiguities rather than
  silently selecting an offset.
- Barman `show-backup --format json` validation now parses the real 3.19
  server-keyed envelope and nested `base_backup_information` fields. The
  stricter selected-backup validation added after the retained field drills had
  accepted only a flat test shape and therefore failed a fresh exact-candidate
  integration run before restore; fixture-driven tests now cover the observed
  format, ambiguous servers, conflicting identities, and nested metadata.
- Hosted demo entrypoints now reject missing option values as usage errors,
  and the runner verifies both provider and run identity before updating a
  provider's `current.json` convenience report.
- Native preflight no longer merges version checks that use the same tool,
  binary, and arguments under different environments or working directories.
  Each distinct execution context is now checked independently.
- Updated `golang.org/x/sys` from `v0.42.0` to `v0.44.0`, the fixed module
  version for `GO-2026-5024`. `govulncheck` found no reachable vulnerable
  symbols before or after the update.
- pgBackRest configuration now rejects `no_archive_check` together with
  `no_archive_mode_check` before preflight. pgBackRest treats the latter as
  invalid when archive checking is disabled, so the previous combination
  could pass pgdrill parsing but fail only when `pgbackrest check` executed.
- The hosted demo wrapper now validates an archived terminal report before
  atomically promoting it to the matching provider's `current.json`; readers
  can no longer observe a partially copied file or retain malformed or
  cross-provider current output.
- The hosted scenario now downloads evidence by the new wrapper-issued run ID
  instead of a possibly stale `current.json`, and retains its complete SSH
  session when an attempt fails before producing a terminal report.
- Release support collection now excludes nested test caches and editor
  artifacts, preserves tracked `.env.example` templates, and rejects excessive
  file counts or sizes before constructing archives. Support paths, bytes, and
  executable modes now come from immutable Git-index blobs, so untracked or
  unstaged local material cannot leak into a release archive. The allowlist now
  also includes the sanitized fixtures and conformance tests referenced by the
  packaged compatibility matrix, which keeps every evidence reference
  resolvable offline.
- Documentation link validation now rejects `file://`, Windows absolute, UNC,
  and repository-escaping symlink targets instead of treating them as
  self-contained or external links.
- Barman and pgBackRest restore planning now reject empty or nested components
  in scoped provider IDs before passing backup identifiers to native commands.
- The Yandex Cloud participant guide now describes its actual read-only report
  access while retaining explicit credential, repository, restore-work, and
  general-sudo boundaries.
- Yandex Cloud source preparation now filters `findmnt` results to NFS
  filesystems, so a rebooted `x-systemd.automount` repository is not rejected
  when `findmnt --target` reports both the `autofs` trigger and its active
  `nfs4` mount.
- pgBackRest catalog discovery once again accepts the protocol's `null`
  `prior` value for a full backup while continuing to reject non-string,
  non-null parent labels. The real integration profile now retains the raw
  `pgbackrest info --output=json` response so this compatibility boundary is
  checksummed before parsing.
- WAL-G v3 `wal_file_name` detail output is now a conflict-checked alias for
  `wal_segment_backup_start`. Catalog validation derives a complete offline
  `timeline`/`lsn` target from the selected backup when explicit values are
  absent, so a repository-only executor does not require an unrelated local
  PostgreSQL connection. Partial explicit targets still fail before command
  execution, while incomplete backup metadata preserves WAL-G's co-located
  discovery behavior.
- The Yandex Cloud demo now propagates the exact identity and isolated
  known-hosts policy through private-VM SSH hops, installs the engine config
  for its `postgres` service account, normalizes privileged wrapper working
  directories, leaves an already-mounted root-squashed NFS export untouched
  during repeated bootstrap, and provisions a temporary generated SCRAM
  credential plus service-only runner password file for authenticated
  loopback recovery probes. Its local evidence gate now accepts the current
  stable `pgdrill.report/v2` schema.
- Latest-recovery proof now guards PostgreSQL recovery-control functions after
  replay has completed, allowing PostgreSQL 18 to report the required
  `recovery_complete` observation instead of failing the evidence query.
- Fleet and drill-set `max_runs` now count every selected source before policy
  and target-placement rejection, so incompatible broad selectors cannot
  bypass the documented complete-expansion bounds. Plan validation
  independently rejects an oversized run-plus-rejection expansion.
- Prometheus/report and changelog writer boundaries return explicit errors for
  absent output, context, or input instead of panicking. JSON report
  publication uses the shared directory-sync implementation and retains both
  sync and close failures.
- CNPG cleanup re-observes owned PVCs after foreground Cluster deletion and
  deletes only resources that still exist, so a garbage-collected PVC cannot
  turn successful cleanup into a stale-UID failure. Cluster, Pod, and PVC
  observations remain bound to exact UIDs, ownership labels, owner references,
  and the recovery-contract digest.
- CNPG manifest-render evidence no longer claims a Cluster UID before the API
  server has created one; it records the deterministic recovery-contract
  digest instead.
- CNPG kubectl parse and comparison errors apply target redaction before
  leaving discovery, including direct `target manifest --discover` calls.
  Cluster, PVC, Pod, Backup, image, and plugin fields that define canonical
  resource identity fail closed if redaction would alter them.
- CNPG pod execution rejects empty, option-like, assignment-bearing, NUL, and
  invalid UTF-8 environment names before converting logical environment
  entries into `env` command arguments.
- Local target publication rejects hard-linked ownership and process receipts,
  writes private state atomically, and refuses work-directory aliases that
  would escape the attempt boundary. Persistence directory scans are bounded,
  and history migration removes only the exact stage tree proven by its plan.
- A report that was provisionally passed but could not be durably published is
  rewritten as failed evidence instead of returning a successful in-memory
  verdict with uncertain persistence.
- Passed reports can no longer omit the selected backup, a prepare/restore/start
  or cleanup operation, or resolvable command evidence for a required passing
  probe. Current
  execution also rejects read-only legacy specs before lifecycle events or
  external work, binds command durations to their timestamps, and prevents
  recovery proof from preceding PostgreSQL start or required probe evidence.
- Reconciliation retains independently valid evidence, artifacts, and checks
  when another returned check is malformed, while still failing the operation
  protocol.
- pgBackRest discovery now marks a backup available only when the stanza status
  is explicitly successful and `backup.error` is explicitly false. Barman
  validation now fails when `show-backup` reports another server, backup ID, or
  a non-available terminal status.
- Local PostgreSQL startup redacts sensitive values inherited from the parent
  environment. Interrupted cleanup signals an identity-bound process handle
  (`pidfd` on Linux and one creation-time-validated handle on Windows) and
  fails closed on platforms without an equivalent primitive.
- CNPG readiness uses one hard deadline across every kubectl poll and sleep.
  Full-recovery observation rejects command failures and JSON that does not
  positively contain a valid pod list instead of treating missing `items` as
  proof that no recovery failed.
- History writes service bounded private `.history-*.tmp` crash prefixes while
  readers tolerate but validate them. Checkpoint writes likewise service
  bounded temporary state, and artifact GC can restart after interruption
  between operation-directory creation and plan publication.
- History migration rejects a symbolic link in any destination ancestor before
  creating locks or staging data, leaves the source snapshot unchanged on
  refusal, and normalizes destination directories to private writable mode so
  a successfully migrated stable store accepts new runs.
- CNPG verification now preserves artifact references returned by
  post-restore probes instead of retaining only their checks and evidence.
- Local target recovery now inspects every retained operation receipt and
  refuses ambiguous cleanup when more than one owned PostgreSQL process is
  still active.
- Completed history-retention operations are now fully revalidated before
  pending cleanup, reject tampered or overlapping maintenance state, preserve
  the confirmed policy, and return the original deletion counts after a
  crash-resume.
- Recovered local PostgreSQL cleanup now revalidates owned postmaster identity
  immediately before signalling and refuses to delete the target while process
  shutdown is unproven. Started-process kill waits are bounded as well.
- OCI verification now applies later-layer whiteouts to the effective pgdrill
  binary and bounds decompressed layer bytes and entries, preventing a removed
  binary or decompression-heavy layer from passing archive verification.
- pgBackRest timestamp recovery now converts canonical RFC3339 targets to the
  PostgreSQL timestamp representation written by pgBackRest; the previous raw
  `T...Z` value made PostgreSQL 18 reject `postgresql.auto.conf`.
- Repeated Barman drills no longer fail solely because `backup_manifest`
  already exists. The exact Barman exit is accepted only when
  `verify-backup` is enabled and subsequently validates the retained manifest;
  unverified reuse remains fail-closed.

### Breaking Changes

- Native targeted drills no longer promote the disposable server after target
  attainment. Post-restore probes for those targets must be valid while
  PostgreSQL remains paused in recovery; use plain `latest` when a promoted
  writable instance is the required contract.
- Redaction configuration that overlaps a canonical identifier now causes the
  relevant discovery or check to fail instead of emitting a redacted
  identifier that cannot be used for restore planning.
- Machine consumers that matched `v1` or `v1alpha1` as the current report
  identifier must accept `pgdrill.report/v2`. Current execution report sinks
  emit only `v2`; `v1` and `v1alpha1` remain reader inputs under their
  documented compatibility contracts.
- The stable writer will not append to a
  `pgdrill.history-store/v1alpha1` directory. Operators must plan and confirm
  `history migrate` to a separate destination, verify it, and then switch the
  configured path. The source is intentionally retained for rollback.

## [0.2.0-rc.2] - 2026-07-27

### Added

- A local demo rehearsal that runs a supplied, checksum-verified published
  Linux release archive through the real WAL-G/PostgreSQL restore drill and
  requires passed latest and timestamp-PITR reports, post-backup WAL replay, a
  proven before/after transaction boundary, policy, cleanup, and checksummed
  retained artifacts.
- An explicit `v1.0.0` release contract separating the stable self-managed
  engine, evidence-backed support matrix, local planner/history, distribution,
  migration, and pilot gates from later web/SaaS and distributed-control-plane
  work.

### Changed

- Native integration runtime preparation can consume an exact external release
  archive bound to an expected version, full commit, platform, and SHA-256
  instead of rebuilding the current checkout, with focused rejection tests for
  invalid metadata, digest, filename, and symlink payloads.
- Development builds now default to `v0.2.0-dev`, and release/demo
  documentation records the published `v0.2.0-rc.1` gate.

### Fixed

- WAL-G timestamp recovery now converts the canonical RFC3339 recovery target
  into the timestamp-with-offset form accepted by PostgreSQL
  `recovery_target_time`; a real PostgreSQL 18.3 PITR regression proves both
  sides of the requested transaction boundary.

## [0.2.0-rc.1] - 2026-07-27

### Added

- A checksum-pinned disposable KinD 0.31.0 / Kubernetes 1.32.11 /
  CloudNativePG 1.26.3 integration drill with PostgreSQL 15.17, MinIO,
  post-backup WAL replay, in-pod probes, policy assertions, isolated
  kubeconfig handling, owned cleanup, and checksummed local artifacts.
- A clean-tree `release-candidate-check` that binds the deterministic release
  gate, ShellCheck, all four native-provider drills, and the disposable CNPG
  drill to one version and full Git commit.
- Retained `v0.1.0-alpha.10` field evidence showing that one clean commit and
  Linux arm64 release archive passed WAL-G 3.0.8, Barman 3.19.1, pgBackRest
  2.58.0, and pg_probackup 2.5.16 restores with PostgreSQL 18.3, plus a
  corresponding CNPG 1.26.3 / PostgreSQL 15.17 disposable drill.

### Changed

- CNPG post-ready preflight now version-checks the PostgreSQL server executable
  inside the restored `postgres` container in addition to configured probe
  clients, making PostgreSQL version claims directly available in new reports.
- CNPG readiness checks now retain the operator version reported by the
  instance-pod annotation.
- Compatibility report validation now verifies managed-target identity,
  readiness, and claimed CNPG operator version. Older CNPG reports without
  `tool.postgres` require at least two distinct matching PostgreSQL client-tool
  checks instead of accepting an unproven version claim.
- Integration release-artifact preparation now supports both Linux container
  targets and the native host target used by kubectl-driven CNPG drills.
- Project status, release, roadmap, compatibility, contribution, and security
  documentation now describe the Engine v0.2 candidate boundary and its exact
  release gate instead of the earlier pre-alpha state.

## [0.1.0-alpha.10] - 2026-07-22

### Added

- Validated `pgdrill.run-event/v1alpha1` lifecycle events with logical run and
  attempt identities, monotonic accepted-write sequences, finite stage
  outcomes, and an injectable fail-closed event sink.
- A shared core lifecycle recorder for stage transitions, cancellation,
  cleanup, terminal report persistence, and terminal event reconciliation.
- Managed-target engine contracts and a CNPG application service that composes
  read-only discovery, ownership-scoped target startup, in-pod checks, and
  cleanup outside the CLI package.
- ADR and roadmap documentation defining the Engine v0.2 hardening gates, the
  future typed fleet control plane, and the repository/module boundary.
- Internal `pgdrill.drill-spec/v1alpha1` snapshots with normalized canonical
  JSON, defensive copies, secret-free component revisions, deterministic
  SHA-256 digests, and separate logical run and attempt identities.
- Attempt-scoped deterministic operation keys and ownership identities,
  durable `pgdrill.operation-checkpoint/v1alpha1` intent records, explicit
  target reconciliation, and fault-injection coverage for executor loss after
  mutation but before terminal checkpoint persistence.
- Local-target operation receipts and read-only CNPG ownership discovery used
  to prove completed mutations without blindly replaying provider or
  Kubernetes commands.
- Bounded `pgdrill.artifact-reference/v1alpha1` records, content-addressed
  in-memory and directory stores, report referential-integrity checks, and
  pre-create persistence of exact CNPG manifests.
- Immutable recovery-policy fields and
  `pgdrill.recovery-policy-evaluation/v1alpha1` verdicts for RTO, RPO, backup
  age, recovery-target satisfaction, and configured cleanup, with CLI and
  bounded Prometheus presentation.
- Reusable provider conformance suites for canonical catalogs, selection,
  validation reports, evidence references, foreign-provider rejection, and
  restore planning across every recovery-target type.
- Reusable native and managed restore-target conformance suites that replace
  executors between mutations, reconcile durable operation state, and prove
  ownership-scoped cleanup.
- A strict `pgdrill.compatibility-matrix/v1alpha1` file separating fixture,
  controlled, and dated exact-version field evidence, with validated file,
  test-function, and Markdown references.
- Native-provider field evidence that retains and parses a passed drill report,
  binds exact pgdrill commits, and rejects version, provider, date, or recovery
  target claims not demonstrated by that report.
- First exact pg_probackup field evidence: a source-built 2.5.16 and PostgreSQL
  18.3 Linux arm64 full STREAM backup, native backup/WAL validation, latest
  restore with post-backup WAL replay, probes, policy verdicts, and owned
  cleanup.
- An evidence-led customer demo contract and a disposable three-VM Yandex
  Cloud WAL-G baseline with allowlisted SSH, dedicated administrator accounts,
  a private source and repository, read-only repository access from the
  runner, UID-scoped NFS access, read-only administrator evidence, pinned
  WAL-G and Terraform inputs, exact runtime inventory, a post-backup WAL
  assertion, report retrieval, an executable administrator-access audit,
  acceptance gates, and teardown guidance.
- A pinned amd64/arm64 Docker integration drill that runs the exact binary from
  a deterministic release archive for clean commits, uses explicit dirty
  metadata for development trees, creates a real WAL-G 3.0.8 backup and
  post-backup WAL boundary on PostgreSQL 18.3, runs provider validation,
  restores and probes a separate local target, requires policy and cleanup
  success, and retains checksummed developer artifacts outside compatibility
  evidence.
- A pinned Barman 3.19.1/PostgreSQL 18.3 amd64/arm64 Docker integration drill
  that creates and validates a real local-rsync backup, archives and replays a
  post-backup WAL sentinel, runs manifest verification and restored-database
  probes, and requires policy-checked owned cleanup.
- A pinned pgBackRest 2.58.0/PostgreSQL 18.3 amd64/arm64 Docker integration
  drill that creates a real filesystem-repository full backup, proves the
  exact post-backup WAL segment is retrievable, runs native `check` and
  selected-set `verify`, and requires restored-database probes, policy, and
  owned cleanup to pass.
- A source-pinned pg_probackup 2.5.16/PostgreSQL 18.3 amd64/arm64 Docker
  integration drill that builds the PostgreSQL 18 compatibility patch, creates
  a compressed full STREAM backup, proves exact archived-WAL retrieval and
  native backup/WAL validation, and requires restored-database probes, policy,
  and owned cleanup to pass.

### Changed

- Native local drills and CNPG target verification now use the same core
  lifecycle and structured failure semantics. `cmd/pgdrill` no longer owns a
  separate CNPG result, cleanup, or report state machine.
- Barman catalog normalization now accepts 3.19.1 epoch timestamp fields and
  falls through malformed display timestamps instead of silently dropping a
  usable backup finish time required by selection and recovery policy.
- Native engine dependencies are segregated into backup discovery, catalog
  validation, and restore planning roles. Existing adapters still implement a
  compatibility composite, while the engine can compose independent objects.
- Native and managed engine requests now carry a concrete immutable spec.
  Arbitrary selector implementations were replaced with canonical
  `latest_available` and `backup_id` intent, and runtime probe descriptors must
  agree with the resolved profile before mutation.
- New reports persist `attempt_id`, `spec_digest`, and the complete secret-free
  spec. New lifecycle events carry the same digest, while readers remain
  compatible with earlier additive-field-absent `v1alpha1` records and reject
  tampered or internally inconsistent spec identity.
- New reports include bounded terminal operation checkpoint records. CLI runs
  persist current operation state under `<report.path>.checkpoints`, expose
  optional logical run/attempt IDs, and fail closed before ordinary mutations
  when intent cannot be durably recorded. Prometheus output exposes bounded
  operation kind, state, and reconciliation counters without identity labels.
- Local and CNPG cleanup ownership is now derived deterministically from the
  immutable attempt identity. This allows a replacement executor to locate
  the same owned resources without persisting random process-local state.
- CNPG verify reports link the exact immutable create manifest from
  `<report.path>.artifacts`; artifact write failure now prevents the `kubectl
  create` mutation. Metrics expose bounded retention/redaction counts and byte
  totals.
- Configured policy assertions now fail closed on `failed` or `unknown`
  evidence at the `policy_evaluation` lifecycle stage. Current producers write
  all five typed verdicts, including explicit `not_configured` outcomes.
- Managed target resolution now confirms the exact canonical recovery target.
  CNPG rejects non-latest PITR, timeline, or inclusive intent before resource
  creation until those fields are implemented by its manifest adapter.
- CNPG create confirmation is enforced by both the CLI and the application
  service. Cancellation observed during final cleanup now produces an
  `aborted` result instead of a possible false `passed` result.
- CNPG target verification now rejects an empty post-restore probe set before
  local preflight or Kubernetes mutation; read-only manifest rendering remains
  probe-independent.
- Rejected event writes no longer consume a sequence number. A rejected passed
  terminal event fails and rewrites the result before a failed terminal event
  is attempted with the same unaccepted sequence.
- CNPG readiness evidence now compacts repeated identical polling states while
  retaining each raw state transition, observation count, and first/last
  observation timestamps.
- Compatibility documentation now records the first end-to-end disposable CNPG
  field drill: the exact public `v0.1.0-alpha.9` Linux amd64 artifact restored a
  latest backup on CNPG 1.26.0 and PostgreSQL 15.13, passed in-pod readiness and
  SQL probes, captured evidence, and completed ownership-scoped cleanup.
- Compatibility evidence now records the first native WAL-G field drill:
  pgdrill at exact commit `8d69347e688efe33d53371c0d94953a89fd20495`
  restored a WAL-G 3.0.8 full backup into PostgreSQL 18.3 on Linux arm64,
  replayed a post-backup sentinel WAL segment, passed readiness, SQL, and
  schema-dump probes, and completed policy-checked cleanup.
- Compatibility evidence now records the first native Barman field drill:
  pgdrill at exact commit `a9c6d4cdf7a7452e5e4021babd172e42320074f6`
  validated and restored a Barman 3.19.1 local-rsync backup into PostgreSQL
  18.3 on Linux arm64, replayed a post-backup WAL sentinel, passed manifest
  generation and verification plus database probes, and completed
  policy-checked cleanup.
- Compatibility evidence now records the first native pgBackRest field drill:
  pgdrill at exact commit `bd5fbb48ab28426ca67c7368b75f67cee72042f9`
  validated and restored a pgBackRest 2.58.0 full backup into PostgreSQL 18.3
  on Linux arm64, replayed a post-backup WAL sentinel, passed native `check`
  and repository `verify`, database probes, and policy-checked cleanup.
- Release archives now include the compatibility document and validated
  machine-readable evidence matrix.
- Native integration drills now share release-candidate binding, pinned image
  cache validation, Docker isolation defaults, and recursive artifact
  checksumming while keeping provider-specific setup and assertions
  independent.

### Fixed

- Yandex Cloud demo bootstrap and inventory now invoke WAL-G 3.0.8 with the
  supported `--version` flag instead of a nonexistent `version` subcommand.
- The documented, local-integration, and Yandex Cloud demo probe configs now
  use the canonical `amcheck` type instead of the `pg_amcheck` executable name;
  committed runnable configs are checked by the runtime semantic resolver.
- Local integration and Yandex Cloud source preparation install the `amcheck`
  extension before backup, so structural checks remain read-only when the
  restored server is still completing archive recovery.
- Local restore targets now force `archive_mode=off` at PostgreSQL startup and
  record the override, preventing a restored source configuration from writing
  generated WAL back into the backup repository while archive recovery remains
  active.
- Local PostgreSQL startup now polls the owned postmaster readiness state and
  returns as soon as it is `ready` or `standby`. `target.startup_timeout` is a
  real deadline instead of an unconditional RTO-inflating delay, and a process
  that remains unready fails with structured runtime evidence.
- Local PostgreSQL startup failures now retain a bounded redacted log tail in
  structured evidence after the process log is closed, making recovery-command
  failures diagnosable without retaining unbounded or known-secret output.
- Redaction now processes overlapping values longest first across base and
  invocation-specific secret sets, preventing a shorter value from exposing a
  suffix of a longer secret.

## [0.1.0-alpha.9] - 2026-07-20

### Fixed

- Local and GitHub release builds now use and require the same full Git object
  ID, eliminating short/full commit metadata differences and making identical
  cross-host release inputs byte-for-byte reproducible.

## [0.1.0-alpha.8] - 2026-07-20

### Fixed

- Release binaries now omit Go's host-dependent linker build ID, making archive
  checksums reproducible across macOS and Linux builders for identical release
  inputs.

## [0.1.0-alpha.7] - 2026-07-20

### Added

- Post-ready CNPG probe-client preflight and shell-free probe execution inside
  the restored `postgres` container through `kubectl exec`, using CNPG's local
  Unix socket without reading database credentials or Kubernetes Secrets.
- Regression coverage for remote tool transport, redaction, non-interactive
  invocation, and cleanup after a restored-target preflight failure.

### Changed

- The default CNPG readiness deadline is now `2h` instead of `20m`, with a
  `9000s` CronJob deadline so realistic base restore and WAL replay time is not
  mistaken for an RTO assertion.
- CNPG runner images require pgdrill and `kubectl`; configured PostgreSQL probe
  binaries are resolved and version-checked inside the restored image.

### Fixed

- Release publication now passes the repository explicitly through `GH_REPO`,
  allowing the checkout-free write-enabled job to create the GitHub Release.

## [0.1.0-alpha.6] - 2026-07-20

### Added

- Configured cluster identity in standard local and CNPG drill reports and text
  summaries. Legacy reports without a cluster remain readable.
- Read-only `pgdrill doctor` preflight for strict config validation, required
  executable discovery, native version capture, structured checks, redacted
  command evidence, and text/JSON output.
- Automatic native-tool preflight in `pgdrill run` and `pgdrill target verify`,
  with early failure before repository access or Kubernetes resource creation
  and version evidence retained in the drill report.
- The executing pgdrill build identity in new drill reports and text summaries.
- Requested and resolved executable paths in durable command evidence.
- Bounded command capture with raw/evidence byte limits, truncation metadata,
  and explicit output-limit failures instead of unbounded process memory use.
- Bounded operational defaults for provider checks, physical restores,
  restore validation, probes, and Kubernetes commands/readiness polling.
- A dedicated `restore.timeout` shared by all provider restore plans, separate
  from the shorter `provider.timeout` used for catalog and provider commands.
- Read-only restore-target validation before native preflight or repository
  access, with local work directory ownership and symlink-boundary checks.
- Per-run random local-target ownership markers verified before recursive
  cleanup.
- Automatic redaction of runtime PostgreSQL connection strings from all probe
  command evidence and errors.
- Required post-restore probes for full drills and bounded `pg_isready`
  retries with per-attempt evidence for startup transitions.
- Private, directory-synced atomic JSON report persistence plus canonical
  report/workdir boundary validation through existing symlink aliases.
- Read-only local work-directory validation in `pgdrill doctor`, required local
  drill work paths, and strict port/evidence-tail numeric bounds.
- Structured drill failures with stable lifecycle stages, diagnostic messages,
  evidence links, text rendering, and bounded-cardinality Prometheus export.
- Redaction-safe command start errors for durable failure reporting.
- Signal-aware cancellation for long-running CLI operations, with bounded
  cleanup and report finalization, `aborted` drill reports, exit code 130, and
  structured `exit_status.canceled` command evidence.
- Deterministic Linux and macOS release archives for amd64 and arm64, embedded
  version metadata, SHA256 checksums, and changelog-derived release notes.
- Read-only release build and guarded tag publication workflows with annotated
  tag, changelog, checksum, and native-binary verification.
- Minimum and release Go toolchain CI gates, pinned workflow linting, immutable
  GitHub Action references, and Dependabot configuration.
- Public contribution, security reporting, compatibility, issue, and pull
  request guidance.
- Versioned JSON drill reports with the `pgdrill.report/v1alpha1` schema,
  legacy unversioned-report normalization, unsupported-schema rejection, and a
  schema label in Prometheus output.
- CNPG discovery evidence in successful and failed target verification reports,
  including a source image fallback to the `postgres` container of a
  source-cluster pod.
- Effective `target.kubernetes.events_tail` enforcement for captured Kubernetes
  event evidence.
- Initial `pg_probackup` catalog discovery adapter for
  `pg_probackup show -B <backup-dir> --format=json` with fixture-driven tests.
- Optional selected-backup validation through `pg_probackup validate`, including
  WAL, block-validation, thread, timeout, redaction, and canonical PITR target
  options.
- Initial `pg_probackup` local restore planning for `pg_probackup restore` with
  provider instance checks and canonical PITR target mapping.
- Semantic provider, restore-check, and probe validation before native
  preflight, catalog discovery, restore, or Kubernetes resource creation.
- Optional `pg_verifybackup` restore step for pg_probackup plans, bringing the
  generic restored-artifact check to every implemented physical adapter.
- A shared core probe executor for local and CNPG drills, preserving partial
  evidence and treating an empty configured-probe report as a failed protocol
  response on both paths.
- Fail-closed core protocol validation for provider catalogs, selector output,
  terminal check reports, restore plans, target implementation identity, and
  probe reports before target mutation. Selectors now authorize only a catalog
  backup ID; the canonical discovered object remains authoritative.
- Producer and consumer validation for versioned drill reports, including
  terminal-state coherence, canonical enum and backup identity checks, command
  evidence shape, unique evidence IDs, and resolvable check/failure links.

### Changed

- WAL-G numeric backup-list WAL locations now normalize to PostgreSQL `X/Y`
  notation, with canonical uppercase hexadecimal output and timeline metadata
  derived from valid WAL segment names. Malformed locations fail parsing.
- Local pgBackRest restore plans now pass `--reset-pg1-host`, preventing a
  stanza's remote database host from redirecting a drill intended for the
  owned local target. Database history metadata is no longer guessed when the
  backup does not identify one unambiguously.
- Barman `rsync` and `snapshot` backup types now normalize as full backups;
  keyed JSON backup objects are covered by fixtures, and configured Barman
  environment variables are retained for the recovery runtime.
- Provider restore plans normalize a zero-value recovery target to canonical
  `latest` before constructing commands and returning the plan.
- Recognized `v1alpha1` reports with contradictory or dangling structured data
  are now rejected. Legacy failed/aborted reports may still omit structured
  failure details, while new producers require them before creating or
  replacing a report file.
- Prometheus export bounds unknown provider, target, recovery-target, probe,
  check-status, evidence-kind, and failure-stage values to `unknown` instead of
  admitting arbitrary enum labels.
- Prometheus samples now include a `cluster` label; update selectors or
  recording rules that match the previous label set. Legacy reports and configs
  without `cluster.name` export `cluster="unknown"`.
- `pgdrill run` now rejects non-local target types during semantic config
  validation, before adapter construction or native preflight. `pgdrill
  explain -format json` separately reports canonical target types and the
  target types implemented by each command path.
- Automatically generated full-drill report IDs now include nanoseconds, and
  explicit IDs are trimmed, matching target-verification ID semantics and
  avoiding same-second collisions.
- `provider.timeout` no longer sets the physical restore command deadline when
  config is loaded; use `restore.timeout` for that operation. Existing explicit
  provider, nested validation, probe, and Kubernetes timeouts remain supported.
- Negative durations and Kubernetes poll intervals longer than the overall
  readiness timeout are rejected during strict config loading.
- Local drills now require a missing or empty, non-symlink `target.work_dir`.
  File restore steps reject existing symlink components, and cleanup refuses a
  missing or mismatched ownership marker. `report.path` must remain outside the
  local work directory; runtime PGDATA and the exclusive PostgreSQL log also
  stay inside the owned boundary.
- CNPG target-only reports no longer claim a configured provider that the
  target verification path did not invoke.
- `pg_dump` probes discard the generated dump payload after validating it;
  reports retain command/status evidence without persisting schema contents.
- Recovery targets are validated consistently before repository access.
  Timestamp PITR now requires an explicit RFC3339 timezone and selects only a
  backup with a known finish time strictly before the requested target.
- Raised the minimum supported Go toolchain to 1.25 and pinned release builds
  to Go 1.26.5.
- Made `make check` non-mutating and added `gofmt` and `go mod tidy -diff`
  enforcement.
- CNPG target-only commands now validate target configuration independently of
  backup providers and no longer require or report a synthetic provider.
- The `strict` `pg_verifybackup` profile now enables fail-fast verification
  without emitting the invalid `--format=json` argument. Explicit backup
  formats are restricted to PostgreSQL's `p`, `plain`, `t`, and `tar` values.
- CNPG verify targets now use create-only semantics instead of adopting an
  existing object through `kubectl apply`. Each verify run adds a random
  ownership label to the `Cluster` and its inherited resources; ambiguous
  create failures and normal teardown delete only resources selected by that
  ownership ID, including when an explicit cluster name is configured.

### Known Limitations

- Adapter fixtures, controlled CLI end-to-end tests, and one exact local
  latest-recovery field point per native provider do not establish blanket
  compatibility across versions, storage backends, platforms, backup modes,
  or PITR targets.
- CNPG verification has automated manifest, lifecycle, ownership, failure, and
  evidence coverage plus one exact-version disposable field observation.
  Broader versions, PITR modes, storage classes, and failure scenarios remain
  external gates before a production-ready claim.
- Full `pgdrill run` execution currently supports the local target. Kubernetes
  is exposed through guarded target manifest/verify commands; the canonical
  container target and UI/TUI remain deliberately unimplemented.

## [0.1.0-alpha.5] - 2026-07-20

### Added

- Guarded `pgdrill target verify` command for CNPG restore target drills:
  create a temporary verify cluster, wait for readiness, run configured probes,
  write a JSON report, and clean up Kubernetes resources.
- Fail-fast CNPG readiness polling that checks full-recovery pods for `Failed`
  status before waiting further for the instance pod.
- Richer CNPG evidence capture for pod descriptions and bootstrap-controller
  logs in addition to cluster YAML, pod/PVC lists, events, and PostgreSQL logs.
- CNPG target verification config and CronJob/RBAC examples.
- Release smoke coverage for `pgdrill target` help surfaces.

## [0.1.0-alpha.4] - 2026-07-07

### Added

- CNPG lifecycle controller boundary for applying verify-cluster manifests,
  waiting for readiness, capturing evidence, and cleanup through a Kubernetes
  client interface.
- `kubectl` compatibility client for the CNPG lifecycle interface, using direct
  command execution with structured command evidence.
- CNPG `kubectl` discovery helpers for latest completed `Backup` selection and
  source cluster image lookup.
- `pgdrill target manifest -discover` for read-only CNPG manifest rendering
  with discovered backup name and source image.

## [0.1.0-alpha.3] - 2026-07-07

### Added

- Strict `pg_verifybackup` restore-check profile for JSON output and
  fail-fast verification.
- Optional Barman `generate-manifest` provider step before `verify-backup`.
- CNPG verify-cluster manifest primitives with deterministic resource names,
  strict target config parsing, resource sizing, node affinity, and recovery
  backup references.
- `pgdrill target manifest` command for rendering CNPG restore target manifests
  from strict configuration.

## [0.1.0-alpha.2] - 2026-07-07

### Added

- Initial pgBackRest catalog discovery adapter for `pgbackrest info
  --output=json` with fixture-driven tests and `pgdrill catalog list` support.
- Optional pgBackRest provider validation through `pgbackrest check` with
  explicit skipped status when disabled.
- Initial pgBackRest local restore planning for `pgbackrest restore` with
  canonical PITR target flag mapping and `pgdrill run` coverage.
- `pgdrill report metrics` command for Prometheus text export from JSON drill
  reports.
- Optional pgBackRest repository verification through `pgbackrest verify
  --set=<backup-label>`.
- Built-in probe presets: `readiness`, `smoke`, and `structural`.

## [0.1.0-alpha.1] - 2026-07-06

### Added

- Canonical recovery-readiness model for backup catalogs, restore plans, checks,
  drill results, command evidence, and structured exit status.
- Core provider, restore target, probe, and evidence sink interfaces.
- Drill engine skeleton for discovery, selection, validation, restore planning,
  target lifecycle, probes, cleanup, and evidence persistence.
- Direct command runner with timeouts, raw command output for adapters, redacted
  report evidence, and structured process status.
- WAL-G catalog discovery adapter for `wal-g backup-list --detail --json` with
  fixture-driven tests.
- Optional WAL-G provider-side validation through `wal-g wal-verify --json`
  with command evidence and status mapping.
- Barman catalog discovery adapter for `barman --format json list-backups` with
  fixture-driven tests.
- Barman provider-side validation through `barman check` and `barman
  check-backup` with command evidence.
- Barman selected-backup evidence through `barman --format json show-backup`
  with normalized check attributes.
- Optional Barman manifest verification through `barman verify-backup` with
  explicit skipped status when disabled.
- Initial Barman local restore planning for `barman restore`.
- Strict YAML/JSON configuration loader.
- Provider registry for CLI construction.
- `pgdrill catalog list` CLI command for provider catalog discovery.
- JSON drill report file sink and `pgdrill report show` CLI command.
- Local restore target skeleton with workdir preparation, command-step
  execution, local PostgreSQL startup/shutdown, structured runtime evidence,
  and guarded cleanup.
- `pg_isready` probe implementation with command evidence.
- SQL probe implementation through `psql`.
- `pg_amcheck` probe implementation for structural checks.
- `pg_dump` probe implementation for schema/logical readability smoke checks.
- Optional `pg_verifybackup` restore check for restored backup directories
  before PostgreSQL startup.
- `pgdrill run` CLI command for WAL-G/local/pg_isready/SQL restore drills.
- Initial WAL-G local restore planning for `wal-g backup-fetch`, `wal-g
  wal-fetch` recovery configuration, and `recovery.signal`.
- Architecture, adapter, restore-target, roadmap, and release-process
  documentation.
- Makefile release snapshot target with version metadata and CLI smoke checks.

### Changed

- Positioned `pgdrill` as a CLI-first recovery readiness engine that
  orchestrates existing PostgreSQL backup and verification tools instead of
  replacing them.
- Changed WAL-G catalog validation from a hard "not implemented" error to an
  explicit opt-in `wal_verify` check with visible skipped status by default.
- Changed provider validation to receive the selected backup, allowing
  backup-specific provider checks before restore planning.
- Changed CI to use the repository `make check` gate instead of plain
  `go test ./...`.
