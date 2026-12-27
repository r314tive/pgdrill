# Local demo from an archive

From a checkout, run `make demo` for the WAL-G scenario. To use the
archive workflow below, [verify your build](installation.md) and follow
the instructions bundled with that version. It restores synthetic data
with WAL-G and pgBackRest in disposable Docker containers.

## Before starting

- A local Docker daemon running Linux containers, including Docker Desktop on
  macOS. The daemon must be able to bind-mount the local working directory.
- Bash, `awk`, `curl`, `grep`, `mktemp`, `sed`, `tar`, and `sha256sum` or `shasum`.
- A trusted **Linux** pgdrill archive matching the Docker daemon architecture,
  its checksum manifest, and the independently supplied full source commit.
- A private working directory with room for images, runtime caches, and reports.
  The current harness caps `/validation` tmpfs at 4 GiB and `/tmp` tmpfs at
  256 MiB per container. These are ceilings, not a measured minimum memory
  requirement; PostgreSQL memory, images, and retained output need additional capacity.

Neither Git nor Go is required. Do not execute the Linux `pgdrill` binary on
macOS: Bash runs the host-side demo scripts, and Docker runs the binary. The
container checks its version and commit before initializing the synthetic
database.

The first run may download the pinned PostgreSQL image and WAL-G executable
or build the pgBackRest runtime image. That preparation needs network access.
The default restore scenarios run with no container network and publish no
database ports. They do not mount a production database or backup repository.
Docker access remains a privileged host capability; use an appropriate test
machine, not a production server merely for convenience.

## Run both providers

Place the archive and checksum manifest in the private working directory.
Use `export` to set these values from the trusted delivery record:

| Variable | Required value |
| --- | --- |
| `PGDRILL_VERSION` | Exact version without the leading `v`. |
| `PGDRILL_COMMIT` | Full lowercase hexadecimal source commit. |
| `PGDRILL_PLATFORM` | `linux_amd64` or `linux_arm64`, matching Docker, not necessarily the host OS. |

Authenticate the checksum manifest as described under
[signature verification](installation.md) before using
it. Checksums alone do not authenticate a delivery. This procedure is for a
trusted project archive, not arbitrary tar files.

Run the following block once, from that directory. It stops on the first
error and refuses an existing extraction directory. Each provider performs
latest recovery and timestamp PITR; WAL-G also exercises interrupted-attempt
cleanup and retry. Use the bundled defaults, without developer integration
environment overrides, for this first rehearsal.

```sh
sh -eu <<'SH'
version="${PGDRILL_VERSION:?Set the agreed archive version without v}"
commit="${PGDRILL_COMMIT:?Set the agreed full source commit}"
platform="${PGDRILL_PLATFORM:?Set the Docker Linux platform}"
case "$version" in ''|v*|*[!0-9A-Za-z.+-]*) exit 2 ;; esac
case "$commit" in *[!0-9a-f]*) exit 2 ;; esac
case "${#commit}" in 40|64) ;; *) exit 2 ;; esac
case "$(docker info --format '{{.OSType}}/{{.Architecture}}')" in
  linux/amd64|linux/x86_64) required=linux_amd64 ;;
  linux/arm64|linux/aarch64) required=linux_arm64 ;;
  *) printf '%s\n' 'A local Linux Docker daemon is required' >&2; exit 1 ;;
esac
test "$platform" = "$required"
archive="pgdrill_${version}_${platform}.tar.gz"
directory="pgdrill_${version}_${platform}"
checksums="pgdrill_${version}_checksums.txt"
test ! -e "$directory"
test ! -L "$directory"
expected="$(awk -v name="$archive" '$2 == name {print $1}' "$checksums")"
test "${#expected}" -eq 64
case "$expected" in *[!0-9a-f]*) exit 1 ;; esac
if command -v sha256sum >/dev/null 2>&1; then
  printf '%s  %s\n' "$expected" "$archive" | sha256sum --check -
else
  printf '%s  %s\n' "$expected" "$archive" | shasum -a 256 --check -
fi
tar -xzf "$archive"
for provider in wal-g pgbackrest; do
  bash "$directory/demo/local/rehearse.sh" \
    --provider "$provider" \
    --archive "$archive" \
    --archive-sha256 "$expected" \
    --commit "$commit" \
    --version "v$version"
done
SH
```

For another run, use the `rehearse.sh` invocation above with the same trusted
archive identity and one `--provider`, rather than extracting over an existing
directory. Each successful invocation retains a new timestamped run directory.
Do not run two rehearsals of the same provider against the same cache at once.

## Read the result

Each successful rehearsal prints `PASS`, the archive digest, and exact paths
to its reports. With default settings, retained output is under the extracted
bundle's `.cache/integration/walg/runs/` and
`.cache/integration/pgbackrest/runs/` directories.

| File | What to inspect |
| --- | --- |
| `report.txt` / `report.json` | Latest recovery, exact binary and backup identities, provider validation, probes, policy, and cleanup. |
| `pitr-report.txt` / `pitr-report.json` | Timestamp target, proof that the earlier transaction was replayed and the later one excluded, and all five policy verdicts. |
| `runtime.txt` | Exact PostgreSQL/provider versions, image identities, platform, archive digest, and absence of a source build. |
| `checksums.txt` | Checksums of the retained evidence files. The rehearsal verifies them before reporting success. |

The synthetic base backup contains 100 rows. Row 101 is committed and archived
after the backup. A later row 102 establishes the other side of the timestamp
boundary. The SQL probes must prove that PITR retained row 101 but excluded
row 102. A successfully started PostgreSQL process alone is not enough.

The logs and reports are synthetic, but may contain local paths and runtime
identifiers. Review them before sharing. Read the text reports directly on
macOS; use a matching native binary for `pgdrill report show`, not the Linux
binary from this Docker bundle.

## Failure and cleanup

A download, image-build, checksum, version, provider, SQL, policy, or cleanup
failure stops the rehearsal. Preserve its output and follow
[Troubleshooting](operations/troubleshooting.md). Do not change expected
checksums or commits to match an unexpected file.

The harness removes only its named containers on normal exit and handled
interruption. An uncatchable process kill or daemon failure can leave a
container behind. Inspect the exact name from the log before removing anything;
do not use a global Docker prune. Images, downloaded tools, and reports are
retained for reuse and inspection. Remove the demo working directory only after
all its processes and containers are stopped and needed reports are retained.

## What this establishes

A pass establishes the recorded synthetic recovery claims for that archive,
provider, PostgreSQL version, storage path, and Docker platform. It does not
establish native-host compatibility, performance on a large database,
production RTO/RPO, hosted-service availability, or independent operator
acceptance. After rehearsal, use [First drill](first-drill.md) to define a
separate, explicitly approved claim against an existing repository.
