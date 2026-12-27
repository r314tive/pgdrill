# Installation

## Build from source

Use Git, Make and the Go version recorded in `.go-version`.

```sh
git clone https://github.com/r314tive/pgdrill.git
cd pgdrill
make build
./bin/pgdrill version
```

## go install

```sh
go install github.com/r314tive/pgdrill/cmd/pgdrill@v0.3.0-alpha.34
```

The CLI prints the module version. Use the signed archive below for a release build with a commit and build date.

## Release archive

When using a binary from GitHub Releases, match it to the tag and commit
of that release. Obtain

- the archive for the execution host;
- its aggregate SHA-256 manifest;
- the exact version and full source commit through a trusted channel;
- the matching documentation and compatibility limits;
- signature bundles and SBOM when supplied as a signed release.

An unpublished local build may have checksums without release-workflow
signatures. That is not equivalent to a signed release or production support.
Do not replace a requested build with an older public archive merely because
its download link works. Review [support](reference/support.md) and
[compatibility](reference/compatibility.md) before accepting a build.

## Choose a platform

Run verification on the execution host. Set these environment variables from
the agreed delivery details, not from an unverified binary's output:

| Variable | Value |
| --- | --- |
| `PGDRILL_VERSION` | Release tag without the leading `v`. |
| `PGDRILL_COMMIT` | Full commit SHA of that tag. |
| `PGDRILL_PLATFORM` | One of the platform suffixes below. |

| Execution host | Platform suffix |
| --- | --- |
| Linux x86-64 | `linux_amd64` |
| Linux ARM64 | `linux_arm64` |
| macOS Intel | `darwin_amd64` |
| macOS Apple Silicon | `darwin_arm64` |

Use shell `export` to make the three values available to the commands below.
Place the received archive and manifest in a private working directory. Their
names are `pgdrill_${PGDRILL_VERSION}_${PGDRILL_PLATFORM}.tar.gz` and
`pgdrill_${PGDRILL_VERSION}_checksums.txt`.

The archive includes the static executable, operating documentation, project
license and historical licensing boundary, and third-party notices. Provider
CLIs and PostgreSQL tools are not included. A version-specific SBOM, when
present, records the linked dependencies; human-readable terms are in
`THIRD_PARTY_NOTICES.md` inside the archive.

## Execution-host requirements

- the provider CLI and PostgreSQL tools required by the selected configuration;
- read access to the backup repository;
- approved provider-specific metadata/lock writes where native operations
  require them; see [deployment](operations/deployment.md);
- a separate writable target with sufficient capacity;
- private paths for reports, history, and artifacts;
- network access only to required provider, PostgreSQL, or Kubernetes endpoints.

Use a dedicated worker for a production-like drill, not the source database
host merely for convenience. The verification commands need a POSIX shell,
`awk`, `tar`, and either `sha256sum` or `shasum`.

## Verify the received archive

The manifest must come from the trusted delivery or be authenticated using the
signature procedure below before executing the binary. A checksum downloaded
beside an archive does not by itself prove who produced it.

Run from the directory containing the archive and manifest. The command stops
on the first error; it does not install a binary or run a drill. An existing
extraction directory is rejected rather than overwritten.

```sh
sh -eu <<'SH'
version="${PGDRILL_VERSION:?Set the agreed archive version without v}"
commit="${PGDRILL_COMMIT:?Set the agreed full source commit}"
platform="${PGDRILL_PLATFORM:?Set the execution-host platform}"
case "$version" in ''|v*|*[!0-9A-Za-z.+-]*) exit 2 ;; esac
case "$commit" in *[!0-9a-f]*) exit 2 ;; esac
case "${#commit}" in 40|64) ;; *) exit 2 ;; esac
case "$platform" in
  linux_amd64|linux_arm64|darwin_amd64|darwin_arm64) ;;
  *) exit 2 ;;
esac
archive="pgdrill_${version}_${platform}.tar.gz"
checksums="pgdrill_${version}_checksums.txt"
directory="pgdrill_${version}_${platform}"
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
identity="$("./$directory/pgdrill" version)"
case "$identity" in
  "pgdrill v$version ($commit,"*")") printf '%s\n' "$identity" ;;
  *) printf '%s\n' 'Unexpected build identity; do not install' >&2; exit 1 ;;
esac
SH
```

Do not continue after an error. A mismatch requires a corrected delivery, not
editing the manifest or accepting the identity printed by the unexpected file.
This checks the chosen build, not its compatibility with a backup repository.

## Signature verification

Set `PGDRILL_RELEASE_REPOSITORY` from the trusted release record.
For [v0.3.0-alpha.33](https://github.com/r314tive/pgdrill/releases/tag/v0.3.0-alpha.33)
use `r314tive/pgdrill-public` and commit
`b711302c813391d496dc84de3c258240ebaed1e3`. The signature records the
name at signing time. Releases after the rename and historical alpha.32
use `r314tive/pgdrill`.

For a release signed by the project's GitHub workflow, obtain its
`pgdrill_${PGDRILL_VERSION}_checksums.sigstore.json` bundle alongside the
manifest. Use Cosign `3.1.3` or newer; the
[verify-blob reference](https://github.com/sigstore/cosign/blob/v3.1.3/doc/cosign_verify-blob.md)
describes the identity and workflow filters. Verify both the exact tag and commit:

```sh
sh -eu <<'SH'
version="${PGDRILL_VERSION:?Set the agreed archive version without v}"
commit="${PGDRILL_COMMIT:?Set the agreed full source commit}"
checksums="pgdrill_${version}_checksums.txt"
bundle="pgdrill_${version}_checksums.sigstore.json"
repository="${PGDRILL_RELEASE_REPOSITORY:?Set the approved owner/repo}"
case "$repository" in
  r314tive/pgdrill|r314tive/pgdrill-public) ;;
  *) printf '%s\n' 'Unexpected release repository' >&2; exit 1 ;;
esac
identity="https://github.com/$repository/.github/workflows/release.yml@refs/tags/v${version}"
cosign verify-blob \
  --new-bundle-format=true \
  --bundle "$bundle" \
  --certificate-identity "$identity" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-github-workflow-repository "$repository" \
  --certificate-github-workflow-ref "refs/tags/v${version}" \
  --certificate-github-workflow-sha "$commit" \
  --certificate-github-workflow-trigger push \
  "$checksums"
SH
```

Do not invent a tag identity for a local development archive. Missing release
signatures must remain explicit in the evaluation agreement; they cannot be
replaced by renaming a file.

## Installation without root

Only after verification succeeds, enter the extracted directory and install
into a private location:

```sh
sh -eu <<'SH'
cd "pgdrill_${PGDRILL_VERSION}_${PGDRILL_PLATFORM}"
install -d -m 0700 "$HOME/opt/pgdrill"
install -m 0755 ./pgdrill "$HOME/opt/pgdrill/pgdrill"
"$HOME/opt/pgdrill/pgdrill" version
SH
```

Use that absolute path, or add `$HOME/opt/pgdrill` to your shell's `PATH`.

## System installation on Linux

Alternatively, from the verified extraction directory, use root only to place
the file:

```sh
sh -eu <<'SH'
sudo install -o root -g root -m 0755 ./pgdrill /usr/local/bin/pgdrill
sudo /usr/local/bin/pgdrill version
SH
```

Do not run a drill as root. Use the dedicated identity and permissions described
under [Deployment](operations/deployment.md), then follow [First drill](first-drill.md).

## Upgrade

1. Stop scheduling new runs and let the active attempt finish.
2. Verify history and artifact stores.
3. Retain the previous binary, checksum manifest, and configuration.
4. Verify the new archive and its exact version/commit.
5. Run `doctor`, catalog discovery, and a controlled drill.
6. Resume scheduling only after accepting the report and cleanup.

Do not migrate pre-1.0 state in place against the only history copy. Migrate a
copy to a separate destination and verify the result first.
