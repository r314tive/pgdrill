# Deployment Classification And Regulatory Intake

Status as of 2026-09-07: required decision record for a commercial evaluation,
pilot, support engagement, or future hosted deployment. It is a scoping tool,
not legal advice, a system classification, a certificate, or evidence that a
customer satisfies a regulatory requirement.

Complete this intake before pgdrill receives production-adjacent access or is
described as suitable for a regulated environment. The result determines the
permitted deployment profile, data flow, access model, review gates, and claims.
Unknown material facts block the affected claim; they are not assumptions in
pgdrill's favor.

The deployment profiles referenced here are defined in
[Security architecture](security-architecture.md). The current implemented
product profile is standalone self-managed execution (`S0`). `S1` and `H1` are
future designs and must not be offered as implemented services.

## Required Inputs

Record evidence for each field. Do not put customer names, credentials, network
addresses, backup contents, or unredacted production evidence in the source
repository.

| Area | Required facts | Acceptable evidence |
| --- | --- | --- |
| Engagement | Evaluation, paid pilot, subscription, support, or development; named technical and commercial owners; term and end state | Signed scope, order, or approved pilot record |
| Product identity | Exact pgdrill version, commit, artifact digest, deployment profile, and enabled capabilities | Verified release manifest and configuration review |
| Delivery model | Locally installed software, customer-hosted service, or supplier-hosted remote service; network path and operating party | Approved architecture and contract scope |
| System ownership | Information-system owner/operator, infrastructure owner, backup owner, and restore-target owner | Customer-approved architecture or responsibility record |
| System category | Ordinary commercial system, personal-data system, state or municipal system, CII object, financial-sector system, or another named category | Customer's written classification or a written statement that classification remains pending |
| Information | Categories present in backup, WAL, restored database, reports, logs, labels, account data, and support material | Customer data inventory and evidence-retention decision |
| Data flow | Every source, destination, protocol, trust boundary, storage location, and country involved | Reviewed data-flow diagram and field inventory |
| Access | Local identities, privileged operations, vendor or partner remote access, approval, recording, revocation, and emergency path | Access matrix and time-bounded access procedure |
| Recovery claim | Selected backup/repository, target, recovery point, probes, RTO/RPO policy, capacity, cleanup, and retention | Approved [pilot acceptance](pilot-acceptance.md) record |
| Procurement | Required registries, certificates, approved products, cryptography, localization, vulnerability process, support location, and contract clauses | Tender, security questionnaire, or customer requirement |
| Operations | Scheduling owner, secret store, target isolation, monitoring, incident response, upgrades, rollback, evidence export, and deletion | Operating model and runbooks |

Verbal statements and generic requests such as "must comply with information
security law" are not enough to select a regulated profile. Request the named
system category, information category, protection class or level where
applicable, pgdrill's intended role, and the written control or procurement
requirement.

## Classification Overlays

One engagement can require several overlays. An overlay identifies additional
review; it does not imply that pgdrill meets the corresponding requirements.

| Overlay | Trigger | Immediate product posture |
| --- | --- | --- |
| Baseline self-managed | `S0`, no vendor runtime access, no recovery or support data enters supplier-controlled systems, and no written regulated-product requirement | Use the published security and operational baseline. Customer remains responsible for host, network, identity, repository, and target controls. |
| Personal data | Backup, restored data, evidence, account records, support material, or hosted metadata can contain personal data | Identify operator and processor roles, lawful purpose, minimization, access, retention, deletion, location, incident duties, and contract terms before transfer or hosting. |
| State-system | The deployment is part of a state or municipal information system or another system covered by a written state-sector requirement | Stop ordinary-product claims. Distinguish locally installed software from a remotely accessed electronic service, then obtain current legal/security review, system class, contractor requirements, procurement conditions, and an approved isolated test boundary. |
| CII | The customer identifies the system as a CII object or significant CII object | Require written categorization and controls plus qualified assessment. Do not represent the ordinary release as CII-compliant. |
| Sector-specific | A regulator, industry standard, or customer control applies, including financial-sector requirements | Obtain the exact current source and map only the controls assigned to pgdrill's role. |
| Hosted metadata | A future vendor service would receive account, network, fleet, schedule, attempt, report, or support metadata | Treat metadata as potentially confidential and personal. Complete privacy roles, tenant isolation, residency, retention, deletion, incident, export, and termination design before launch. |
| Contractor access | Supplier personnel or systems can access the customer's system, information, or recovery environment | Use a written access scope, customer approval, least privilege, isolation, logging, revocation, and explicit rules for copying evidence. Default to no standing vendor access. |
| Product qualification | Procurement requires registry inclusion, certification, approved cryptography, secure-development certification, or a named support regime | Record an explicit gap until the exact requirement is independently assessed and satisfied. A signed binary, SBOM, or test report is not a substitute. |

## Decision Procedure

1. **Fix the product boundary.** Select `S0`, `S1`, or `H1` from the security
   architecture. Reject `S1` or `H1` while those profiles remain unimplemented.
2. **Identify the recovery system.** Record the PostgreSQL source, existing
   backup provider and repository, permitted target pool, policy, and cleanup
   owner as one recovery domain.
3. **Classify information before transport.** Include labels, hostnames, object
   names, SQL output, error text, and support bundles; encryption does not make
   an otherwise unnecessary transfer acceptable.
4. **Apply every triggered overlay.** A personal-data state system can require
   both personal-data and state-system review. Do not select only the least
   restrictive label.
5. **Map written requirements to responsibilities.** Separate product behavior,
   customer configuration, customer organizational process, infrastructure
   control, contract term, and independent assessment.
6. **Record unsupported requirements.** Decide whether to change the deployment,
   fund a bounded gap assessment, defer the opportunity, or decline it. Never
   convert an unsupported requirement into a roadmap promise during a sales
   call.
7. **Approve the exact claim.** Technical, security, data, and commercial owners
   sign the intake result before mutating access or a pilot drill.
8. **Reclassify on change.** Repeat the intake when data flow, remote access,
   product profile, customer classification, hosting country, artifact scope,
   or written requirements change.

## Product Evidence Versus Customer Compliance

pgdrill can produce evidence for one bounded PostgreSQL recovery attempt. The
customer or its assessor decides how that evidence contributes to a wider
control, business-service exercise, or compliance record.

| Requirement area | Relevant pgdrill evidence | Limit |
| --- | --- | --- |
| Artifact authenticity and change control | Release checksums, signatures where published, SBOM, provenance, exact build identity, reproducible archive checks, and pre-production drill results | The customer still owns artifact approval, trusted-key management, installation, and production change authorization. |
| Recovery testing | Selected backup identity, recovery target, ordered events, measured duration, PostgreSQL startup and recovery proof, probes, policy verdicts, and final target state | One database drill does not prove recovery of every backup, dependent application, significant function, or incident procedure. |
| RTO/RPO evidence | Measured drill duration and the report's bounded recovery-point observations evaluated against explicit policy | A synthetic or differently sized target does not establish disaster RTO/RPO. The customer defines the applicable objective and environment equivalence. |
| Contractor isolation | Customer-side execution, explicit target ownership, no required vendor service, bounded support export, and owned cleanup | Host isolation, access approval, channel protection, recording, and revocation remain deployment controls. |
| Personal-data recovery | Evidence that a selected database copy was restored and validated in an approved target | This does not determine legal roles, cover every personal-data system component, or establish all Article 19 measures. |

For a deployment covered by FSTEC Order No. 117, the current consolidated text
contains three directly relevant anchors:

- point 39 requires authenticity and integrity checks for software updates,
  testing before production use, authorization, and approved secure settings;
- point 55 requires recovery copies and periodic recovery exercises, including
  checks at least once every two years for significant functions; and
- point 58 sets controls for contractor interaction, prohibits unapproved
  copying, and requires contractor development or testing to use isolated
  non-production environments.

pgdrill artifacts and drill reports can support evidence used in those
processes. They do not by themselves satisfy the points, classify the system,
recover the complete significant function, or make pgdrill a certified
information-security product. Use the official publications for
[Order No. 117](https://publication.pravo.gov.ru/document/0001202506170011) and
[Order No. 137](https://publication.pravo.gov.ru/document/0001202608110006),
compare them with the
[current consolidated text](https://117fstec.credos.ru/prikaz-fstek-117), and
have qualified reviewers confirm the specific opportunity.

### State-System Remote-Service Boundary

[Federal Law No. 568-FZ](https://publication.pravo.gov.ru/document/0001202512290056)
and [Government Resolution No. 1024 of 2026-08-18](https://publication.pravo.gov.ru/document/0001202608200048)
have been in force since 2026-09-01. They create a distinct framework for
remotely accessed technical means, software, and databases used to create or
operate the state information systems within their scope. For covered
procurement, protected interaction and contractual allocation of security,
incident, recovery-time, data-handling, availability, and supplier obligations
must be assessed. A subscription label alone does not make locally installed
`S0` software such a service.

[FSB Order No. 321 of 2026-08-22](https://publication.pravo.gov.ru/document/0001202608310027)
takes effect on 2026-09-11 and establishes cryptographic-protection requirements
for the state-system scope named by that order, including relevant remote
software and databases under Article 13(5.1) of 149-FZ. Do not infer from it
that ordinary pgdrill deployments require cryptography or certification. Record
the exact delivery model and obtain a qualified applicability assessment before
offering `H1` or another remote service for a covered state system.

Article 19 of
[Federal Law No. 152-FZ](https://www.consultant.ru/document/cons_doc_LAW_61801/ca9e5658710519f09ab2fdb8196fcb3eb024a051/)
includes legal, organizational, and technical protection measures and recovery
of personal data modified or destroyed through unauthorized access. A database
recovery drill can be one technical input only after the actual operator,
processing, system, and control scope have been established.

## Required Decision Record

Use this structure in the opportunity or pilot record. Store it in the approved
commercial or customer system, not in this repository.

```text
assessment_id:
assessment_date:
review_before:

engagement_type:
customer_technical_owner:
supplier_technical_owner:

pgdrill_version:
pgdrill_commit:
artifact_sha256:
deployment_profile: S0 | S1 | H1
delivery_model: locally_installed | customer_hosted | supplier_hosted_remote
remote_electronic_service_assessment: not_applicable | pending | reference

recovery_domain_id:
system_owner:
system_operator:
system_category:
classification_evidence:

information_categories:
data_leaving_customer_boundary: none | describe
storage_and_processing_locations:
vendor_runtime_access: none | describe
evidence_retention_and_deletion:

triggered_overlays:
written_requirements:
unsupported_requirements:
required_external_reviews:

approved_recovery_claim:
target_isolation_and_cleanup_owner:
support_and_escalation_boundary:

decision: baseline_approved | approved_with_conditions | review_required | blocked
conditions_or_blockers:
technical_approval:
security_approval:
data_or_privacy_approval:
commercial_approval:
```

## Stop Conditions

Do not install, enable remote access, transfer evidence, or make a regulated
product claim when any of the following remains unresolved:

- the customer cannot identify the system owner/operator or target owner;
- the system category or written procurement requirement is unknown;
- a required registry, certificate, cryptographic control, or protection class
  is being assumed rather than evidenced;
- credentials, backup/WAL contents, restored rows, or raw SQL evidence would
  enter a vendor system;
- standing privileged supplier access is proposed without a written need and
  revocation procedure;
- the restore target is not demonstrably isolated from production identity,
  mounts, credentials, and writable routes;
- support or entitlement expiry could interrupt an active drill, evidence
  inspection, attempt recovery, or owned cleanup; or
- the proposed claim exceeds the exact version, topology, target, and evidence
  actually tested.
