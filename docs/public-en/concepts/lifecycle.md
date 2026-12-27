# Drill lifecycle

## Pre-mutation gates

### 1. Package verification

Before execution, verify the archive's detached checksum plus the version and
commit reported by `pgdrill version`. The checksum must come from the same
versioned release directory.

### 2. Config loading

The strict decoder and semantic validation reject unknown or inapplicable
fields.

### 3. Doctor

`doctor` runs bounded version probes for required executables. It does not read
the catalog or create a target.

### 4. Catalog discovery

The provider CLI reads real backup metadata. pgdrill normalizes the catalog and
selects a backup using an explicit strategy.

## Mutation lifecycle

```text
validate selected backup
          |
          v
prepare owned target
          |
          v
execute restore plan
          |
          v
start restored PostgreSQL
          |
          v
prove recovery target and run post-restore probes
          |
          v
stop PostgreSQL and apply configured cleanup
          |
          v
evaluate policy and persist terminal report
```

Every mutation has an operation checkpoint. Intent is persisted before the
side effect and terminal state after an observed result. This distinguishes
“not started,” “outcome unknown,” and “proven complete.”

## Failure semantics

- `failed` means an operation, probe, or policy error was demonstrated.
- `aborted` means interruption or cancellation with a retained boundary.
- `unknown` means required proof could not be obtained.
- a missing terminal report is not success, regardless of scheduler exit code.

Cleanup remains a required stage after most failures. A cleanup failure does
not hide the original restore error.

## Interrupted attempt

After executor loss, do not repeat a run with the same attempt ID. First:

1. prove that the original executor and its process group are stopped;
2. build a read-only recovery plan;
3. verify identity and digest;
4. apply the exact plan with `-confirm`;
5. retain reconciliation evidence.

`attempt recover` does not manufacture a successful drill report.
