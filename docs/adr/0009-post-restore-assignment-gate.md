# ADR 0009: Post-Restore Assignment Gate

- Status: accepted; internal foundation implemented
- Date: 2026-08-27

## Context

An offline controller restore rewinds transactional metadata independently of
the immutable report store, executors, and recovery targets. A valid SQLite
snapshot therefore cannot by itself prove that referenced reports are still
available, that restored leases describe current execution, or that external
resources are safe to mutate.

The restore primitive already blocks startup while database replacement has an
uncertain outcome. That recovery marker protects the database file, but clearing
it previously left no durable controller state that prevented immediate
assignment from the restored queue.

Report availability is one necessary reconciliation condition, not proof that
all executor and target ownership is safe. The controller needs a gate that can
record these conditions independently and cannot be cleared by checking only
the easiest one.

## Decision

Controller schema v5 adds a durable post-restore assignment gate. Every
successful offline restore publishes a new gate in the restored database before
the recovery marker is removed. Recovering an interrupted restore with `commit`
publishes or reuses the exact same gate before startup is unblocked. Recovering
with `rollback` returns to the pre-restore database and does not add a gate to
that rollback state.

The gate identity is the exact tuple of controller database identity, local
generation, and restore identity. Generations increase within retained
controller history, while the restore identity prevents stale completion after
a snapshot rewind reuses an earlier generation number.

Each gate contains three required conditions:

1. `terminal_reports`: every terminal controller reference has an available,
   valid report with the same run, attempt, spec, status, and content digest;
2. `execution_state`: restored leases and attempts have been reconciled with
   executor state; and
3. `owned_resources`: external targets and resources have been reconciled with
   engine ownership evidence.

Each requirement has its own actor, reason, completion time, subject digest,
and evidence digest. The required order is `execution_state`, then
`owned_resources`, then `terminal_reports`. Ownership cannot be audited while
an executor may still create or mutate a target. Reports are audited last;
otherwise a late terminal transition could invalidate an earlier report
snapshot while the gate was still open. The current gate becomes complete only
with that final report audit. A completion must identify the exact
database, generation, and restore operation, so it cannot update another gate
even if a snapshot rewind reused a generation number. An exact retry of the same
requirement evidence is idempotent; different evidence or attribution
conflicts.

`ClaimNextAttempt`, including an exact claim retry, fails while the current gate
is incomplete. `StartAttempt` and lease renewal fail inside their transactions
under the same condition. Read operations, queue creation, lease release or
expiry, attempt reconciliation, and terminal report intake remain available so
an operator can diagnose and reduce unsafe state without issuing new mutation
authority.

A fresh controller database that has never been restored has no restore gate.
Ordinary engine execution and standalone CLI operation are unaffected.

## Terminal Report Reconciliation

`internal/application/reportreconcile` implements only the
`terminal_reports` condition. It refuses to start until `execution_state` and
`owned_resources` are complete.

The service:

1. reads a deterministic controller snapshot of at most 10,000 terminal report
   references;
2. loads each report through a typed immutable report-reader interface;
3. validates the current producer contract and recomputes the canonical report
   identity;
4. compares run, attempt, spec, terminal status, and report digest;
5. derives bounded content-addressed reconciliation evidence; and
6. asks schema v5 to complete the requirement against the exact database,
   generation, restore identity, and terminal-reference subject digest.

The completion transaction recalculates the terminal-reference subject before
commit. A terminal transition that races with the audit therefore causes a
conflict instead of publishing a stale completion.

Missing, unreadable, identity-mismatched, status-mismatched, or digest-mismatched
reports leave the requirement pending. Because the other two requirements are
prerequisites, successful terminal-report completion is the final transition
that closes the gate.

The audit records a point-in-time observation across separate durability
domains. The controller transaction rechecks its own reference set, but it
cannot prevent a report-retention process from deleting a report after that
report was read. A supported unattended restore procedure therefore also needs
a stable report-store snapshot or a retention pin spanning the audit and gate
commit. That coordination is not implemented in this slice.

## Execution State Reconciliation

`internal/application/executionreconcile` implements the typed protocol and
application-service boundary for `execution_state`. The controller store
produces a canonical subject containing every retained leased, running, or
reconciliation-required authority and rechecks that subject during completion.

The restored subject is not treated as complete: work may have been assigned
after the backup was created. A trusted external observer must therefore prove
complete controller-database coverage, report exact evidence for every restored
lease, and enumerate any additional post-snapshot authority. Missing coverage,
missing or mismatched leases, and `active` or `unknown` dispositions leave the
condition pending.

Observer evidence does not replace controller state transitions. A retained
attempt recorded as `leased` or `running` also blocks `execution_state`
completion, even when the observer reports it stopped or revoked. It must first
be released, expired, or made terminal. A `reconciliation_required` attempt may
remain in the subject because neither an exact claim retry nor normal queue
selection can return it; its mutation scope stays blocked until separately
reconciled. The store checks this invariant in the same transaction as the
subject digest, preventing a restored exact claim from reappearing after the
gate closes.

No production observer, executor registry, authenticated transport, or
target-enforced fencing is implemented. This slice defines and tests the
fail-closed boundary; it does not make unattended restore operationally
supported. The full decision is [ADR 0010](0010-post-restore-execution-authority-reconciliation.md).

## Owned Resource Reconciliation

`internal/application/resourcereconcile` implements the typed protocol and
application-service boundary for `owned_resources`. It runs only after
`execution_state` completes. The controller subject includes every restored
attempt that crossed `execution_started`; a complete external observer must
also enumerate post-snapshot ownership absent from the restored database.

Only exact `absent` or externally enforced `isolated` observations are safe.
Missing, mutable, conflicting, unknown, stale, duplicate, incomplete, or racing
state leaves the requirement pending. The store transaction rechecks the
subject before completion. The service observes but does not delete, quarantine,
or repair resources. No production target observer or enforcement adapter is
implemented. The full decision is
[ADR 0011](0011-post-restore-owned-resource-reconciliation.md).

## Failure Semantics

- Failure before the gate transaction commits leaves the restore recovery
  marker in place.
- Process loss after gate commit but before recovery-marker removal is resolved
  by detecting the exact gate in the already replaced database; the original
  source artifact is not required for that commit retry.
- Process loss before a requirement commit leaves it pending.
- Process loss after a requirement commit is resolved by an exact retry.
- `owned_resources` completion before `execution_state` fails with an
  incomplete-prerequisite error and does not call the resource observer.
- A changed terminal-reference set between report reads and completion fails
  with a subject conflict.
- A retained `leased` or `running` authority fails execution-state completion
  even when its external observation is safe.
- A malformed gate, incomplete requirement set, invalid digest, broken
  generation sequence, or inconsistent completion time fails store startup and
  verification.

Controller backup includes gate state because it is ordinary transactional
metadata. Restoring that backup still creates a new current gate: prior
completion cannot authorize work after a later restore.

## Security Boundary

The gate is controller-side admission state. It does not prove that a remote
executor stopped, revoke credentials, fence a target, authenticate a network
caller, or inspect PostgreSQL backup payloads. Subject and evidence digests are
content identities, not signatures or identities of the actors that produced
them.

The terminal report reader receives only run and attempt identities. Report
validation does not fetch backup data, WAL, restored data directories, or
arbitrary artifact blobs.

## Explicit Non-Goals

This decision does not implement:

- executor heartbeat production/transport, a production execution-state observer, or
  executor/target enforcement;
- production target observer adapters or ownership fencing;
- automatic cleanup, reassignment, or scheduler policy;
- remote executor identity, enrollment, mTLS, replay protection, or transport;
- artifact-blob availability or replication;
- controller HTTP, gRPC, CLI, TUI, web UI, RBAC, or commercial entitlement; or
- any engine recovery verdict or report-schema change.

## Consequences

### Positive

- A verified database restore cannot silently resume assignment against
  unreconciled external state.
- Report availability and execution-state evidence are checked against exact
  controller subjects without weakening the remaining external enforcement and
  resource obligations.
- Restore and requirement retries have explicit process-loss semantics.
- The engine remains the only component that produces recovery verdicts.

### Costs

- A restored controller remains unable to assign work until production
  execution and ownership observers, external enforcement, and all gate
  requirements run.
- Controller restore now intentionally changes the restored database by adding
  a new gate before startup resumes.
- Operators need report-store availability during reconciliation even when the
  controller snapshot itself is healthy.

## Promotion Criteria

Before a controller restore procedure is supported for unattended operation:

1. production execution and target observers must complete their ordered gate
   requirements from retained evidence;
2. executor/target fencing must reject pre-restore authority independently of
   controller state;
3. operator tooling must expose pending requirements and retained evidence
   without direct database access;
4. controller and report-store backup/restore ordering must be documented and
   rehearsed; and
5. report retention must provide a stable snapshot or pin across the final
   audit and gate commit; and
6. process-loss, missing-store, stale-executor, orphaned-target, rollback, and
   repeated-restore campaigns must pass on supported deployment platforms.
