# ADR 0027: Epoch-Bound Claim Stream Enrollment State

- Status: accepted and implemented as an internal persistence foundation
- Date: 2026-09-07

## Context

Assignment claims currently identify a holder, controller assignment epoch, and
random claim ID. These fields make retries exact, but they do not establish
which durable executor instance an operator approved or whether that approval
was later withdrawn.

This distinction matters after controller restore. Restored authorization state
must not silently reactivate an executor against a new controller lineage. It
also provides the durable stream identity used by claim sequencing and the
future acknowledgement and retirement state.

An identifier carried in a request is not proof of peer identity. Persisting and
enforcing an enrollment must therefore remain separate from transport
authentication.

## Decision

Controller schema v9 adds a durable claim-stream enrollment ledger. One
enrollment binds:

- a 128-bit lowercase hexadecimal stream ID;
- one configured executor ID; and
- one content-derived controller assignment epoch.

The intended stream ID is the executor journal identity. It is generated and
persisted locally by the executor rather than assigned by a network request.
The same stream ID cannot be rebound to another executor ID in any retained
epoch.

Enrollment and revocation are explicit operator actions. Each new action
creates one immutable, globally sequenced event whose ID is derived from the
controller database identity and complete event content. The materialized
enrollment row references those events. Exact enrollment and revocation retries
return the committed state without appending another event.

Revocation is irreversible within an assignment epoch. Controller schema v10
rejects a new sequenced position for that enrollment, but revocation does not
by itself terminate an already issued lease, stop a process, fence a target, or
clean a recovery environment.

Controller restore creates a new assignment epoch. Enrollments from the
restored snapshot remain historical evidence under their original epoch and do
not become current. A stream may be enrolled for the new epoch only after the
post-restore reconciliation gate is complete. Re-enrollment must preserve the
original stream-to-executor binding.

The store retains at most 10,000 epoch-specific enrollment rows. Reaching the
limit fails closed. There is no automatic deletion or age-based compaction.

## Persistence And Verification

The enrollment ledger is included in controller integrity verification,
verified backup inspection, offline restore, and backup-gated schema upgrade.
Verification checks:

- a complete contiguous event sequence and matching state row;
- canonical timestamps that are monotonic and do not precede their assignment
  epoch;
- content-derived event IDs;
- references only to the genesis epoch or a retained restore gate;
- exactly one enrollment event and at most one later revocation event per
  materialized row;
- no orphan or multiply referenced events;
- stable stream-to-executor binding across epochs; and
- the configured retention bound.

Process-loss tests cover both sides of enrollment and revocation commit.
Restore tests prove that old enrollment remains readable but cannot authorize a
new epoch.

## Security Boundary

Schema v9 records operator intent only. Controller schema v10 consumes active
enrollment when admitting a new sequenced claim, as specified by
[ADR 0029](0029-sequenced-claim-stream-enforcement.md). That store-level check
does not implement:

- mutual TLS, certificate or key issuance, workload identity, or peer
  authentication;
- proof that the caller-supplied actor or executor ID belongs to the remote
  peer;
- pool membership, capability policy, tenant scope, drain, or credential
  rotation;
- enrollment enforcement by heartbeat intake, execution start, terminal intake,
  or a target-side fence;
- claim-outcome receipt handling, retirement watermark, or compaction; or
- a controller API, daemon, or operator command.

Until a transport binds the request executor to an independently authenticated
principal, an active row and a matching sequence are not an authorization claim
for a deployed system.

## Compatibility

Upgrading controller schema v8 to v9 creates an empty enrollment ledger. It
does not infer approval from existing leases, claim resolutions, executor IDs,
or journal files. Existing claims retain their v8 behavior and remain readable.

No executor schema changes are part of this decision. No current configuration
or CLI command is changed.

## Protocol Extension

Executor schema v6 allocates a restore-safe sequence under the journal stream
identity, as specified by
[ADR 0028](0028-restore-safe-executor-claim-sequence.md). Controller schema v10
carries that position through acquisition and exact outcomes and rejects absent,
revoked, regressing, conflicting, or gapped streams before queue lookup, as
specified by [ADR 0029](0029-sequenced-claim-stream-enforcement.md).

Principal-to-holder binding and durable claim-outcome acknowledgement are
implemented as separate application and persistence boundaries under
[ADR 0014](0014-executor-principal-to-lease-binding.md) and
[ADR 0030](0030-durable-claim-outcome-acknowledgement.md). Neither boundary
authenticates a transport. The retirement watermark is implemented separately
under [ADR 0031](0031-digest-confirmed-claim-retirement-boundary.md), while
compaction remains governed by
[ADR 0026](0026-acknowledged-claim-retirement-before-compaction.md).
