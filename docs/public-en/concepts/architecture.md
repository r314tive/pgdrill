# Architecture

## Engine boundary

Core operates on the canonical model and does not know a provider's internal
backup format. Provider adapters map native metadata and commands into bounded
types, while restore targets manage only resources owned by the current
attempt.

```text
                         +----------------------+
                         |   CLI / future API   |
                         +----------+-----------+
                                    |
                         immutable DrillSpec
                                    |
             +----------------------+----------------------+
             |                      |                      |
      +------v------+        +------v------+        +------v------+
      |  Provider   |        |    Core     |        |   Evidence  |
      |  adapters   +------->+   engine    +------->+   reports   |
      +------+------+        +------+------+        +-------------+
             |                      |
      native backup CLI       owned restore target
             |                      |
      backup repository       PostgreSQL + probes
```

## Core invariants

1. Provider identity is fixed before selection and must match every downstream
   object.
2. The selected backup must belong to the canonical catalog that was read.
3. The recovery target is normalized and validated before target mutation.
4. The restore plan contains provider-specific steps, while core controls their
   lifecycle, timeouts, and evidence.
5. Probes run only against the restored PostgreSQL instance.
6. Policy evaluates retained facts; missing proof cannot become success.
7. Cleanup affects only resources carrying the current attempt identity.

## Control plane

The current engine has no hosted scheduler or fleet controller. The repository
contains a daemon-free planner that compiles typed inventory into immutable run
specs, but it neither resolves credentials nor executes adapters.

Internal executor services can bind an assignment to a private local
configuration with exact inventory revisions and a pinned file hash. Secrets
remain on the executor, and the existing engine still checks assigned intent.
The internal local-storage composition isolates each attempt's working report
and keeps it separate from immutable terminal history. It checks that storage
does not overlap the local restore directory before execution. A working report
is not used as proof of completion after process loss.
This integration is not a deployable controller/executor service; external
secret stores, live credential rotation, and target fencing remain open.

A future control plane should manage intent, schedules, and summaries while
restore executors remain inside the customer boundary. Report schemas, attempt
identity, events, and operation checkpoints form the basis for that separation.

## Shell boundary

Shell remains appropriate for packaging, scheduler glue, and customer
compatibility wrappers. Backup selection, ownership, timeout, cleanup, and
terminal-status decisions belong to the Go control plane, not a shell pipeline.

## Data and secrets

Core persists bounded, redacted command evidence. A report may still contain
cluster identifiers, object names, timestamps, and probe output. Reports,
history, and artifacts are therefore customer data that require private
storage, retention, and access control.
