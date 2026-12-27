# Release Process

`pgdrill` is pre-1.0. Every published build must be traceable to one immutable
source commit, one changelog entry, deterministic artifacts, and the
compatibility evidence claimed by that release.

## Distribution Status

[v0.3.0-alpha.33](https://github.com/r314tive/pgdrill/releases/tag/v0.3.0-alpha.33)
is the first public source release, built from
`b711302c813391d496dc84de3c258240ebaed1e3` on 2026-12-27.
The [release workflow](https://github.com/r314tive/pgdrill/actions/runs/52045468961)
signed it as `r314tive/pgdrill-public` before the rename. Use that identity
for the checksum manifest, SBOM and [container](container-image.md).
New releases use `r314tive/pgdrill` as the signing repository.

A branch push only runs CI. The release workflow runs on version tags.
The records below through alpha.32 describe earlier builds from the
original repository.

The alpha.30 candidate was not published. The alpha.31 tag is retained, but its
publication stopped at OCI verification before signing or publishing assets.
Alpha.32 includes those fixes and corrects the BuildKit v1 provenance parser.
Failed tags are not moved or reused.

New evaluations require the selected archive, full source commit, authenticated
checksum manifest and compatible documentation. Historical archives remain
historical evidence; do not recommend them for newer commands or fixes. Local
`v0.3.0-dev` builds are not signed release-workflow artifacts. The documentation
inside an immutable archive records the pre-publication source snapshot; this
record and the release assets establish subsequent distribution status.

Only add a concrete version to `download_versions` in
`docs/public-docs-manifest.yaml` after independently verifying its published
assets. This allowlist limits documentation links; it is not live availability
monitoring or a support claim. Update both installation locales and the README
after publication, not when reserving a candidate version. Retain the URL,
version, full commit, checksums, signature verification, and observation date
in the release record. Recheck availability before handing a link to a user.

## Verified alpha.32

Observed on 2026-09-09 after publication:

- Source: `80bd5eb576c18a74d092064aa7ccef7d468b9999`; annotated tag `v0.3.0-alpha.32`.
- Release workflow `34351641659`,
  source CI `34349601696` and
  native amd64 campaign `34349658990`
  completed successfully on that source.
- Two consecutive local aggregate gates passed on unchanged source and metadata.
  Their four archives were byte-identical. Forty final positive reports and
  22 evidence manifests were checked for source, archive and policy identity.
- The native campaign contains 12 provider cells and two supplemental S3/CNPG
  cells. Its Linux amd64 archive matches the local and published archive.
- All 11 workflow-published files were downloaded and matched GitHub's asset
  digests and sizes. Cosign v3.1.3 verified the checksum and SBOM bundles and
  registry image signature against the exact tag, commit, workflow and issuer.
- Published OCI index:
  `sha256:517c92084351dcb07ccf5ad84d20cdc63473263957b38337730b3ef8d4530e1b`.
  Anonymous manifest retrieval, both platform entries, native macOS execution
  and a restricted non-root Linux arm64 container execution were checked.
  Registry provenance for both platforms contains the exact five release
  arguments, pinned base-image digest and successful publication workflow ID.
- The documented WAL-G/pgBackRest archive-only demo and native private install
  passed outside the checkout. This was maintainer rehearsal, not independent
  operator acceptance.

| Archive platform | SHA-256 |
| --- | --- |
| `darwin_amd64` | `010fffba2ee75f4d03303cc1d3ebba47afa0b8e59eb59ed6a318e661ceb0073d` |
| `darwin_arm64` | `3d441f1c584f3b3951ca831ce8a82569972e49bb7fc5ac8cfc4fb710a042794a` |
| `linux_amd64` | `73a06076e86d86c2e99758687a32260ccec6eb5d8f9c4f1a4ec503271deda183` |
| `linux_arm64` | `f6665be947e7777ce5806530ef4927e66ca81e00618553c2ec5725692fd072ee` |

The release also includes `pgdrill_0.3.0-alpha.32_compatibility-evidence.tar.gz`
and its separate checksum file. This bounded overlay was downloaded from the
native workflow, validated and attached separately; it is not covered by the
workflow-signed four-archive checksum manifest. Its SHA-256 is
`59ad080baad76df44d9d0f0bfeeed81ecf7c4a3adf3c4c619b14407c7ae72945`.

Independent review, independent operator acceptance, customer repository
validation, an external pilot and GA support remain open. Neither synthetic
Docker/KinD evidence nor a signed release establishes those outcomes.

## Versioning

- Use Semantic Versioning tags with a leading `v`, for example
  `v0.1.0-alpha.6`, `v0.2.0-rc.2`, or `v0.2.0`.
- Before `v1.0.0`, incompatible CLI, configuration, report JSON, or canonical
  model changes require at least a minor version bump and an explicit changelog
  note.
- Use incrementing prerelease identifiers for field-test builds. Do not move or
  reuse a tag after it has been pushed.
- Every release has an exact `## [<version>] - YYYY-MM-DD` section in
  `CHANGELOG.md`. `Unreleased` remains at the top for subsequent work.
- `v1.0.0` additionally requires every exit criterion in the
  [v1.0 release contract](v1.0-release-contract.md). A green build alone is not
  a GA support claim.

## Toolchain Contract

- `go.mod` declares the minimum supported Go language/toolchain version.
- `.go-version` pins the exact compiler used for release artifacts.
- CI checks the minimum supported Go patch release and the pinned release
  compiler separately.
- GitHub Actions are pinned to immutable commit SHAs and updated by Dependabot.

Changing the release compiler can change binary bytes and checksums. Update
`.go-version` deliberately, rerun the complete release gate, and record the
change in `CHANGELOG.md`.

The two release image jobs pin Buildx `v0.37.0` and BuildKit `v0.32.2` at
`moby/buildkit@sha256:28a898719c18a33f4e8000685287fa36fd0dd9560c6440227d3a732d79bb41d8`.
For local release verification, use an explicitly selected disposable
docker-container builder with that image, rather than changing a shared
builder or assuming the Docker Desktop daemon uses the same BuildKit version.
Pass its name through `BUILDX_BUILDER` to the aggregate gate. The workflow tests
require verification and publication to use the same pinned generator.

BuildKit's SLSA v1 format places effective build arguments under
`buildDefinition.externalParameters.request.args`; v0.2 uses
`invocation.parameters.args`. The verifier checks the same exact release
identity in either format and rejects ambiguous locations. A non-empty
predicate, builder identity or material list alone is insufficient.

## Local Gates

`make check` is the normal development gate. It is non-mutating and verifies:

- `gofmt` cleanliness
- `go mod tidy -diff`
- `go mod verify`
- `go vet ./...`
- `go test ./...`
- Windows amd64 cross-compilation (runtime support remains unclaimed)
- Bash syntax for the versioned demo scripts
- Bash syntax for disposable integration scripts

The separate Windows CI job compiles the complete test graph and executes
focused file-lock/ACL and recovered-process identity tests. Neither local
cross-compilation nor that job runs the POSIX-oriented provider drill suite
on Windows.

Use `make format` to apply Go formatting. `make release-check` is the release
gate and requires a clean checkout of the exact commit embedded in its
artifacts. It additionally runs pinned `actionlint`, ShellCheck across every
versioned demo and integration script, the race detector, aggregate coverage
with the committed floor, CLI smoke tests, and release artifact generation. It
fails immediately when the active compiler does not exactly match
`.go-version`. Artifact construction checks the source both before the build
and immediately before publishing the completed archives, so a concurrent
worktree, index, or `HEAD` change fails closed.
Release support payloads also reject host-local user-home, workstation
temporary, and private-workspace paths before packaging. Repository-only
engineering records under `docs/internal/` are deliberately omitted from
release support payloads.

Use `make check`, `make race`, and `make coverage` while changes are still
uncommitted. This prevents release archives from combining a worktree binary
with support files from a different Git index or commit.

The Yandex Cloud demo has an additional opt-in infrastructure gate because it
requires external Terraform and ShellCheck binaries:

```sh
make demo-infra-check
```

That target runs ShellCheck, initializes the locked Yandex Cloud provider with
the state backend disabled and lock file read-only, enforces Terraform
formatting, and validates the provider schema. It does not replace a reviewed
`terraform plan` or a live rehearsal.

Native tool changes have an additional opt-in local interoperability gate:

```sh
make integration-check
make test-integration-walg
make test-integration-walg-s3
make test-integration-barman
make test-integration-pgbackrest
make test-integration-pgprobackup
make test-integration-native
make test-integration-postgresql-17
make test-integration-postgresql-current-majors
make test-integration-provider-versions
make test-integration-compatibility-matrix
make test-integration-cnpg
make test-integration-cnpg-plugin
```

`integration-check` requires ShellCheck. The executable tests prepare pinned
provider and PostgreSQL inputs, then perform rootless network-isolated real
backup and restore drills. The full native matrix covers the current provider
set on PostgreSQL 18.4, current WAL-G on PostgreSQL 14.23 through 18.4, and
pinned previous provider releases on PostgreSQL 17.10. It is intentionally
excluded from `release-check` because it requires Docker and may download
external artifacts; release owners must run affected cells explicitly. A pass
from a dirty tree is marked dirty and is never release evidence.

```sh
make -s release-check VERSION=v0.3.0-alpha.32
```

The aggregate prerelease-candidate gate requires a clean worktree and runs the
release gate, a CentOS 7 userspace smoke of the general Linux archive, a
non-published Linux amd64/arm64 OCI build and content verification, ShellCheck,
all four native-provider drills on PostgreSQL 18.4 and 17.10, the WAL-G/MinIO
profile on 18.4, and both disposable KinD/CNPG protocol drills:

```sh
make -s release-candidate-check VERSION=v0.3.0-alpha.32
```

Every integration process receives the same version and full Git commit.
Native drills execute the corresponding deterministic Linux archive; the CNPG
drivers execute the deterministic host archive while restoring into pinned
Linux KinD targets. Both WAL-G storage profiles additionally kill the complete
pgdrill process group after durable restore intent, require digest-confirmed
owned-target recovery, preserve the incomplete attempt, and pass a clean new
attempt. The S3 profile uses pinned MinIO/MinIO Client images on an internal
network, retains an object inventory, rejects credential leakage, and proves
harness cleanup. Checksummed run artifacts remain under `.cache/integration`.
They are reviewed release evidence, not automatic additions to the committed
compatibility matrix.

## Candidate Compatibility Evidence

`compatibility/matrix.yaml` is a reviewed historical registry. It cannot also
contain evidence created by its own final commit: adding that evidence would
produce a new commit and invalidate the embedded identity. For an intended
prerelease, keep the exact-candidate overlay outside the source tree and treat
it as a separate release input.

Dispatch the compatibility workflow with the intended version string while the
named branch points at the exact candidate commit. The full Linux amd64 scope
runs the 12-cell positive native provider matrix and, in a separate job, the
WAL-G S3-compatible and CNPG Barman Cloud Plugin campaign. After both jobs
complete, verify the run commit and download both artifacts. The workflow explicitly
omits hidden files: finalization permits only empty `.lock` files as local
runtime coordination state, excludes them from manifests, and rejects every
other hidden path before upload.

```sh
VERSION=v0.3.0-alpha.32
COMMIT="$(git rev-parse HEAD)"
BRANCH="$(git branch --show-current)"
test -n "$BRANCH"
gh workflow run compatibility.yml \
  --ref "$BRANCH" \
  -f scope=full \
  -f target_arch=amd64 \
  -f candidate_version="$VERSION"

RUN_SHA="$(gh run view "$RUN_ID" --json headSha --jq .headSha)"
RUN_CONCLUSION="$(gh run view "$RUN_ID" --json conclusion --jq .conclusion)"
RUN_URL="$(gh run view "$RUN_ID" --json url --jq .url)"
RUN_ATTEMPT="$(gh api "repos/r314tive/pgdrill/actions/runs/$RUN_ID" --jq .run_attempt)"
test "$RUN_SHA" = "$COMMIT"
test "$RUN_CONCLUSION" = success

NATIVE_ARTIFACT="compatibility-${RUN_ID}-${RUN_ATTEMPT}-full-amd64"
SUPPLEMENTAL_ARTIFACT="candidate-evidence-${RUN_ID}-${RUN_ATTEMPT}-linux-amd64"
NATIVE_ARTIFACT_ROOT="$(mktemp -d)"
SUPPLEMENTAL_ARTIFACT_ROOT="$(mktemp -d)"
OUTPUT="${TMPDIR:-/tmp}/pgdrill-candidate-evidence-${VERSION#v}-${COMMIT}"
REPOSITORY=r314tive/pgdrill

NATIVE_ARTIFACT_ID="$(gh api \
  "repos/$REPOSITORY/actions/runs/$RUN_ID/artifacts?name=$NATIVE_ARTIFACT" \
  --jq '.artifacts | if length == 1 then .[0].id else error("expected one native artifact") end')"
NATIVE_ARTIFACT_DIGEST="$(gh api \
  "repos/$REPOSITORY/actions/runs/$RUN_ID/artifacts?name=$NATIVE_ARTIFACT" \
  --jq '.artifacts | if length == 1 then .[0].digest else error("expected one native artifact") end')"
NATIVE_ZIP="${NATIVE_ARTIFACT_ROOT}.zip"
gh api "repos/$REPOSITORY/actions/artifacts/$NATIVE_ARTIFACT_ID/zip" >"$NATIVE_ZIP"
test "sha256:$(shasum -a 256 "$NATIVE_ZIP" | awk '{print $1}')" = \
  "$NATIVE_ARTIFACT_DIGEST"
unzip -q "$NATIVE_ZIP" -d "$NATIVE_ARTIFACT_ROOT"

SUPPLEMENTAL_ARTIFACT_ID="$(gh api \
  "repos/$REPOSITORY/actions/runs/$RUN_ID/artifacts?name=$SUPPLEMENTAL_ARTIFACT" \
  --jq '.artifacts | if length == 1 then .[0].id else error("expected one supplemental artifact") end')"
SUPPLEMENTAL_ARTIFACT_DIGEST="$(gh api \
  "repos/$REPOSITORY/actions/runs/$RUN_ID/artifacts?name=$SUPPLEMENTAL_ARTIFACT" \
  --jq '.artifacts | if length == 1 then .[0].digest else error("expected one supplemental artifact") end')"
SUPPLEMENTAL_ZIP="${SUPPLEMENTAL_ARTIFACT_ROOT}.zip"
gh api "repos/$REPOSITORY/actions/artifacts/$SUPPLEMENTAL_ARTIFACT_ID/zip" \
  >"$SUPPLEMENTAL_ZIP"
test "sha256:$(shasum -a 256 "$SUPPLEMENTAL_ZIP" | awk '{print $1}')" = \
  "$SUPPLEMENTAL_ARTIFACT_DIGEST"
unzip -q "$SUPPLEMENTAL_ZIP" -d "$SUPPLEMENTAL_ARTIFACT_ROOT"
```

Validate both artifacts and package one bounded candidate overlay:

```sh
make compatibility-package-candidate \
  NATIVE_ARTIFACT_ROOT="$NATIVE_ARTIFACT_ROOT" \
  NATIVE_ARTIFACT_NAME="$NATIVE_ARTIFACT" \
  NATIVE_CAMPAIGN="${VERSION#v}-linux-amd64" \
  NATIVE_EVIDENCE_OUTPUT="$OUTPUT" \
  NATIVE_RUN_URL="$RUN_URL" \
  SUPPLEMENTAL_ARTIFACT_ROOT="$SUPPLEMENTAL_ARTIFACT_ROOT" \
  SUPPLEMENTAL_ARTIFACT_NAME="$SUPPLEMENTAL_ARTIFACT" \
  SUPPLEMENTAL_RUN_URL="$RUN_URL"
(cd "$OUTPUT" && sha256sum -c SHA256SUMS)
```

On Linux, replace the two ZIP digest commands with `sha256sum`. On macOS, use
`shasum -a 256 -c SHA256SUMS` for the final overlay. The download sequence
checks GitHub's digest over each transported ZIP before extraction; the importer
then checks internal manifests and evidence semantics. The output contains a
standalone matrix, bounded evidence, and text and JSON audits. The importer
accepts the combined input only when both campaigns have the same exact version,
full commit, native Linux architecture, and pinned Go toolchain. Signing,
publication, independent verification by another operator, repeated unchanged
runs, and an external pilot remain separate manual release gates. The repository
does not claim that the release workflow publishes this overlay; the release
owner constructs and reviews it outside the source tree.

Re-run the audit against an external overlay rather than the historical source
matrix with:

```sh
make compatibility-audit \
  COMPATIBILITY_MATRIX="$OUTPUT/matrix.yaml" \
  COMPATIBILITY_REPOSITORY_ROOT="$OUTPUT" \
  CANDIDATE_COMMIT="$COMMIT" \
  CANDIDATE_VERSION="$VERSION" \
  CANDIDATE_AUDIT_FORMAT=json
```

## Release Artifacts

The release builder runs in Go and creates deterministic archives for a fixed
source commit, release compiler, version, and commit timestamp:

- Linux amd64
- Linux arm64
- macOS amd64
- macOS arm64

Each `.tar.gz` contains `pgdrill`, the current and historical project license
boundary, the required project notice, runtime third-party notices, and the
canonical `docs/`, `examples/`, `demo/`, and `compatibility/` trees. Their
repository-relative paths are preserved so links in the packaged README and
documentation remain valid offline. It also contains the small allowlisted
WAL-G/pgBackRest local-demo runtime harness and the sanitized provider fixtures
and conformance tests referenced by the compatibility matrix. Selected Go
files linked from the [architecture guide](architecture.md) are included for
offline reading. To run the tests, use a full checkout of the same revision.
Local Terraform state,
provider caches, plans, test caches, editor files, ignored environment files,
and `*.tfvars` are excluded from the bundle. Support paths, contents, and
executable modes come from immutable blobs in the Git index; arbitrary
untracked or unstaged working-tree content is never collected. File count,
individual size, and total size are bounded before archive construction.

The release builder validates links in the packaged documentation, validates
the packaged compatibility matrix and its retained evidence, and compiles the
packaged fleet example before creating any archive. Archive paths, modes,
ordering, timestamps, architecture levels, Go workspace settings, and build
flags are normalized. The bundle also includes a SHA256 checksum file:

```text
pgdrill_<version>_linux_amd64.tar.gz
pgdrill_<version>_linux_arm64.tar.gz
pgdrill_<version>_darwin_amd64.tar.gz
pgdrill_<version>_darwin_arm64.tar.gz
pgdrill_<version>_checksums.txt
```

Publication preflights every final name with no-clobber semantics. A
byte-identical retry is idempotent, different existing content is rejected,
and the checksum manifest is linked last as the candidate commit marker. Any
link or output-directory sync failure rolls back only files created by that
publication attempt.

Build only the artifacts with:

```sh
make -s release-artifacts VERSION=v0.3.0-alpha.32
```

Verify them on Linux or macOS respectively:

```sh
(cd dist && sha256sum -c pgdrill_0.3.0-alpha.32_checksums.txt)
(cd dist && shasum -a 256 -c pgdrill_0.3.0-alpha.32_checksums.txt)
```

`release-snapshot` remains available as a quick host-only build and smoke
check. It is not a substitute for `release-check`.

## OCI, SBOM, And Provenance

The clean candidate gate constructs a non-published OCI layout from the exact
Linux release archives:

```sh
make -s container-check VERSION=v0.3.0-alpha.32
make -s container-smoke VERSION=v0.3.0-alpha.32
```

The release archive directory is the Docker build context. A Dockerfile-specific
allowlist excludes everything except the Linux archives, including unrelated
files in a custom `DISTDIR`. The Dockerfile selects the archive by BuildKit
`TARGETARCH`, copies the exact pgdrill binary, uses a digest-pinned Debian
runtime manifest, and runs as numeric UID/GID `65532`. It does not install
provider, PostgreSQL, or Kubernetes executables.

The Go OCI verifier rejects a layout unless all of the following hold:

- the content-addressed blobs and descriptor sizes are valid;
- the platform set is exactly Linux amd64 and arm64;
- version, full commit, timestamp, source, license, and base-image labels
  match the release inputs;
- the runtime user, work directory, entrypoint, and stop signal match the
  documented contract;
- each embedded pgdrill binary is byte-identical to its checksummed archive;
- release archive traversal stays within compressed-size, expanded-size,
  per-entry, and entry-count limits;
- each platform has structurally valid SPDX SBOM and SLSA provenance
  statements produced with the digest-pinned BuildKit scanner, including a
  document-to-package relationship that includes pgdrill, non-empty builder
  identity, and resolved build materials;
- SLSA invocation parameters exactly bind the archive version, release
  version, full commit, RFC3339 creation time, and source-date epoch, and the
  resolved materials contain the pinned runtime-base digest;
- the reported index digest identifies the exact raw direct index or the
  content-addressed nested index descriptor that binds all verified leaves.

The non-published local gate records
`urn:pgdrill:builder:local-buildkit` by default; callers can set
`CONTAINER_BUILDER_ID` to a more specific local build-platform URI. Published
GitHub Actions provenance retains the workflow-run builder identity supplied
by BuildKit.

The native smoke gate separately loads the host-architecture Linux image,
executes the non-root entrypoint, and requires exact version/full-commit
output. Before publication, the tag workflow repeats the full two-platform OCI
content verification against its exact tag archives. After pushing the index,
it repeats image smoke on Linux amd64 by immutable digest.

The tag workflow additionally generates one release-wide SPDX 2.3 document
from all four archives. Pinned Cosign `v3.1.3` uses the GitHub Actions OIDC
identity to create keyless Sigstore signatures for:

- the checksum manifest, which binds all four archives;
- the release-wide SPDX document;
- the pushed `ghcr.io/r314tive/pgdrill-public:<version>` manifest digest.

Each signature is verified before publication against the exact workflow,
repository, tag ref, source commit, and `push` trigger. The Sigstore bundles
are retained as `.sigstore.json` GitHub Release assets together with the image
digest and resolved manifest metadata. The image also carries BuildKit
SBOM/SLSA provenance referrers. This direct keyless-signing path does not depend
on GitHub Artifact Attestation storage, which is
[available to private repositories only on Enterprise Cloud](https://docs.github.com/en/actions/how-tos/secure-your-work/use-artifact-attestations/use-artifact-attestations).
The release workflow pins every third-party action, Cosign and Syft version,
runtime base, and image SBOM generator to an immutable version or digest.

The release commit timestamp normalizes the two platform image payloads.
BuildKit's SLSA statements correctly retain each real invocation time, so the
attested top-level index is not claimed to be byte-reproducible across separate
builders. Verify and deploy the one published digest; compare platform-manifest
digests when checking payload reproducibility.

The GHCR package must be publicly readable. On its first publication, confirm
the package is linked to the repository and set its visibility to public. The
image job logs out and performs an anonymous manifest read before the GitHub
Release job can run; if visibility is still private, make it public and rerun
the failed workflow jobs without moving the tag.

## Release Checklist

1. Prepare the release changes and move them from `Unreleased` into a dated
   version section, leaving an empty `Unreleased` section.
2. Run `make check`, review the diff, and commit the release preparation.
3. Confirm that the resulting intended release commit has a clean worktree,
   the configured maintainer identity, and project-specific branch, commit, and
   release metadata.
4. Run the exact-candidate gate and extract release notes:

```sh
VERSION=v0.3.0-alpha.32
make -s release-candidate-check VERSION="$VERSION"
make -s release-notes VERSION="$VERSION"
```

5. Run or dispatch the required exact-version native, WAL-G S3, and CNPG
   campaigns. Package the candidate evidence outside the source tree and run
   `make compatibility-audit` or inspect the overlay's JSON audit.
6. Inspect `dist/RELEASE_NOTES.md`, archive contents, checksums, CLI help,
   `pgdrill version` from the native archive, the verified OCI layout, the five
   latest integration artifact directories, and the extracted payload for
   host-local paths, unexpected identities, or other unrelated metadata.
7. If any source or release metadata changes after the gate, create a new
   commit and repeat steps 3 through 6 because commit metadata is part of every
   binary and report.
8. Create an annotated tag on the exact clean, tested commit:

```sh
git tag -a "$VERSION" -m "pgdrill $VERSION"
```

9. Push the release commit, wait for branch CI, then push the tag as a separate
   explicit publication action.
10. Wait for the archive-build, GHCR-image, and GitHub-Release jobs. Confirm that
    a prerelease is marked correctly and contains archives, checksums, SPDX
    SBOM, checksum/SBOM/image Sigstore bundles, image identity, and resolved
    image manifest metadata.
11. Download the published assets into a fresh directory, verify every archive
    against the signed checksum manifest, verify the SBOM and image signatures,
    run the native `pgdrill version`, anonymously resolve the image by digest,
    and confirm that the remote annotated tag dereferences to the exact tested
    commit.

Run from the checkout containing the trusted release tag of this edition:

```sh
VERSION="${PGDRILL_RELEASE_TAG:?Set the verified release tag including v}"
REPOSITORY=r314tive/pgdrill
if [ "$VERSION" = v0.3.0-alpha.33 ]; then
  REPOSITORY=r314tive/pgdrill-public
fi
NAME="${VERSION#v}"
COMMIT="$(git rev-list -n 1 "$VERSION")"
IDENTITY="https://github.com/$REPOSITORY/.github/workflows/release.yml@refs/tags/$VERSION"
ISSUER='https://token.actions.githubusercontent.com'
cosign verify-blob \
  --new-bundle-format=true \
  --bundle "pgdrill_${NAME}_checksums.sigstore.json" \
  --certificate-identity "$IDENTITY" \
  --certificate-oidc-issuer "$ISSUER" \
  --certificate-github-workflow-repository "$REPOSITORY" \
  --certificate-github-workflow-ref "refs/tags/$VERSION" \
  --certificate-github-workflow-sha "$COMMIT" \
  --certificate-github-workflow-trigger push \
  "pgdrill_${NAME}_checksums.txt"
cosign verify-blob \
  --new-bundle-format=true \
  --bundle "pgdrill_${NAME}_sbom.sigstore.json" \
  --certificate-identity "$IDENTITY" \
  --certificate-oidc-issuer "$ISSUER" \
  --certificate-github-workflow-repository "$REPOSITORY" \
  --certificate-github-workflow-ref "refs/tags/$VERSION" \
  --certificate-github-workflow-sha "$COMMIT" \
  --certificate-github-workflow-trigger push \
  "pgdrill_${NAME}_sbom.spdx.json"
cosign verify \
  --new-bundle-format=true \
  --certificate-identity "$IDENTITY" \
  --certificate-oidc-issuer "$ISSUER" \
  --certificate-github-workflow-repository "$REPOSITORY" \
  --certificate-github-workflow-ref "refs/tags/$VERSION" \
  --certificate-github-workflow-sha "$COMMIT" \
  --certificate-github-workflow-trigger push \
  "ghcr.io/r314tive/pgdrill-public:$VERSION"
```

## Tag Automation

`.github/workflows/release.yml` runs only for pushed `v*` tags. Before any
publication it verifies that:

- the tag is annotated and resolves to the checked-out commit
- the version is valid SemVer
- an exact non-empty changelog section exists
- the full release gate passes with the pinned compiler
- checksums and the native Linux archive are valid
- the checksum manifest and release SBOM are signed and re-verified
- the exact Linux archives produce a two-platform GHCR image
- the image digest passes native smoke, keyless-signature, and anonymous-read
  verification

The archive build job has read-only repository access plus only OIDC token
permission for keyless signing. A separate image job waits for that verified
bundle and alone receives `packages: write`. A final job receives both verified
bundles and gets `contents: write` solely to create the GitHub release. The
publish job deliberately does not check out the repository; it passes
`github.repository` to GitHub CLI through `GH_REPO` instead of relying on local
Git metadata. Prerelease tags are published as prereleases and are not marked
latest.

If a pushed tag fails before publication, fix the source and use the next
prerelease identifier. Do not silently retarget the failed tag.

## Field Validation

A green artifact release does not prove provider or Kubernetes compatibility.
For provider-facing releases, record at least one real `catalog list` or drill
run for the changed adapter. CNPG changes require the applicable disposable
live-cluster protocol drill. `release-candidate-check` supplies the controlled
local baseline; a production support claim still requires separately scoped
customer or field evidence.
