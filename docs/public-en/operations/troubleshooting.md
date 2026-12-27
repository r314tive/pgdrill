# Troubleshooting

## `pgdrill: command not found`

Check the exact path and identity:

```sh
command -v pgdrill
/usr/local/bin/pgdrill version
```

`sudo` may use a different secure path. Use an absolute binary path instead of
changing global `PATH` without need.

## Checksum failed

Do not extract or run the file. Confirm that archive and checksum carry the same
version string and were completely downloaded from the same versioned release
directory.

## `unknown field` or config rejected

The field is misspelled, misplaced, or inapplicable to the selected provider or
probe. Do not delete it blindly. Compare against `sample-config` and the
provider guide.

## Doctor failed

Start with the failed check's error, configuration reference and reason code.
The text view includes an action; `-format json` retains the same classification
as `checks[].attributes.reason_code` with its command evidence.

| Reason | What to inspect |
| --- | --- |
| `command_not_started` | Configured executable, execution account's `PATH`, execute permissions and working directory. The code alone does not prove the file is missing. |
| `command_timed_out` | Executable and environment before changing the per-command `doctor -timeout`. |
| `command_canceled` | Partial checks; rerun preflight before starting a drill. |
| `command_output_limit` | Executable or wrapper producing excessive version output. Truncated output is not a valid version check. |
| `command_failed` | Original error and linked command evidence under the same account and environment. |
| `version_rejected` | Required profile/range and exact native version. Use an admitted binary; never spoof version output or disable required checks. |

`binary_config_fields` names the executable settings to review. A shared `psql`
check can refer to both `target.psql_binary` and `probes[].binary`; changing the
target setting alone does not configure SQL probes. Probe presets use `PATH`
and cannot set `binary`. Use explicit probe definitions when per-tool paths are
needed.

These attributes may be absent in older results. Unknown or missing reason
codes do not change the check status; use its original error and evidence.
Configuration or local-path rejection before tool execution appears on stderr
and may have no doctor JSON object. Fix the reported setting before retrying;
do not delete a non-empty target or increase privileges blindly. No restore was
started by `doctor`, and a passed doctor result is not recovery proof.

## Catalog discovery

`catalog list` separates three outcomes:

- A valid empty catalog exits with `0` and reports that no backups were
  returned. Review repository selection and access; emptiness alone does not
  prove that retention removed a backup.
- A command failure reports its original error and a bounded diagnosis on
  stderr. The first non-empty stderr line from the failed provider command is
  shown after redaction. It is a clue, not a confirmed root cause.
- A rejected catalog means the command output or canonical metadata could not
  be accepted. Malformed output, duplicate IDs and incompatible metadata must
  not be treated as an empty catalog or a usable backup list.

On discovery or validation failure, stdout is empty even with `-format json
-evidence`; no partial catalog is exported. Discovery is not retried
automatically and no restore is started.

| Diagnosis | What to inspect |
| --- | --- |
| `command_not_started` | `provider.binary`, execution account's `PATH`, permissions and `provider.work_dir`. |
| `command_timed_out` | Provider logs and repository connectivity before increasing `provider.timeout`. |
| `discovery_interrupted` | Cancellation or parent deadline; no complete catalog was accepted. |
| `command_output_limit` | Excessive provider or wrapper output; a truncated catalog cannot be accepted. |
| `command_failed` | Original provider error under the same account and environment. Exit status alone does not distinguish credentials, network or retention problems. |
| `catalog_rejected` | Provider version/profile, output format and the specific metadata error. Do not edit metadata to bypass validation. |
| `discovery_failed` | Original error and provider configuration when command evidence does not establish a narrower cause. |

Repository selection is controlled by `provider.env` and native settings for
WAL-G; `provider.config_path`, `server` and `barman_profile` for Barman;
`provider.config_path`, `stanza` and `repo` for pgBackRest; and
`provider.backup_dir` and `instance` for pg_probackup. Use the native discovery
command only after checking these settings under the same execution account.

`available` is a status in provider metadata, not integrity or recovery proof.
If every listed backup is unavailable, investigate the provider status before
planning a restore. Do not substitute another backup when the recovery claim
requires an explicit ID.

## Insufficient space

Stop the drill. Do not delete production, backup, or unowned restore paths.
Collect `df`, mount, and size observations; move the target to a separately
prepared volume and start a new attempt.

## PostgreSQL does not start

Inspect provider restore evidence, server log, binary major version,
permissions, recovery settings, port conflict, and available WAL. Do not mask a
startup failure with unbounded readiness retries.

## Recovery stopped on missing WAL

Record the requested point, last replayed LSN or timestamp, and the provider
reference for the missing WAL. The recovery target remains failed or unknown
until the agreed point is reached.

## Probe failed

Distinguish:

- PostgreSQL connection failure;
- query execution failure;
- false boolean assertion;
- an amcheck corruption finding;
- dump or tool-version failure;
- probe timeout.

Do not weaken a required probe after the result without a new claim and config
revision.

## Policy is failed or unknown

Read the exact attempt's policy table, not just the number of passed probes.
`LIMIT` is the configured limit; `OBSERVED` is the recorded duration or boolean
observation, and `-` means absent. Interpret the observation together with
`BASIS`: it is not always a direct measurement of data loss.

| Basis | Meaning and next inspection |
| --- | --- |
| `missing_recovery_proof` | Recovery proof did not complete. Inspect the first failed stage, startup and required probe evidence. Starting PostgreSQL alone is not enough. |
| `backup_finish_lower_bound`, `backup_start_lower_bound` | Historical estimate from backup times. Data freshness is unproven. |
| `missing_backup_finish`, `missing_backup_start` | Required provider metadata is absent. Inspect the selected backup's catalog evidence and provider profile. Do not manufacture timestamps in the report. |
| `non_temporal_recovery_target` | An LSN, XID or named restore point has no verified wall-clock mapping for RPO. Treat the temporal claim as unproven; agree a separate timestamp recovery test if that fits the requirement. |
| `future_recovery_target`, `invalid_time_order` | The requested target or recorded timestamps cannot establish the duration relative to drill start. Inspect the configured target, timezone, clocks and original metadata; do not edit the retained result. |
| `monotonic_start_to_recovery_proof` | RTO uses elapsed time from drill start through the required probes. Read `recovery_elapsed_nanos` even if the UTC clock changed. |
| `drill_start_to_recovery_proof` | RTO is measured from drill start to completed recovery proof, not just the provider restore command. A failed verdict exceeded the agreed limit. |
| `drill_start_to_requested_recovery_time`, `drill_start_to_backup_finish` | The requested timestamp or selected backup age exceeded its configured limit. Review the policy and selected point against the requirement, not merely to obtain a pass. |
| `missing_cleanup_checkpoint`, `target_cleanup_checkpoint` | Failed or unknown cleanup requires [interruption and ownership inspection](failures.md), not automatic deletion or a new restore over the same directory. |

With `maximum_rpo: 15m`, both `latest` and `immediate` give `rpo=unknown`
without an observed interval even for a recent backup.

`not_configured` is different: that policy assertion was not required, so it
cannot be presented as a passed check. Changing policy creates a different
claim; retain the old result and review the new configuration before another
attempt. Never rewrite a verdict or disable a requirement just to pass.

## Report is missing

A missing report is not a pass. Inspect process exit, permissions, disk,
history events, and checkpoints. For an unknown mutation, follow the
[interruption procedure](failures.md).

## Cleanup failed

Do not delete the path manually. First prove that the executor is stopped, then
use a read-only `attempt recover` plan.

## What to send to support

- version, commit, and checksum;
- OS and architecture plus provider and PostgreSQL versions;
- minimal sanitized config fragment;
- exact command and exit code;
- report and failure stage;
- cleanup state;
- smallest reproducible sanitized output.

Do not send secrets, backup data, or unredacted reports.
