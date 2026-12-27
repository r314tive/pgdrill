# Commercial Entitlement Safety Contract

Status as of 2026-08-25: accepted behavior and threat boundary; no entitlement
wire format or runtime enforcement is implemented. Implementation remains gated
by reviewed commercial terms and at least one paid pilot.

The repository license defines permitted use of the source. A commercial
entitlement is a separate machine-verifiable record of a customer's written
right to use a supported distribution and licensed capabilities. It is not a
substitute for the commercial agreement and cannot make software installed for
a privileged administrator impossible to copy or patch.

## Decision

Commercial entitlement verification will be:

- vendor-signed and locally verifiable without Internet access;
- checked before admission of a new licensed mutating attempt or scheduler job;
- independent from provider, PostgreSQL, report, history, and cleanup logic;
- unable to interrupt an accepted attempt or block inspection, evidence export,
  attempt recovery, or owned cleanup;
- explicit in diagnostics and audit records;
- free of recovery credentials, customer payloads, raw evidence, and host
  inventory; and
- optional to renew online, never dependent on an online vendor service for
  ordinary execution.

There will be no remote kill switch, hidden telemetry path, or requirement to
send backup metadata to obtain a runtime decision.

## Commercial Unit

The initial allowance is a count or explicit set of **recovery domains**. A
recovery domain is one logical PostgreSQL source, its repository/provider
boundary, one recovery-policy identity, and its permitted target pool. It is not
a seat, run count, backup byte count, host count, or database count.

The customer assigns each domain an opaque stable ID. The entitlement may list
opaque IDs or a maximum active-domain allowance. It does not include hostnames,
cluster names, repository URLs, credentials, database names, or customer data.

Changing a label or rotating credentials does not create a new domain. Moving
to another source, repository/provider boundary, policy identity, or permitted
target pool does. Final legal wording and operational migration rules must be
tested in pilots before this metric is sold as fixed.

## Signed Claims

The first versioned entitlement document is expected to carry only:

- schema and product identifier;
- opaque license and customer/organization identifiers;
- edition or explicitly enabled feature identifiers;
- issue, not-before, expiry, and grace timestamps;
- recovery-domain allowance or opaque domain IDs;
- optional opaque installation/fleet binding;
- supported entitlement-schema range;
- signing key identifier and signature envelope; and
- non-secret contract/reference identifier for support correlation.

The canonical serialization, signature algorithm, and key-rotation envelope are
implementation decisions that require test vectors and independent review. The
runtime contains verification public keys only. Vendor signing keys are held
outside the build and runtime environments with documented issuance, rotation,
backup, access, and incident procedures.

## Admission Boundary

Entitlement state is evaluated before the first side effect of a new licensed
attempt. The accepted decision is recorded with the attempt identity so a later
expiry or service outage cannot change that attempt's lifecycle.

| State | New licensed attempt | Already accepted attempt | Inspect/export | Attempt recovery and owned cleanup |
| --- | --- | --- | --- | --- |
| Valid | Allowed within scope and allowance | Continue | Allowed | Allowed |
| Grace | Allowed with explicit warning and audit event | Continue | Allowed | Allowed |
| Expired | Rejected before mutation | Continue | Allowed | Allowed |
| Missing or invalid where required | Rejected before mutation | Continue from durable admission record | Allowed | Allowed |
| Unknown schema or signing key | Rejected before mutation | Continue from durable admission record | Allowed | Allowed |
| Allowance exceeded or domain out of scope | Rejected before mutation | Continue | Allowed | Allowed |
| Suspicious clock rollback | Rejected before mutation pending operator resolution | Continue | Allowed | Allowed |
| Vendor service unavailable | No effect on offline verification | Continue | Allowed | Allowed |

An invalid entitlement must never be represented as a drill failure or failed
recovery claim. It is an admission failure with its own structured reason and
exit status because no recovery attempt occurred.

Any future entitlement applies only to separately licensed capabilities.
The [Apache-2.0 engine](../LICENSING.md) runs without activation,
a subscription or a connection to a licensing service, including when a
consultant runs a drill for a client.

## Clock And Offline Limits

Offline expiry depends on the customer's system clock. The product may persist a
signed or integrity-protected last-observed time to detect obvious rollback, but
local root can delete or patch that state. The design therefore treats clock
rollback detection as support-state integrity, not strong anti-tamper security.

On suspicious rollback:

- deny only admission of new licensed mutating work;
- show the observed and required time boundary without exposing unrelated
  configuration;
- preserve all read, export, recovery, and cleanup operations; and
- allow a documented administrator repair or replacement-entitlement procedure.

Offline revocation before expiry is not guaranteed. A future optional signed
revocation list or online refresh can shorten response time, but failure to
reach it cannot stop ordinary licensed operation before the locally signed term
expires. High-risk customers can use shorter entitlement terms if contractually
appropriate.

## Controller And Standalone Use

The standalone engine remains complete without a controller. If commercial
standalone admission is enabled, it reads a local entitlement and a local opaque
domain identity before mutation.

A controller may centralize entitlement decisions for scheduling and fleet
allowance, but each assignment records the entitlement decision identity and
the executor validates that the assignment is within the accepted term. The
controller cannot use entitlement to construct a passed report or override an
engine rejection.

Loss of the controller can stop assignment of new work. It cannot revoke the
engine's local ability to inspect durable state, reconcile an interrupted
attempt, export evidence, or clean up owned resources.

## Diagnostics And Audit

Read-only diagnostics report:

- entitlement schema and signing key ID;
- valid, grace, expired, not-yet-valid, invalid-signature, unknown-key,
  unknown-schema, clock-rollback, or allowance state;
- issue, expiry, and grace timestamps;
- enabled features and allowance counts;
- opaque license, installation, and decision IDs; and
- the structured reason for a rejected admission.

Diagnostics must not print the complete signed document by default, customer
legal name, contract terms, host inventory, source labels, credentials, or
recovery evidence. Controller audit records capture actor, domain ID, decision,
entitlement ID, time, and result without storing the signing payload repeatedly.

## Upgrade, Rotation, And Termination

- Readers accept only explicitly supported entitlement schema versions.
- Key rotation supports an overlap window in which old and new verification
  keys are recognized; removal requires evidence that no supported active term
  depends on the old key.
- A replacement entitlement is published atomically and validated before it
  becomes active. The prior valid file remains the rollback copy.
- Product downgrade cannot silently reinterpret a newer entitlement. Unsupported
  schema fails admission while safe operations remain available.
- At contract end, the customer can export reports and audit records, complete
  or clean up accepted attempts, remove the entitlement, and uninstall the
  product using documented procedures.
- Expiry does not delete controller state, history, artifacts, or restored
  targets. Retention and deletion remain explicit operator actions.

## Required Tests Before Implementation Is Promoted

1. Valid, not-yet-valid, grace, expired, malformed, duplicate-field,
   unknown-schema, unknown-key, invalid-signature, wrong-product, and
   out-of-scope documents.
2. Boundary timestamps, time zones, clock rollback, leap-day, and long-offline
   operation.
3. Exact admission before any mutation and a distinct non-attempt exit status.
4. Expiry immediately before and after admission; accepted work must finish and
   clean up in both cases.
5. Process loss after admission, followed by restart and digest-confirmed
   attempt recovery without reauthorizing historical work.
6. Allowance concurrency so two schedulers cannot oversubscribe the same
   recovery-domain capacity.
7. Atomic renewal, corrupt replacement, rollback, key overlap, key removal, and
   unsupported downgrade.
8. Vendor DNS/network outage with valid local entitlement.
9. Redaction and support-bundle tests proving that the entitlement path carries
   no recovery credentials or customer payload.
10. Fuzzing and independent cryptographic/protocol review of canonical parsing
    and signature verification.

## Promotion Gates

| Gate | Exit evidence |
| --- | --- |
| Contract design | Counsel-approved commercial terms define entity, term, recovery-domain allowance, permitted use, support, expiry, audit, and remedies. |
| Protocol design | Versioned schema, canonical encoding, test vectors, key lifecycle, structured statuses, and threat model are reviewed. |
| Local preview | All safety tests above pass; no entitlement state blocks inspection, evidence, recovery, or cleanup. |
| Controller preview | Transactional allowance accounting, HA/failover behavior, audit, backup/restore, and executor validation are proven. |
| Supported release | A paid customer deployment validates renewal and termination procedures; independent security review has no unresolved critical finding. |

The first implementation begins only after the contract-design gate and one paid
pilot. Until then, signed release artifacts, support value, repository access,
and written license terms are the commercial controls.
