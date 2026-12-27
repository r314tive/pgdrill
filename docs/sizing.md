# Sizing And Capacity Evidence

pgdrill has a small Go control process, but it orchestrates a potentially large
restore workload. Product sizing must separate engine overhead from provider,
repository, network, storage, PostgreSQL recovery, and probe cost.

## No Universal Size Claim

There is no reliable conversion from database size to recovery duration or
runner size. Two databases with the same logical size can differ in backup
compression, tablespaces, file count, WAL volume, replay cost, extension set,
index structure, storage latency, repository throttling, and probe scope.

The engine does not impose a fixed data-size field. That means only that its
canonical model is not capped by a byte count. It does not establish that a
30 TB or 50 TB drill fits a particular retention window, filesystem, network,
maintenance window, or RTO.

## Capacity Domains

Measure these domains independently:

| Domain | Inputs to record | Typical failure boundary |
| --- | --- | --- |
| Backup repository | backend, region, protocol, encryption, throttling, retention, concurrent readers | unavailable object, expired backup/WAL, throttling, authorization |
| Restore transfer | compressed and restored bytes, provider parallelism, sustained throughput, network path | deadline, bandwidth contention, transient I/O failure |
| Target storage | usable bytes, tablespaces, filesystem, IOPS, latency, temporary and WAL space | ENOSPC, inode exhaustion, slow fsync, unsupported layout |
| PostgreSQL recovery | exact major/patch, WAL volume, timeline, recovery target, CPU and memory | missing WAL, replay stall, incompatible extension or library |
| Probes | database scope, relation count, query plan, dump mode, concurrency | probe timeout, excessive load, predicate failure |
| Engine and evidence | pgdrill build, report/artifact limits, command deadlines, history path | bounded capture failure, deadline, persistence failure |

Do not reserve target storage using a universal multiplier. Calculate the
provider's restored layout, all tablespaces, expected WAL and temporary space,
and an explicitly approved operating margin. The operator must withhold run
confirmation when the target cannot satisfy that budget. The current engine
validates declared paths and tool prerequisites; it does not infer a complete
storage budget or prove free-space sufficiency automatically.

## Representative Rehearsal

Use this procedure before proposing an operational objective:

1. Record the exact backup ID, provider and PostgreSQL versions, repository
   path, target topology, resource limits, concurrency, and probe set.
2. Verify that backup and required WAL retention exceed the complete restore,
   replay, probe, investigation, and retry window. If retention cannot be
   extended, missing backup or WAL is an expected failed-drill outcome.
3. Run the same immutable spec under representative bandwidth and competing
   load. Do not use an emulator for performance evidence.
4. Retain per-stage timestamps, approved provider artifacts with stated
   collection fidelity, target resource observations, policy verdicts, and
   cleanup proof for every attempt, including failures.
5. Repeat enough times to expose normal variance, cache effects, contention,
   and transient failure. A single successful run remains one observation.
6. Define any proposed objective from the observed distribution and an
   approved safety margin. Keep the raw observations separate from the
   business SLA decision.

pgdrill reports duration and recovery-policy observations; it does not perform
statistical SLA certification. Capacity analysis and the decision to approve
an RTO/RPO remain operator and customer responsibilities.

## Concurrency

The current fleet planner performs deterministic, capacity-aware assignment of
drills to declared target-pool slots. It is an offline plan compiler, not a
runtime scheduler or adaptive admission controller. An external scheduler must
serialize work that shares:

- repository read bandwidth or API quotas;
- restore network links;
- target disks, tablespaces, or PostgreSQL ports;
- report, history, checkpoint, or artifact paths;
- CPU- or I/O-heavy probes.

Do not infer safe concurrency from idle engine CPU. Provider clients and
restored PostgreSQL processes dominate the workload.

## Large-Volume Claim Gate

A claim for 30 TB, 50 TB, or another named scale requires retained native
evidence for that scale. At minimum record:

- logical, compressed, transferred, and restored byte counts;
- backup mode, chain shape, WAL volume, and retention window;
- sustained and tail transfer rates plus repository throttling;
- target disk capacity, IOPS, latency, filesystem, and tablespaces;
- provider parallelism and complete command lines after redaction;
- PostgreSQL recovery/replay duration and the exact probes executed;
- total recovery-proof time, cleanup time, failures, and retries;
- repeated observations on representative hardware.

Until this gate passes, describe large-volume operation as a customer pilot or
capacity experiment, not supported scale or a guaranteed RTO.

## Sizing Record

Capture the decision in a reviewable record:

```text
claim scope:
backup/provider/storage:
PostgreSQL/tool versions:
compressed/restored/WAL bytes:
target CPU/memory/storage/IOPS:
network and repository limits:
provider parallelism:
probe scope and deadlines:
retention window:
observed attempts and variance:
approved concurrency:
unproven dimensions:
owner and review date:
```

Link the record to the immutable drill spec and reports. Do not put a size or
duration in product material without that evidence chain.
