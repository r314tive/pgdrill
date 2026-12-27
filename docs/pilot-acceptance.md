# Technical Pilot Acceptance

This document defines the minimum technical record for a bounded pgdrill pilot.
It is a template for an attachment to a separately reviewed evaluation or pilot
agreement; it is not a contract, price, SLA, or production-support promise.

A pilot tests one explicit recovery claim in one approved environment. It does
not authorize open-ended custom development, access to unrelated systems, or a
claim that every backup is recoverable.

## Required Decisions Before Access

Record all fields before installation or repository access:

| Field | Required content |
| --- | --- |
| Pilot owner | Customer and supplier technical owners plus escalation contacts |
| Deployment classification | Approved deployment profile, triggered regulatory/data overlays, unresolved requirements, and decision record from [deployment classification](deployment-classification.md) |
| Recovery domain | Opaque ID, logical source, provider/repository boundary, policy, and permitted target pool |
| Exact versions | pgdrill artifact digest, PostgreSQL, provider, operating system/architecture, object store, and target platform |
| Backup selection | Exact backup or deterministic selection rule |
| Recovery target | Latest, timestamp, LSN, XID, restore point, timeline, and inclusive behavior where supported |
| Target boundary | Disposable host/container/namespace, capacity, network, mounts, credentials, and cleanup ownership |
| Required probes | Readiness, recovery proof, `pg_amcheck`, schema dump, row sampling, and approved custom SQL as applicable |
| Policy | Maximum backup age, RTO, RPO, required recovery-target proof, and cleanup expectation |
| Evidence | Report/history/artifact locations, classification, retention, export, redaction, access, and deletion |
| Stop conditions | Capacity floor, time budget, missing WAL, incompatible version, isolation failure, unexpected production access, and cleanup uncertainty |
| End state | Supported cleanup behavior for the selected workflow; process shutdown, retained data if any, retention deadline and named deletion owner |
| Support boundary | Named hours, channels, response expectations, and excluded work |

Credentials, connection strings, backup contents, customer names, and raw
production evidence do not belong in a repository issue or committed pilot file.

For standalone `pgdrill run`, successful cleanup stops the owned PostgreSQL
process before applying `target.remove_work_dir`. With `true`, it also removes
the owned work directory and proves absence. With `false`, it keeps the files
for inspection; it does not keep PostgreSQL running or transfer a running
database to the customer. Do not agree to a running-target handover under
this workflow. Retained directories require a separate custody and removal
decision, and the next drill needs a fresh or empty work directory.

The local target's isolation overrides are applied at process startup, not
saved as a reusable service configuration. Retained files may still contain
source settings. Restarting them manually is outside the accepted drill and
requires a separate configuration and isolation review. Other target workflows
must state their own supported end state; see [restore targets](restore-targets.md).

## Recovery Claim

Use one sentence that can be evaluated from the terminal report and retained
evidence:

> Using pgdrill artifact `<version/digest>`, restore backup `<selection>` from
> `<provider/repository boundary>` into `<isolated target>` up to `<recovery
> target>`, start PostgreSQL `<version>`, pass `<probe profile>` and `<policy>`,
> and reach the agreed cleanup or retained-target state within `<time/capacity
> boundary>`.

Do not use “backup system is reliable”, “zero data loss”, “production-ready”, or
“meets disaster RTO” as the pilot claim. Those are broader conclusions than one
drill can prove.

## Access And Safety Gate

Before the first mutating command, both technical owners review:

- artifact checksum/signature and exact source commit;
- deployment-classification decision, data flow, and any conditions on access;
- read-only `doctor`, provider catalog, and target discovery output;
- target ownership and cleanup markers;
- execution identity, sudo/container boundary, filesystem mounts, and egress;
- repository permissions and secret references;
- capacity estimate and measured free space;
- backup/WAL retention window and stop conditions;
- custom SQL and any provider `restore_command` as trusted code; and
- an explicit confirmation that the target has no production identity,
  credentials, or writable route.

Any mismatch returns the pilot to read-only diagnosis. It is not waived during a
live call merely to finish the demonstration.

## Execution Record

Keep the following records for each pilot run.

1. Artifact identity and verification result
2. Redacted preflight and discovered component versions
3. Immutable drill spec and digest
4. Selected backup identity and recovery target
5. Ordered lifecycle events and operation checkpoints
6. Terminal `pgdrill.report/v6`
7. Policy verdicts and bounded probe evidence
8. Target ownership and final cleanup or retention state
9. Wall-clock duration and peak capacity observations
10. Operator notes for deviations, manual actions, and environment limitations

Raw repositories, WAL, restored data directories, credentials, and unreviewed
logs are not pilot deliverables by default.

## Acceptance Outcomes

The pilot ends in exactly one recorded outcome:

### Accepted

The exact claim passed, all required evidence is present and internally
consistent, the agreed target end state is proven, and no unapproved manual
intervention changed the meaning of the test.

### Accepted With Limitation

The drill produced useful evidence but one pre-agreed non-blocking limitation
remains. Record the limitation, affected claim, owner, and decision whether it is
product work, customer configuration, or unsupported scope.

### Rejected

The claim failed, evidence is incomplete or contradictory, isolation/ownership
is uncertain, a stop condition was reached, or completion required an unapproved
change. A correct fail-closed rejection can still be a successful product
evaluation when it exposes a real recovery gap.

### Inconclusive

The environment or engagement ended before the claim could be evaluated. Do not
convert inconclusive work into either a passed recovery claim or a product defect
without evidence.

## Product And Commercial Review

After the technical outcome, record separately:

- what the customer used before pgdrill and its measured operator effort;
- which evidence or workflow the customer considered valuable;
- missing product capability versus one-off topology integration;
- security, procurement, deployment, and support objections;
- whether the recovery-domain metric was understandable and acceptable;
- paid amount, bounded supplier effort, and conversion/renewal decision where
  commercial disclosure permits; and
- whether any public claim may be derived, with customer data removed and
  written permission obtained.

The first pilot cannot validate market-wide pricing. Two paid outcomes are the
minimum gate before treating the pricing model as more than a hypothesis.

## Closeout Checklist

- [ ] Outcome and exact claim recorded.
- [ ] Terminal report and required evidence verified.
- [ ] Supported target end state proven; for local runs, PostgreSQL stopped and
      the owned directory either removed or retained under named custody and
      a deletion deadline.
- [ ] Temporary credentials and access revoked.
- [ ] Supplier copies of customer material deleted or retained only under the
      written evidence policy.
- [ ] Remaining owned resources and costs are zero or explicitly assigned.
- [ ] Findings are classified as product defect, compatibility gap,
      documentation issue, customer configuration, unsupported scope, or
      commercial hypothesis.
- [ ] No compatibility, compliance, RTO/RPO, or market claim is promoted beyond
      the evidence produced.
