# Versioned WAL-G reads

A native local drill can pin an S3 snapshot and record the complete objects
served to WAL-G. Use this profile on an isolated executor with WAL-G 3.0.8.
The ordinary cloud profile still identifies only the configured route.
FILE snapshot verification, managed drills and other cloud APIs use separate
contracts and cannot supply this proof.

## Trust and access

Use a fresh private network namespace for each attempt. Only the trusted
executor, its WAL-G and PostgreSQL processes and any trusted local relay may
share it. The gateway listens on **127.0.0.1:18765** without client
authentication. Another process there could read backup data or create
misleading traffic. Keep control of the target directory and the binaries.

The upstream interface is an unsigned path-style HTTPS GET to
`/<bucket>/<key>?versionId=<escaped version>`. For private storage provide
a trusted read-only relay that authenticates to S3 and preserves the exact
version query, response version and bytes. HTTP is allowed only on IPv4
loopback (use another port). Never expose a private bucket for this purpose.
The relay is part of the trust boundary. pgdrill supplies inert credentials
to the local SDK and forwards no client credentials. Use a clean environment
without cloud profiles, session tokens, endpoint overrides or prefetch paths.

## Before the drill

Independently retain the exact inventory file and its SHA-256 before running.
Obtain version IDs and checksums from a trusted source at archival time.
Keep the inventory and the trust record outside the executor's writable stores.
A fresh listing from a suspect bucket cannot establish the expected bytes.
The inventory defines what WAL-G sees, including discovery and missing keys.
Include metadata, backup dependencies, history and WAL through the target.

One illustrative entry follows. An actual restore needs the full selection.

```json
{
  "schema_version": "pgdrill.object-inventory/v1",
  "endpoint": "https://relay.example.org",
  "bucket": "fixture",
  "prefix": "main",
  "objects": [
    {
      "key": "main/wal_005/000000010000000000000003.lz4",
      "version_id": "v1-00010",
      "size": 1,
      "sha256": "sha256:2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881",
      "modified": "2026-01-01T12:00:00Z"
    }
  ]
}
```

Use strictly increasing byte order by full key, one version per key.
Keys use ASCII letters, digits, dot, underscore, slash and hyphen in clean
relative paths. Version IDs use visible ASCII and exclude `null`. Both are
limited to 1024 bytes. The inventory limit is 16 MiB and 30,000 entries.
Every entry requires an explicit integer `size`, including zero for an empty object.
Objects can be up to 1 GiB each. Allow 2 GiB of disposable staging space
in addition to the restored cluster. The transfer log allows 30,000 entries
and 8 MiB of compact JSON.

Set `provider.object_inventory_digest` to `sha256:` followed by the lowercase
hex digest of the raw inventory file, including its final newline if present.
Set `provider.env.WALG_S3_PREFIX` to the corresponding URI, here
`s3://fixture/main`. Retain the same configuration for attempt recovery.

```sh
pgdrill run -f drill.yaml -object-inventory inventory.json -object-receipt receipt.json
pgdrill report objects -inventory inventory.json -receipt receipt.json report.json
```

Use a new receipt path. The optional export follows the durable decision.
Verification requires the inventory and exactly one external reference.
Keep the original receipt separately, or regenerate it from the independently
retained [terminal digest](report-format.md#offline-proof-identity).

```sh
pgdrill report objects -inventory inventory.json -report-digest "$REPORT_DIGEST" report.json
```

Both forms write the canonical receipt to stdout on success. A changed
report, unknown field or reordered completion fails verification. Concurrent
reads can overlap and share a completion time within a phase. A transfer
must belong to exactly one command or recovery window.

Anyone able to replace
all of the evidence can recompute its unkeyed hashes. The files include
object names and versions, so restrict access.

## What a pass establishes

LIST and HEAD are synthesized locally. Absent keys return 404. Each admitted
GET requires a full successful response with one matching version header,
the expected size and SHA-256 before forwarding. A mismatched response or
incomplete transfer prevents a pass even if a later request succeeds.
The report records completed transfers in gateway completion order including
repeats. At least one selected backup partition must be transferred during
backup-fetch and a full WAL segment during recovery before the SQL observation.
The gateway drains before user probes.

This proves what the gateway flushed to its client under the isolation
assumption. It cannot show which bytes WAL-G parsed or PostgreSQL replayed,
whether every object in storage was inventoried, or whether the selected
version is the latest. Check recovery and source freshness separately.
