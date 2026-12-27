# ADR 0035: Offline State Inspection

- Status: implemented; operational reconciliation remains separate
- Date: 2026-09-08
- Related: [ADR 0034](0034-unavailable-claim-outcome-after-controller-restore.md)

## Decision

Expose existing state through `pgdrill state inspect`, with a typed application
service and separate controller/executor read-only entry points. Do not reuse
`Open`: it can initialize state, and executor reopen invalidates the previous
startup session. Inspection is not restore, startup reconciliation, or a source
of execution authority.

`internal/sqliteinspect` pins an existing private lock and database descriptor,
holds the process lock shared with a bounded caller context, rejects SQLite
sidecars and WAL-format headers before driver access, and detects path
replacement. Callers validate canonical private directories, reject pending
restore markers, open SQLite with `mode=ro` and `query_only`, and use a deferred
read transaction. They verify the whole supported schema/domain snapshot and
hash the pinned database before ending the transaction. No use of SQLite
immutable mode, journal recovery, file creation, chmod, or migration is allowed.
Normal owners remain exclusive. An arbitrary privileged writer bypassing these
locks is outside the concurrency boundary.

The controller backup inspector and offline inspector share the historical
schema verifier. Current-state verification delegates to the same checks.
Executor inspection reuses its historical transaction verifier. No on-disk
schema change is needed.

## Output Contract

The envelope is `pgdrill.state-inspection/v1`. It exposes identities, schema,
database digests, restore-gate requirements, attempt counters, retained startup
state, and bounded outstanding outcome acknowledgements. It omits assignment
payloads and operator free text. Whole-state counters and keyset pagination
make truncation explicit. Every page and every source is a separate snapshot;
no cross-domain agreement, chronology, signature, or target observation is
inferred. A successful inspection, including one with attention findings, exits
zero. It is not a readiness verdict.

## Verification and Follow-through

Tests cover every historical schema, unchanged bytes and modification times,
preserved ready startup sessions, owner-lock deadlines, missing files, restore
markers, SQLite sidecars/header formats, identity and domain corruption,
outstanding receipt kinds, pagination, corruption outside the requested page,
CLI error/output behavior, and complete-or-no-report composition.

The operator procedure is maintained in equivalent
[English](../public-en/operations/state-inspection.md) and
[Russian](../public/operations/state-inspection.md) documentation.
Mutation/repair commands, automatic disagreement resolution, authenticated
transport, production target observers, and process lifecycle remain outside
this decision. A usable recovery workflow must add those capabilities without
turning inspection output into an override token.
