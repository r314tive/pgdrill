# ADR 0022: Retained Running Terminal Reconstruction

- Status: accepted; internal no-renewal recovery implemented
- Date: 2026-09-04

## Context

[ADR 0021](0021-unified-startup-assignment-worker-ownership.md) prevented an
executor restart from sending an assignment already recorded as `running` back
through the engine. Its first implementation kept that assignment alive with a
heartbeat-only worker.

That behavior avoided duplicate restore mutation but could not make progress.
After the original engine process disappeared, a replacement process had no
checkpoint, child-process identity, or target-side ownership proof from which
to resume it. Renewing the lease nevertheless made the controller continue to
observe an active owner. An unattended deployment could therefore retain a
permanently `running` attempt even though no engine was executing.

There is one recoverable failure window: the engine may have produced and
durably stored its complete terminal report before the controller terminal
transition or its response reached the executor. The report can be reconstructed
without repeating target mutation if its complete identity and original claim
are proved.

## Decision

`internal/application/executorrecovery` owns retained `running` assignments
selected by startup reconciliation. It is a completing worker with the
following state machine:

| Current evidence | Action |
| --- | --- |
| Exact local terminal report and the original running lease is current | Submit the report through normal terminal intake |
| Exact controller terminal state and exact local report | Retry terminal intake to prove the terminal event belongs to the original claim |
| No local terminal report before the controller deadline | Return `awaiting_expiry`; do not renew the lease |
| No local terminal report at or after the controller deadline | Commit expiry; `running` becomes `reconciliation_required` |
| Another lease or a safely requeued attempt is observed | Return `authority_changed` without mutation |
| Missing, malformed, regressed, or contradictory state | Fail closed |

The worker invokes one bounded cycle immediately. Early expiry is a normal poll
outcome because only the controller clock decides whether its deadline has
arrived. Cycle failures require an explicit retry classifier and use bounded
equal-jitter backoff. The worker returns successfully only after terminal
reconstruction, reconciliation quarantine, or confirmed authority change.

The worker never invokes the recovery engine. It does not send heartbeats,
release an attempt, requeue an unknown outcome, inspect the target, or perform
cleanup. A `reconciliation_required` attempt retains its historical lease and
continues to block the mutation scope until independent target evidence permits
the existing reconciliation protocol to requeue it.

## Terminal Ownership

Terminal reconstruction uses the same report-first intake as normal execution:

1. load a fully validated immutable report by run and attempt;
2. recompute the deterministic report digest;
3. verify run, attempt, spec, status, and retained lease proof;
4. persist the exact report idempotently;
5. retry the controller terminal transition.

An exact terminal retry now verifies the latest terminal event's `claim_id` in
addition to the historical lease, status, and report digest. A later replacement
claim cannot satisfy the old executor's retry even if it produces identical
report content. This check is part of the controller ledger contract, not only
the restart worker.

If terminal intake returns an uncertain error, the worker rereads controller
state. It succeeds only after another exact terminal-intake retry proves the
original claim and report. If expiry won the race, the report remains retained
as evidence and the attempt stays `reconciliation_required`; stale terminal
publication is not attempted.

## Failure Semantics

- A controller attempt must preserve the retained run, attempt, spec, mutation
  scope, creation identity, monotonic event sequence, and monotonic update time.
- Repeated reads at one event sequence must return the same state, lease,
  terminal record, and update time; a later event sequence must not move update
  time backwards.
- Terminal, reconciliation, safe requeue, and replacement-claim observations
  must include at least the number of ledger events required by their legal
  transition path from the startup-observed `running` state. Reconciliation,
  requeue, and replacement authority cannot precede the retained lease deadline.
- A current lease with the retained `claim_id` must match lease ID, holder,
  generation, fencing token, issue time, and the startup-observed deadline
  floor.
- `running` followed by the same retained lease in `leased` state is a state
  regression and fails closed.
- Terminal controller state without the exact local report is an error, not a
  successful reconstruction.
- Malformed or unreadable local report state is an error, not absence.
- A concurrent expiry, terminal commit, reconciliation, or replacement claim is
  accepted only after rereading and validating its complete durable state.
- Retry exhaustion and non-retryable failures remain typed worker failures and
  cancel the fixed supervisor batch.
- Context cancellation stops polling and retries. A durable final outcome
  already returned by the cycle is not downgraded to cancellation.

## Security Boundary

The implementation prevents false liveness and duplicate engine invocation in
the current local trust domain. It does not prove that a remote process is dead,
authenticate a network peer, revoke operating-system credentials, or fence the
recovery target. Local history and controller state remain separate durability
domains, and a privileged executor-host actor remains trusted.

No backup payload, WAL, restored row, secret, private key, or raw SQL output is
added to controller state. The worker reads only the local validated report and
secret-free assignment identity.

## Explicit Non-Goals

This decision does not implement:

- engine checkpointing or process reattachment;
- automatic resume or restart of a restore;
- target inspection, target-side fencing, cleanup, release, or requeue;
- a production observer that proves an old process or target owner is gone;
- remote controller transport, enrollment, authentication, or authorization;
- dynamic assignment discovery, daemon lifecycle, or service-manager packaging;
- distributed clock qualification or production retry classification; or
- a recovery verdict, availability claim, SLA, or supported deployment profile.

## Consequences

### Positive

- An executor restart no longer extends a lease for work it cannot prove is
  progressing.
- The report-written/controller-response-lost window can terminate without
  repeating a restore.
- Unknown target outcomes become explicitly quarantined and remain fenced from
  blind retry.
- Terminal exact retry is bound to the claim that actually produced the terminal
  event.
- Process-loss tests now distinguish terminal reconstruction from unknown-outcome
  reconciliation.

### Costs

- A process restart normally converts a still-running restore into an unknown
  outcome after lease expiry unless future checkpoint or process-reattachment
  evidence is available.
- `reconciliation_required` still needs an independent observer and target
  policy before requeue.
- A fixed startup batch still cannot accept newly arriving assignments.
- The worker requires explicit polling and retry policy from its eventual
  process composition.

## Promotion Criteria

Before this path is enabled in a supported unattended executor:

1. implement authenticated production controller transport and executor
   identity establishment;
2. implement target-side fencing and a production reconciliation observer;
3. define whether supported targets permit cleanup, isolation, process
   reattachment, or checkpoint resume, and test each enabled action separately;
4. distribute versioned timing and retry policy and qualify required clocks;
5. add bounded dynamic assignment ownership without weakening startup recovery;
6. run the lifecycle under the packaged process supervisor and test forced
   termination, restart, upgrade, and uncooperative child processes; and
7. retain adversarial evidence for terminal response loss, expiry races,
   partitions, replacement claims, missing reports, and target ambiguity.
