# Reports and evidence

## Terminal report

The JSON report is the primary result. Logs help diagnosis but must not replace
a validated report.

```sh
pgdrill report show /var/lib/pgdrill/reports/cluster-a/current.json
```

The text summary separates the recorded status from its scope. `Not set` lists
policy assertions explicitly recorded as `not_configured`; `none recorded` is
not proof that a historical report covered every policy. Missing policy data
is shown as `not recorded`. `Cleanup` shows the recorded cleanup-policy verdict
and basis, not a new assessment of the filesystem. Successful configured
teardown may retain data according to the target settings; it does not mean
every restored file was deleted.

Reports from older recognized schemas carry a `Historical schema` notice.
Reading them does not upgrade their proof to current engine requirements.
`report show` returns `0` when it reads and displays a valid report, even when
the recorded drill failed. Use the report's `status` for automation, not the
display command's exit code. Reading applies the schema's validation rules,
including policy consistency checks where required. The text view renders
stored verdicts and does not rerun the drill.

Inspect:

- schema version;
- pgdrill version and commit;
- run and attempt IDs;
- config and spec digest;
- provider identity and selected backup;
- recovery target and observed recovery point;
- command evidence and truncation flags;
- probe reports;
- policy verdicts;
- operation checkpoints;
- cleanup evidence;
- terminal status and failure stage.

## Metrics

Prometheus text is exported from an already persisted report:

```sh
pgdrill report metrics /var/lib/pgdrill/reports/cluster-a/current.json
```

Alerting should cover:

- non-zero process exit;
- missing terminal report;
- failed or aborted status;
- a required unknown policy verdict;
- stale last successful drill;
- unresolved cleanup or attempt recovery.

## History

History is enabled explicitly:

```sh
pgdrill run \
  -f /etc/pgdrill/cluster-a.yaml \
  -run-id cluster-a-20260818 \
  -attempt-id cluster-a-20260818-a1 \
  -history-dir /var/lib/pgdrill/history

pgdrill history list -store /var/lib/pgdrill/history
pgdrill history show -store /var/lib/pgdrill/history -attempt-id cluster-a-20260818-a1 cluster-a-20260818
pgdrill history verify -store /var/lib/pgdrill/history
```

A run ID groups one logical check. Every physical execution has a unique
attempt ID. A scheduler retry must create a new attempt ID.

For an attempt with a terminal report, `history show` includes its build
identity, provider, selected backup, target, requested recovery point and proof
time. Its policy table shows the same required flags, limits, observations,
bases and messages as `report show`. These values belong to that attempt;
an unfinished attempt does not inherit them from an earlier success.
The recovery summary includes `timeline` and `inclusive` when explicitly
recorded. Omitted options are not filled with inferred defaults, and the
requested point must not be confused with a new observation of the server.

`unknown` means the recorded evidence is insufficient for a configured policy,
not that the measured value was zero or that the backup is necessarily broken.
A required unknown verdict prevents a pass. See
[policy diagnosis](operations/troubleshooting.md#policy-is-failed-or-unknown)
before changing a limit or repeating a restore.

## Artifacts

Large evidence may be retained separately by content digest, with immutable
references in the report.

```sh
pgdrill artifact verify \
  -store /var/lib/pgdrill/reports/cluster-a/current.json.artifacts \
  -history-store /var/lib/pgdrill/history
```

Verification must use the complete history scope; otherwise garbage collection
may not see a live reference.

## Retention

`history prune` and `artifact gc` first produce a dry-run plan. Mutation
requires its exact `sha256:` digest through `-confirm`. If the store changes,
discard the old plan and build a new one.

## Sensitivity

Redaction reduces risk, but a report remains potentially sensitive. Review
before publishing:

- repository or object names;
- cluster and namespace identifiers;
- command output;
- SQL results;
- customer paths;
- topology and timing details.
