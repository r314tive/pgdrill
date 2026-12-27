# Container Image

The release workflow for this source edition targets:

```text
ghcr.io/r314tive/pgdrill-public:<version>
```

A local `container-check` result does not mean that an image is published.
No release assets are imported into this repository. Obtain the approved
version, full source commit, and immutable digest from the corresponding
release record. The historical verified alpha.32 image is
`ghcr.io/r314tive/pgdrill@sha256:517c92084351dcb07ccf5ad84d20cdc63473263957b38337730b3ef8d4530e1b`.
It supports anonymous retrieval. See the [verification record](release.md#verified-alpha32)
and verify the exact tag/commit signature before use; an accessible image is
not a production-support claim.

The image contains the exact statically linked Linux `pgdrill` binary and the
project license, licensing boundary, notice, historical license texts, and
third-party notices from the checksummed release archive for its platform.
The current packaging covers `linux/amd64` and `linux/arm64`. The image runs as
numeric UID/GID `65532`, uses `/tmp` as its working directory, and forwards
`SIGTERM` directly to the pgdrill process. The bundled documents remain
readable by that unprivileged runtime identity under `/usr/share/doc/pgdrill/`.

The published alpha.32 image retains its PolyForm Noncommercial license.
Images built from [this checkout](../LICENSING.md) carry the `Apache-2.0`
OCI license label. Verify historical images with the matching checkout.
The local OCI verifier expects that revision's license label.

## Runtime Boundary

The image is a distribution of pgdrill, not a bundled PostgreSQL backup stack.
It deliberately does not choose or silently pin WAL-G, Barman, pgBackRest,
pg_probackup, PostgreSQL client, or kubectl versions for an operator.

After signature verification, set `PGDRILL_IMAGE` to the approved
image digest reference for that release. Commands that do not need provider
executables can run directly; the example configuration is from the matching
source/archive, not automatically included in the container:

```sh
sh -eu <<'SH'
image="${PGDRILL_IMAGE:?Set the verified immutable image reference}"
docker run --rm "$image" version
docker run --rm \
  -v "$PWD/examples:/config:ro" \
  "$image" \
  plan validate -f /config/fleet.yaml
SH
```

A real drill still needs its configured provider, target, and probe
executables. Build a reviewed derived image with exact tool versions or mount
the binaries and configuration at runtime. Run `pgdrill doctor` inside that
same execution environment before repository access. The presence of an
executable in a derived image is not a compatibility claim; the exact
provider/PostgreSQL/storage cell must still exist in the compatibility matrix.

Do not bake repository credentials into an image layer. Resolve secrets at
runtime through the execution environment or mounted secret files, and mount
history, checkpoint, report, artifact, and restore-target paths explicitly
with the required ownership.

## Integrity

Release images are identified by immutable digest. The tag workflow attaches
BuildKit SBOM/provenance records and a keyless Sigstore signature to the
manifest digest. Verify the signature before use. Take the repository
identity from the trusted release record, not from the untrusted image.
For alpha.33 use `r314tive/pgdrill-public` and
`ghcr.io/r314tive/pgdrill-public@sha256:780e782368fbb934850d25a4e68f5a26f5b740ded4ba137b1bae5ca3436a93e4`.
Historical alpha.32 and releases signed after the rename use
`r314tive/pgdrill` as the signing repository. The public image package
remains at `ghcr.io/r314tive/pgdrill-public`.

```sh
sh -eu <<'SH'
VERSION="v${PGDRILL_VERSION:?Set the approved release version without v}"
COMMIT="${PGDRILL_COMMIT:?Set the approved full source commit}"
IMAGE="${PGDRILL_IMAGE:?Set the approved immutable image reference}"
REPOSITORY="${PGDRILL_RELEASE_REPOSITORY:?Set the approved owner/repo}"
case "$REPOSITORY" in
  r314tive/pgdrill|r314tive/pgdrill-public) ;;
  *) printf '%s\n' 'Unexpected release repository' >&2; exit 1 ;;
esac
IDENTITY="https://github.com/$REPOSITORY/.github/workflows/release.yml@refs/tags/$VERSION"
cosign verify \
  --new-bundle-format=true \
  --certificate-identity "$IDENTITY" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-github-workflow-repository "$REPOSITORY" \
  --certificate-github-workflow-ref "refs/tags/$VERSION" \
  --certificate-github-workflow-sha "$COMMIT" \
  --certificate-github-workflow-trigger push \
  "$IMAGE"
SH
```

Verify and deploy the same digest rather than resolving a mutable tag after
verification. The expected commit must come from the trusted release record,
not from an unverified image label.
The OCI labels bind the version, full source commit, commit timestamp, source
repository, and pinned Debian runtime-base manifest. The local content verifier
also binds the SLSA build arguments to those exact release inputs, requires the
pinned base digest among resolved materials, and requires the SPDX document to
describe a pgdrill package.

## Local Build Gate

Build deterministic release archives first, then build both OCI platform
manifests without publishing:

```sh
make -s release-artifacts VERSION=v0.3.0-dev
make -s container-check VERSION=v0.3.0-dev
make -s container-smoke VERSION=v0.3.0-dev
```

`container-check` writes an ignored OCI layout archive under `dist/`. BuildKit
first writes inside a private temporary directory next to the final archive;
only a successful, non-empty, verified result is moved to the final path. A
failed or interrupted build and a rejected layout therefore leave no artifact
at the published path.
The native
`container-smoke` gate loads the host-architecture Linux image, runs its
entrypoint, verifies exact version/commit output, and removes the local tag.
Both targets also support an explicit `DISTDIR`; that archive directory becomes
an allowlisted Docker build context rather than requiring release files under
the repository-local `dist/` path.
The clean-tree aggregate `release-candidate-check` includes both gates. The tag
workflow repeats the full two-platform verifier against the exact tag archives,
then independently rebuilds and pushes the image only after all checks pass.

After authenticated smoke and keyless-signature verification, the image job
logs out from GHCR and resolves the digest with a fresh credential-free Docker
configuration, retaining only CLI plugin discovery when required. This is the
publication gate for anonymous pull access; a first package may need its GHCR
visibility changed to public before rerunning the failed jobs.

`SOURCE_DATE_EPOCH` binds each platform image payload to the release commit
timestamp, so repeated builds from the same archives and pinned base retain the
same platform-manifest digests. The top-level attested index is intentionally
build-specific: SLSA provenance records the actual invocation time, so its
digest is expected to change between independent builds. The published index
digest remains immutable and is the deployment identity.
