# Local Release-Artifact Rehearsals

For an archive-only WAL-G and pgBackRest walkthrough, use the operator guide:
[English](../../docs/public-en/local-demo.md) or
[Russian](../../docs/public/local-demo.md). It includes prerequisites,
checksum and identity handling, the synthetic recovery claim, reports, and
cleanup. Neither Git nor Go is required for a supplied archive.

This directory holds the host-side compatibility script. The packaged
integration harness performs real restores with the exact Linux binary in the
archive. It does not run that binary directly on macOS. The expected commit
comes from the trusted delivery record, not the output of an unverified file.

## Rehearse A Local Candidate

Maintainers with a clean checkout and the pinned Go toolchain can build the
candidate and exercise its packaged runtime using both providers:

```sh
sh -eu <<'SH'
VERSION=v0.3.0-dev
COMMIT="$(git rev-parse HEAD)"
make -s release-check VERSION="$VERSION" RELEASE_COMMIT="$COMMIT"
case "$(docker info --format '{{.OSType}}/{{.Architecture}}')" in
  linux/amd64|linux/x86_64) ARCH=amd64 ;;
  linux/arm64|linux/aarch64) ARCH=arm64 ;;
  *) printf '%s\n' 'A Linux Docker daemon is required' >&2; exit 1 ;;
esac
ARCHIVE="$PWD/dist/pgdrill_${VERSION#v}_linux_${ARCH}.tar.gz"
ARCHIVE_SHA256="$(
  awk -v archive="${ARCHIVE##*/}" '$2 == archive { print $1 }' \
    "$PWD/dist/pgdrill_${VERSION#v}_checksums.txt"
)"
for provider in wal-g pgbackrest; do
  make -s demo-rehearsal \
    VERSION="$VERSION" \
    DEMO_PROVIDER="$provider" \
    DEMO_RELEASE_COMMIT="$COMMIT" \
    DEMO_RELEASE_ARCHIVE="$ARCHIVE" \
    DEMO_RELEASE_SHA256="$ARCHIVE_SHA256"
done
SH
```

`make demo-rehearsal-pgbackrest` is an alias selecting pgBackRest. The Makefile
invokes the runtime inside the verified archive, not a possibly different
checkout's provider harness. `PGDRILL_INTEGRATION_CACHE` can select a separate
retained-output root. Do not reuse one provider cache concurrently.
The wrapper reads an invocation-specific completion receipt, not the shared
`latest-run.txt` pointer. Version-specific scenario directories remain under
the selected cache root; an earlier successful run cannot substitute for a
missing current result.

The rehearsal rejects mismatched archive names, checksums, target platform,
version, and commit. A successful local rehearsal is not publication,
independent-operator acceptance, native-host qualification, or customer evidence.
