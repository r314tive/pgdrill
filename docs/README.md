# Documentation

This index separates pgdrill's user, operator, contributor, and protocol
documentation. Start with the shortest path that matches the work you need to
perform; protocol documents are not prerequisites for a first drill.

The curated operator documentation has equivalent
[Russian](public/) and [English](public-en/) source trees. It is published as
a static export at <https://pgcraft.tech/pgdrill/docs/> with English under
`/en/`. The static export boundary is documented in
[Public documentation publication](publication.md).

## Users

| Topic | Document |
| --- | --- |
| Try a restore on synthetic data and compare passed and failed reports | [Demos](../demo/README.md) |
| Install pgdrill and execute a first local restore drill | [Getting started](getting-started.md) |
| Understand configuration semantics and defaults | [Configuration](configuration.md) |
| Validate required executables before repository access | [Preflight](preflight.md) |
| Define readiness, SQL, amcheck, and dump checks | [Probes](probes.md) |
| Define RTO, RPO, backup-age, recovery-target, and cleanup assertions | [Recovery policy](recovery-policy.md) |
| Understand exactly what a passed drill does and does not prove | [Assurance boundary](assurance-boundary.md) |
| Inspect terminal reports and Prometheus output | [Report format](report-format.md) |
| Select local or CloudNativePG target workflows | [Restore targets](restore-targets.md) |

## Operators

| Topic | Document |
| --- | --- |
| Deploy, schedule, retain evidence, and handle failures | [Operator guide](operator-guide.md) |
| Size a pilot and establish capacity evidence | [Sizing and capacity](sizing.md) |
| Recover cleanup after an interrupted local attempt | [Attempt recovery](attempt-recovery.md) |
| Store and verify append-only local run history | [History format](history-format.md) |
| Verify and garbage-collect content-addressed artifacts | [Artifact format](artifact-format.md) |
| Upgrade, roll back, and migrate pre-GA local state | [Upgrade guide](upgrade.md) |
| Read existing offline controller and executor metadata | [State inspection](public-en/operations/state-inspection.md) |
| Run pgdrill from the published OCI image | [Container image](container-image.md) |
| Understand trust zones, data classes, and deployment security gates | [Security architecture](security-architecture.md) |
| Classify a deployment before a pilot, hosted flow, or regulated claim | [Deployment classification](deployment-classification.md) |
| Build and publish the bilingual external operator documentation | [Public documentation publication](publication.md) |

## Providers And Compatibility

| Topic | Document |
| --- | --- |
| Provider adapter behavior and native commands | [Adapters](adapters.md) |
| Demonstrated versions and evidence levels | [Compatibility](compatibility.md) |
| Machine-readable exact-version matrix | [Compatibility matrix](../compatibility/matrix.yaml) |
| Reviewed retained observations | [Evidence index](../compatibility/README.md) |

Compatibility entries are intentionally narrow. A passing cell proves the
recorded provider, PostgreSQL version, platform, storage profile, recovery
target, and pgdrill revision; it does not imply an untested version range.
Legacy protocol experiments remain in dedicated maintainer documents and
fixtures. They are not part of the public getting-started path and do not become
support claims without a complete retained drill.

## Automation Contracts

| Contract | Document |
| --- | --- |
| Immutable normalized drill input | [Drill spec](drill-spec-format.md) |
| Ordered lifecycle events | [Run events](run-event-format.md) |
| Durable mutation intent and terminal state | [Operation checkpoints](operation-checkpoint-format.md) |
| Fleet input and deterministic placement output | [Fleet plan](fleet-plan-format.md) |

## Architecture And Project Direction

| Topic | Document |
| --- | --- |
| Follow a WAL-G restore from Go code to SQL proof and a durable verdict | [Architecture and tests](architecture.md) |
| Claims, leases, heartbeats and assigned execution | [Controller and executor internals](controller-internals.md) |
| Who can mutate a target or redeliver a report after a crash? | [ADR 0036](adr/0036-attempt-decision-and-delivery.md) |
| Why can two servers accept connections and only one drill pass? | [ADR 0037](adr/0037-recovery-evidence.md) |
| Engine/control-plane ownership decision | [ADR 0001](adr/0001-engine-v0.2-and-control-plane-boundary.md) |
| Stable schema and copy-migration decision | [ADR 0002](adr/0002-stable-schema-and-copy-migration.md) |
| Single-tenant self-hosted control plane decision | [ADR 0003](adr/0003-single-tenant-self-hosted-control-plane.md) |
| Offline commercial entitlement safety decision | [ADR 0004](adr/0004-safe-commercial-entitlement.md) |
| Single-site controller persistence decision | [ADR 0005](adr/0005-single-site-controller-persistence.md) |
| Durable technical run-admission decision | [ADR 0006](adr/0006-durable-technical-run-admission.md) |
| Durable attempt queue and lease decision | [ADR 0007](adr/0007-durable-attempt-queue-and-leases.md) |
| Durable terminal report intake decision | [ADR 0008](adr/0008-durable-terminal-report-intake.md) |
| Post-restore assignment gate decision | [ADR 0009](adr/0009-post-restore-assignment-gate.md) |
| Post-restore execution authority reconciliation decision | [ADR 0010](adr/0010-post-restore-execution-authority-reconciliation.md) |
| Post-restore owned resource reconciliation decision | [ADR 0011](adr/0011-post-restore-owned-resource-reconciliation.md) |
| Idempotent heartbeat intake decision | [ADR 0012](adr/0012-idempotent-heartbeat-intake.md) |
| Durable executor assignment and heartbeat outbox decision | [ADR 0013](adr/0013-durable-executor-assignment-and-heartbeat-outbox.md) |
| Executor principal-to-lease binding decision | [ADR 0014](adr/0014-executor-principal-to-lease-binding.md) |
| Pending heartbeat delivery boundary | [ADR 0015](adr/0015-pending-heartbeat-delivery-boundary.md) |
| Bounded heartbeat scheduling cycle | [ADR 0016](adr/0016-bounded-heartbeat-scheduling-cycle.md) |
| Lease-bound heartbeat renewal policy | [ADR 0017](adr/0017-lease-bound-heartbeat-renewal-policy.md) |
| Bounded per-claim heartbeat worker | [ADR 0018](adr/0018-bounded-heartbeat-worker.md) |
| Durable executor startup and heartbeat supervision | [ADR 0019](adr/0019-durable-executor-startup-and-heartbeat-supervision.md) |
| Assigned engine execution boundary | [ADR 0020](adr/0020-assigned-engine-execution-boundary.md) |
| Unified startup assignment worker ownership | [ADR 0021](adr/0021-unified-startup-assignment-worker-ownership.md) |
| Retained running terminal reconstruction | [ADR 0022](adr/0022-retained-running-terminal-reconstruction.md) |
| Durable assignment claim acquisition | [ADR 0023](adr/0023-durable-assignment-claim-acquisition.md) |
| Authoritative assignment claim reconciliation | [ADR 0024](adr/0024-authoritative-assignment-claim-reconciliation.md) |
| Restore-lineage-bound assignment claims | [ADR 0025](adr/0025-restore-lineage-bound-assignment-claims.md) |
| Acknowledged claim retirement before compaction | [ADR 0026](adr/0026-acknowledged-claim-retirement-before-compaction.md) |
| Epoch-bound claim stream enrollment state | [ADR 0027](adr/0027-epoch-bound-claim-stream-enrollment-state.md) |
| Restore-safe executor claim sequence | [ADR 0028](adr/0028-restore-safe-executor-claim-sequence.md) |
| Sequenced claim stream enforcement | [ADR 0029](adr/0029-sequenced-claim-stream-enforcement.md) |
| Durable claim outcome acknowledgement | [ADR 0030](adr/0030-durable-claim-outcome-acknowledgement.md) |
| Digest-confirmed claim retirement boundary | [ADR 0031](adr/0031-digest-confirmed-claim-retirement-boundary.md) |
| Verified claim compaction assessment | [ADR 0032](adr/0032-verified-claim-compaction-assessment.md) |
| Retirement-aware acknowledgement delivery | [ADR 0033](adr/0033-retirement-aware-acknowledgement-delivery.md) |
| Unavailable claim outcome after controller restore | [ADR 0034](adr/0034-unavailable-claim-outcome-after-controller-restore.md) |
| Offline state inspection without mutation | [ADR 0035](adr/0035-offline-state-inspection.md) |
| Current implementation roadmap | [Roadmap](roadmap.md) |
| Setup, results, recurring operation and evaluation usability | [Product experience roadmap](product-experience-roadmap.md) |
| Distributed control-plane sequence | [Control-plane roadmap](control-plane-roadmap.md) |
| Commercial entitlement admission, expiry, renewal, and termination | [Entitlement contract](entitlement.md) |
| Bounded technical scope and outcome record for a pilot | [Pilot acceptance](pilot-acceptance.md) |
| Required evidence before `v1.0.0` | [v1.0 release contract](v1.0-release-contract.md) |
| Release construction and publication | [Release guide](release.md) |
| Evaluation, commercial contact, and support boundary | [Support policy](../SUPPORT.md) |

## Demonstrations

- [Technical demo contract](../demo/README.md)
- [Local exact-artifact rehearsal](../demo/local/README.md)
- [Yandex Cloud operator guide](../demo/yandex-cloud/README.md)
- [Yandex Cloud participant runbook](../demo/yandex-cloud/USER-RUNBOOK.md)

The demo material uses synthetic data and disposable targets. It must not be
presented as customer compatibility, production support, or a production RTO
measurement.

## Contributors

Start with [CONTRIBUTING.md](../CONTRIBUTING.md). User-visible behavior changes
also require an entry in [CHANGELOG.md](../CHANGELOG.md). Security reports
follow [SECURITY.md](../SECURITY.md).
