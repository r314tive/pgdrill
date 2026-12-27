# Failures, cleanup, and interruption

## First rule

Stop at the first demonstrated error and preserve evidence. Do not turn a
failure into a pass by manually deleting a path, replacing output, or disabling
a required policy.

## What to preserve

- UTC start and failure time;
- `pgdrill version`;
- run ID and attempt ID;
- config and spec digest;
- process exit code;
- terminal stdout and stderr;
- report path;
- history, checkpoint, and artifact paths;
- filesystem, process, and provider observations;
- cleanup status.

Redact before sharing.

## Cleanup failure

Absence of a PostgreSQL process does not prove that the target can be deleted.
Inspect the ownership marker, attempt identity, checkpoints, mounts, symlinks,
and process group.

Do not:

- run `rm -rf` against a guessed path;
- delete a directory owned by live PostgreSQL;
- repeat the same attempt over an unknown mutation;
- edit checkpoints manually;
- treat the original restore as passed when required cleanup failed.

## Interrupted attempt recovery

First obtain a read-only plan:

```sh
pgdrill attempt recover \
  -f /etc/pgdrill/cluster-a.yaml \
  -run-id cluster-a-20260818 \
  -attempt-id cluster-a-20260818-a1 \
  -history-store /var/lib/pgdrill/history \
  -format json
```

Before applying it, independently prove that the original executor and its
process group are stopped. Then repeat the command with both confirmations:

```sh
pgdrill attempt recover \
  -f /etc/pgdrill/cluster-a.yaml \
  -run-id cluster-a-20260818 \
  -attempt-id cluster-a-20260818-a1 \
  -history-store /var/lib/pgdrill/history \
  -confirm-executor-stopped \
  -confirm 'sha256:<reviewed-plan-digest>'
```

If config, identity, checkpoints, or target state changed, the previous digest
must not apply. Build a new plan and restart review.

## Missing backup or WAL

This is an operational failure at a specific stage, not permission to change
retention during the drill without approval. Preserve:

- selected backup identity;
- requested recovery point;
- last available or replayed WAL;
- provider error;
- retention observation;
- time of detection.

## Unknown terminal state

If the executor disappears before a terminal report:

- do not create a report manually;
- do not interpret scheduler timeout as cleanup success;
- do not start a new attempt in the same target;
- use durable checkpoints and `attempt recover`.
