# Run Event Format

`pgdrill.run-event/v1` is the append-only lifecycle contract emitted by
the engine when an `EventSink` is configured. It complements the terminal
`pgdrill.report/v6` report.

The standalone CLI does not persist an event journal by default. Passing
`-history-dir` to `pgdrill run` or `pgdrill target verify` enables the local
append-only history store. A later networked control plane must consume the
same lifecycle without parsing logs or wrapping CLI output.

For local persistence, `internal/application/executionintake` validates each
current producer event before durable acceptance. The history store still owns
immutable ordering and exact-retry idempotency; the intake service neither
creates lifecycle events nor interprets them as recovery verdicts.

## Identity And Ordering

- `run_id` identifies one logical drill.
- `attempt_id` identifies one execution attempt of that run.
- Both identities follow the shared 512-byte canonical identity rule: valid
  UTF-8, no surrounding whitespace, and no control characters.
- `spec_digest` binds the attempt to the immutable drill input used by the
  terminal report.
- `sequence` starts at 1 and increases only after the configured sink accepts
  an event durably.
- Ordering is defined only within one attempt.
- `occurred_at` is UTC and records when the engine constructed the event, not
  when a downstream consumer processed it.

An event sink returns an error whenever durable acceptance was not confirmed.
Because publication may have happened before a final directory sync or remote
acknowledgement failed, the emitter materializes one immutable event and
retries that exact payload, including `occurred_at`, with the same sequence.
After the pending event is reconciled, a different intent uses the following
sequence. Sink-side immutable idempotency remains required before a networked
event store can be considered production-ready.

## Event Types

| Type | Required fields | Meaning |
| --- | --- | --- |
| `run_started` | run identity, sequence, time | The attempt entered the engine lifecycle. |
| `stage_started` | identity, sequence, time, `stage` | The stage was recorded before its operation was invoked. |
| `stage_completed` | identity, sequence, time, `stage`, `outcome` | The operation finished with `succeeded`, `failed`, or `aborted`. |
| `run_finished` | identity, sequence, time, terminal `status` | The engine reached `passed`, `failed`, or `aborted`. |

The finite stage vocabulary is shared with structured report failures. The
engine emits only stages that apply to the selected native or managed-target
path.

## Failure Semantics

A configured event sink is part of execution correctness:

- failure to record `stage_started` prevents that stage's normal side effects
- cleanup still executes when its start event cannot be recorded
- a cleanup completion event is suppressed when its start event was rejected,
  preventing an orphaned stage transition in the accepted stream
- an uncertain `run_started` remains pending; finalization first reconciles
  that exact event and only then emits `run_finished` at the next sequence, so
  an accepted stream cannot begin with a terminal-only record
- an uncertain stage event is reconciled byte-for-byte before any later
  terminal intent is emitted at the next sequence; a failed `stage_started`
  call still prevents the normal stage operation
- once `run_finished` is materialized, its status and payload are immutable;
  unresolved acceptance returns a finalization error but never rewrites the
  result or persisted report to a conflicting status
- every `EventSink` call receives a fresh attributes clone, so callback
  mutation cannot change the materialized pending event or an exact retry;
  report sinks receive the same ownership isolation for the terminal result
- terminal retries use only that exact immutable payload; because `EventSink`
  cannot distinguish rejection from publication without a durability
  acknowledgement, the sink may contain the event or the stream may remain
  explicitly incomplete
- execution v3 commits the verdict before delivery and includes the report
  digest in `run_finished` attributes. An uncertain report write leaves
  the terminal event pending for explicit reconciliation
- cancellation after an accepted `stage_started` is checked before the normal
  stage operation, while cleanup retains its bounded always-run semantics
- immediately before committing `passed`, finalization checks the operation
  context again; cancellation or deadline expiry commits `aborted` with a
  `policy_evaluation` failure and persists the report and terminal event through
  detached bounded contexts
- cancellation during cleanup also remains `aborted` when cleanup itself
  succeeds, including cancellation triggered after its completion event is
  accepted

The report sink and event sink are not a distributed transaction. The local
store therefore exposes event-only and imported report-only attempts instead
of fabricating missing records. Durable remote delivery remains behind the
future lease, idempotency, and reconciliation gate described in
[ADR 0001](adr/0001-engine-v0.2-and-control-plane-boundary.md). The local
layout and crash boundaries are defined in
[history-format.md](history-format.md).

## Compatibility

Consumers must reject unknown schema versions and unknown enum values. Current
emitters populate `spec_digest` on every event; validators retain compatibility
with early `v1alpha1` events where this additive field was absent. Those
events remain readable as the documented pre-GA generation. Additive optional
fields may be introduced within `v1`; incompatible identity,
ordering, or state-transition changes require a new schema version.

Messages and attributes are diagnostic context, not machine-parsed protocol.
They must contain only redacted values and must not contain resolved secrets.
Messages and individual attribute values are bounded to 4 KiB, attribute keys
to 128 bytes, and one event to at most 32 attributes. All diagnostic strings
must be valid UTF-8.
