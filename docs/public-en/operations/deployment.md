# Deployment and security boundary

## Dedicated identity

Create a dedicated account without access to source `PGDATA` or a shared root
shell. Grant only:

| Resource | Access |
| --- | --- |
| Backup and WAL payloads | Read access for the selected provider operations. |
| Provider metadata, locks, logs and cache | Scoped write access where native validation or restore requires it; see [provider requirements](../providers.md). |
| Source PostgreSQL | None for repository-only operations; separately approve connections used by native provider checks. |
| Provider and PostgreSQL binaries | Execute. |
| Work root | Create, read, write, and delete owned targets. |
| Report, history, and artifact roots | Private read and write. |
| Kubernetes | Scoped operations on owned verify resources only. |

Do not add the pgdrill account to `postgres`, `docker`, or a broad sudo group
without a separate review. Such groups commonly amount to root or live-data
access.

## Filesystem layout

```text
/etc/pgdrill/
  cluster-a.yaml
/var/lib/pgdrill/
  work/cluster-a/
  reports/cluster-a/
    current.json
    current.json.checkpoints/
    current.json.artifacts/
  history/
```

Use execution-account-owned `0700` directories for each cluster's work and
reports, and for the history store.
The [first-drill procedure](../first-drill.md) installs `/etc/pgdrill` as
`root:pgdrill` mode `0750` and the configuration as `root:pgdrill` mode `0640`:
the worker can read, but not edit, the approved configuration. A private
configuration managed by the execution account instead uses mode `0600` and
must be owned by that account. Mode `0600` on a root-owned file would prevent
the worker from reading it. Keep the binary root-owned, mode `0755`.

The report path stays outside the work root. Checkpoints are report siblings;
the artifact directory is used when artifact storage is configured. A separate
`/var/lib/pgdrill/artifacts` directory is not selected automatically.

## Secret handling

Preferred order:

1. workload identity or a provider-native role;
2. a least-privilege mounted secret;
3. a private environment file for the chosen launcher;
4. a static credential file when the provider offers no safer mechanism.

The [systemd example](scheduling.md) uses a root-owned `0600`
`EnvironmentFile`. The system service manager reads it before starting the
unprivileged process; the worker does not need file read access. A file read
directly by the worker must instead be readable by that account. Do not
`source` a systemd environment file as shell code.

Provider commands, restored PostgreSQL and probes run within the same worker
trust boundary. Do not assume provider credentials are isolated from restored
code. Approve only the access that this entire boundary may hold; if it is too
broad, redesign the deployment before running a drill.

Do not put secrets in:

- command-line arguments;
- YAML sent for review;
- shell history;
- a systemd unit body;
- reports or history;
- an issue, email, or chat.

## Network boundary

Allow only required destinations:

- backup or object-storage endpoint;
- provider metadata service when required;
- restored PostgreSQL on a local or private interface;
- Kubernetes API for a CNPG target;
- monitoring or evidence destination when explicitly configured.

Restored PostgreSQL must not become automatically reachable from the production
network.

The local target forces loopback-only startup and disables inherited
replication, hook, preload, TLS, logging, authentication-file, and
automatic-worker side effects. Its generated HBA trusts loopback so restored
LDAP, RADIUS, PAM, and include rules are not used. It intentionally retains the
provider `restore_command`, and PostgreSQL can still follow restored tablespace
links or execute extension and probe code. Enforce the worker boundary at the
OS/container/VM and network layers; pgdrill startup flags and loopback trust do
not replace it.

## Capacity

Account separately for:

- compressed backup size;
- restored data size;
- WAL staging and replay;
- provider temporary files;
- PostgreSQL temporary files;
- report and artifact retention;
- filesystem safety margin.

Do not place a drill on a root filesystem with little headroom. A capacity
error must fail the attempt, not trigger deletion of unowned data.

## Pre-deployment acceptance

- binary and checksum are fixed;
- the execution identity does not own the source cluster;
- the target path is empty, separate, and correctly mounted;
- provider payload access and required native metadata/lock writes are approved;
- report and history paths are private and durable;
- config contains no secrets;
- all timeouts are finite;
- cleanup ownership is understood;
- rollback retains the previous binary and config;
- the PostgreSQL service owner approved the recovery claim.
