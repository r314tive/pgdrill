# Assurance Boundary

pgdrill proves the result of one observed recovery drill. It does not certify a
backup product, a repository, an application, or every future recovery. This
document defines the strongest statement that may be derived from a terminal
report.

## Canonical Claim

A passed terminal report from a complete native `pgdrill run` supports this
bounded statement:

> The selected backup was restored by the recorded provider and toolchain to
> the recorded isolated target and recovery target. PostgreSQL started, the
> configured probes passed, the configured recovery policy passed, and the
> owned cleanup contract reached its recorded terminal state during this
> attempt.

The claim is identified by the report schema, pgdrill build, immutable spec
digest, run and attempt IDs, selected backup, provider version, target,
recovery target, timestamps, checks, evidence, policy verdicts, and operation
checkpoints. Removing any of those dimensions produces a broader claim that
the report does not establish.

## Proof Ledger

| Statement | Required proof | Boundary |
| --- | --- | --- |
| A particular backup was selected | Provider-scoped backup identity retained in the report and consistent with the immutable selection rule | Does not cover another backup or a future repository state |
| The provider accepted the recovery path | Exact native validation commands, structured exit status, and normalized evidence | Applies only to the recorded provider version, options, storage profile, and observed command path |
| PostgreSQL was restored and started | Successful owned restore and start checkpoints plus runtime evidence | Does not prove application correctness or production promotion readiness |
| The requested recovery target was reached | Typed recovery observation and the `recovery_target` policy verdict | Does not prove source-currentness; temporal loss is a separate RPO question |
| A data invariant holds | A named SQL probe with `expect_true: true` returned exactly one PostgreSQL boolean true value | Proves only the configured predicate on the restored server; it is not a full source-to-restore comparison |
| Physical or logical structures are readable | Successful configured `pg_amcheck` and/or `pg_dump` probes | Scope follows the exact probe mode and arguments; skipped objects and unselected databases remain outside the claim |
| The observed recovery met an RTO limit | `rto` verdict measured from drill start through PostgreSQL start and all required probes | One observation is not an SLA, percentile, capacity model, or future guarantee |
| The observed point met an RPO limit | `rpo` verdict with the evidence basis documented in the recovery policy | Only the requested timestamp distance is measured. Backup times cannot prove data freshness |
| The configured cleanup contract completed | Successful terminal cleanup checkpoint for resources owned by the attempt | The contract can intentionally retain resources; pgdrill does not delete an unowned target or guarantee retention controlled by external systems |
| Metrics describe the run | Prometheus samples derived from a validated terminal report | They are drill-result metrics, not source PostgreSQL monitoring or arbitrary application telemetry |
| Command evidence explains execution | Redacted, bounded command previews and structured exit state | It is not a byte-complete provider log archive; output can be truncated by the documented limits |

## Claims Not Established

The following statements require additional product work or field evidence and
must not be inferred from a passed report:

- every backup will always restore;
- all data is byte-for-byte or logically identical to a live source;
- every backup format, streaming protocol, repository backend, provider
  version, PostgreSQL version, extension, locale, or platform is supported;
- a successful small or synthetic drill proves behavior at 30 TB, 50 TB, or
  any other untested volume;
- one measured duration is a customer-approved RTO/RPO or a guaranteed
  interval;
- a repository-only drill creates no load outside the target: provider reads
  can consume repository, storage, network, and optional source-side native
  check capacity;
- one-time configuration creates a scheduler, distributed control plane,
  multi-tenant RBAC system, or web platform;
- pgdrill diagnoses and remediates every reason for a failed backup or restore.

The engine intentionally supports native formats through explicit adapters. A
backup format or transport is supported only when an adapter can discover,
validate, plan, and execute it and an exact compatibility observation records
the complete path. The absence of a hard-coded data-size limit is not evidence
that a particular large restore will complete within available storage,
retention, bandwidth, or time.

Other commands can emit a terminal `DrillResult` for narrower workflows. For
example, target-only CNPG verification proves only the explicitly supplied
target and probes; without provider selection and restore evidence it does not
support the canonical backup-recovery claim above.

## Baseline And Source Comparison

pgdrill does not query the production source as part of the normal recovery
lifecycle. A data-level assertion should compare restored state with an
immutable expectation that is meaningful at the requested recovery point, for
example:

- a sentinel transaction committed after the base backup;
- an application-owned control-table value;
- a row count or checksum captured by an independently governed process;
- a schema or extension invariant approved by the application owner.

The baseline provenance, capture time, transaction boundary, and expected
recovery point belong in the pilot acceptance criteria. Comparing a restored
database with a live source that has continued changing is not an identity
test. If a customer requires source snapshots or cross-run comparison, that is
an external evidence producer until a separate versioned protocol is designed
and implemented.

## Expanding A Claim

Expand support one dimension at a time. A new compatibility or capacity claim
requires:

1. an immutable candidate artifact and configuration;
2. exact runtime inventory and provider-native validation;
3. a real backup, restore, PostgreSQL start, explicit probes, policy verdicts,
   and owned cleanup;
4. a retained checksummed report and supporting artifacts whose collection
   fidelity is stated explicitly; bounded command previews must not be
   described as raw provider logs;
5. an explicit list of observed and unobserved dimensions;
6. independent review before the compatibility matrix or product material is
   updated.

Use the [compatibility matrix](compatibility.md) for functional observations,
the [sizing protocol](sizing.md) for capacity evidence, and the
[recovery-policy contract](recovery-policy.md) for exact RTO/RPO semantics.

## Product Language

Use evidence-bound wording:

- Say: "this drill restored backup X and passed predicates A and B."
- Do not say: "your backups are guaranteed to restore."
- Say: "the engine has no configured data-size ceiling; this topology remains
  unvalidated at 50 TB."
- Do not say: "pgdrill supports any database size."
- Say: "the report observed recovery proof in 42 minutes on this topology."
- Do not say: "the customer RTO is guaranteed at 42 minutes."
- Say: "this exact provider/storage/version path has retained field evidence."
- Do not describe a protocol range or fixture parser as a field-tested support
  range.
