# Compatibility Evidence Matrix

`matrix.yaml` is the machine-readable source of truth for compatibility
evidence. Its current schema is `pgdrill.compatibility-matrix/v1`; the reader
retains compatibility with the pre-GA `v1alpha1` generation.

Evidence levels have intentionally narrow meanings:

- `fixture`: committed native output and contract tests; no tool-version claim
- `controlled`: lifecycle behavior against controlled executables or clients
- `field`: a dated external observation with exact component, pgdrill commit,
  PostgreSQL, and platform versions

An entry records demonstrated capabilities, not a blanket support promise. A
field entry represents one exact implementation, pgdrill commit, PostgreSQL,
platform, and recovery-target point; add another entry for another point.
Every entry must include limitations. Repository tests strictly decode the
matrix and resolve every file, Go test function, and Markdown heading
reference. Native-provider field entries must retain a passed drill report;
referenced reports are parsed and cross-checked against provider or target
identity, recovery target, date, PostgreSQL/tool versions, CNPG operator
version when applicable, pgdrill version, and full commit. Release packaging
repeats the same validation.

Field entries may also retain a typed `runtime_inventory` reference. It binds
the observed Linux target, container architecture, candidate archive name and
checksums, pgdrill version, and full commit. Entries that claim
`cross_architecture_functional` must include this evidence and prove that the
Docker daemon architecture differs from the executed Linux architecture. Such
an observation is functional evidence only, not native-hardware performance or
RTO evidence.

Entries claiming `s3_compatible_object_storage` must also retain typed runtime
inventory with an S3-compatible backend, endpoint, bucket, and network
topology. The drill report must prove a successful WAL-G `backup-fetch` with an
S3 prefix, custom endpoint, and path-style addressing while excluding
credential fields and filesystem storage from command evidence.

Add a native version only after retaining a completed real drill report. Add a
new field entry rather than widening an older observation to untested versions.
Run `make compatibility-summary` after a reviewed matrix change; the generated
README table aggregates exact field points and deliberately excludes fixture
and controlled evidence. Its version, platform, and target columns are sets,
not a supported cross-product; use the individual matrix entries for an exact
combination.

For a successful clean native matrix artifact, use the bounded importer rather
than copying the entire CI directory or editing 26 entries manually:

```sh
make compatibility-retain-native \
  NATIVE_ARTIFACT_ROOT=/path/to/extracted-artifact \
  NATIVE_ARTIFACT_NAME=compatibility-<run>-<attempt>-full-amd64 \
  NATIVE_CAMPAIGN=<stable-id> \
  NATIVE_EVIDENCE_OUTPUT=compatibility/evidence/<bundle> \
  NATIVE_RUN_URL=https://github.com/r314tive/pgdrill-public/actions/runs/<run>
make compatibility-summary
```

The importer requires the exact structured 12-cell positive definition, clean
campaign metadata, zero failures, one matching runtime inventory per cell,
valid latest and timestamp reports, the pinned Go toolchain, regular bounded
files, and an existing non-emulated template for every claimed exact protocol
point. It
retains only the evidence needed by the matrix and generates checksums. Raw
logs, repositories, database files, images, and private history stores remain
outside Git. WAL-G recovery records are decoded and validated as canonical
plan/result contracts, then tied to the interrupted attempt and successful
clean retry rather than accepted merely because three JSON files exist.

Use `make compatibility-audit CANDIDATE_COMMIT=<full> CANDIDATE_VERSION=<exact>`
to inspect one build identity. The source matrix is a historical registry. A
final release must additionally publish a checksummed and signed candidate
evidence overlay because evidence produced after a commit cannot be added to
that same commit without changing its identity.

Package the native part of that overlay outside the source tree with the same
inputs and `make compatibility-package-native`:

```sh
make compatibility-package-native \
  NATIVE_ARTIFACT_ROOT=/path/to/extracted-artifact \
  NATIVE_ARTIFACT_NAME=compatibility-<run>-<attempt>-full-amd64 \
  NATIVE_CAMPAIGN=<stable-id> \
  NATIVE_EVIDENCE_OUTPUT=/path/to/candidate-native-evidence \
  NATIVE_RUN_URL=https://github.com/r314tive/pgdrill-public/actions/runs/<run>
```

The output is a self-contained directory with bundle-relative evidence
references, `matrix.yaml`, text and JSON candidate audits, and `SHA256SUMS`.
It is not by itself a complete release-evidence asset: WAL-G S3 and CNPG
observations must be added for the same exact identity, then the complete
artifact must be archived, signed, published, and independently verified.
An overlay matrix can be audited directly with
`COMPATIBILITY_MATRIX=/path/to/overlay/matrix.yaml` and
`COMPATIBILITY_REPOSITORY_ROOT=/path/to/overlay` make variables.
