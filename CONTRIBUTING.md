# Contributing

We welcome patches, reproducible bug reports and compatibility observations.
For a change to the recovery protocol, include the failure case it addresses
and a regression test. See [SUPPORT.md](SUPPORT.md) for the evaluation scope.

## Development Setup

Install the Go release listed in `.go-version`, then run:

```sh
make check
```

`make check` does not rewrite files. Use `make format` before committing when
formatting is required. Release-process changes should also pass with
ShellCheck installed after the intended source has been committed, because
release artifacts require a clean exact-commit checkout:

```sh
make -s release-check VERSION=v0.0.0-dev
```

Use `make docs-check` while editing Markdown. It rejects missing, absolute, or
repository-escaping local links and also protects the self-contained release
documentation bundle. The repository link check reads working-tree files;
the packaged-link check reads immutable blobs from the Git index, just like
the release builder. Stage the intended documentation changes and rerun
`make docs-check` before committing. An unstaged pass does not validate the
new bundle. Keep links from packaged documents inside the bundle; refer to
maintainer-only source paths explicitly when the target is not shipped.

`make clean` removes only reproducible build output,
test caches, Terraform provider caches, and generated plans; it deliberately
preserves `.notes`, compatibility evidence, Terraform state, and local
variable files.

Changes to the external operator documentation must update the Russian source
under `docs/public` and the matching English source under `docs/public-en` in
the same commit. Keep headings and executable examples structurally identical;
translate explanatory prose, not command semantics. Register every route and
its repository fact sources in `docs/public-docs-manifest.yaml`, then run:

```sh
make public-docs-check
```

That gate checks the public documentation boundary, route and asset
parity, local links, selected canonical claims, and both strict MkDocs builds.
Review the generated site on desktop and mobile with `make public-docs-serve`
before publication. The publication and rollback boundary is documented in
`docs/publication.md`.

Adversarial changes to parsers, canonical models, evidence, persistence, or
recovery ownership should also use the reproducible quality gates:

```sh
make coverage
make stress STRESS_COUNT=10 STRESS_TIMEOUT=20m
make fuzz FUZZ_TIME=30s FUZZ_PARALLEL=4
make torture FUZZ_TIME=30s FUZZ_PARALLEL=4 STRESS_COUNT=10 STRESS_TIMEOUT=20m
```

`make check` includes the pinned `staticcheck` analyzer. Run
`make security-check` separately when network access is available; it queries
the current Go vulnerability database and is also scheduled in GitHub Actions.
The vulnerability scan is deliberately not part of the deterministic local or
release gate because an unavailable or changing external database must not make
an otherwise reproducible candidate nondeterministic.

`make coverage` uses `-coverpkg=./...`, so shared conformance and integration
tests contribute to the packages whose behavior they execute. Go appends one
profile fragment per test binary; with `-coverpkg` that repeats the same source
blocks. The target therefore canonicalizes the raw profile with the maintained
`golang.org/x/tools/cover` parser before calculating the committed total
statement floor. `COVERAGE_RAW_PROFILE` and `COVERAGE_PROFILE` default to
ignored `.cache` paths and retain the raw input and canonical union for local
inspection. Raise the floor only with tests that assert behavior; branch
execution without a meaningful oracle is not evidence of correctness. `make fuzz` runs each parser or validator target separately
because the Go fuzz driver permits one target per process, and bounds worker
parallelism independently of host CPU count. Semantic fuzz inputs are capped
at 256 KiB so random size growth does not replace invariant checking with an
accidental load test; production size boundaries have deterministic tests. A
campaign uses and resets the repository-local `FUZZ_CACHE`, avoiding stale
generated corpus from changing later campaign cost or shutdown behavior.
`STRESS_TIMEOUT` is an explicit finite package timeout and should be increased
alongside unusually large `STRESS_COUNT` values. A minimized failing corpus
belongs in `testdata/fuzz` only after the failure is reproduced, understood,
and either fixed or documented as an accepted limitation.

Changes to native provider discovery, validation, restore planning, the local
target, probes, policy evaluation, or cleanup should also run the real
disposable paths when Docker is available:

```sh
make test-integration-walg
make test-integration-barman
make test-integration-pgbackrest
make test-integration-pgprobackup
make test-integration-native
make test-integration-cnpg
```

`make release-check` runs ShellCheck across both `demo/` and
`test/integration/`. `make integration-check` remains the narrower shell gate
for integration scripts. Integration output is intentionally ignored and does
not become a compatibility claim without a separate reviewed evidence update.

The full native matrix is defined once in
`test/integration/native-matrix.tsv`. After a successful clean GitHub Actions
run, `make compatibility-retain-native` can validate and retain the bounded
report/runtime subset; run `make help` for the required variables. Review the
generated field note, limitations, checksums, matrix diff, and secret scan
before committing. Use `make compatibility-audit` with an exact version and
full commit to show what that build identity still lacks. Historical evidence
from the same source commit but another version string does not close a release
gate. For an exact candidate, use `make compatibility-package-native` to keep
the self-contained checksummed overlay outside the source commit. That native
directory is only one input to the eventual signed release-evidence asset; it
does not replace exact-candidate WAL-G S3, CNPG, repeated-run, review, or pilot
gates.

The native Windows CI lane compiles the complete Go test graph without running
the POSIX-oriented provider fixtures, then executes the Windows file-lock/DACL
and identity-bound recovered-process tests. This is a portability gate, not a
claim that provider drills are supported on Windows.

Release-candidate owners should use the clean-tree aggregate gate:

```sh
make -s release-candidate-check VERSION=v0.3.0-alpha.1
```

It builds and verifies the non-published Linux amd64/arm64 OCI layout in
addition to all deterministic archives and live disposable drills. Packaging
changes may run the narrower gate after `release-artifacts`:

```sh
make -s container-check VERSION=v0.3.0-alpha.1
make -s container-smoke VERSION=v0.3.0-alpha.1
```

## Engineering Rules

- Keep the control plane in Go. Shell is a compatibility boundary for external
  tools and operator environments.
- Normalize provider output into `internal/model`; do not leak native JSON
  shapes into the core engine.
- Execute commands through `internal/command` so timeout, redaction, raw adapter
  output, and structured exit evidence remain consistent.
- Add sanitized fixtures for every provider output shape that changes parsing.
- Run new providers and restore targets through the reusable suites in
  `internal/testkit/conformance`; implementation-specific tests remain
  required for native command semantics.
- Update `compatibility/matrix.yaml` without promoting fixture evidence to a
  version claim. Exact versions belong only in a retained field observation.
- Keep developer integration systems under `test/integration`, operator-facing
  presentation infrastructure under `demo`, and immutable reviewed claims under
  `compatibility/evidence`.
- Preserve provider-scoped backup IDs and explicit cleanup evidence.
- Treat report JSON as a versioned consumer contract. Follow
  `docs/report-format.md` for compatibility changes.
- Never commit repository credentials, connection secrets, or unredacted
  production evidence.
- Keep tracked files and publication-facing Git or release metadata
  project-specific. Use the configured maintainer identity and neutral
  product, component, or issue names.

## Pull Requests

Only submit work you have the right to contribute. Unless you explicitly
state otherwise, contributions intentionally submitted for inclusion are
under [Apache License 2.0, section 5](LICENSE). Identify third-party code and
its terms in the pull request. Discuss large changes before implementing them.

Keep commits cohesive and include:

- focused tests for behavior changes
- documentation for user-visible behavior
- an `Unreleased` changelog entry when the change affects users, operators, the
  CLI, configuration, reports, release artifacts, or compatibility
- an explicit note when live provider or Kubernetes validation was not possible

For substantial interface or canonical-model changes, open an issue first so
the compatibility cost can be discussed before implementation.
