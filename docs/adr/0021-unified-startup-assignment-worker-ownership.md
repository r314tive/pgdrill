# ADR 0021: Unified Startup Assignment Worker Ownership

- Status: accepted; retained `running` lifecycle superseded by ADR 0022
- Date: 2026-09-04

## Context

[ADR 0019](0019-durable-executor-startup-and-heartbeat-supervision.md)
established durable process ownership for heartbeat workers selected from a
complete startup reconciliation. [ADR 0020](0020-assigned-engine-execution-boundary.md)
established the ordering for one newly leased assignment from executor-journal
admission through controller `execution_started`, engine execution, and
terminal intake.

Those paths could not safely be assembled as written. Running the direct
assignment path beside the startup supervisor created two potential owners of
one journal and claim. Treating every supervised worker as a heartbeat loop was
also incorrect: a recovery execution is expected to finish, while a heartbeat
worker must remain active until cancellation. Finally, restarting an engine for
an assignment the controller already records as `running` could repeat external
mutation without a checkpoint or target-side fence.

[ADR 0022](0022-retained-running-terminal-reconstruction.md) replaces the
heartbeat-only `running` branch described below. Retained running work now uses
a completing no-renewal recovery worker that reconstructs an exact terminal
report when possible and otherwise permits controller expiry into
`reconciliation_required`. The `leased` mapping and common supervisor ownership
defined here are unchanged.

## Decision

`internal/application/executorwork` is the construction-only bridge between a
durable active startup disposition and its per-claim worker lifecycle. It maps
the independently observed controller authority as follows:

| Authority state | Worker | Exit policy |
| --- | --- | --- |
| `leased` | `executorrun.Service` over the retained canonical assignment | completing |
| `running` | terminal reconstruction or expiry quarantine (ADR 0022) | completing |
| any other state | reject construction | none |

The factory validates the durable assignment projection, startup observation,
controller deadline, event sequence, and separately supplied executor
principal before returning a worker. It starts no goroutine and performs no
external mutation. `executorsupervisor.Supervisor` still constructs the complete
fixed worker set first and atomically changes the startup session from `ready`
to `supervising` before any worker `Run` method is called.

The supervisor now requires every factory result to declare one of two typed
exit policies:

- a `continuous` worker must run until supervisor cancellation; any earlier
  return, including nil or a spontaneous context error, is a failure;
- a `completing` worker may return nil after it has durably completed its
  assignment; a non-nil return is a failure.

One successful completing worker does not cancel continuous peers or other
completing workers. Parent cancellation and the first worker failure cancel all
remaining workers. Shutdown remains bounded, claim-scoped failures remain
typed and deterministically ordered, and a shutdown timeout leaves the durable
session in `supervising` for outer process termination.

## Terminal Completion Contract

`executorrun.Result.TerminalCommitted` is true only after terminal intake
returns and the response is validated against the exact engine-produced report,
attempt, status, mutation scope, and digest. The completing wrapper treats that
state as successful *worker lifecycle completion*, even when the engine returned
an error represented by a valid `failed` or `aborted` report. This never changes
the recovery verdict: the engine report and controller terminal record retain
the actual result. A `passed` report accompanied by an engine error is rejected
before terminal publication and cannot satisfy the completing-worker contract.

An executor heartbeat shutdown timeout is never suppressed by a terminal
commit. It means a goroutine may still act in the process, so the supervisor
must retain ownership and the process must terminate before the journal is
reopened.

## Restart Semantics

A retained `leased` assignment may enter `executorrun` because the controller
observation proves that `execution_started` has not committed. `executorrun`
still performs an exact current controller `Start` transition before invoking
the prepared engine. A historical startup observation alone never authorizes
target mutation.

A retained `running` assignment is not sent to the engine. Under ADR 0022 it
receives a completing recovery worker. An already persisted exact report may be
published through terminal intake; otherwise the worker sends no heartbeat and
lets the controller move the expired unknown outcome to
`reconciliation_required`. Automatic resume, restart from a checkpoint,
cleanup, release, or requeue is not inferred by this factory.

The startup session continues to freeze the complete retained assignment set
while `ready` or `supervising`. This implementation therefore owns one fixed
startup batch. It does not admit or discover assignments that arrive after the
reconciliation snapshot.

## Failure Semantics

- Invalid assignment projection, mismatched startup observation, principal
  mismatch, unsupported authority state, worker construction failure, nil
  worker, or invalid exit policy fails before durable session activation.
- Failure before controller `Start` performs no engine mutation.
- A valid terminal commit ends a completing worker even when the report records
  a failed or aborted drill.
- A `passed` report returned with an engine error is contradictory and is not
  committed.
- Missing or unvalidated terminal state remains a worker failure and cancels
  peers.
- A continuous worker return is always unexpected before cancellation.
- Peer context cancellation during coordinated shutdown is not reported as a
  second failure; independent non-cancellation failures remain visible.
- A shutdown timeout is joined with known worker failures and does not release
  the durable startup session.
- A release failure remains visible and is joined with the supervisor result.

## Security Boundary

This composition validates local identity and ordering; it does not authenticate
a remote controller or executor. Controller and executor stores remain separate
transactions. The controller `Start` and heartbeat intake revalidate current
lease proof, but the recovery target still does not enforce the fencing token
before every mutation. A privileged executor host remains inside the trust
boundary.

The assignment and observations are secret-free. Provider credentials,
database credentials, private keys, backup payloads, WAL, restored rows, and raw
SQL output remain executor-local under the existing engine and evidence rules.

## Explicit Non-Goals

This decision does not implement:

- a controller or executor daemon, service manager, or supported process
  profile;
- remote assignment polling, dynamic admission during supervision, enrollment,
  mTLS, authorization, or revocation;
- automatic engine checkpoint resume, target-outcome resolution, attempt
  release, requeue, or cleanup for retained `running` work;
- production configuration or secret resolution;
- target-enforced fencing, isolation, provisioning, cleanup reconciliation, or
  protection from a privileged executor host;
- timing-policy distribution, clock qualification, or a production retry
  classifier;
- artifact transport, notifications, commercial entitlement, or an operator
  interface; or
- a recovery claim, policy verdict, SLA, HA, or multi-controller guarantee.

## Consequences

### Positive

- One durable startup session now owns both newly leased execution and retained
  running recovery lifecycles.
- Already running work cannot be silently re-executed after process loss.
- Normal terminal completion no longer cancels unrelated workers.
- Engine failure remains represented by the terminal report instead of being
  confused with process-supervision failure.
- Process-loss integration tests cover both `leased` execution and `running`
  no-rerun behavior across controller and executor durability domains.

### Costs

- The fixed startup batch cannot accept new work until its session is released
  and another complete authority pass is performed.
- Retained `running` work cannot make forward engine progress after process
  loss; absent an exact terminal report, it becomes reconciliation-required
  after expiry.
- One uncooperative worker still requires whole-process termination.
- This closes an internal ownership conflict but does not make the executor a
  deployable or unattended service.

## Promotion Criteria

Before this path is enabled in a supported executor process:

1. define and test any target-specific checkpoint resume, process reattachment,
   cleanup, release, and requeue policy for retained `running` assignments;
2. add a bounded dynamic assignment loop without weakening complete startup
   ownership or exact admission;
3. authenticate controller and executor identities independently of request
   content and preserve response-loss behavior over the real transport;
4. implement and adversarially test target-side fencing before every external
   mutation;
5. qualify clocks and distribute versioned heartbeat timing and retry policy;
6. run the assembled lifecycle under a real process supervisor and prove clean
   shutdown, forced termination, restart, journal locking, and upgrade; and
7. retain failure-injection evidence for partitions, stale authority, terminal
   delivery, target ambiguity, and uncooperative shutdown.
