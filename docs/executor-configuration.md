# Executor-Local Configuration And Ownership

`internal/application/executorrun.FileConfigResolver` connects immutable
controller assignments to existing native or CNPG engine configurations on the
executor host. It is an internal integration component. There is no executor
daemon or CLI command that consumes this manifest yet; standalone `pgdrill run`
continues to take its ordinary configuration directly.

## Selection Contract

The executor operator supplies a private JSON manifest with schema version
`pgdrill.executor-config/v1`. It contains `bindings`, an array of 1-1,000 entries.
The manifest is limited to 1 MiB. Each binding has three required fields:

| Field | Meaning |
| --- | --- |
| `references` | Exact `drill_set`, `source`, `target_pool`, `target`, `policy`, and `probe` objects. Each object contains `id`, `driver`, and `revision`. Copy these values from the admitted planned run, not a subsequently rebuilt plan. |
| `path` | Clean absolute path to one existing ordinary engine configuration file. Relative paths, environment expansion, and path templates are not supported. |
| `sha256` | SHA256 of the raw configuration bytes, as 64 lowercase hexadecimal characters without a prefix. Whitespace changes affect this digest. |

All eighteen reference values must match the assignment. There is no default,
wildcard, provider-only fallback, or latest-revision lookup. Duplicate tuples
are rejected even when their paths and hashes agree. JSON duplicate fields,
unknown fields, and trailing documents are rejected. Reference text must be
non-empty, trimmed, free of control characters, and at most 512 bytes per
value. The resolver does not calculate inventory revisions from local SQL or
credential files.

The manifest itself is not canonical controller state. Keep it private: paths,
inventory identifiers, and hashes of secret-bearing files belong to the
executor deployment, not public reports or telemetry.

## Integration Order

1. Load the manifest with `LoadFileConfigResolver(ctx, manifestPath)`. This reads
   only the manifest and retains a validated mapping in memory. Referenced
   configurations do not need to exist at this point.
2. Construct `NewLocalStores(root)` and pass the resolver to its
   `EnginePreparer` method. This supplies the existing native/CNPG services with
   separate working reports, checkpoints, artifacts, and immutable history.
   Use the same `stores.History` for terminal intake and retained-running
   recovery. Custom composition through `NewEnginePreparer` remains possible
   but must preserve these storage and finalization contracts.
3. Use that preparer in `executorrun.Service` under the startup worker owner.
   The execution service validates the assignment and separately supplied
   executor principal, then durably admits the assignment before resolution.
4. `Resolve` validates the assignment, finds the exact tuple, opens only its
   configuration, verifies the raw hash, and parses and normalizes the file.
5. The engine preparer independently compares canonical intent with the
   assigned spec. A matching file hash does not bypass this comparison.
6. Only after preparation succeeds does the service start heartbeat maintenance
   and cross the controller's `execution_started` boundary before engine `Run`.

Calling the resolver directly does not authenticate a caller, commit journal
state, check current lease validity, or grant execution authority. Those
responsibilities stay with the owning application services.

## Local Process Owner

`internal/application/executorlocal.Open` assembles those services for one
already-admitted fixed batch. It is an internal Go API, not an installed
executor command. Ordinary CLI users do not need to create controller stores,
journals, or these manifests.

The caller supplies `ControllerDir`, `JournalDir`, `OutputDir`, `ConfigManifest`,
the expected `ControllerID`, an independent `ExecutorID`, and `MaxWorkers`
(1-64). All paths must be clean absolute non-root paths. The three directories
must be disjoint, including existing aliases. Local restore targets must also
be disjoint from both state directories and all four output stores. Keep their
parents under trusted operator control; this does not fence later path changes.

`Open` has a 15-second context budget. It loads the private manifest, opens only
existing initialized databases, verifies the expected controller/executor
identities, rejects a pending controller restore gate, and holds both exclusive
process locks. Missing state is not silently bootstrapped. Supported older
schemas require a separate verified backup-before-migrate upgrade. Opening the
journal invalidates an earlier executable startup session after acquiring its
lock. A verified `acquiring` snapshot is preserved with its exact pending claim;
it cannot authorize workers. This is a mutating open, not a substitute for
`pgdrill state inspect`.

Before `Run`, the caller may invoke `Owner.AcquireOne(ctx, lease)` to obtain
assignments from the already admitted controller queue. Each new request first
sweeps expired leases and reconciles retained assignments. It requires fewer
active assignments than `MaxWorkers`; a full batch returns
`executorsupervisor.ErrWorkerCapacity` without claiming more work. The requested
lease must be between 1 second and 1 hour. A retained pending request instead
uses its original identity, sequence, epoch, and lease, ignoring replacement
lease input, and calls authoritative reconciliation rather than `ClaimNext`.
The caller's context bounds the whole acquisition operation.

Executor schema v11 permits a new claim from a verified `ready` snapshot, even
when the journal already retains assignments:

```text
ready -> acquiring -> unresolved -> fresh startup reconciliation
```

The request and transition to `acquiring` commit together. Existing assignments,
heartbeat state, and startup observations remain frozen; neither activation of
the former ready session nor another reconciliation can bypass the pending
request. Reopen and backup/restore preserve this non-executable boundary. The
matching assignment, controller resolution, or retirement receipt commits in
the same transaction as invalidation of that snapshot. Execution and further
acquisition then require fresh controller observations. The original first-claim
path in an empty `unresolved` journal remains valid.

This changes the executor on-disk schema from v10 to v11. Existing journals
require the internal verified backup-before-migrate operation before mutating
open; older builds cannot read v11. Current offline inspection and backup
verification retain support for schemas v1 through v11. Controller schema v12,
assignment protocol v3, and standalone engine reports are unchanged.

`Owner.Run(ctx)` is single-use:

1. Refuse an unresolved assignment request. Resolve it through `AcquireOne`
   before starting this batch; an ambiguous response is not permission to skip it.
2. Sweep already-expired controller leases, at most 100 batches of 100 entries,
   with a 10-second context budget per batch. This is a controller-wide sweep,
   not an executor clock verdict or a background scheduler.
3. Reconcile retained assignments against the locked local controller, then
   activate one durable startup session with bounded worker concurrency.
4. Execute retained `leased` assignments through the existing engine. For
   retained `running` assignments, retry only an exact immutable terminal report
   while authority remains valid; otherwise send no heartbeat and let lease
   expiry quarantine the unknown outcome. Do not read or rerun a working report.
5. Stop workers and release the durable session only after shutdown is proven.

The startup sweep can quarantine an expired `running` attempt even when a
terminal report exists in history. That report remains evidence for explicit
reconciliation; it does not restore expired authority. No target inspection,
checkpoint resume, PostgreSQL reattachment, or cleanup is performed for this
unknown outcome.

Local heartbeat renewal uses half the immutable lease interval as its lead,
with a context budget of `min(lease/4, 5s)` per delivery and a poll interval of
`min(lease/10, 1s)`. Both endpoints use the same process clock. This is not a
distributed clock qualification or protection from clock jumps and CPU stalls.
Local durable-store errors are not automatically classified as transient and
retried. Recovery polls every second without renewing unknown running work.
Heartbeat shutdown is bounded to 5 seconds, terminal intake to 30 seconds,
worker shutdown to 2 minutes, and durable session release to 10 seconds.
Context deadlines do not forcibly interrupt arbitrary kernel/filesystem calls.

The caller must inspect the returned error **and** report/state:

| Outcome | Meaning and required handling |
| --- | --- |
| `Run` returns nil | The fixed worker batch completed. A failed drill or expiry quarantine can still be present. Read immutable history and controller state for the recovery result. |
| Ordinary preparation, execution, or cancellation error | Preserve the failure, wait for `Run` to return, then call `Close`. An admitted assignment is not silently forgotten or requeued. |
| `ErrSessionRunning` | Another acquisition or `Run` is in progress. `Close` also refuses to release stores during either operation. Cancel the owning operation's context and wait. |
| `ErrProcessTerminationRequired` | Some worker or nested heartbeat did not prove shutdown. `Close` deliberately retains both process locks. Terminate the owning process; do not reopen the stores inside it. |
| `ErrSessionUsed` | The owner has already run or closed. Create a fresh owner only after the previous one has safely closed or its process has terminated. |

Process death releases OS file locks; it does not prove that an external
PostgreSQL, provider process, container, or target stopped. Deployment-level
quiescence and target reconciliation remain necessary. The owner never calls
`os.Exit`, and it does not install a service manager or trap process signals.

To run another batch, safely close the previous owner, reopen the same state
directories, acquire work, and invoke `Run` once. Do not replace the journal to
work around startup state: its identity and monotonic claim sequence must survive
across batches. Acquisition cannot overlap `Run`, `Close`, or another acquisition.
No background polling or refill of running workers is implemented. Retained
assignments and claim requests each have a 10,000-record retention limit.
Resolved empty-queue requests also consume claim capacity. This is not an
unlimited queue or automatic compaction policy.

Run admission, stream enrollment, claim-outcome acknowledgement delivery, and
post-restore enrollment administration remain separate operations. Reading the
locked controller's current epoch does not enroll a stream in that epoch or
authenticate a remote peer. A deployable executor and scheduler remain open work.

The referenced file is limited to 4 MiB. `.json` selects the strict JSON engine
loader; other extensions use the YAML loader, as in standalone configuration.
Native assignments use `config.Load`; managed assignments use
`config.LoadTarget` and the existing CNPG preparation checks. A fresh decode on
each resolution keeps maps and slices independent between callers. The
resolver does not retain configuration contents in a shared cache.

## Local Output Storage

`NewLocalStores(root)` constructs paths without creating files or acquiring a
process lock. Use a clean absolute non-root path on trusted local storage. The
engine creates each store only when it needs to write there:

| Directory | Writer and purpose |
| --- | --- |
| `reports/attempt-<ownership-id>/report.json` | Mutable engine report, isolated by complete run ID, attempt ID, and spec digest. The ownership ID is derived by `AttemptIdentity.OwnershipID()`; raw IDs are not path components. |
| `checkpoints/` | Existing attempt-scoped mutation checkpoint store. |
| `artifacts/` | Existing content-addressed artifact store, supplied to the managed CNPG engine. |
| `history/` | Append-only engine events and immutable terminal reports committed by terminal intake. |

`LocalStores.EnginePreparer` supplies explicit dependencies instead of deriving
stores from the configuration's `report.path`. That field can be empty. If it
is present, ordinary configuration validation still applies, but these engines
do not write to it. Standalone `pgdrill run` is unchanged. The resolver does not
expand attempt IDs or rewrite the configuration file.

Working report reads and replacements use a private per-attempt advisory lock.
Existing report bytes must satisfy the current producer contract and match the
complete identity before replacement. Invalid JSON, incompatible schema,
identity substitution, unsafe files, and non-private or symlinked store
directories fail closed. Missing-store reads create nothing. The writer uses
the existing bounded JSON, fsync, rename, and directory-sync implementation;
successful same-attempt retries may replace an earlier report.

A working `passed` report is **not** proof that engine finalization completed.
The engine may still owe terminal event delivery. `stores.Reports.Read`
therefore does not implement the terminal-recovery `LoadReport` interface.
Only immutable `stores.History` is connected to terminal recovery. A crash
before terminal history commit leaves an uncertain outcome even if a working
report exists; the replacement process does not infer success or rerun the
engine from that file.

Preparation checks that every store directory is disjoint from a local
`target.work_dir`, including aliases in existing prefixes. Neither may contain
the other. This is an admission-time filesystem check, not fencing against
later path replacement. Keep parent directories under trusted operator control,
keep the executor journal and controller state outside restore targets as well,
and do not override the four stores with overlapping directories. The storage
factory does not enforce process ownership, quotas, disk reservation, automatic
retention, or removal of temporary files left by process loss. It does not
change controller, executor, checkpoint, artifact, or report schemas.

## File Trust And Rotation

Manifest and configuration reads require existing private regular files and
reject a symbolic link in the final path component. On Unix, group/other
permission bits must be clear, normally mode `0600`. The existing file-lock
helper checks private DACLs on Windows; this is not a Windows execution-support
claim. Parent directories must be controlled by the executor operator. This
reader does not establish ownership of every parent, authenticate the manifest,
or defend against a privileged process on the executor host.

There is no implicit reload. To change credentials or other configuration:

1. Write and review a new private configuration snapshot at a separate path.
2. Calculate its raw SHA256 and update the private manifest binding.
3. Explicitly load the new manifest in the owning process. Keep old snapshots
   available until assignments using the old resolver no longer need them.

An already loaded resolver retains the old path and digest. Replacing that
file with different bytes causes a later resolution to fail, even if the
configuration means the same thing. A running engine has already received its
configuration; changing the manifest does not rotate its live credentials.

The hash pins this configuration file only. It does not pin executable files,
provider configuration files, kubeconfig contents, certificates, or other files
referenced from inside it. Their permissions, distribution, and rotation remain
deployment responsibilities. A trusted binding chooses the full local
configuration, including SQL and tool paths not carried in the secret-free
assignment; review that binding as deployment authorization, not just metadata.

Filesystem reads are bounded by size, with context checks before and after
reading. A blocked kernel/filesystem read is not forcibly interrupted by a
context deadline. Use local storage, not an unreliable network mount, for these
inputs. Subsequent engine preparation and controller start retain their own
failure and lease checks.

## Failure Handling

| Result | Operator action |
| --- | --- |
| Invalid manifest | Check its schema, unique complete reference tuples, absolute paths, and lowercase hashes. The parser does not echo unknown keys or secret values. |
| `ErrConfigBindingMissing` | Install an explicitly reviewed binding for the exact admitted revisions. No configuration file has been opened. |
| `ErrConfigFileUnreadable` | Check local existence, regular-file type, private permissions, readable size, and storage health. Paths and low-level file errors are not returned by the resolver. |
| `ErrConfigFileChanged` | Reconcile the deployed snapshot with the manifest. Do not silently accept new bytes or rewrite the assignment. |
| `ErrConfigFileInvalid` | Validate the selected native or target configuration locally. Raw parser and validation errors are suppressed at this boundary because they may contain credentials. |
| Engine intent mismatch | Correct the binding or submit a new plan. A valid local file cannot replace the assigned cluster, placement, policy, or probe descriptors. |

Resolution failure leaves the admitted assignment retained, without starting
heartbeat maintenance or executing the engine. It is not a successful drill and
does not automatically release, requeue, or reconcile the controller attempt.
Use the existing lease and recovery lifecycle; do not fabricate a terminal
report for an engine that never ran.

## Verification Scope

Tests cover exact selection across all six references, unknown revisions,
unselected missing files, native JSON and YAML, managed CNPG preparation,
hash changes, explicit reload, independent concurrent reads, strict parsing,
size limits, private files, and sanitized resolver errors. An integration test
uses real controller/journal/history stores and the native engine: missing
configuration stops before start; an intentionally absent WAL-G executable
produces an engine preflight failure that reaches durable terminal intake
without creating the restore target. A second integration test executes two
attempts of the same logical run with one configuration, verifies both working
reports and both immutable history reports, and confirms that the configured
report path remains untouched. Additional tests cover concurrent report retries,
reopen, identity substitution, corrupt files, unsafe paths, lock deadlines,
storage/target overlap, and the separation of working output from terminal
recovery.

Local-owner tests additionally use the real heartbeat chain, immutable terminal
history, restart without engine rerun, expiry quarantine, and killed child
processes to verify both exclusive locks. Regression tests preserve independent
errors joined with cancellation and retain durable ownership after a nested
heartbeat shutdown timeout. These do not prove external child-process quiescence.

Acquisition tests cover subsequent attempts through one unchanged journal,
capacity refusal, empty-queue resolution, lost assignment and resolution
responses, reopen with an exact pending request, and exclusive acquisition versus
activation. Killed-process tests verify request, assignment, and resolution
commit boundaries. Backup/restore preserves `acquiring`; backup-before-upgrade
tests retain populated v10 journals. Corrupt frozen snapshots cannot be erased
by assignment admission.

These tests do not restore a backup. Provider/Kubernetes runtime gates,
authenticated administration, external secret stores, deployable process
management, continuous queue refill, and target fencing remain separate requirements.
