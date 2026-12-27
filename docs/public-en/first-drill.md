# First recovery drill

To try the tool without an existing repository, start with the
[local archive demo](local-demo.md) using synthetic data. The procedure below
is for a separately approved drill against your backup.

## 1. Record the recovery claim

Before execution, answer in writing:

- which cluster and backup provider are under test;
- how the backup is selected;
- which recovery point must be reached;
- which data checks are required;
- which RTO, RPO, and backup-age limits apply;
- where the disposable target is located;
- who accepts cleanup and the final result.

Without these answers, the report describes a technical experiment rather
than evidence for an agreed recovery-readiness claim.

## 2. Prepare directories

These Linux commands assume a dedicated, unprivileged `pgdrill` account and
group already exist. Verify with `id pgdrill`; create them through your normal
system provisioning if missing. The binary archive does not create accounts.
Do not substitute the source PostgreSQL account simply to avoid provisioning.

```sh
sudo install -d -o root -g pgdrill -m 0750 /etc/pgdrill
sudo install -d -o pgdrill -g pgdrill -m 0700 /var/lib/pgdrill/work/cluster-a
sudo install -d -o pgdrill -g pgdrill -m 0700 /var/lib/pgdrill/reports/cluster-a
sudo install -d -o pgdrill -g pgdrill -m 0700 /var/lib/pgdrill/history
```

`work_dir` must not be the source `PGDATA`, backup repository, shared
application path, or filesystem root.

## 3. Create a config

```sh
install -d -m 0700 "$HOME/.config/pgdrill"
pgdrill sample-config -provider wal-g \
  -output "$HOME/.config/pgdrill/cluster-a.yaml"
```

Choose `wal-g`, `barman`, `pgbackrest`, or `pg_probackup`. The command creates
only a private configuration file and refuses an existing destination. Check
`sample-config -h` when using an older archive. See
[configuration](configuration.md) for each starter's validation settings.

Edit the file before installing it. Replace the repository settings and set
the two paths below to match the directories from step 2:

```yaml
target:
  work_dir: /var/lib/pgdrill/work/cluster-a
report:
  path: /var/lib/pgdrill/reports/cluster-a/current.json
```

These are fields to change in the full file, not a replacement configuration.
Review the restored PostgreSQL role/database, executable paths, timeouts,
probes and recovery limits too. The sample SQL assertion is only a smoke test.
Supply credentials through the execution environment or the provider's secret
mechanism. Then install the reviewed configuration:

```sh
sudo install -o root -g pgdrill -m 0640 \
  "$HOME/.config/pgdrill/cluster-a.yaml" /etc/pgdrill/cluster-a.yaml
```

Run the remaining commands as the `pgdrill` execution account, with the same
provider environment and trusted executable paths that scheduled runs will use.
For an interactive Linux session, an authorized administrator can use
`sudo -u pgdrill -H /bin/bash`. Set up the reviewed environment in that shell;
do not assume `sudo` preserved credentials or `PATH` from the caller.
It also does not change the working directory. In the execution-account shell:

```sh
umask 077
cd /var/lib/pgdrill
```

Keep configured paths absolute. Diagnostic output below goes into the prepared
private report directory, not the administrator's current directory.

## 4. Run read-only preflight

```sh
pgdrill doctor -f /etc/pgdrill/cluster-a.yaml
```

`doctor` validates config, executables, and admitted version protocols. It does
not read the backup catalog, create a target, or start a restore.

Stop on the first failure. Do not bypass the version gate with a wrapper or
renamed binary.

## 5. Read the catalog

```sh
pgdrill catalog list \
  -f /etc/pgdrill/cluster-a.yaml \
  -format json \
  >/var/lib/pgdrill/reports/cluster-a/catalog.json
```

Check provider identity, backup IDs, status, timestamps, and the selection
boundary. Catalog discovery is read-only but accesses the real repository
through the provider CLI.
Stop if the command fails. Shell redirection can create an empty file before
the command runs; file existence alone does not establish a valid catalog.

## 6. Check target and capacity

- free space must cover restored data, WAL replay, and temporary provider files;
- reports and history must be outside the disposable work directory;
- port and process identity must not conflict with live PostgreSQL;
- cleanup must own only the current attempt's target.

## 7. Run the drill

```sh
run_id="cluster-a-$(date -u +%Y%m%d)"
attempt_id="${run_id}-$(date -u +%H%M%S)"
printf 'run-id=%s attempt-id=%s\n' "$run_id" "$attempt_id"

pgdrill run \
  -f /etc/pgdrill/cluster-a.yaml \
  -run-id "$run_id" \
  -attempt-id "$attempt_id" \
  -history-dir /var/lib/pgdrill/history
```

This command performs a physical restore and creates the target. Do not start a
second attempt on the same work and report paths.

### Observe from another session

`run` prints its summary when it finishes. While it runs, open another session
as the same execution account and use the IDs printed above:

```sh
pgdrill history show -store /var/lib/pgdrill/history \
  -attempt-id '<attempt-id>' '<run-id>'
```

The command reads saved stage events; it does not check whether the executor
is still running. A long provider command may produce no new stage event until
it finishes. There is no byte counter, ETA or heartbeat in this view. Repeat
the command to read newer events. A missing terminal report, even after a
`run_finished` event, is not proof of recovery or cleanup. Do not use an older
`current.json` as a progress indicator for this attempt.

To interrupt a foreground run, press Ctrl-C once and let cancellation and
cleanup finish. A repeated signal or forced kill can interrupt finalization.
For systemd-managed runs, use the stop procedure in
[Scheduling](operations/scheduling.md).

## 8. Accept or reject the result

```sh
pgdrill history show -store /var/lib/pgdrill/history -attempt-id "$attempt_id" "$run_id"
pgdrill report show /var/lib/pgdrill/reports/cluster-a/current.json
pgdrill history verify -store /var/lib/pgdrill/history
```

The variables refer to the invocation above. In a new shell, use the exact IDs
from its summary. An early failure can leave an older `current.json` unchanged
and no new history record. A successful report/history read or store
verification is not itself a successful drill; do not accept a different
attempt's report.

Accept the claim only when all of these are true:

- terminal status is `passed`;
- the correct backup and recovery target were selected;
- provider validation has the expected terminal status;
- all required probes passed;
- all required policy verdicts are `passed`;
- cleanup completed and, for this sample's delete policy, target absence is proven;
- report identity matches the same run, attempt, and config.

`unknown`, a missing report, or a skipped required check is not a pass.

## 9. Repeat manually

Before enabling a scheduler, complete two consecutive successful drills with
different attempt IDs and independently verify cleanup. One successful run
does not establish process stability.
