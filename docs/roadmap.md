# Roadmap

Status as of 2026-09-09: the verified alpha.32 prerelease is published. The
next gates are independent operator acceptance, distribution handoff and a
bounded external evaluation. Engine feature freeze and commercial/hybrid
boundary design remain the release track. New control-plane foundations are allowed only
as explicitly non-deployable internal contracts and do not extend the engine
candidate claim.

This roadmap is an execution order, not a feature wish list or a calendar.
Work enters `Now` only when it closes a stated product, correctness, evidence,
or pilot gate. Historical compatibility campaigns belong in
[the compatibility record](compatibility.md), detailed GA requirements belong
in [the v1.0 release contract](v1.0-release-contract.md), and distributed
product design belongs in [the control-plane roadmap](control-plane-roadmap.md).
Commercial packaging and regulatory scoping do not relax an engine or
evidence gate. See the [license terms](../LICENSING.md) and the
[entitlement safety boundary](entitlement.md).

The [product experience roadmap](product-experience-roadmap.md) defines the
next operator-facing work: provider-specific setup, actionable preflight,
clear results, repeatable operation and a bounded evaluation package. These
are CLI and documentation improvements within the engine boundary, not a
reason to start a network service or bypass external release/pilot evidence.

## Product Direction

`pgdrill` is a provider-neutral PostgreSQL recovery-readiness engine. It
orchestrates existing backup systems and PostgreSQL verification tools; it does
not create another backup format or retention system.

The release order is deliberately:

1. trustworthy standalone engine and CLI;
2. exact compatibility and release evidence;
3. reproducible operator demo and bounded customer pilot;
4. stable self-managed `v1.0.0`;
5. scheduler, remote executors, multi-user control plane, and interfaces.

A browser UI, hosted SaaS, more providers, and arbitrary workflow graphs do not
belong on the critical path to the first stable product.

## Current Baseline

The standalone engine in `v0.3.0-alpha.32` has been exercised on its exact
release source. Internal controller/executor code remains an integration
foundation, not a deployable product or an independently validated service:

- one fail-closed lifecycle from discovery through restore, PostgreSQL startup,
  probes, policy, evidence, and owned cleanup;
- WAL-G, Barman, pgBackRest, and pg_probackup local restore paths;
- latest recovery and timestamp PITR boundaries with post-backup WAL replay;
- disposable CloudNativePG recovery through both the legacy native API and the
  forward-looking Barman Cloud Plugin path;
- typed run, report, event, operation, policy, artifact, fleet, plan, history,
  and attempt-recovery contracts;
- daemon-free planning, durable local history, migration, retention, artifact
  GC, and digest-confirmed interrupted-attempt reconciliation;
- deterministic archives, multi-architecture OCI construction, SBOM and
  provenance generation, workflow linting, race/static analysis, fuzzing, and
  disposable integration gates;
- retained exact field observations separated from fixture and controlled
  evidence in `compatibility/matrix.yaml`;
- a fail-closed two-campaign candidate importer that combines the native Linux
  amd64 provider matrix with exact WAL-G S3-compatible and CNPG Barman Cloud
  Plugin evidence without introducing a source-commit self-reference.

Alpha.32 at `80bd5eb576c18a74d092064aa7ccef7d468b9999` passed two consecutive
local aggregate gates, native amd64 compatibility, source CI, publication and
fresh-download verification. The archive-only demo and private installation
were rehearsed outside the checkout. See the
[release record](release.md#verified-alpha32) for exact artifacts, checksums
and evidence boundaries. Provider-specific setup, actionable diagnostics,
shared report/history interpretation and recurring-operation examples are
included. Independent usability and buyer acceptance remain unproved.

### Historical Evidence

The exact `v0.3.0-alpha.30` candidate at commit
`6f531913fa61e794850db89a99edea2bd2312a45` completed two independent local
`release-candidate-check` runs on unchanged source and release metadata. The
aggregate gates exercised WAL-G 3.0.8, Barman 3.19.1, pgBackRest 2.59.0, and
pg_probackup 2.5.16 with PostgreSQL 17.10 and 18.4, plus WAL-G S3-compatible,
interrupted-attempt recovery, and both declared CNPG paths. Standard remote CI
and the vulnerability workflow passed for the same commit. This is exact
candidate evidence, but it is not yet a published release, independent operator
acceptance, native customer repository proof, or a production-RTO claim.

Subsequent executable source at commit
`6dc2c3bb0afc150b1097cd95c08892e3be77abbb` completed two unchanged local
`release-candidate-check` runs on 2026-09-04 using the pinned Go 1.26.6
toolchain. Those runs exercised the complete provider, S3-compatible, CNPG,
interruption, archive, OCI, SBOM, provenance, race, and static-analysis gates
for the later executor-startup foundation. The build identity remained
`v0.3.0-dev`; this is local source evidence, not a published prerelease. A
tagged candidate must repeat the exact-candidate publication gates after its
final documentation and release metadata are fixed.

Commit `4b5e30f631b3ea5bd2fecb6a3d6894f9f44c34bd` completed two further
unchanged local aggregate passes on 2026-09-08 with Go 1.26.6 and build identity
`v0.3.0-dev`. Both exercised the four providers on PostgreSQL 17.10/18.4,
S3-compatible storage, interruption recovery, both CNPG paths, and the archive,
OCI, SBOM/provenance, race, and static-analysis gates. Forty final passed
reports and 22 evidence checksum manifests were rechecked. The four release
archives were byte-identical; platform image manifests matched, while fresh
attestations produced distinct OCI indexes. Go's successful test cache was
retained between passes; each runtime scenario used fresh disposable resources.
This is source-specific local evidence on arm64 Docker/KinD, with emulated
amd64 EL7 userspace smoke, not native amd64 or independent operator acceptance.

The historical native Linux amd64 matrix build remains inspectable with:

```sh
make compatibility-audit \
  CANDIDATE_COMMIT=b88ac851f47b3e2869c165ac6b418aeabfac9cf4 \
  CANDIDATE_VERSION=v0.0.0-integration
```

That candidate is a strong prerelease engine baseline. It is not yet a
GA support, customer topology, or production-RTO claim.

## Priority Model

- **P0**: incorrect recovery claims, unsafe mutation or cleanup, secret
  exposure, evidence integrity, incompatible durable data, or unreproducible
  release identity.
- **P1**: exact-version compatibility, operator failure diagnosis, upgrade and
  rollback, demo repeatability, and pilot acceptance.
- **P2**: workflow efficiency, report comparison, broader topologies, and
  additional evidence dimensions.
- **P3**: new product surfaces such as scheduler, TUI, web UI, hosted service,
  or extra providers.

P3 work remains frozen while a P0 or required P1 release gate is open.
Coverage percentage, line count, and feature count are diagnostics rather than
goals. Tests must assert meaningful behavior or failure boundaries.

## Execution Train

The work below is intentionally ordered by dependencies. A later package can
be designed in parallel, but it cannot be called complete by skipping an open
gate above it.

| Work package | Deliverable | Exit evidence | State |
| --- | --- | --- | --- |
| E0: freeze and source hygiene | Small reviewable changes, changelog, support boundary, clean candidate source | Clean review branch and deterministic local checks | Completed locally |
| E1: engine adversarial review | Separate review findings for execution, target ownership, history/artifacts, reports, and release tooling | Confirmed defects have regression tests; no known P0 remains | Completed locally |
| E2: legacy protocol boundary | Read-only catalog and recovery-metadata parsing without arbitrary shell execution | Sanitized fixtures, parser tests, fail-closed restore planning, and no accidental support claim | Completed locally |
| E3: operator proof | Artifact-only install, local demo, failure diagnosis, and recovery runbooks | A second operator completes the documented demo unaided | In progress |
| E4: exact prerelease candidate | Immutable version/commit, two unchanged aggregate gates, candidate evidence package | Exact candidate audit has no automated gap in its advertised scope | Alpha.32 published and verified; beta promotion is separate |
| E5: external evidence | Native Linux amd64, provider/cnpg evidence, independent review, bounded pilot | Retained exact-candidate evidence and written pilot outcome | Alpha.32 native amd64 and supplemental evidence retained; independent review and pilot pending |
| E6: release and GA | Published artifact verification, support policy, stable schemas, release notes | Every `v1.0` contract gate is satisfied | Alpha.32 artifact verification complete; GA pending |

`Completed locally` records only repository-owned implementation and validation
work. It is not independent technical acceptance, remote native-platform
evidence, published-artifact verification, or customer-pilot evidence.

The E2 implementation is a non-mutating compatibility boundary. It is not a
license to extend the legacy profile into a generic external-script executor or
to claim a managed Barman 2.4/PostgreSQL 9.4 restore path.

## Now: Next Prerelease

The next prerelease is a release-process and evidence checkpoint. No new
provider, target, scheduler, TUI, or web surface enters it.

Alpha.32 has completed the automated candidate and publication checkpoints
below. The current work is operator handoff and external acceptance, not
repeating those completed runs. A later candidate needs its own exact-source
evidence; alpha.32 results do not automatically qualify a new version.

### 1. Candidate Evidence Pipeline

- Keep the native matrix definition in one structured source consumed by both
  the runner and retained-evidence importer.
- Validate clean-tree metadata, toolchain, exact version and commit, platform,
  all expected cells, latest/PITR reports, runtime inventories, and checksums
  before accepting a campaign.
- Retain only bounded reports, runtime identities, source boundaries, and
  recovery records; exclude raw repositories, databases, container layers,
  private history stores, and unreviewed logs.
- Produce a standalone candidate-evidence overlay as a checksummed release
  asset. Source `compatibility/matrix.yaml` remains the reviewed historical
  registry; it cannot contain evidence produced after its own commit without
  creating an impossible self-reference.
- Audit one exact `version + commit` identity. Evidence from another linker
  version string or another commit may remain useful field evidence, but it
  does not close the candidate gate.

Exit gate: one command validates and packages the exact candidate evidence,
and another command reports remaining automated and manual release gaps.

Implementation and exact-candidate verification are complete for alpha.32.
The native Linux amd64 campaign and supplemental campaign produced the
published bounded overlay: 12 native cells, two supplemental cells and 27
field points. Its candidate audit records no automated gaps. See the
[release record](release.md#verified-alpha32) for the source identity,
workflow evidence and separately checksummed overlay. Independent review and
pilot acceptance are manual gates, not conclusions of this audit.

### 2. Engine Correctness Freeze

- Classify all static-analysis, fuzz, race, stress, and review findings by
  behavior and blast radius.
- Add tests for confirmed defects before or with the fix.
- Preserve fail-closed behavior around partial reports, report persistence,
  unknown mutation outcomes, cancellation, process termination, symlinks,
  filesystem durability, artifact references, and cleanup ownership.
- Review public error/exit semantics and durable schema readers for accidental
  compatibility changes.
- Do not chase 100% coverage with assertion-free execution. Raise package or
  total thresholds only after meaningful missing branches are covered.

Exit gate: no known P0 defect and two consecutive aggregate candidate checks
on unchanged executable source and release metadata.

### 3. Compatibility Completion

- Repeat every advertised native Linux amd64 provider cell using the exact
  prerelease version identity.
- Retain exact-candidate WAL-G S3-compatible evidence.
- Retain exact-candidate CNPG Barman Cloud Plugin recovery, post-backup WAL,
  probes, history, artifact, and cleanup evidence.
- Keep the Barman 2.4/PostgreSQL 9.4 profile parser-only and outside the
  advertised release scope. Reconsider a managed target only from a new product
  requirement backed by a real restore and retained report; there is no active
  dedicated pilot for this topology.
- Add versions, storage backends, backup modes, or recovery targets only after
  a real drill; never infer a range from adjacent passing points.

Exit gate: the candidate audit has no automated compatibility gap for the
advertised release scope.

### 4. Operator And Demo Readiness

- Rehearse installation from a checksummed artifact without a Go toolchain.
- Keep one synthetic local demo as the reliable default and provision cloud
  infrastructure only for a scheduled session or explicit compatibility run.
- Exercise `doctor`, catalog, latest restore, timestamp PITR, report reading,
  failure diagnosis, and cleanup using the documented runbook.
- Verify the invited operator's exact SSH/sudo boundary when a hosted demo is
  used.
- Record what a passed drill proves and does not prove before the session.

Exit gate: another PostgreSQL operator can reproduce the demo from the
artifact and runbook without source-level assistance.

### 5. Independent Review And Pilot

- Review command execution/redaction, local target ownership, interrupted
  attempts, artifact GC, history migration/retention, report validation,
  compatibility claims, and release workflow as separate review scopes.
- Record confirmed findings as issues with severity, reproduction, affected
  contract, and required evidence; do not create quota-driven issues.
- Convert one customer topology into a written pilot spec: source, repository,
  target, versions, storage/retention constraints, expected recovery claim,
  probes, cleanup, evidence handling, and stop conditions.
- Record the incumbent path and named alternatives before each pilot, then
  measure setup time, recurring manual steps, diagnosis time, and evidence
  preparation instead of treating feature count as product value.
- Complete one bounded external pilot and record operator feedback and
  limitations, operator-effort deltas, and the buyer's win/loss reason without
  publishing customer data.

Exit gate: independent technical acceptance and one completed pilot with no
open release blocker.

## Next: v0.3.0 Beta

Beta begins when the current engine/CLI surface is feature complete and all
automated P0 gates above are closed.

Beta work is limited to:

- exact compatibility expansion and regression fixes;
- documentation, diagnostics, installation, upgrade, and rollback;
- candidate-evidence publication and independent verification;
- operator feedback from demo and pilot use;
- schema freeze review for the remainder of the `v0.3.0` train.

Beta entry requires:

1. no known release-blocking correctness, cleanup, evidence, secret, or
   migration defect;
2. a frozen list of public schemas and automation exit codes;
3. validated history migration from the declared pre-GA floor;
4. a reviewed exact compatibility table with no inferred cells;
5. a reproducible artifact-based demo.

Beta exit requires all accepted findings fixed or explicitly classified,
upgrade and rollback rehearsal, and a candidate audit with no unexplained
automated gap.

## Then: v0.3.0 Release Candidate

RC entry requires:

- two consecutive full aggregate checks on unchanged source and metadata;
- native Linux amd64 compatibility, WAL-G S3, and CNPG plugin evidence for one
  exact RC identity;
- deterministic archives and OCI image plus checksums, SBOM, provenance, and
  signature/attestation verification;
- an independently reviewed release evidence bundle;
- a reproducible demo and completed bounded pilot;
- release notes that enumerate supported and unsupported exact cells.

Any change to executable source, durable schemas, compatibility claims, or
release metadata resets the affected candidate gates. Documentation-only
changes are classified explicitly rather than automatically forcing or
waiving a rerun.

## v0.3.0 Supported Pre-GA Release

`v0.3.0` is the first intended supported engine release, still under a pre-GA
compatibility policy. It freezes the implemented standalone engine, planner,
local history, evidence, and operator CLI surface while retaining explicit
limitations.

Required outcomes:

- published and independently downloaded archives and OCI image;
- signed/attested candidate evidence bound to the tag and full commit;
- documented supported-version lifetime and upgrade/rollback path;
- public security and support channels with no implied SLA;
- no dependency on a daemon, browser UI, or hosted service.

## v1.0.0 GA

The complete contract is [documented separately](v1.0-release-contract.md).
In summary, GA adds:

- stable external schemas and a documented deprecation policy;
- demonstrated migration from the retained pre-GA floor;
- final exact-candidate compatibility and signed distribution evidence;
- independently reproduced demo and external pilot;
- no open P0 correctness, isolation, secret, cleanup, or upgrade defect.

`v1.0.0` does not wait for a TUI, web UI, SaaS, remote executors, or arbitrary
workflow plugins.

## Later: Control Plane And Interfaces

Control-plane product promotion starts after the standalone release contracts
settle. Internal foundations may land earlier behind explicit non-deployable
boundaries. The engine remains the only implementation allowed to create a
passed drill report.

### Stage 1: Typed Local API

- expose existing fleet, plan, run, event, report, and history contracts
  through an in-process service boundary;
- retain direct CLI operation without a daemon;
- add report comparison only after operators validate the comparison fields.

Implementation status: typed in-process services exist for standalone engine
execution, fleet planning, history query/intake, versioned inventory, run
admission, attempt dispatch, terminal intake, lease expiry, restore
reconciliation, and heartbeat intake/delivery/scheduling. The private executor
journal persists exact assignments and pending heartbeats, supports verified
backup, restore, and backup-before-migrate upgrade, and durably reconciles local
startup authority before supervising one fixed set of active worker plans.
Schema v3 also persists one exact assignment request before `ClaimNext` and
atomically binds its matching response to the first assignment admitted into an
empty unresolved journal. Controller schema v7 and executor schema v4 add the
alternative non-assignment outcome: a pending or queue-empty claim is
serialized against future acquisition and resolved with a canonical controller
receipt. Controller schema v8, executor schema v5, and the current assignment
and receipt schemas bind that request to the controller restore-lineage epoch.
A committed restore changes the epoch; delayed pre-restore acquisition cannot
lease post-restore work and can only be reconciled closed. A tombstone already
present in the restored snapshot is confirmed for the new epoch without
rewriting its append-only row. Transport errors, response loss, and process
restart retain the exact request and claim epoch until one outcome commits
locally; a stale configured controller epoch rejects the response.
Executor schema v6 gives new claims a journal-stream identity and monotonic
sequence, preserving the greater verified high-water mark across offline
restore. Controller schemas v9 and v10 persist epoch-bound enrollment and accept
only an active stream's first positive baseline or exact next position before
new queue work. A committed lease or non-assignment tombstone advances that
position atomically; empty queue observation alone does not.
Controller schema v11 and executor schema v7 add a durable acknowledgement
outbox, exact immutable receipts, and contiguous per-stream acknowledgement
progress after the executor commits an assignment or non-assignment outcome.
The application boundary binds an independently supplied principal to the
retained holder, but does not authenticate that principal or operate a delivery
loop.
Controller schema v12 adds a separate digest-confirmed retired prefix over at
most 1,000 contiguous acknowledged positions after assignment authority has
ended. Delayed requests below that prefix are rejected before queue access, and
reconciliation returns a request-bound receipt that executor schema v8 records
under a distinct on-disk discriminator. Retirement preserves detailed protocol
rows; it is not compaction or permission to delete them.
Read-only compaction assessment now inventories a bounded interval and its
dependencies from one fully verified controller snapshot. It does not replace
the remaining compacted-span schema, verifier, rollback-backed mutation, or
executor retention work described in
[ADR 0032](adr/0032-verified-claim-compaction-assessment.md).
Executor schema v9 also distinguishes acceptance from retirement closure of an
outcome-acknowledgement outbox whose controller response was lost. This preserves
retry completion without relying on detailed acceptance rows, but does not
compact them; see [ADR 0033](adr/0033-retirement-aware-acknowledgement-delivery.md).
Executor schema v10 also retains an explicit unavailable-outcome receipt after
a different restored controller epoch cannot substantiate the original result.
Offline `pgdrill state inspect` now exposes that disagreement, restore-gate
requirements, and pending delivery in text/JSON without altering either store.
It does not resolve disagreements or authorize execution; see
[ADR 0034](adr/0034-unavailable-claim-outcome-after-controller-restore.md) and
[ADR 0035](adr/0035-offline-state-inspection.md).
Retained leased authority enters the existing engine through the exact
controller `Start` boundary. Retained running authority is not rerun: an exact
terminal report from immutable history is retried through claim-bound terminal intake, or
the replacement process sends no heartbeat and lets controller expiry quarantine
the unknown outcome as `reconciliation_required`.

These are internal contracts, not a deployable control plane. There is no
controller or executor daemon, scheduler, supported wire API, network identity
establishment, automatic executor epoch refresh, production observer, dynamic
assignment loop, running-engine checkpoint resume, target-side fencing, claim
compaction or supported retention administration, or remote artifact transport.
The controller enforces persisted enrollment and sequence for new assignment
claims, but request identity is not peer authentication. Restoring an older
executor journal also does not prove that omitted work stopped or that its
target is safe; deployable restore requires external quiescence and ownership
reconciliation. The complete implemented/open boundary is kept in
[the control-plane roadmap](control-plane-roadmap.md) and ADR 0003 through
ADR 0035.

Local file configuration and output routing now have an in-process composition:
exact inventory references select a private pinned file; each attempt gets its
own replaceable report, while events and terminal reports use the existing
history store. Storage/restore-directory separation is checked before engine
preparation. Two sequential native preflight failures with one configuration
retain independent evidence. This is not backup-restore or daemon acceptance;
see [executor configuration](executor-configuration.md).

An internal `executorlocal.Owner` now holds both process locks for one retained
batch and wires the real engine, heartbeat delivery, terminal intake, and
running-attempt recovery services. It refuses missing/uninitialized state and
retains both locks when worker shutdown is unproven. Local preflight, heartbeat,
reopen, expiry, and killed-process tests cover this ownership boundary. It now
supports explicit acquisition before a batch from a freshly reconciled journal.
Schema v11 retains a frozen, non-executable `acquiring` snapshot with the exact
pending request across restart; committing an outcome requires fresh startup
reconciliation before execution. Subsequent batches reuse the same journal and
claim sequence. This does not refill running workers, install a daemon, or prove
external target quiescence.

### Stage 2: Single-Site Scheduler

- schedules, concurrency policy, integration of bounded acquisition and
  fixed-batch worker ownership into a real executor process, continuous refill
  of running workers, authenticated transport,
  timing and retry configuration distribution, clock qualification,
  cancellation, and automatic process-loss reconciliation;
- one transactional controller and executor deployment using the bounded
  embedded-store profile in
  [ADR 0005](adr/0005-single-site-controller-persistence.md);
- executor-local secret resolution and immutable run inputs over the existing
  durable assignment and heartbeat journal.

### Stage 3: Remote Executors

- mutually authenticated enrollment and scoped execution pools;
- lease fencing, offline/unknown outcome handling, artifact transport, and
  network-boundary audit;
- no customer database or backup payload sent to a hosted control plane.

### Stage 4: Multi-User Product

- RBAC, approval policy, audit trail, notifications, retention, and fleet
  history;
- API versioning, upgrade sequencing, backup/restore of controller state, and
  tenant isolation where applicable.

### Stage 5: TUI Or Web UI

- TUI first when the main need is single-operator local history, comparison,
  cancellation, and rerun;
- web UI only when multi-user RBAC, approvals, audit, and fleet workflows make
  it materially useful;
- all interfaces consume the same API and contain no provider or restore
  orchestration logic.

The engine, planner, local history, and first controller stay in this
repository and Go module until release cadence, ownership, security boundary,
or licensing genuinely requires a split.

## Parallel Product Operations

These activities do not block every prerelease, but they must mature before a
commercial GA claim:

- licensing and contributor terms reviewed by qualified counsel;
- supported-version and end-of-life policy;
- vulnerability intake, dependency review, and coordinated disclosure;
- installation, upgrade, rollback, data retention, export, and removal docs;
- pilot agreement, support boundary, pricing hypothesis, and design-partner
  feedback;
- privacy-preserving product metrics limited to opt-in operational metadata,
  never backup contents or customer SQL evidence by default.

The current product-foundation package records decisions without implementing a
new network service:

- standalone, self-hosted, hybrid, and regulated data boundaries in
  [the security architecture](security-architecture.md);
- admission-safe offline subscription semantics in
  [the entitlement contract](entitlement.md);
- a bounded external evaluation record in
  [the pilot acceptance template](pilot-acceptance.md); and
- accepted controller, entitlement, persistence, run-admission, durable
  attempt/lease, terminal-intake, restore-gate, execution-authority,
  owned-resource, heartbeat-intake, executor-journal, principal-binding, and
  heartbeat delivery/scheduling, lease-bound renewal, bounded worker, and durable
  executor startup, assigned-engine, fixed-batch worker-ownership, and retained
  running reconstruction, durable assignment-claim acquisition, and
  authoritative claim reconciliation, restore-lineage binding, and safe
  claim-retirement prerequisites, epoch-bound enrollment, restore-safe claim
  sequencing, sequenced assignment enforcement, and durable outcome
  acknowledgement and digest-confirmed retirement in ADR 0003 through ADR 0031.

These documents close design ambiguity; they do not close implementation or
promotion gates. The current internal foundation remains in-process and does
not provide a supported controller/executor deployment, remote trust boundary,
target enforcement, commercial entitlement, or user interface. Its exact state
and remaining promotion conditions are maintained in
[the control-plane roadmap](control-plane-roadmap.md), while operator-visible
engine readiness stays governed by the release train above.

## Deferred Until Evidence Justifies It

- additional backup providers;
- cross-major PostgreSQL restore claims;
- every object-store vendor or Kubernetes distribution;
- incremental/differential and tablespace matrices beyond pilot needs;
- non-timestamp PITR field claims;
- arbitrary shell/DAG plugin protocols;
- permanent hosted demo infrastructure;
- multi-tenant SaaS and browser-first administration.

## Definition Of Done

A roadmap item is complete only when:

1. behavior and non-goals are explicit;
2. failure and cleanup boundaries are tested;
3. user-visible contracts and changelog are updated;
4. deterministic local gates pass;
5. required real-provider or target evidence is retained at the correct level;
6. the claim names the exact version, commit, platform, topology, and recovery
   target it actually proves;
7. remaining limitations stay visible.

Implementation, fixture coverage, CI success, a demo, and a customer pilot are
different evidence levels. None may be silently promoted into another.
