# Security Architecture And Deployment Profiles

Status as of 2026-09-07: the standalone engine boundary is implemented. An
internal persistence foundation exists for the future single-site controller,
including durable attempt leases, bounded transactional lease-expiry sweeping,
its serial in-process worker, in-process terminal report intake, and local
executor startup reconciliation with fixed-batch leased execution and running
heartbeat ownership, but no controller or executor service or hybrid profile
is available. The future profiles in this document remain design requirements,
not product or compliance claims.

This document defines what pgdrill must protect, where data may flow, and which
security evidence is required before each deployment model can be offered. The
operational vulnerability policy remains in [SECURITY.md](../SECURITY.md); the
meaning of a recovery result remains in [the assurance boundary](assurance-boundary.md).
Commercial and regulated opportunities must also complete the
[deployment classification](deployment-classification.md) before access or a
deployment claim is approved.

## Security Objectives

pgdrill must:

1. execute a drill only from validated immutable intent;
2. prevent secrets from entering plans, reports, events, entitlement requests,
   controller records, or default diagnostics;
3. mutate and clean up only resources owned by the addressed attempt;
4. make interruption, incomplete evidence, and unknown outcomes visible rather
   than converting them into success;
5. keep backup payloads, WAL, restored rows, and raw application evidence inside
   the customer-controlled execution boundary by default;
6. preserve inspection, attempt recovery, evidence export, and owned cleanup
   when a license, controller, network, or vendor service is unavailable; and
7. bind supported artifacts and reports to exact version and source identities.

The current engine is not an operating-system sandbox, malware scanner,
tamper-proof ledger, backup immutability control, secret manager, or certified
information-security product. A passed drill does not establish those properties.

## Protected Assets

| Asset | Primary security requirement |
| --- | --- |
| Provider and database credentials | Confidentiality, least privilege, local resolution, revocation |
| Backup repository and WAL | Confidentiality, integrity, no unintended retention or transfer |
| Restore target | Isolation from production, attempt ownership, bounded lifetime, safe cleanup |
| Immutable drill spec | Integrity, identity binding, deterministic digest, no secrets |
| Operations and checkpoints | Idempotency, ownership, crash visibility, unknown-outcome reconciliation |
| Events and terminal report | Ordering, integrity, bounded content, versioned validation, exact attempt binding |
| History and artifact stores | Private permissions, immutable publication, bounded reads, explicit retention and deletion |
| Controller state | Authentication, authorization, audit, backup/restore, tenant and execution-pool isolation |
| Entitlement and signing keys | Offline verification, key separation, rotation, no runtime access to the vendor signing key |
| Release artifacts | Checksums, provenance, SBOM, signature identity, no-clobber publication |

## Data Classes

| Class | Examples | Default handling |
| --- | --- | --- |
| Public product data | Version, schema identifiers, documented capability names | May appear in releases, reports, and support material. |
| Operational metadata | Opaque source/run IDs, labels, timestamps, provider and PostgreSQL versions, policy verdicts | Customer-side by default. A future hosted controller may receive a documented bounded subset. |
| Credentials and secret material | Passwords, tokens, private keys, repository credentials, Kubernetes credentials, connection strings | Executor-local only; never persisted in canonical plans, reports, events, license requests, or telemetry. |
| Recovery payload | Base backups, WAL, restored files, database rows, tablespaces | Repository-to-target inside the customer boundary; never sent to a vendor control plane. |
| Sensitive evidence | Raw command output, schema dumps, custom SQL results, object names, error text | Redacted and bounded before persistence or transport; raw form remains customer-controlled and is excluded from default support bundles. |
| Commercial identity | Legal organization, license ID, allowance, term, opaque installation/fleet ID | Present only in the signed entitlement and vendor commercial records; not mixed with recovery payload or credentials. |

Labels and hostnames can identify a customer or infrastructure even when they do
not contain credentials. Hosted metadata must therefore use opaque identifiers
and a documented classification rather than assuming that metadata is harmless.

## Trust Zones

```text
vendor release/signing boundary
        |
        | signed artifacts and optional signed entitlement
        v
customer administrative boundary
  controller state (future) ---- audit / bounded metadata store
        |
        | immutable assignment, lease, capability metadata
        v
  executor boundary ---- local secret resolver
        |       |       |
        |       |       +---- private history / artifact store
        |       +------------ isolated restore target
        +-------------------- backup repository / WAL
```

The vendor signing boundary is not an online runtime dependency. The backup
repository, restore target, executor, and current history store are controlled
by the customer. A future controller can be customer-hosted or vendor-hosted,
but its permitted data does not expand merely because the transport is encrypted.

## Deployment Profiles

### S0: Standalone Self-Managed Engine

Implemented today.

- One CLI process executes one immutable attempt.
- Typed native and managed CNPG application services compose the same engines;
  typed fleet-planning and read-only history-query services reuse the existing
  secret-free planner and validating local store. Local current-producer
  execution intake validates events and terminal reports before that same store
  accepts them. Internal typed inventory and technical run-admission services
  remain disconnected from standalone execution. These services do not add a
  daemon, listener, scheduler, external data flow, or new trust zone.
- Configuration, provider tools, credentials, repository access, target,
  reports, history, and artifacts remain in the customer environment.
- No daemon, vendor API, account, or product telemetry is required.
- Scheduling can be provided by cron, CI, systemd, or Kubernetes Jobs.
- The customer provides host/container isolation, egress policy, secret storage,
  filesystem protection, and access control around reports and restored data.

This is the first commercial and `v1.0.0` deployment profile.

### S1: Single-Site Self-Hosted Controller

Future profile and first control-plane target.

- One administrative domain and one customer tenant.
- Controller, transactional state store, artifact store, and executors are
  customer-hosted.
- The controller owns inventory, schedules, leases, assignment, authorization,
  audit, and notification; the engine still owns recovery truth.
- Secrets remain in executor-local secret stores and are resolved only after an
  assignment passes capability and authorization checks.
- Controller backup, restore, migration, rollback, and disaster recovery are
  required product procedures, not support-only interventions.
- The first controller store is restricted to one active controller and a
  durable local filesystem; it has no shared-disk or HA claim. Its database,
  migration, backup, restore, and promotion boundaries are fixed in
  [ADR 0005](adr/0005-single-site-controller-persistence.md).

#### Implemented Internal Foundation

The following components are Go libraries with durable-state and application
tests. They are not connected into a deployable controller or executor service.

| Area | Current boundary |
| --- | --- |
| Controller state | A private single-process SQLite store holds secret-free inventory, immutable run admissions, attempts, leases, fencing tokens, heartbeats, assignment-claim resolutions, epoch-bound claim-stream enrollment, accepted stream positions, claim-outcome acknowledgements, contiguous acknowledgement progress, digest-confirmed retirement checkpoints, retired prefixes, terminal report references, and post-restore reconciliation state. Its schema, backup, restore, migration, and corruption checks are implemented. New sequenced assignment claims require an active matching enrollment and exact next position. Request fields and content digests are not peer authentication. |
| Dispatch and liveness | Typed services cover idempotent claims, execution start, lease-bound heartbeat renewal, bounded expiry sweeps, pending-heartbeat delivery, scheduling cycles, and per-claim heartbeat workers. Heartbeat receipts prove a controller commit; they do not by themselves prove executor liveness. |
| Executor state | A separate private SQLite journal retains canonical assignments, one durable unresolved assignment claim, at most one pending heartbeat per admitted claim, and one deterministic outcome-acknowledgement request and receipt per resolved sequenced claim. Schema v3 binds a claim to its exact assignment; schema v4 can instead retain a canonical controller receipt for an inactive or unassigned claim; schema v5 binds current claims to the controller database and assignment epoch; schema v6 allocates a journal-stream sequence and preserves its high-water mark across verified offline restore; schema v7 adds the acknowledgement outbox; schema v8 gives retired-request receipts a distinct on-disk discriminator; schema v9 separately discriminates retirement closure of a pending acknowledgement from outcome acceptance; schema v10 retains unavailable-after-restore completion as visible disagreement; schema v11 freezes a ready snapshot in non-executable acquiring state until its exact pending request resolves. Backup, restore, interrupted-restore recovery, and backup-gated schema v1 through v11 upgrades are implemented as internal APIs. An unresolved epoch-less or unsequenced legacy claim blocks the migration that would otherwise have to infer missing authority state. High-water preservation prevents sequence reuse but does not prove that work omitted by an older restored snapshot stopped. |
| Assignment acquisition | One bounded application operation commits an exact stream-sequenced claim before `ClaimNext`. A retained pending or queue-empty claim is reconciled to the original active assignment, an authoritative controller tombstone, or an exact retired-request receipt; the executor validates the controller identity, current and claim epochs, stream position, and exact response before local commit. New queue acquisition requires an active matching enrollment and the exact next stream position. A successful controller restore invalidates delayed pre-restore acquisition while allowing its exact epoch-aware old outcome only to be retrieved or closed without current authority. Already started or renewed authority fails closed for execution reconciliation. Executor schema v11 also permits acquisition from a verified ready snapshot: a non-executable acquiring phase freezes prior state until the exact outcome commits and invalidates it. The local owner can acquire before a fixed batch, never concurrently with its workers. No authenticated transport, polling loop, automatic epoch refresh, compaction, or supported retirement command exists. |
| Claim outcome acknowledgement | After an exact protocol-v3 assignment or non-assignment resolution is durable, the executor can prepare one content-bound acknowledgement. A principal-bound intake service commits an immutable controller receipt and advances only a contiguous acknowledged prefix; a delivery service commits only that exact receipt to the executor journal. Acknowledgement neither authenticates its caller nor grants, renews, revives, or ends execution authority. It is not a retirement or deletion boundary. |
| Claim retirement | Controller schema v12 can advance a retired prefix by at most 1,000 positions through an exact digest-confirmed plan. Every position must be acknowledged; assignment-producing claims must have a durable deactivation event and no longer hold active or uncertain authority. Delayed requests below the prefix are rejected before detailed lookup, and reconciliation returns a request-bound receipt that executor schema v8 can commit. Retirement grants no authority and deletes no state. Actor fields and digests are integrity metadata, not authenticated administrative authorization. |
| Startup ownership | Startup state introduced in schema v2 records one identity-bound active or inactive controller observation for every retained assignment. The journal freezes the covered set, rechecks active deadlines before activation, supervises one fixed worker plan per active claim, bounds shutdown, and invalidates prior ownership after process loss and reopen. Leased authority selects completing execution; running authority selects completing terminal reconstruction or no-renewal expiry quarantine. |
| Assigned execution | A one-assignment service durably admits the assignment, binds executor-local native or CNPG configuration to its canonical spec, commits `execution_started`, invokes the existing engine, and validates terminal intake ordering. A construction-only factory places this service under the durable startup supervisor for retained leased authority and never reruns an assignment already observed as running. |
| Local configuration | A private manifest maps exact inventory references to raw-SHA256-pinned private configuration files. Only the selected file is read, after journal admission; resolver errors do not echo private contents. This trusts the local deployment operator, does not authenticate assignments, and does not pin executables or other files referenced by the configuration. External secret stores and live credential rotation remain unimplemented. |
| Local output | Internal engine composition isolates replaceable reports by complete attempt identity, supplies existing checkpoint/artifact/history stores, and checks that each store is disjoint from the local restore directory before execution. Working reports may still change during finalization and are not terminal receipts. Private directories and advisory locks assume a trusted local operator; they are not protection against host administrators or concurrent path replacement. |
| Running recovery | A retained running assignment is never sent back to the engine. An exact terminal report from immutable history is retried through claim-bound terminal intake; mutable working reports are not used. Otherwise the replacement process sends no heartbeat and lets the controller move the expired unknown outcome to `reconciliation_required`. This prevents false liveness but does not inspect, resume, fence, or clean up the target. |
| Controller recovery | A restored controller blocks assignment until execution authority, externally owned resources, and terminal report state have been reconciled in order. The services validate complete observations but do not produce those observations or enforce cleanup and isolation. |
| Principal binding | Execution start, heartbeat intake, terminal report intake, and claim-outcome acknowledgement intake require a principal supplied separately from the operation payload and bind it to the retained holder. New sequenced assignment claims also require active stream enrollment. No implemented component authenticates that principal, issues credentials, or proves caller identity at a network boundary. |

Controller observations used during executor startup are individual
point-in-time reads, not one transaction shared with the executor journal. A
later controller transition can therefore make a committed disposition
historical. The disposition authorizes only process worker ownership. A leased
execution must still pass the exact current controller `Start` transition before
the engine can mutate a target, and the next heartbeat is checked against
current lease authority. The disposition itself is never a mutation grant.

The stores use content digests for local consistency and replay binding. Those
digests are not signatures, encryption, or proof of origin, and they do not
protect against coordinated replacement by a privileged host actor. Detailed
storage and protocol decisions are indexed in [the ADR list](README.md#architecture-and-project-direction),
with the current startup boundary in
[ADR 0019](adr/0019-durable-executor-startup-and-heartbeat-supervision.md) and
the assigned-engine boundary in
[ADR 0020](adr/0020-assigned-engine-execution-boundary.md), with their current
fixed-batch composition in
[ADR 0021](adr/0021-unified-startup-assignment-worker-ownership.md) and retained
running recovery policy in
[ADR 0022](adr/0022-retained-running-terminal-reconstruction.md), with durable
assignment request acquisition in
[ADR 0023](adr/0023-durable-assignment-claim-acquisition.md), with
authoritative same-state resolution in
[ADR 0024](adr/0024-authoritative-assignment-claim-reconciliation.md), and
restore-lineage binding in
[ADR 0025](adr/0025-restore-lineage-bound-assignment-claims.md), and the
required acknowledgement boundary before claim compaction in
[ADR 0026](adr/0026-acknowledged-claim-retirement-before-compaction.md).
The enrollment-state boundary is recorded in
[ADR 0027](adr/0027-epoch-bound-claim-stream-enrollment-state.md), with
restore-safe executor sequencing in
[ADR 0028](adr/0028-restore-safe-executor-claim-sequence.md) and controller
enforcement in
[ADR 0029](adr/0029-sequenced-claim-stream-enforcement.md), followed by durable
outcome acknowledgement in
[ADR 0030](adr/0030-durable-claim-outcome-acknowledgement.md) and the separate
retirement boundary in
[ADR 0031](adr/0031-digest-confirmed-claim-retirement-boundary.md).

Executor schema v10 distinguishes unavailable outcomes after controller restore
from acceptance and retirement. A full same-snapshot controller check and
content-bound restored epoch are required before delivery can close negatively.
The original executor outcome and a reconciliation-required diagnostic remain;
this grants no authority and changes no restore gate or target state. See
[ADR 0034](adr/0034-unavailable-claim-outcome-after-controller-restore.md).

#### Missing Before S1 Is Deployable

- controller and executor daemons with owned startup, shutdown, restart, and
  upgrade procedures;
- mutually authenticated transport, credential issuance and rotation, and
  binding of the authenticated principal to persisted executor enrollment,
  authorization, and revocation;
- continuous assignment polling and refill of running workers, timing-policy
  distribution, clock qualification, and retry classification;
- controlled executor epoch discovery and refresh after a restore, without
  rewriting a retained pending claim or admitting into an active startup batch;
- authenticated transport binding for monotonic claim streams and outcome
  acknowledgements, authenticated retirement administration, and
  dependency-aware bounded compaction;
- an operator restore procedure that quiesces old executor processes and
  reconciles controller authority and target ownership before assignment
  resumes;
- target-observed retained-running reconciliation,
  production secret resolution, and target-enforced fencing;
- authenticated production observers plus external cleanup or isolation
  enforcement for controller recovery;
- report and artifact transport, administrative audit, notifications,
  commercial entitlement, and operator-facing backup/restore procedures; and
- failure-injection and recovery evidence for the assembled service, not only
  its internal components.

If a heartbeat worker ignores cancellation, the current supervisor deliberately
leaves its durable session in `supervising`. The owning process must terminate;
closing and reopening the journal in that same surviving process would not prove
that the old worker stopped.

S1 must be proven before remote executor enrollment or multi-tenancy.

### H1: Hybrid Metadata Control Plane

Future optional profile.

- A vendor-hosted service may store opaque fleet identities, schedule and policy
  revisions, executor capability summaries, attempt state, policy verdicts,
  audit records, and bounded redacted artifact references.
- Customer-side executors establish outbound mutually authenticated sessions;
  no inbound administrative SSH path is required.
- Credentials, backup/WAL payloads, restored data, raw custom-SQL output, and
  unredacted provider logs remain customer-side.
- Customer operation must define metadata residency, retention, deletion,
  subprocessors, administrative access, incident response, export, and service
  termination behavior.
- Use for a covered state information system may trigger the separate
  remote-electronic-service and cryptographic review described by `R1`; an
  ordinary subscription does not establish applicability or compliance.
- Loss of the hosted service may stop new scheduling but cannot prevent local
  inspection, attempt recovery, evidence export, or owned cleanup.

H1 is not a prerequisite for the standalone product and must not be described as
implemented until its protocol and operations pass the gates below.

### R1: Regulated Deployment Overlay

R1 is not a separate binary by default. It is a customer-specific overlay on S0,
S1, or H1 after the customer identifies the system type, information category,
regulatory role, protection class or level, and written procurement controls.
The classification, data flow, vendor access, unresolved requirements, and
approvals are recorded using the
[deployment intake](deployment-classification.md). Standing vendor access is
not part of the default profile.

No ordinary pgdrill release is represented as FSTEC-certified, CII-compliant,
registered Russian software, a cryptographic protection product, or suitable for
a government information system without that separate assessment.

As of 2026-09-07, [Federal Law No. 568-FZ](https://publication.pravo.gov.ru/document/0001202512290056)
and [Government Resolution No. 1024 of 2026-08-18](https://publication.pravo.gov.ru/document/0001202608200048)
are in force for the state-system and remote-service scope they name.
[FSB Order No. 321 of 2026-08-22](https://publication.pravo.gov.ru/document/0001202608310027)
takes effect on 2026-09-11 for its named cryptographic-protection scope. These
sources do not create a blanket requirement for a private `S0` deployment.
The [deployment intake](deployment-classification.md) must distinguish local
software from a remotely accessed service before any regulated claim or
contract commitment.

## Current Standalone Data Flow

1. The operator loads a bounded local configuration and invokes a read-only
   preflight or a confirmed drill.
2. pgdrill resolves the selected executable paths and credential-bearing
   environment locally. The canonical drill spec contains identities and intent,
   not those secrets.
3. The provider reads the selected backup and WAL from the configured repository
   and writes into an attempt-owned restore target.
4. PostgreSQL starts in the isolated target with pgdrill's hardened startup
   settings. Provider `restore_command` and operator-selected custom SQL remain
   trusted execution boundaries.
5. Built-in and configured probes produce bounded evidence. Redaction applies
   before command evidence enters reports or history.
6. The engine evaluates typed policy assertions and publishes ordered events and
   one terminal report.
7. Cleanup observes ownership before mutation. Incomplete or uncertain attempts
   use the explicit digest-confirmed recovery path.

## Future Controller And Executor Protocol

A controller assignment may contain only:

- run and attempt identity;
- controller database identity and assignment epoch;
- canonical spec and digest;
- resolved non-secret resource revisions;
- required engine and protocol versions;
- execution-pool and capability constraints;
- lease identity, fencing generation, deadline, and retry budget; and
- bounded artifact/evidence policy.

It may not contain provider credentials, shell fragments, arbitrary environment
variables, backup payloads, or a precomputed terminal verdict. The executor must
reject an assignment when its digest, protocol, capability, entitlement,
authorization, lease, or local secret reference cannot be validated.

The protocol sequence is:

1. executor enrollment and identity validation;
2. signed or mutually authenticated capability advertisement;
3. immutable assignment with lease generation;
4. durable executor acceptance after local admission checks;
5. durable acknowledgement of that exact claim outcome;
6. heartbeat and ordered event publication;
7. terminal report validation by the engine and durable controller acceptance;
8. explicit reconciliation of expired leases or unknown mutation outcomes; and
9. artifact retention or deletion according to class and policy.

Network retries never authorize two active executors to mutate the same target.
Lease fencing and ownership observation are required before automatic recovery.

## Authorization And Audit

The first controller supports one tenant but still separates roles:

- **viewer**: inspect inventory, plans, attempts, reports, and audit records;
- **operator**: create plans, start or cancel permitted drills, and request safe
  reruns;
- **approver**: approve policy-defined high-cost or high-impact runs;
- **administrator**: manage inventory, execution pools, identity, retention, and
  controller operation; and
- **auditor**: read immutable results and audit export without run mutation.

Every desired-state change, approval, assignment, cancellation, retry,
entitlement decision, retention operation, credential-reference change, and
administrative access must produce an append-only audit event with actor,
action, target, revision, time, and result. Audit records do not contain secret
values or raw recovery payload.

## Threats And Required Responses

| Threat | Required response |
| --- | --- |
| Malicious or compromised restored database | Dedicated unprivileged executor, container/VM boundary, no production mounts or credentials, restricted egress, hardened PostgreSQL startup, disposable target. |
| Command or configuration injection | Typed configuration, direct argv execution, bounded environment, trusted executable-path boundary, no arbitrary controller shell graph. |
| Secret disclosure in output | Central redaction, bounded capture, structured evidence, tests for argument/environment/output failures, support bundle deny-by-default. |
| Cleanup of another resource | Attempt-scoped ownership identity, observation before deletion, replacement detection, fail-closed unknown outcomes. |
| Duplicate or reordered heartbeat delivery | Stable heartbeat identity, contiguous per-claim sequence, one transaction for receipt and renewal event, renewal duration derived from the immutable initial lease interval, exact retries, and exclusive deadline checks. |
| Duplicate execution after partition | Lease generation and fencing, one active attempt owner, heartbeat expiry, reconciliation before reassignment. |
| Delayed assignment request after controller rollback | Derive a new assignment epoch from the committed restore lineage; require the current epoch before lease acquisition; bind assignments, receipts, and executor claims to it; permit stale reconciliation to close but never assign; retain the claim's original epoch across restart and response loss; confirm a restored epoch-aware tombstone for the current lineage without mutating its ledger row. |
| Controller compromise | No recovery credentials or payloads in controller state, scoped executor pools, mTLS rotation/revocation, RBAC, audit, backup/restore, bounded artifact access. |
| Executor compromise | Per-pool credentials, short-lived access where available, restricted repository permissions, no access to unrelated pools, revocation and drain. |
| Artifact or report substitution | Immutable identities, schema validation, content digests, exact build/provider proof, signed release and candidate evidence where claimed. |
| Controller snapshot rewound independently of reports and targets | Publish a new durable gate bound to the exact database, generation, and restore identity before startup resumes; first require complete external enumeration and quiescence of known and post-snapshot execution authority, then require complete target ownership coverage with exact absence or externally enforced isolation, and finally verify terminal references; transactionally recheck controller subjects and keep assignment blocked until every condition completes. |
| Entitlement outage or expiry | Offline verification, admission-only enforcement for new work, active-attempt continuity, always-available inspection/recovery/cleanup. |
| Privileged customer bypass | Contract and support-state visibility. Local root is outside the entitlement tamper-resistance model; no claim of unpatchable enforcement. |

## Telemetry And Support Data

Current product telemetry is absent. Any future telemetry must be:

- off by default for self-managed profiles;
- separately authorized from entitlement verification;
- documented field by field with purpose, retention, destination, and deletion;
- bounded and redacted before transport;
- free of credentials, backup/WAL contents, database rows, raw custom-SQL output,
  unredacted logs, and customer-provided configuration; and
- disableable without disabling local recovery, evidence, or cleanup.

A default support bundle contains version/build identity, platform and component
versions, schema identifiers, redacted reason codes, bounded attempt metadata,
and integrity results. Raw reports or logs require explicit operator selection
and review before transfer.

## Promotion Gates

| Gate | Required evidence |
| --- | --- |
| S0 supported release | Exact signed/checksummed artifacts, SBOM/provenance, supported compatibility cells, operator runbook, local isolation guidance, vulnerability process, upgrade/rollback, external pilot. |
| S1 controller preview | Single-host process-loss, lease, fencing, queue, migration, backup/restore, rollback, credential rotation, retention, audit, and support-bundle tests. |
| S1 supported | Independent security review, two-operator deployment evidence, repeatable controller disaster recovery, no engine dependency on controller availability. |
| H1 private preview | Reviewed protocol, mTLS enrollment/rotation/revocation, field-level data inventory, privacy roles, tenant and admin access model, regional retention/deletion, service recovery. |
| H1 supported | External penetration and architecture review, tenant-isolation tests, incident exercise, export/termination rehearsal, contractual data terms, monitored service objectives. |
| R1 offer | Completed deployment intake, written customer classification and controls, funded legal/security gap assessment, exact deployment evidence, approved contract language, no unsupported certification claim. |

UI screenshots, unit coverage, repository size, an SBOM, or a successful demo do
not satisfy these deployment gates.
