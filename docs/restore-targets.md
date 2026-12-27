# Restore Targets

Restore targets own the lifecycle of disposable recovery environments. Provider
adapters should not know whether a restore happens in a local directory,
container, or Kubernetes cluster.

Executable targets must also pass the shared native or managed target suite in
`internal/testkit/conformance`. The suite replaces the executor between
mutations, reconstructs state from attempt identity and durable target facts,
reconciles operation checkpoints, and proves owned cleanup. Controlled target
tests and external field observations remain distinct evidence levels in
[`compatibility/matrix.yaml`](../compatibility/matrix.yaml).

## CloudNativePG Target

CloudNativePG is useful as a Kubernetes restore target because a temporary
`Cluster` can be bootstrapped from an existing backup and then queried as a real
PostgreSQL instance. It uses the managed-target lifecycle behind `target
manifest` and `target verify`; the native `pgdrill run` command remains limited
to `target.type: local`.

The current implementation enforces these operational rules:

- Discover the source cluster image and reuse it for the verify cluster. Fall
  back to the `postgres` container image from a source-cluster pod when
  `Cluster.spec.imageName` is omitted. Do not hardcode a PostgreSQL image or
  major version.
- Build deterministic, DNS-safe verify cluster names with a bounded length and a
  short hash suffix.
- Create a one-instance verify cluster with explicit CPU, memory, and storage
  requests so drills do not inherit production sizing accidentally.
- Wait separately for recovery pod creation and PostgreSQL pod readiness.
- Fail fast if the CNPG full-recovery job fails before the instance pod appears.
- Run the probe set only after the instance pod is Ready.
- Capture evidence before cleanup: verify cluster YAML, pod list, PVC list,
  recent events, full-recovery logs, bootstrap-controller logs, and postgres
  logs.
- Capture evidence on success as well as failure so the most recent successful
  drill proves what actually restored.
- Delete the owned cluster after a successful verification, optionally delete
  owned PVCs, record cleanup evidence, and make cleanup after start failure
  configurable.
- After cancellation, use a bounded context detached from the canceled work
  context for diagnostics, cleanup, and report persistence.

Go owns naming, manifest construction, orchestration, polling, ownership,
evidence, and cleanup decisions. The current transport is a `kubectl`
compatibility client injected behind a Go interface. A direct Kubernetes API
client is not implemented.

### CNPG Manifest Primitives

The typed manifest builder constructs the temporary `Cluster` resource used by
both read-only rendering and guarded verification. No shell controller is
inserted into this path.

Implemented primitives:

- deterministic verify-cluster names: `verify-<source-prefix>-<hash8>`,
  bounded to the CNPG-friendly 50-character limit
- strict config parsing for `target.kubernetes` and `target.cnpg`
- explicit `backup_resource` and `plugin` recovery protocols; the plugin path
  binds recovery to the selected Barman `status.backupId`
- source image, backup name, storage size/class, resource requests/limits, and
  optional node affinity in the generated CNPG `Cluster`
- stable pgdrill labels for ownership, drill ID, and source cluster; mutating
  target verification replaces the preview value with an ownership ID derived
  from the immutable run attempt
- derived instance pod and full-recovery job names used for readiness and
  evidence collection

The manifest builder requires the selected CNPG `Backup` resource name and
PostgreSQL image. Plugin recovery additionally needs the Barman backup ID,
plugin name, `ObjectStore` reference, archive server name, and external-cluster
source name. The command can discover these values read-only from the selected
`Backup` and source `Cluster` before rendering the manifest.

The read-only CLI renders this manifest without applying it:

```sh
pgdrill target manifest -f pgdrill-cnpg.yaml
```

If `target.cnpg.backup_name` or `target.cnpg.image_name` are omitted, the CLI
can discover them read-only through the `kubectl` compatibility client. In
plugin mode it also resolves and cross-checks `Backup.spec.method`,
`Backup.spec.pluginConfiguration.name`, `Backup.status.backupId`, and missing
source plugin parameters:

```sh
pgdrill target manifest -f pgdrill-cnpg.yaml -discover
```

### Lifecycle Controller

The CNPG lifecycle controller is transport-neutral: a Kubernetes client is
injected behind a Go interface, while the controller owns the ordered drill
lifecycle.

Implemented lifecycle contract:

- render the verified CNPG `Cluster` manifest and record manifest evidence
- persist the exact manifest as a bounded content-addressed artifact before
  invoking `kubectl create`
- create the temporary verify cluster without adopting an existing object
- treat every create error after process start as potentially mutating
- propagate a deterministic attempt-scoped ownership label through
  `inheritedMetadata` and scope Cluster/PVC cleanup to that label, including
  for explicit names
- poll full-recovery pods and fail fast if any of them enters `Failed`
- wait for the instance pod to become Ready
- retain raw polling state transitions while compacting identical repeated
  observations with a count and first/last timestamps
- after confirmed creation, capture diagnostics on failure before cleanup when
  configured: cluster YAML, pod/PVC state, events, pod descriptions,
  full-recovery logs, bootstrap-controller logs, and postgres logs
- delete the verify cluster and optional PVCs idempotently with cleanup evidence
- capture diagnostics on successful destroy when configured
- bound captured event output with `target.kubernetes.events_tail`

The current `kubectl` compatibility client implements that interface. It
executes `kubectl` directly from Go, passes manifests through stdin for `create
-f -`, records structured command evidence, and keeps log capture best-effort
so missing debug artifacts do not mask the original restore failure. Replacing
this transport with a direct Kubernetes API client must preserve the same
controller and evidence contracts.

The same compatibility client can discover CNPG inputs by parsing Kubernetes
JSON output in Go:

- select the newest `Backup` with `status.phase=completed` for the configured
  source cluster, or validate an explicitly named completed `Backup`
- retain the selected backup method, plugin name, exact Barman backup ID, and
  creation timestamp as typed inputs
- for plugin recovery, reject method/plugin/backup-ID mismatches and discover
  `barmanObjectName` plus `serverName` from the source Cluster plugin; an
  omitted server name defaults to the source cluster name
- read `Cluster.spec.imageName` from the source cluster so verify clusters
  reuse the same PostgreSQL image, falling back to a source pod's `postgres`
  container image when needed; the fallback accepts one unique image and
  rejects multiple distinct source-Pod images regardless of list order

The guarded verification CLI uses the same lifecycle controller:

```sh
pgdrill target verify -f pgdrill-cnpg.yaml -discover -confirm-create
```

`target verify` creates a temporary CNPG verify cluster, waits for the instance
pod to become Ready, runs the configured probe set inside the restored
`postgres` container, writes the standard JSON report, and destroys the verify
cluster. It refuses to run without `-confirm-create` because it mutates
Kubernetes resources. At least one post-restore probe is required and validated
before local preflight or resource creation. Backup-provider configuration is
optional for target-only commands because the referenced CNPG `Backup` is the
restore input; read-only
discovery commands are retained as report evidence when `-discover` is used,
including when discovery itself fails.

Probe commands use direct argument execution through `kubectl exec`; no shell is
inserted. Before the first probe, pgdrill executes each required client's native
version command in the restored container and retains the result as preflight
evidence. Database clients connect as the container's `postgres` user through
`host=/controller/run dbname=postgres user=postgres`. This avoids service
authentication and does not require reading a password or Kubernetes Secret.
Configured probe binary paths are interpreted inside the PostgreSQL image. The
runner image needs only pgdrill and `kubectl`.

This adapter currently implements only plain `recovery.target: latest`.
Timestamp, LSN, XID, restore-point, timeline, or inclusive intent is rejected
before target creation until the CNPG manifest mapping and live PITR evidence
exist. Managed resolution echoes the applied target so the engine cannot accept
a silent fallback.

`target.cnpg.recovery_method` selects the restore protocol:

- `backup_resource` (default) emits
  `bootstrap.recovery.backup.name` and preserves the exercised CNPG 1.26 path.
- `plugin` emits `bootstrap.recovery.source`,
  `bootstrap.recovery.recoveryTarget.backupID`, and a read-only
  `externalClusters[].plugin` reference. It deliberately does not add
  `spec.plugins` or `isWALArchiver` to the verify cluster, so a drill cannot
  archive WAL back into the source repository.

The Barman Cloud Plugin protocol has fixture/unit coverage and a separate
checksum- and digest-pinned live KinD gate:

```sh
make test-integration-cnpg-plugin
```

Passing that developer gate is not by itself a CNPG 1.29 compatibility claim.
Promotion still requires reviewed evidence bound to an exact clean release
candidate.

The service account needs `create` on the `pods/exec` subresource in addition to
the lifecycle and evidence permissions shown in the example. Because pod exec is
a privileged capability, use a dedicated service account and namespace-scoped
Role. pgdrill does not request Secret access.

Readiness binds the observed Pod UID, Cluster UID, ownership label, owner
reference, and recovery-contract digest before probes begin. Kubernetes
`pods/exec` itself is addressed by Pod name and offers no UID precondition, so
this transport cannot eliminate a replacement race between the readiness
observation and an exec request. Namespace write access is therefore inside the
current trust boundary; do not grant unrelated principals permission to replace
the verification Pod during a drill.

`SIGINT` or `SIGTERM` cancels active `kubectl` and probe commands and produces
an `aborted` report. If cancellation happens while the cluster is starting,
automatic cleanup follows `target.kubernetes.cleanup_on_fail`; after a cluster
has become Ready, target destruction is always attempted with a bounded
finalization context. If startup returns an error but reconciliation proves
that the owned instance is Ready, the live attempt takes responsibility for
cleanup before saving the checkpoint or merging evidence. The failed
readiness check remains in the report. Observing a Ready instance after a
restart does not grant this authority. An uncertain deletion is never
retried by this handoff.

Generated verify-cluster names and every verify manifest
are bound to the attempt-derived ownership ID on the Cluster and in
`spec.inheritedMetadata` for related CNPG resources. Any create
error after process start uses the same finalization path because a client-side
error cannot prove that the API server did not create the object. Readiness
retries an explicitly absent instance Pod but fails immediately on non-zero
`kubectl get pod` results such as authorization or API errors. Cleanup uses
that ownership label rather than an unqualified resource name, so an existing
explicit-name Cluster is not adopted or deleted. A command that never started
does not trigger cleanup. UID-preconditioned raw deletion treats `NotFound` as
a race only after an exact-name re-observation proves the resource absent;
an observed replacement or a forbidden re-observation remains a cleanup error.

Before `create`, the managed engine persists an operation intent keyed by the
attempt. If a command result is uncertain, or another executor later finds an
orphaned intent, the target queries CNPG Clusters by the exact ownership label.
It may prove absence, a matching Ready target, or an ownership conflict without
issuing another create. This is reconciliation, not automatic command replay.
The manifest artifact is written after the operation intent and before the
Kubernetes mutation; reconciliation can regenerate and deduplicate it.

See [../examples/cnpg-target-verify.yaml](../examples/cnpg-target-verify.yaml)
for the native Backup-resource path,
[../examples/cnpg-plugin-target-verify.yaml](../examples/cnpg-plugin-target-verify.yaml)
for Barman Cloud Plugin recovery, and
[../examples/kubernetes/cnpg-target-verify-cronjob.yaml](../examples/kubernetes/cnpg-target-verify-cronjob.yaml)
for a CronJob/RBAC template.

Example target config shape:

```yaml
target:
  type: kubernetes
  kubernetes:
    namespace: pgdrill-demo
    kubectl_binary: kubectl
    command_timeout: 2m
    wait_timeout: 2h
    poll_interval: 5s
    cleanup_pvc: true
    cleanup_on_fail: true
    capture_logs: true
  cnpg:
    source_cluster: source-db
    recovery_method: backup_resource
    backup_name: source-db-backup-20260707
    image_name: ghcr.io/cloudnative-pg/postgresql:16
    storage_size: 20Gi
    cpu_request: 500m
    memory_request: 1Gi
recovery:
  target: latest
policy:
  maximum_rto: 2h
  require_recovery_target: true
  require_cleanup: true
probes:
  - type: sql
    name: select_1
    query: "select 1 = 1"
    expect_true: true
report:
  format: json
  path: ./pgdrill-cnpg-report.json
```

If these fields are omitted, the compatibility client uses a `2m` timeout per
`kubectl` command, a `2h` overall readiness wait, and a `5s` polling interval.
The command timeout is independent so one stuck client process cannot bypass
the overall readiness deadline. Size the readiness deadline from measured base
restore and WAL replay time; it is a safety bound, not an RTO assertion.

## Probe Mapping

Useful CNPG target probes:

- quick SQL execution: `SELECT 1`
- configurable SQL invariants for application-specific proof
- `pg_isready` for connection readiness
- `pg_amcheck` for structural checks where available
- `pg_dump` schema or data smoke checks when logical readability matters

`vacuumdb --all --analyze-in-stages` can be used as an optional compatibility
probe, but it should not replace explicit correctness probes.
Use `expect_true: true` when the SQL result itself is part of the recovery
claim; otherwise a successful client exit proves execution only.

## Local Target

The local target is the first executable restore target. It prepares a
disposable work directory, runs command-based restore steps, starts a restored
PostgreSQL process on `127.0.0.1`, records runtime evidence with pid, port, and
log path, and stops the process during cleanup.

The target does not trust PostgreSQL runtime settings restored from the source.
Command-line settings force the attempt-owned `data_directory`, loopback TCP,
no Unix socket, `archive_mode=off`, empty archive-cleanup and recovery-end
hooks, no upstream replication connection or slot,
no logical-replication workers, no autovacuum, no preload or JIT libraries,
TLS off with no passphrase hook, Bonjour off, and stderr-only logging without
an external PID file. It also forces private, attempt-owned `pg_hba.conf` and
`pg_ident.conf` files. The HBA contains one `trust` rule for `127.0.0.1/32`;
restored HBA includes and LDAP, RADIUS, PAM, certificate, or password rules are
not used by built-in local probes. Archive recovery through the provider-owned
`restore_command` remains active; otherwise PITR could not run. The effective
archive-mode and authentication-file overrides are retained in runtime
evidence.

Before startup, the target reads the restored cluster's bounded, regular
`PG_VERSION` file and fails closed unless it contains PostgreSQL major 12 or
newer. PostgreSQL 12 through 15 also receive an empty
`promote_trigger_file`; PostgreSQL 16 removed that server parameter, so newer
majors intentionally omit it. The observed major is retained in runtime
evidence.

The connection identity persisted in the operation receipt also supplies
libpq startup options that clear database- or role-level
`session_preload_libraries`, `local_preload_libraries`, and `temp_tablespaces`.
`psql`, `pg_isready`, `pg_dump`, `pg_amcheck`, and recovery-target proof all use
that same versioned connection identity. `target.env.PGUSER` and
`target.env.PGDATABASE` are encoded into it when configured, so every built-in
probe selects the same existing role and database without a password. A receipt
created before this authentication contract is rejected during interruption
recovery because it cannot prove that the running process or its probe sessions
were hardened. The recovery-observation query also qualifies all system
functions with `pg_catalog`, preventing database- or role-level `search_path`
from substituting user-schema functions in the recovery claim.

This is configuration hardening, not a process sandbox. WAL replay can follow
restored tablespace or `pg_wal` links; extension code and operator-selected SQL
can access host capabilities; and `restore_command` intentionally executes a
provider binary. Run the local target under a dedicated unprivileged identity
inside a container, VM, or worker with no production data mounts or
credentials. Restrict egress to the backup repository and other reviewed
dependencies. Do not treat loopback binding or the work-directory ownership
marker as isolation from other workloads on the same host. Because the
attempt-owned HBA trusts loopback, another process on a shared worker could
connect as any role that exists in the restored cluster.

The work directory must be missing or empty and must not itself be a symlink.
This is checked read-only before native preflight and repository access, then
checked again during preparation. Preparation sets the adopted empty directory
to mode `0700` before publishing its private ownership marker. A non-empty path
is never adopted by writing a marker into it.

The target does not remove `work_dir` by default. Removal must be explicitly
enabled and is guarded by a deterministic attempt-scoped ownership marker whose
exact value is verified before recursive cleanup. When retained artifacts are
required, use a fresh path for the next drill. Recurring automation should
normally set `remove_work_dir: true`.

Successful cleanup stops the owned PostgreSQL process with either value. `remove_work_dir: false`
retains files, not a running database; it is not a running-target handover
mode. Record who may inspect those files, how long they may remain, and who
removes them. Startup isolation overrides are command-line settings and are
not a reusable service configuration. A manual restart of retained data can
reuse source settings and requires a separate configuration and isolation
review.

After uncatchable executor loss, `pgdrill attempt recover` reconstructs a fresh
local target from immutable attempt identity. It never adopts a merely
matching path: preparation, operation receipts, any recovered PostgreSQL
process, and cleanup must agree with the exact ownership marker. Apply requires
the reviewed recovery-plan digest and a separately stopped executor process
group; conflicts preserve the path and fail. See
[attempt-recovery.md](attempt-recovery.md).

The process receipt also binds the PID to its operating-system creation
identity. Linux recovery signals the opened `pidfd`; Windows uses one
creation-time-validated process handle. macOS and other platforms without an
equivalent identity-bound signalling primitive fail closed when an interrupted
PostgreSQL process is still running, rather than signalling a raw PID that
could have been reused. Normal in-process cleanup is unaffected.

File-writing restore steps are lexically limited to `work_dir` and reject
existing symlink path components before and after parent-directory creation.
The PostgreSQL runtime data directory must be a real directory inside the same
boundary, and `postgres.log` is created exclusively so restore output cannot
pre-place a path that pgdrill would overwrite or follow.
