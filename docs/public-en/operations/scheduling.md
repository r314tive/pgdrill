# Scheduling and maintenance

Use a dedicated Linux execution host and account. Complete two consecutive
manual drills with accepted policy and cleanup results before enabling any
schedule. The examples below require systemd; a binary's compatibility with an
older Linux distribution does not establish compatibility with these unit
settings. Validate the units on the intended host.

## Identify the result of each invocation

`run-id` identifies one logical occurrence; `attempt-id` identifies one physical
execution. With neither flag supplied, the CLI creates distinct identities for
each invocation. An external scheduler can assign one run ID per occurrence
and a new attempt ID for each retry. Never put fixed IDs in a recurring unit.

Run the reviewed configuration as the execution account, with the environment
from [the first-drill procedure](../first-drill.md):

```sh
pgdrill run -f /etc/pgdrill/cluster-a.yaml -history-dir /var/lib/pgdrill/history
```

Inspect the exit status and summary before the next run. Repeat only after
accepting the first result. Check the retained identities:

```sh
pgdrill history list -store /var/lib/pgdrill/history -limit 10
pgdrill history show -store /var/lib/pgdrill/history -attempt-id '<attempt-id>' '<run-id>'
pgdrill history verify -store /var/lib/pgdrill/history
```

Substitute IDs from that invocation's summary, not an arbitrary last successful
row. `history list` is newest-first and bounded; it is not a record of every
scheduler invocation. Configuration/preparation failures can occur before an
engine attempt exists and therefore leave no new history record.

`current.json` is a replaceable report destination, not a freshness guarantee.
After an early failure, the previous report may remain unchanged. Compare its
`id`, `attempt_id`, `cluster`, `spec_digest` and start/finish timestamps with
the expected invocation and configuration. Neither file existence, mtime,
`history verify` nor a successful `report show` command proves a fresh passed
drill. Use the immutable report for the exact attempt in history; inspect
scheduler logs when an expected attempt is absent.

## Install the service

The archive contains `examples/scheduling/pgdrill-cluster-a.service`:

```ini
[Unit]
Description=pgdrill recovery readiness check for cluster-a
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
User=pgdrill
Group=pgdrill
UMask=0077
WorkingDirectory=/var/lib/pgdrill
EnvironmentFile=/etc/pgdrill/cluster-a.env
ExecStart=/usr/local/bin/pgdrill run -f /etc/pgdrill/cluster-a.yaml -history-dir /var/lib/pgdrill/history
TimeoutStartSec=12h
TimeoutStopSec=30min
KillMode=mixed
KillSignal=SIGTERM
Restart=no
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=true
ProtectSystem=strict
ReadWritePaths=/var/lib/pgdrill
```

Keep the config, report, work and history paths aligned with
[the first-drill layout](../first-drill.md). All configured paths should be
absolute; `WorkingDirectory` also makes relative paths deterministic.
Provision `/etc/pgdrill/cluster-a.env` as a root-owned `0600` environment file,
even if empty. It uses systemd environment-file syntax, not a shell script:
no `export`, command substitution or shell profile. Set the required `PATH`
or use explicit binary paths, including paths for individual probes.
Do not assume the administrator's environment reaches the service.

Credentials can use the reviewed provider-native mechanism or this private
environment file. Do not put them in the unit or repository. `ProtectHome`
hides home directories and `PrivateTmp` changes the temporary-file namespace;
move required credentials and durable state to deliberate paths, rather than
disabling all hardening. Native validation may need metadata and lock writes
inside the provider catalog as well as separate log/cache writes; see
[provider requirements](../providers.md). The example's `ReadWritePaths` grants
none outside `/var/lib/pgdrill`. Add only separately approved paths and verify
their ordinary ownership/permissions too: systemd does not grant filesystem
access that the execution account lacks.

`TimeoutStartSec` bounds the full oneshot invocation, not only PostgreSQL
startup. `RuntimeMaxSec` is not a substitute for oneshot services.
`TimeoutStopSec` provides a separate shutdown/finalization budget. The example's
12 hours and 30 minutes must be reviewed against enabled operations and storage
behavior; they are not guaranteed worst-case limits.
[systemd service timeouts](https://github.com/systemd/systemd/blob/v256/man/systemd.service.xml)

`KillMode=mixed` initially signals pgdrill, allowing the engine to cancel child
commands and perform owned cleanup. Remaining processes can be forcibly killed
when the main process exits or the stop deadline expires. This is containment,
not proof of cleanup. A forced termination requires inspection and, where
applicable, [attempt recovery](failures.md).
[systemd process termination](https://github.com/systemd/systemd/blob/v256/man/systemd.kill.xml)

For initial installation, run from the extracted archive directory:

```sh
sudo install -o root -g root -m 0644 examples/scheduling/pgdrill-cluster-a.service /etc/systemd/system/pgdrill-cluster-a.service
sudo systemd-analyze verify /etc/systemd/system/pgdrill-cluster-a.service
sudo systemctl daemon-reload
sudo systemctl start --no-block pgdrill-cluster-a.service
systemctl show pgdrill-cluster-a.service -p ActiveState -p SubState -p Result -p ExecMainStatus -p InvocationID -p ExecMainStartTimestamp -p ExecMainExitTimestamp
sudo journalctl -u pgdrill-cluster-a.service --since today --no-pager
```

A oneshot normally returns to `inactive` after finishing; this alone is not an
error. Wait for completion, correlate the invocation with its report/history,
and accept cleanup before enabling a schedule. Neither `Restart=always` nor
automatic retry-on-failure is used.

`start --no-block` confirms only that systemd accepted the start request, not
that the drill succeeded. `systemctl show` is a live-state snapshot, not a
durable execution record. After an inactive unit is unloaded, fields such as
`InvocationID`, exit status and timestamps can be empty or reset. A later
`Result=success` with no execution identity does not prove a completed drill.
Retain the journal and match its `ID` and `Attempt` summary lines to history.
[systemd unit state retention](https://github.com/systemd/systemd/blob/v252/man/systemd.unit.xml)

To inspect a completed invocation, locate its `_SYSTEMD_INVOCATION_ID` in the
verbose journal, then use that exact value:

```sh
sudo journalctl -u pgdrill-cluster-a.service --since today --output=verbose --no-pager
sudo journalctl _SYSTEMD_INVOCATION_ID='<invocation-id>' --no-pager
```

The systemd invocation ID is not the pgdrill run or attempt ID. The filtered
view contains process messages; retain the unit journal too for manager-side
start, timeout and stop diagnostics. If required journal entries have expired,
report that correlation is unavailable instead of accepting an old report.

## Choose one schedule

The archive's `examples/scheduling/pgdrill-cluster-a.timer`:

```ini
[Unit]
Description=Run pgdrill for cluster-a weekly

[Timer]
OnCalendar=Sun *-*-* 02:00:00 UTC
Persistent=true
RandomizedDelaySec=15m

[Install]
WantedBy=timers.target
```

`Persistent=true` can cause a catch-up invocation after activation or downtime.
It does not replay every missed occurrence. A trigger does not start a second
copy of an already running service; it does not queue one drill for every
missed tick. Do not use `RemainAfterExit=true`.
[systemd timer behavior](https://github.com/systemd/systemd/blob/v256/man/systemd.timer.xml)

After the service test passes:

```sh
sudo install -o root -g root -m 0644 examples/scheduling/pgdrill-cluster-a.timer /etc/systemd/system/pgdrill-cluster-a.timer
sudo systemd-analyze verify /etc/systemd/system/pgdrill-cluster-a.service /etc/systemd/system/pgdrill-cluster-a.timer
sudo systemctl daemon-reload
sudo systemctl enable --now pgdrill-cluster-a.timer
systemctl list-timers --all pgdrill-cluster-a.timer
```

Alternatively, on a systemd host using cron, install
`examples/scheduling/pgdrill-cluster-a.cron` as
`/etc/cron.d/pgdrill-cluster-a` (root-owned, mode `0644`):

```text
# /etc/cron.d/pgdrill-cluster-a; choose cron OR the systemd timer.
# Requires the reviewed systemd service; cron only triggers it.
# Uses the cron host's timezone, not the timer's explicit UTC calendar.
SHELL=/bin/sh
PATH=/usr/bin:/bin
0 2 * * 0 root /usr/bin/systemctl start pgdrill-cluster-a.service
```

Cron only requests a start. The engine still runs as `pgdrill` in the same
service with the same timeout, environment and journal. This is a system
crontab with a username field, not an entry for `crontab -e`. Its time is in
the cron host's timezone. Do not enable both triggers. On hosts without
systemd, use a separately reviewed job-runner integration with equivalent
identity, environment, serialization, cancellation and output capture.

Use `systemctl start` for subsequent manual runs under the same service.
Different units, direct CLI invocations, or different hosts are not serialized
by this unit. Coordinate shared work/report paths, ports, repository bandwidth
and restore capacity separately. Scheduler serialization does not replace
engine ownership checks.

## Monitor and pause

Alert on nonzero process/service result, missing expected invocation, a stale
last pass, failed/aborted/unknown outcomes, required policy not proved,
unresolved attempts, cleanup failures, failed history/artifact verification
and insufficient capacity. Retain the service journal; `Restart=no` does not
provide monitoring or notification.

To pause a timer without interrupting the current drill:

```sh
sudo systemctl disable --now pgdrill-cluster-a.timer
systemctl show pgdrill-cluster-a.service -p ActiveState -p SubState -p MainPID
```

For cron, remove or comment its reviewed entry instead. Disabling a trigger
does not stop an active service. Prefer waiting for it to finish; when an
interruption is approved, stop the service and inspect the result:

```sh
sudo systemctl stop pgdrill-cluster-a.service
sudo journalctl -u pgdrill-cluster-a.service --since today --no-pager
```

Do not resume after an unproven stop or forced kill until the executor's
processes and owned target have been reconciled.

## Retain evidence

History pruning is a two-phase operation:

```sh
pgdrill history prune -store /var/lib/pgdrill/history -before 2026-01-01T00:00:00Z -keep-latest 2 -format json
```

Replace the cutoff with the approved date. `-keep-latest 2` protects attempts
**per run ID**, not the last two scheduled occurrences or the last two runs of
a cluster. With one attempt per run, it may protect every run. Review the plan;
do not lower protection just to make a dry run select records.

Only apply the reviewed plan against the unchanged store with the same binary:

```sh
pgdrill history prune -store /var/lib/pgdrill/history -before 2026-01-01T00:00:00Z -keep-latest 2 -confirm 'sha256:<reviewed-plan-digest>'
```

Audit-class deletion needs separate approval. Artifact GC also requires a plan
and the complete canonical history scope. Retention is not a reason to remove
unresolved checkpoints. See [evidence](../evidence.md).

## Upgrade or remove

1. Pause the chosen schedule, then finish or reconcile active work.
2. Verify and retain the history, artifacts, checkpoints, configuration and
   installed binary identity.
3. For upgrade, install the approved build, run doctor and catalog discovery,
   then accept a controlled drill before resuming.
4. For removal, remove only the reviewed timer/cron entry, service and binary.
   Run `systemctl daemon-reload` after removing units.
5. Archive evidence according to retention policy. Remove credentials and
   revoke repository access through the credential owner. Do not recursively
   delete `/var/lib/pgdrill`, the backup repository or restored data as an
   implicit uninstall step.

Do not downgrade persisted state merely by replacing the binary. Follow the
build's upgrade and historical-state compatibility instructions.
