# Doctor And Preflight

`pgdrill doctor` is a read-only environment preflight. It loads the same strict
YAML or JSON config as the execution commands, derives the external executables
that the selected target will use, and runs a bounded native version command for
each distinct binary.

Provider, restore-check, and expanded probe semantics are validated while the
requirements are built. Invalid required fields, profiles, modes, or named args
therefore fail before any version command is started. This is the same
construction contract used by catalog and drill execution.

`pgdrill run` and `pgdrill target verify` execute the same checks automatically
and retain them in the standard drill report. Doctor is the standalone,
non-mutating way to inspect that preflight before scheduling a drill.

```sh
pgdrill doctor -f pgdrill.yaml
pgdrill doctor -f pgdrill.yaml -format json
pgdrill doctor -f pgdrill.yaml -timeout 10s
```

## Scope

For `target.type: local`, doctor requires a complete drill config and checks:

- the local work directory preconditions without creating or modifying it
- the selected provider client
- `postgres`
- `psql` for recovery-target proof
- `pg_verifybackup` when restore verification is enabled
- every client required by the expanded probe list

For `target.type: kubernetes`, doctor follows the implemented CNPG target
verification path and checks:

- `kubectl` in client-only mode

Provider configuration is not checked for the Kubernetes target because
`pgdrill target verify` restores from a CNPG `Backup` resource and does not call
the configured provider adapter. The unimplemented `container` target fails
preflight explicitly. Probe semantics are still validated before the client-only
`kubectl` check, but their binaries are paths inside the future restored
`postgres` container and cannot be executed by read-only doctor.

After a CNPG instance becomes Ready, `pgdrill target verify` runs a second
preflight through `kubectl exec` inside that pod. It captures each configured
probe client's native version before executing any database probe. A failure in
this post-ready phase fails the drill and still follows normal evidence capture
and owned-resource cleanup.

Probe presets are expanded before requirements are calculated. Repeated uses of
the same tool, binary, arguments, working directory, and environment are merged
into one command while preserving the list of components that depend on it.
Requirements that would execute under different environments remain separate.

Provider profiles may also attach a bounded native-version constraint. Doctor
currently enforces WAL-G `wal_verify.selected_backup` as `>=3.0.8,<4.0.0`,
WAL-G `wal_verify.current_cluster` as `>=3.0.7,<4.0.0`, Barman `modern_json` as
`>=3.12.0,<4.0.0`, and Barman `legacy_2_4_recovery_only` as
`>=2.4.0,<2.5.0`, and selected-backup pgBackRest `verify` as `>=2.55.0`.
An unparseable or out-of-range version is a failed check even
when the version command exits zero. The JSON check records `version_profile`,
`version_constraint`, and the normalized three-part version when parsing
succeeds. These are command-protocol admission rules, not field-validation
claims.

## Read-Only Boundary

Doctor does not discover backup catalogs, contact PostgreSQL, query the
Kubernetes API, create resources, or test credentials. A passing result means:

- the config is accepted for the implemented target path and the local work
  directory, when selected, is currently safe to prepare
- every executable in doctor's target-local scope can be started
- every native version command in that scope exits successfully within the
  timeout
- requested and resolved executable paths, output, timing, and exit status were
  captured as redacted command evidence

For Kubernetes this means only local `kubectl`; it does not prove the probe
binaries exist in a future restored image. Doctor also does not prove repository
access, WAL continuity, restore correctness, PostgreSQL startup, probe success
against a server, or production compatibility. Those claims require provider
checks and a completed restore drill.

The version invocations follow the upstream command contracts: WAL-G and Barman
use `--version`; pgBackRest and pg_probackup use their `version` commands;
PostgreSQL client/server binaries use `--version`; and kubectl uses
`version --client --output=json`. See the upstream references for
[WAL-G](https://wal-g.readthedocs.io/),
[Barman](https://docs.pgbarman.org/release/3.12.0/user_guide/commands.html),
[pgBackRest](https://pgbackrest.org/command.html),
[pg_probackup](https://postgrespro.github.io/pg_probackup/),
[PostgreSQL clients](https://www.postgresql.org/docs/current/reference-client.html),
and [kubectl](https://kubernetes.io/docs/reference/kubectl/generated/kubectl_version/).

## Output Contract

Text is the default operator view. JSON output uses the schema identifier:

```text
pgdrill.doctor/v1
```

The top-level object identifies the pgdrill build, cluster, effective provider,
and target, then contains `status`, timestamps, normalized checks, and the
redacted command evidence supporting each check. A missing binary, timeout, or
non-zero version command produces `status: failed`, but doctor continues through
the remaining tools. Cancellation produces the partial result with
`status: aborted`.

Text output includes the check's scope, the next inspection step, and guidance
for each failed tool. It does not suggest that a passed doctor result proves
backup health. Local success leads to catalog review; Kubernetes client success
still requires cluster-side access and resource review.

New checks may carry these additive `attributes` in the existing schema:

- `binary_config_fields`: comma-separated configuration references for the
  executable. Merged checks retain each reference once. `probes[].binary`
  applies to explicit probe entries; presets use `PATH` and reject `binary`.
  Expand a preset into explicit probe definitions if per-tool paths are needed.
- `reason_code`: present on a failed version check, classified at the failure
  site from command status or the version gate, never guessed from error text.

| Reason | Observation | Operator action |
| --- | --- | --- |
| `command_not_started` | The command could not start, including invocation rejection | Check the configured executable, execution account's `PATH`, permissions and working directory. This code alone does not distinguish a missing file from a permission failure. |
| `command_timed_out` | The version command exhausted its timeout | Inspect the executable and environment before changing the per-command `doctor -timeout`. |
| `command_canceled` | The version command was interrupted | Inspect the partial result and rerun preflight before a drill. |
| `command_output_limit` | Version output exceeded the runner's capture limit | Inspect the executable or wrapper. Do not accept truncated output as a valid version check. |
| `command_failed` | Other execution or capture failure, including a nonzero exit | Review the original error and linked command evidence under the same account and environment. |
| `version_rejected` | A successful command returned an unparseable or out-of-range version | Compare `version_profile` and `version_constraint` with the executable. Use an admitted binary, never spoof output or disable required checks. |

Older reports may omit these attributes. Readers must retain the original
status, message and evidence when the reason is absent or unknown; lack of a
reason is not a pass. Config and local-path errors raised before tool execution
are reported on stderr without a completed doctor JSON object. No diagnostic
automatically installs tools, modifies paths or credentials, or repeats a restore.

Exit codes match the rest of the CLI:

- `0`: every tool check passed
- `1`: invalid config or one or more tool checks failed
- `2`: invalid CLI usage
- `130`: interrupted or canceled
