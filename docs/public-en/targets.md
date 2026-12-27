# Restore targets

## Local target

`pgdrill run` uses `target.type: local` only.

The local target:

- creates an attempt-owned work directory;
- executes provider restore steps;
- starts PostgreSQL with fail-closed local runtime overrides;
- runs probes;
- stops only the process whose identity is bound to the attempt;
- deletes only a target with the correct ownership marker when removal is enabled;
- proves target absence after removal.

| Field | Default | Purpose |
| --- | ---: | --- |
| `work_dir` | required | Exclusive disposable root for `pgdrill run`. |
| `postgres_binary` / `psql_binary` | `postgres` / `psql` | Server and SQL client for the restored instance. |
| `postgres_port` | `0` | Automatic loopback port; an explicit value must be `1..65535`. |
| `startup_timeout` / `shutdown_timeout` | `30s` / `10s` | Bounded startup and owned-process shutdown. |
| `env` | empty | Additional environment for local target commands. |
| `remove_work_dir` | `false` | When true, delete and prove absence of the owned work directory. |

### After the drill

Successful cleanup stops the owned PostgreSQL process for either value of
`remove_work_dir`. `false`
retains files for inspection, not a running database. It is not a handover
mode for a replacement server. Assign a retention deadline and deletion owner
to retained data; the next drill needs a fresh or empty work directory.

Do not restart retained data with `pg_ctl` as a continuation of the drill.
The isolation overrides below are applied at startup, not saved as a reusable
service configuration. Retained files may still contain source settings;
restarting them requires a separate configuration and isolation review.

### Local PostgreSQL hardening

The local target overrides inherited settings for `data_directory`, network
listeners and sockets, archive output and recovery hooks, upstream replication,
logical-replication workers, automatic vacuum, preload and JIT libraries, TLS
hooks, authentication files, logging, and the external PID file. Private,
attempt-owned HBA and identity files replace restored authentication rules; the
HBA trusts only loopback TCP. It preserves the provider-owned `restore_command`,
because WAL recovery depends on it. The versioned connection URI used by every
built-in probe clears database- and role-level session preload libraries and
temporary tablespace selection. Set `target.env.PGUSER` and, if required,
`target.env.PGDATABASE` to a role and database present in the restored cluster.
Recovery-proof SQL qualifies system functions with `pg_catalog` so restored
`search_path` settings cannot shadow them. Before startup, the target validates
the bounded regular `PG_VERSION` file and requires major 12 or newer. It also
clears `promote_trigger_file` on PostgreSQL 12–15; PostgreSQL 16 removed that
parameter, so newer majors omit it. The observed major is retained in runtime
evidence.

This is not a host sandbox. WAL replay may follow restored tablespace or
`pg_wal` links, and extensions, provider commands, or custom SQL may use the
worker's filesystem and network privileges. Use a dedicated unprivileged
container, VM, or worker with no production mounts or credentials, and permit
egress only to reviewed dependencies. Loopback TCP and the ownership marker do
not isolate the restore from other workloads on the same host. Because the
generated HBA uses loopback trust, another process on a shared worker could
connect as an existing database role.

### Forbidden paths

Do not use any of the following as `work_dir`:

- live `PGDATA`;
- the backup repository;
- `/`, `/var`, `/var/lib/postgresql`, or another shared parent;
- an NFS directory used concurrently by another restore;
- a symlink to a path not owned by the attempt;
- the report or history directory.

## CloudNativePG target

CNPG uses a separate guarded workflow:

```sh
pgdrill target manifest -f cnpg.yaml -drill-id review-001

pgdrill target verify \
  -f cnpg.yaml \
  -drill-id review-001 \
  -attempt-id review-001-a1 \
  -confirm-create
```

`target manifest` only renders manifests. After explicit confirmation,
`target verify` creates ownership-scoped resources, observes recovery, runs
probes, and applies configured cleanup to the owned verify target.

### Kubernetes connection and cleanup

| Field | Default | Purpose |
| --- | ---: | --- |
| `target.kubernetes.namespace` | current kubectl namespace | Namespace for the source and verify cluster; set it explicitly in automation. |
| `target.kubernetes.kubeconfig` / `target.kubernetes.context` | kubectl defaults | Optional explicit Kubernetes identity. |
| `target.kubernetes.kubectl_binary` | `kubectl` | Current compatibility transport. |
| `target.kubernetes.command_timeout` / `wait_timeout` / `poll_interval` | `2m` / `2h` / `5s` | Bounded commands and readiness polling. |
| `target.kubernetes.cleanup_on_fail` | `false` | Clean owned resources after startup failure or an ambiguous create. |
| `target.kubernetes.cleanup_pvc` | `false` | Explicit PVC deletion and absence proof after Cluster deletion. |
| `target.kubernetes.capture_logs` | `false` | Bounded diagnostics on failure and destroy. |
| `target.kubernetes.events_tail` / `postgres_log_tail` | `0` | Zero adds no native tail option; configure explicit bounds. |

### CNPG manifest

`target.cnpg.source_cluster` is required. Without `-discover`,
`target.cnpg.backup_name` and `target.cnpg.image_name` are also required.
`target.cnpg.verify_cluster_name` may be omitted; the engine generates an attempt-scoped
DNS-safe name.

| Field | Default |
| --- | ---: |
| `target.cnpg.storage_size` / `target.cnpg.storage_class` | `10Gi` / unset |
| `target.cnpg.cpu_request` / `target.cnpg.memory_request` | `200m` / `512Mi` |
| `target.cnpg.cpu_limit` / `target.cnpg.memory_limit` | unset |
| `target.cnpg.node_label_key` / `target.cnpg.node_label_value` | unset; configure only together |

`target.cnpg.recovery_method` defaults to `backup_resource`. The `plugin` method requires
the exact backup ID and plugin source parameters. `-discover` may resolve them
read-only from the source Backup and Cluster, after which explicit values are
cross-checked.

`target.kubernetes.cleanup_pvc: false` is not a retention guarantee: Cluster deletion,
CloudNativePG, Kubernetes garbage collection, or storage policy may still
remove PVCs.

A CNPG cluster with a matching name is not pgdrill-owned unless it carries the
expected ownership labels and identity.

## Container target

`container` exists as a canonical type for future implementation but is not an
executable restore target. Availability of the pgdrill OCI image does not
change this boundary.

## Target acceptance

Before the first run, confirm:

- capacity;
- ownership and filesystem permissions;
- PostgreSQL binary compatibility;
- an available port and runtime namespace;
- absence of shared application data;
- cleanup and interruption procedures;
- a durable report path outside the target.
