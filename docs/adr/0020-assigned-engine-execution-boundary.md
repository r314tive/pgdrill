# ADR 0020: Assigned Engine Execution Boundary

- Status: accepted; internal composition integrated by ADR 0021 and ADR 0022
- Date: 2026-09-04

## Context

The controller can already admit an immutable planned run, create and lease an
attempt, issue a canonical secret-free assignment, renew its lease, and accept
an engine-produced terminal report. The native and managed CNPG application
services can already construct the existing recovery engines used by the
standalone CLI.

The missing internal boundary was the ordering between those components. A
composition that invokes the engine before durable executor admission or
before the controller records `execution_started` can lose ownership evidence
or mutate a target under stale authority. A composition that reconstructs a
different run from executor-local configuration can execute something other
than the admitted plan. A composition that trusts an unvalidated terminal
response can detach controller state from the report that the engine produced.

This decision covers one already supplied assignment. It does not define how a
process discovers assignments, authenticates a remote controller, or resumes
recovery work after process loss.

## Subsequent Decision

[ADR 0021](0021-unified-startup-assignment-worker-ownership.md) places this
one-assignment composition and retained running work under the durable
startup-session supervisor. [ADR 0022](0022-retained-running-terminal-reconstruction.md)
adds claim-bound terminal reconstruction and no-renewal expiry quarantine. The
conflicting ownership and false-liveness gaps are closed; assignment polling,
dynamic admission, authenticated transport, target fencing, target-observed
reconciliation, and resume of an already running engine remain open.

## Decision

The subsequent [executor-local file resolver](../executor-configuration.md)
implements exact revision bindings and raw configuration hash checks. External
secret stores and runtime credential rotation remain outside this decision.

`internal/application/executorrun` coordinates one exact assignment with the
existing native or managed CNPG engine. Its ordering is:

1. validate the canonical assignment snapshot and bind the independently
   supplied executor principal to the lease holder;
2. commit the exact snapshot to the private executor journal;
3. resolve full executor-local configuration against every immutable inventory
   reference in the assigned run;
4. construct the selected existing engine without invoking a recovery tool or
   mutating a target;
5. construct and start the assignment heartbeat worker;
6. commit `execution_started` through the controller boundary;
7. invoke the prepared engine;
8. validate the complete current-producer report against run, attempt, and spec
   identity;
9. submit that report through terminal intake; and
10. cancel the heartbeat worker and wait for bounded shutdown.

The journal commit precedes configuration and secret resolution. Process loss
after assignment receipt therefore cannot leave an executor that acted on work
it cannot identify after restart.

`execution_started` is the pre-mutation controller boundary. Native and CNPG
services now expose construction-only `Prepare` and `PrepareAssigned` methods;
their `Run` methods remain the first point that may invoke recovery tools or
mutate a target. The controller makes an exact `Start` retry idempotent while
the same lease remains current. A retry after the deadline or with different
lease proof fails closed.

## Resolved Configuration Binding

The assigned drill spec is secret-free. Provider credentials, database
credentials, private keys, command environments, and other local values remain
executor-local and are returned only through a caller-supplied
`ConfigResolver`.

The resolver must return the exact drill-set, source, target-pool, target,
policy, and probe-profile references used for resolution. Reference mismatch
fails before engine construction.

The local configuration is independently converted to a canonical drill spec.
For this comparison only, its locally derived component references are replaced
with the controller-assigned references. Every executable field that remains,
including mode, cluster, provider, backup selection, target type and placement,
recovery target, policy assertions, and probe descriptors, must then match the
assigned canonical bytes exactly. The engine receives the assigned spec, not a
new locally invented identity.

This permits secret-bearing provider configuration to remain local without
allowing the resolver to change execution intent.

## Report And Cancellation Semantics

Only a report accepted by the current producer validator may cross terminal
intake. Its run, attempt, and spec identities must match the assignment. A nil,
malformed, legacy-producer, or differently bound result is returned as an
engine-report error and is not published as terminal controller state.

Terminal publication uses a separate bounded context derived without caller
cancellation. This lets an engine that handled cancellation and produced a
valid `aborted` or `failed` report persist that result. The report still passes
the same strict producer and terminal-intake checks; cancellation cannot mint a
verdict. A report claiming `passed` together with a non-nil engine error is a
contradictory outcome and is not published.

The terminal response is also validated. It must identify the exact report
bytes and return the same terminal attempt, mutation scope, status, and digest.
A successful transport return without that agreement is an error.

An unexpected heartbeat-worker exit before the engine returns cancels the
engine context and remains a visible joined error. If the engine still returns
a valid terminal report, the service attempts bounded terminal publication. A
worker exit after the engine returns is ignored only when the exact terminal
commit is subsequently validated; the lease is no longer needed in that state.
If a heartbeat worker ignores cancellation past the configured shutdown bound,
the service returns a typed shutdown-timeout error. The owning process must
terminate before the journal is reopened; in-process reuse cannot prove that
the old worker stopped.

## Failure And Retry Semantics

- Invalid snapshots and principal mismatch perform no executor journal write,
  configuration resolution, heartbeat construction, controller transition, or
  engine call.
- Journal failure prevents configuration and secret resolution.
- Resolver failure or canonical intent drift occurs after durable assignment
  admission but before heartbeat start and `execution_started`; the engine is
  not invoked.
- Heartbeat construction failure occurs before `execution_started`; the engine
  is not invoked.
- Controller `Start` failure cancels and joins heartbeat shutdown; the engine is
  not invoked. An exact retry can recover a committed response-loss outcome
  only while the same lease is current.
- Engine failure and report validation are separate outcomes. A valid `failed`
  or `aborted` terminal report may be retained together with the engine error;
  a `passed` report may not.
- Terminal intake failure leaves the complete engine result with the caller and
  remains retryable under the terminal-intake contract.
- The service performs no hidden retry. Transport, retry classification,
  process restart, and reconciliation remain explicit outer responsibilities.

## Security Boundary

The service relies on the supplied journal, resolver, controller client,
heartbeat factory, and terminal client. Interfaces make their ordering and
identity checks testable; they do not authenticate those implementations.

The controller fencing token is checked by controller transitions and retained
in the executor journal. It is still not enforced by the restore target before
each external mutation. Therefore this composition does not prove protection
against a stale or compromised executor.

The resolver may read local secret stores but must not mutate the recovery
target. Secret values must not enter the assignment, controller store, planner
inventory, report identity fields, or logs.

## Explicit Non-Goals

This decision does not implement:

- assignment polling, queue scheduling, approvals, cancellation requests, or a
  deployable executor loop;
- transport authentication, enrollment, authorization, revocation, mTLS, or a
  public wire protocol;
- a production configuration or secret resolver;
- target-side fencing, isolation, provisioning, cleanup reconciliation, or
  protection from a privileged executor host;
- dynamic recovery-worker admission, engine checkpoint resume after process
  loss, or automatic attempt requeue;
- event or artifact-blob transport, notifications, or report-store
  replication;
- a controller or executor daemon, service-manager unit, API, CLI, TUI, or web
  interface; or
- an alternate recovery state machine or a controller-produced recovery
  verdict.

This package remains an internal integration foundation rather than a
deployable executor. ADR 0021 now provides one durable owner for startup
heartbeat and recovery workers, and ADR 0022 resolves report-written terminal
state or quarantines the unknown outcome after expiry. The composition still
operates on a fixed reconciled batch and does not inspect, resume, or reconcile
the retained `running` target state.

## Consequences

### Positive

- The exact assignment is durable before local secrets are resolved.
- Controller `execution_started` precedes every engine call.
- Native and managed execution use the existing engines and report validators.
- Local configuration drift cannot silently change assigned execution intent.
- Start response loss, cancellation, heartbeat failure, invalid reports, and
  terminal-response mismatch have explicit tested outcomes.
- Controller state references the exact engine-produced report identity.

### Costs

- Preparation failure leaves a durable local assignment that later startup and
  retention policy must classify.
- Configuration resolution occurs before heartbeat start, so a slow resolver
  may consume the lease and cause `Start` to fail closed.
- The composition now has one startup-session owner and fail-closed retained
  `running` quarantine, but a fixed startup batch and missing target
  reconciliation still prevent a supported long-running executor.
- Target-side fencing and authenticated transport remain mandatory promotion
  work.

## Promotion Criteria

Before this path is enabled in a supported executor process:

1. define target-specific checkpoint, resume, process reattachment, cleanup,
   requeue, cancellation, and process-termination semantics beyond ADR 0022;
2. authenticate controller and executor identities independently of request
   content and retain exact response-loss behavior over the real transport;
3. implement and adversarially test target-side fencing before every mutation;
4. bound configuration resolution and heartbeat timing against qualified clock
   skew and observed transport latency;
5. add production secret resolution without placing credentials in controller
   state, reports, logs, or support bundles; and
6. pass restart, partition, stale-authority, terminal-delivery, and
   uncooperative-shutdown campaigns under the real process supervisor.
