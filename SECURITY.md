# Security Policy

## Supported Versions

`pgdrill` is pre-1.0. Security fixes are applied to the latest released
prerelease and the default branch; older prerelease builds are not maintained.

## Reporting A Vulnerability

Email [tanswis42@gmail.com](mailto:tanswis42@gmail.com) with subject
`pgdrill security`. If GitHub private vulnerability reporting is enabled,
you can also report through the Security tab. Do not post vulnerability
details in a public issue.

Include the affected pgdrill version or commit, execution platform, provider or
target, impact, reproduction steps, and any evidence after removing secrets.
Do not attach production backup data, credentials, connection strings, or raw
unredacted command output.

The project will acknowledge reports and coordinate disclosure, but does not
yet promise a fixed response SLA.

## Trusted Input Boundary

pgdrill intentionally executes configured provider, PostgreSQL, and Kubernetes
binaries and can run configured SQL probes. Configuration files and executable
paths are trusted operator input. Security issues include escaping configured
filesystem ownership boundaries, unsafe cleanup, redaction failures, command
argument injection beyond the declared invocation, report integrity problems,
or release supply-chain compromise.

The local target hardens PostgreSQL startup against configuration inherited
from a restored cluster. It forces the attempt-owned data directory, loopback
TCP, no Unix socket, no archive emission, no upstream replication connection,
no logical-replication workers, no automatic vacuum, no preload or JIT
libraries, no TLS passphrase hook, and stderr-only logging without an external
PID file. It replaces restored HBA and identity maps with private,
attempt-owned files containing one loopback trust rule, so restored LDAP,
RADIUS, PAM, and include rules are not used by built-in probes. Recovery still
executes the provider-owned `restore_command`; client connections clear
role/database session preload settings and temporary tablespace selection.
Recovery-proof SQL schema-qualifies PostgreSQL system functions with
`pg_catalog` so restored `search_path` settings cannot shadow them.
The target derives version-specific startup settings from the bounded restored
`PG_VERSION` file. It clears `promote_trigger_file` only on PostgreSQL 12–15;
the parameter was removed in PostgreSQL 16 and is not sent to newer majors.

These controls are not an operating-system sandbox. A physical restore may
contain tablespace or WAL symlinks, extensions, catalog objects, and data that
cause host access when PostgreSQL replays WAL or an operator-selected probe
uses them. Provider restore commands and custom SQL are also trusted code.
Run local drills under a dedicated unprivileged identity in a container, VM,
or worker without production mounts or credentials, and restrict egress to the
repository and explicitly required services. Loopback binding alone is not a
tenant-isolation boundary. In particular, the generated HBA trusts loopback:
other processes sharing the worker could connect as an existing database role.

Releases completed by the current tag workflow use checksummed deterministic
archives, SPDX SBOMs, and OIDC-backed keyless Sigstore signatures. Older
published releases may predate that workflow and must not be assumed to carry
those assets. The Linux OCI image is assembled only from the exact release
archives with digest-pinned runtime and scanner inputs. Consumers should
verify the retained signature against the expected repository, release
workflow, tag ref, and source commit, then deploy an immutable image digest. See
[`docs/release.md`](docs/release.md) and
[`docs/container-image.md`](docs/container-image.md).

The implemented standalone trust boundary and the promotion requirements for a
future self-hosted or hybrid controller are documented in
[`docs/security-architecture.md`](docs/security-architecture.md). Future
commercial entitlement is deliberately outside recovery correctness and must
follow [`docs/entitlement.md`](docs/entitlement.md); it is not implemented in the
current prerelease.
