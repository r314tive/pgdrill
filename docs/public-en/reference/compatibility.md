# Compatibility

## Reading the table

One row aggregates exact retained field observations. It is not a continuous
range or a cross-product of all listed values. For example, PostgreSQL 17 and
18 entries do not prove every intermediate combination of provider,
architecture, storage, and recovery target.

The table below is checked automatically against exact `field` entries in
`compatibility/matrix.yaml`. Field points count separate observations, not
permitted cross-product combinations.

<!-- public-compatibility-summary:start -->
| Adapter or target | Exact implementation versions | Exact PostgreSQL versions | Platforms | Recovery targets | Field points | Last observed |
| --- | --- | --- | --- | --- | ---: | --- |
| WAL-G provider | `3.0.7`, `3.0.8` | `14.23`, `15.18`, `16.14`, `17.10`, `18.3`, `18.4` | `linux/amd64`, `linux/arm64` | `latest`, `timestamp` | 32 | 2026-08-12 |
| Barman provider | `3.13.3`, `3.19.1` | `17.10`, `18.3`, `18.4` | `linux/amd64`, `linux/arm64` | `latest`, `timestamp` | 15 | 2026-08-12 |
| pgBackRest provider | `2.55.1`, `2.58.0`, `2.59.0` | `17.10`, `18.3`, `18.4` | `linux/amd64`, `linux/arm64` | `latest`, `timestamp` | 17 | 2026-08-12 |
| pg_probackup provider | `2.5.15`, `2.5.16` | `17.10`, `18.3`, `18.4` | `linux/amd64`, `linux/arm64` | `latest`, `timestamp` | 15 | 2026-08-12 |
| CloudNativePG target | `1.26.0`, `1.26.3`, `1.29.2` | `15.13`, `15.17` | `linux/amd64`, `linux/arm64` | `latest` | 3 | 2026-07-28 |
<!-- public-compatibility-summary:end -->

This table is an overview. For one combination, inspect the source matrix entry
and its limitations. The distribution contract is additionally bound to
version, commit, MANIFEST or SBOM, release evidence, and the agreed evaluation
scope.

WAL-G 3.0.7 appears only as a historical observation using the
`current_cluster` scope. That scope checks the source cluster and repository,
not the selected backup. A current passed canonical report requires
selected-backup validation, so the positive release campaign starts at WAL-G
3.0.8.

## Evidence levels

| Level | What it proves |
| --- | --- |
| Fixture | A parser or mapper handled retained representative output. |
| Controlled integration | The real tool passed in a disposable test topology. |
| Field observation | A real exact-version and topology drill was retained and reviewed. |
| Customer pilot | An exact customer boundary was tested against an agreed claim. |
| Supported | A published artifact, support policy, and contractual boundary exist. |

A higher level does not transfer automatically to an adjacent version.

## Paths outside the field table

Some parser-only or read-only compatibility utilities exist for examining old
protocols, but they are not recovery workflows. In particular, the
`legacy_2_4_recovery_only` profile does not build a restore plan and rejects
`pgdrill run`. This path creates no recoverability claim and does not expand
the table above.

## Protocol range and support range

Doctor may admit a version range when the command protocol is known. This is a
technical admission gate, not a promise that every version in that range has
field compatibility.

## Adding a version

Expanding the matrix requires:

1. exact provider, PostgreSQL, and platform identity;
2. an immutable pgdrill candidate;
3. native catalog and validation;
4. physical latest or PITR restore for the claimed scope;
5. probes, policy, and cleanup;
6. retained sanitized evidence;
7. review that the observation does not imply more than it proved.
