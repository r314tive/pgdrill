# systemd Lifecycle Rehearsal

This optional test executes the service and timer shipped in an exact Linux
release archive. It creates a fresh KinD node with systemd as PID 1, installs
PostgreSQL inside that node, takes a synthetic WAL-G backup, stops the source,
and runs the engine as the unprivileged `pgdrill` account. Nothing is installed
on the host; no existing cluster or shared kubeconfig is changed.

KinD requires privileged containers. Use an approved local Docker environment,
not a production Docker daemon. This is containerized systemd interoperability,
not native-host certification, customer-topology validation, performance
evidence or an independent operator trial. It does not need CNPG.

## Inputs

Use Bash, Docker, jq, tar, the standard Unix tools and a SHA-256 utility. Supply
an already verified Linux archive for the Docker daemon's architecture, with
its exact version, full commit and checksum. This harness never builds a
replacement binary and does not require Go or Git.

Two existing executables are also required. The harness checks their pinned
hashes before creating infrastructure:

- `PGDRILL_SYSTEMD_KIND`: [KinD v0.31.0](https://github.com/kubernetes-sigs/kind/releases/tag/v0.31.0)
  for the host OS/architecture.
- `PGDRILL_SYSTEMD_WALG`: [WAL-G v3.0.8](https://github.com/wal-g/wal-g/releases/tag/v3.0.8),
  `wal-g-pg-24.04-amd64` or `wal-g-pg-24.04-aarch64`, for the Docker daemon's
  architecture. Existing checksummed integration-cache binaries are suitable.

The node image is pinned by digest in `run.sh`. Its Debian repositories supply
`postgresql-15` and `postgresql-client-15`, both exactly `15.19-0+deb12u1`.
APT verifies repository signatures; other dependencies are resolved by that
repository and the full installed package list is retained. This is not a
fully reproducible OS image. If the pinned PostgreSQL package disappears,
preparation fails rather than silently selecting another version.

From the repository root, set the paths and identities to the approved inputs:

```sh
export PGDRILL_SYSTEMD_KIND=/path/to/kind
export PGDRILL_SYSTEMD_WALG=/path/to/wal-g
export PGDRILL_INTEGRATION_RELEASE_ARCHIVE=/path/to/pgdrill_VERSION_linux_ARCH.tar.gz
export PGDRILL_INTEGRATION_RELEASE_ARCHIVE_SHA256=ARCHIVE_SHA256
export PGDRILL_INTEGRATION_VERSION=vVERSION
export PGDRILL_INTEGRATION_COMMIT=FULL_COMMIT
bash test/integration/scheduling/run.sh
```

Only `run.sh` is a host entry point. The other scripts deliberately change
accounts, configuration and test data inside the new disposable node; do not
execute them on a real server. JSON in `cluster-a.json` is a valid configuration
input and is installed at the unit's `/etc/pgdrill/cluster-a.yaml` path.

## Assertions

1. Two consecutive starts restore the same backup but create distinct attempts.
   The SQL probe proves replay of row 101, written after the 100-row base backup.
   All five configured policies pass, including owned cleanup.
2. Invalid provider configuration fails before creating an attempt; history
   count and the previous report bytes stay unchanged. The journal records the
   failure. The previous successful report is not accepted as this result.
3. A repeated start and an actual timer trigger during a slow SQL probe retain
   the same main PID and invocation ID. Pausing the timer does not stop the
   drill. Explicitly stopping the service produces an aborted report with
   successful cleanup and no remaining target PostgreSQL process.
4. A test-only `TimeoutStartSec=10s` override aborts the slow probe, records
   systemd's timeout result and completes cleanup.
5. After removing the overrides, the original configuration passes again.
   History contains exactly five terminal attempts and verifies completely.
   Repository payload checksums are unchanged throughout.

The normal service is used without edits. Only the two negative test cases use
temporary `/run/systemd/system` drop-ins: an immediate timer trigger and a
short execution deadline. No forced-kill, reboot, calendar catch-up, cron
daemon execution, long storage stall or multi-host exclusion is proved here.

## Results And Cleanup

Each invocation gets a private `.cache/integration/scheduling/run-*` directory.
`runtime.txt` binds the archive and tool inputs; `harness.sha256` identifies
the test files. `evidence/` retains the tested units, effective settings,
OS/packages, per-case journals, reports, history views, complete history
archive and repository manifests. `SHA256SUMS` detects accidental changes; it
is not a signature or an attestation of independent review.

Per-case journals are bounded by a cursor captured before each start. Match
the report's run/attempt IDs to that invocation's messages. `systemctl show`
is only a live-state snapshot: successful inactive units can be unloaded and
lose their stored execution fields. See the
[operator procedure](../../../docs/public-en/operations/scheduling.md).

The exit trap collects available evidence and deletes only the newly named
cluster, including after a test failure or catchable interruption. Collection
or deletion failure makes the harness fail. `result.txt` is written after
cleanup. A host crash or `SIGKILL` cannot run that trap; inspect `create.log`
and remove only its recorded `pgdrill-systemd-*` cluster. Keep the kubeconfig
private and do not include it in a shared evidence packet.
