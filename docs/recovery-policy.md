# Recovery Policy

Recovery policy turns measured drill facts into explicit, machine-readable
assertions. It is part of the immutable drill spec, so changing a limit or a
required outcome changes the spec digest and creates different execution
intent.

## Configuration

All assertions are opt-in. A duration must use Go duration syntax and be at
least `1ms`.

```yaml
policy:
  maximum_rto: 2h
  maximum_rpo: 15m
  maximum_backup_age: 24h
  require_recovery_target: true
  require_cleanup: true
```

An omitted assertion produces an explicit `not_configured` verdict. It is not
reported as `passed`. A configured assertion with insufficient evidence
produces `unknown`, and both `unknown` and `failed` block a passed drill.

## Evaluation Contract

A configured RTO with completed recovery proof uses
`pgdrill.recovery-policy-evaluation/v2`. Other evaluations use
`pgdrill.recovery-policy-evaluation/v1`. Both versions contain one verdict
per assertion in this order

- `rto`
- `rpo`
- `backup_age`
- `recovery_target`
- `cleanup`

Each verdict records whether it was required, its status, a finite evidence
basis, the configured duration limit where applicable, a typed observation,
and diagnostic text. The evaluation also stores the exact
`recovery_proven_at` fact when recovery completed. Consumers must use the typed
fields and must not parse the message.

Duration verdicts use the underlying interval at nanosecond precision. Configured limits use whole-
millisecond precision. A positive non-integral duration is rounded up in
`observed_millis`, so the persisted observation never understates an exact
overrun.

Report validation binds status to basis: missing or invalid evidence can only
produce `unknown`, direct measurements can produce only their documented
terminal outcomes, and a duration observation is accepted only for a basis
that actually measured one. Contradictory combinations are rejected as
tampered or malformed policy evidence.

For current produced reports, the evaluator's machine fields are recomputed
from the retained backup and operation graph. Recovery proof must be at or
after successful PostgreSQL startup and all evidence referenced by required
passing probes; a self-consistent but physically impossible earlier timestamp
is rejected.

### RTO

The engine samples the process monotonic clock at drill start (including
managed preparation) and after PostgreSQL startup and all required probes.
The v2 evaluation records `recovery_elapsed_nanos` and uses
`monotonic_start_to_recovery_proof`. A wall-clock correction cannot shorten
this measurement. The UTC timestamps still establish event ordering.
A platform may suspend its monotonic clock during host sleep.

Validation recomputes the verdict from that recorded interval. It cannot
reconstruct a monotonic reading from UTC timestamps. Historical v1 readings
retain the UTC basis `drill_start_to_recovery_proof`. Cleanup and report
persistence occur after the measurement. Command timeouts remain independent
safety bounds.

### Backup Age

Backup age is the interval from the selected backup's `finished_at` to drill
start. A missing finish timestamp is `unknown`. A measured age above the limit
is `failed`.

### RPO

RPO evaluation is deliberately evidence-sensitive:

| Recovery target | Observation | Result semantics |
| --- | --- | --- |
| `timestamp` | drill start minus requested timestamp | Exact pass/fail after successful recovery proof |
| `latest`, `immediate`, `lsn`, `xid`, `restore_point` | no verified timestamp mapping | `unknown` without an observed duration |

A fresh backup from a lagging standby can omit older transactions. An old
backup may replay newer WAL. Neither backup timestamp bounds the time reached
by recovery. Reports through v4 can record a passing estimate based on backup
times. Treat those estimates as historical only, including in metrics.

For timestamp targets the interval describes the requested cutoff. It does
not measure replication lag, the age of the last included commit or the
latest recoverable point. Inclusive and exclusive targets use the same cutoff
but differ on commits exactly at it. Supply whole microseconds. Extra trailing
zeros are accepted. A nonzero submicrosecond remainder is rejected before
restore because rounding could include or exclude a transaction.

For an independent check of a committed source row, use the
[source marker workflow](source-marker.md). Its result is separate from RPO.

### Recovery Target

The recovery-target assertion passes only after the restore plan or managed
target has confirmed the same canonical target, PostgreSQL has started, and all
required post-restore probes have passed. Its basis is
`post_restore_probes`. This proves a runnable database under the requested
PostgreSQL recovery contract; source-currentness requires independent evidence.

Local timestamp recovery also requires matching PostgreSQL stop messages
for the recorded launch. For LSN, XID and named restore points, matching
settings and paused replay alone cannot establish what caused the pause.
Use independent application checks for the intended data boundary.

For native targeted recovery (`immediate`, timestamp, LSN, XID, or restore
point), restore planning configures `recovery_target_action=pause`. The current
`pgdrill.recovery-observation/v2` proof requires PostgreSQL to remain in
recovery with both `pg_is_wal_replay_paused()` and
`pg_get_wal_replay_pause_state()` proving the actual `paused` state. A pause
request that has not taken effect, or a target that already promoted, is not
accepted. Plain `latest` instead requires completed, unpaused recovery.

Local timestamp recovery additionally requires the startup process to report
a stop before a commit or abort, followed by its final recovery pause. For an
inclusive target the stopping record must be later than the target. For an
exclusive target equality is also valid. A manual pause fails this check.
Other recovery types do not acquire this additional guarantee.

The local process uses C messages, UTC, ISO dates and a dedicated log prefix
for timestamp runs. This also sets the default time zone and date style seen
by queries unless overridden in the session. The verifier reads the private
file descriptor opened for this launch, bounded to 8 MiB and the scanner's
64 KiB line limit. Missing or unrecognized messages, excessive output and
conflicting startup identities fail the check. The log is evidence from the
trusted target and restore tools. It cannot authenticate a malicious binary
or an independently rewritten report.

Managed targets must echo the exact recovery target they applied. The current
CNPG adapter supports only plain `latest` recovery. Timestamp, LSN, XID,
restore-point, timeline, and inclusive CNPG intent are rejected before target
creation until the manifest adapter implements and verifies those fields.

### Cleanup

Cleanup passes when the attempt has no owned target or has a terminal
successful `target_cleanup` checkpoint. A failed checkpoint is `failed`; a
missing or uncertain checkpoint after target activity is `unknown`.

This assertion verifies completion of the configured target cleanup contract.
It does not override target retention settings. For example,
`target.remove_work_dir: false` may retain a stopped local work directory, and
`cleanup_pvc: false` disables pgdrill's explicit owned-PVC deletion and absence
proof. It does not guarantee retention because foreground Cluster deletion,
CNPG, Kubernetes garbage collection, or storage policy may still remove the
PVCs. Use target configuration or a future TargetPool policy to define what
must be deleted, then use `require_cleanup` to require that configured teardown
to finish successfully.

## Terminal Status And Presentation

Policy is evaluated after target cleanup on the `policy_evaluation` lifecycle
stage. A blocking verdict produces top-level `status: failed` and structured
failure stage `policy_evaluation`. If another stage already failed, available
policy facts are still recorded without replacing the primary failure stage.

The `run` and text `report show` summaries explain the recorded status and
list explicitly unconfigured policy assertions. Missing policy data is not
presented as configured or passed. The cleanup row renders the stored verdict
and basis; it neither inspects live resources nor overrides retention settings.
Historical report schemas are labeled rather than presented as current proof.
This is presentation over the existing schema validation, not a second policy
evaluator. `report show` exit `0` means successful inspection, not a passed drill.

`pgdrill report show` also prints the full typed verdicts. Prometheus export uses bounded
assertion, status, and basis labels:

- `pgdrill_policy_verdict_info`
- `pgdrill_policy_limit_seconds`
- `pgdrill_policy_observed_seconds`
- `pgdrill_policy_satisfied`
- `pgdrill_recovery_proven_timestamp_seconds`

Run IDs, messages, backup IDs, and evidence IDs are not metric labels.
