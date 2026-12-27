# ADR 0004: Safe Offline Commercial Entitlement

- Status: accepted for design; implementation deferred
- Date: 2026-08-25

This design concerns optional, separately licensed capabilities only.
The [Apache-2.0 engine](../../LICENSING.md) has no entitlement check.

## Context

A self-managed commercial distribution needs a visible, renewable authorization
state, but pgdrill operates in recovery workflows where vendor availability or a
license failure must not strand resources, hide evidence, or interrupt cleanup.
The customer may also have local root, so technical enforcement cannot guarantee
that an installed binary is impossible to patch or copy.

The repository license, commercial agreement, supported release channel, and
recurring compatibility/support value remain the primary commercial controls.
Runtime entitlement is useful only if it makes authorized scope auditable
without creating a recovery hazard.

## Decision

Commercial entitlement will use a vendor-signed, offline-verifiable document.
It is checked at admission of new licensed mutating work, before the first side
effect. The accepted decision is bound to the attempt and cannot be revoked
mid-run by expiry, clock change, network loss, or vendor action.

Invalid, expired, unknown, or out-of-scope entitlement may reject a new licensed
attempt. It never blocks:

- version and entitlement diagnostics;
- report, event, history, artifact, and audit inspection or export;
- continuation/finalization of an already accepted attempt;
- digest-confirmed interrupted-attempt recovery; or
- observation and cleanup of attempt-owned resources.

Entitlement contains only commercial identity, term, feature, allowance, and
opaque installation/domain claims. It contains no credentials, host inventory,
backup/WAL metadata, database contents, or raw evidence. Online renewal or
revocation may be added as an optional workflow but is not a runtime dependency.

There is no remote kill switch or hidden product telemetry. Local root is outside
the anti-tamper threat model; bypass becomes an unsupported and potentially
unlicensed state rather than a claim of cryptographic impossibility.

The exact schema, canonical encoding, signature algorithm, and key lifecycle are
not frozen by this ADR. They require test vectors and independent protocol review
before implementation.

## Consequences

### Positive

- Air-gapped and restricted customer environments can verify authorization.
- Subscription expiry cannot become a restore, evidence, or cleanup incident.
- Supported use and allowance decisions become explicit in diagnostics and
  audit records.
- Vendor signing keys never enter product binaries or customer environments.

### Costs

- Offline revocation cannot be immediate without an optional refreshed signed
  list or shorter terms.
- System-clock and local-state rollback can only be detected best-effort against
  a privileged administrator.
- Admission, renewal, key rotation, downgrade, and termination require a new
  versioned protocol and operations runbooks.
- Technical checks cannot replace legal chain of title, contracts, or recurring
  customer value.

## Rejected Alternatives

### Mandatory online license check

Rejected because vendor DNS, network, account, or service failure would become a
single point of failure for an on-premises recovery tool.

### Mid-run revocation or kill switch

Rejected because it can strand restored data, suppress evidence, and prevent
owned cleanup.

### Obfuscation as the primary commercial control

Rejected because a privileged customer can inspect or patch a local binary and
because obfuscation does not establish contractual rights, ownership, or support
value.

### Entitlement embedded in reports or provider adapters

Rejected because it would mix commercial authorization with recovery truth and
could change a technical verdict after execution.

## Implementation Gate

No entitlement code is added until:

1. commercial and evaluation terms are reviewed;
2. at least one paid pilot validates the recovery-domain allowance;
3. the versioned protocol, key lifecycle, clock behavior, and exit statuses are
   reviewed; and
4. tests prove the complete safe-operation matrix in
   [the entitlement contract](../entitlement.md).
