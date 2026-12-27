# Product Experience Roadmap

Status: 2026-09-09. The next product work is a usable standalone recovery
workflow, not another control-plane subsystem. Release and commercial
promotion gates remain in [the main roadmap](roadmap.md).

## Product To Evaluate

The initial offer is a supported way to repeatedly verify an existing
PostgreSQL backup system inside the customer's infrastructure. It consists
of an exact distribution, a reviewed configuration, a repeatable drill,
verifiable results, and bounded support. It does not require a hosted account,
a new backup repository, or replacing the customer's provider.

The operator is a DBA/DBRE/SRE. The reviewer may be a DBA lead, service owner
or auditor. They need different levels of detail from the same result, not
different definitions of success. Commercial value must be measured against
their existing process, not inferred from a feature list.

The initial scope is one existing provider, one approved source, one isolated
local target and one agreed recovery policy. Fleet use is a subsequent
workflow over that same contract, not a prerequisite for trying the product.

## Design Rules

- Keep one Go binary and the current YAML/JSON configuration model. Add
  conveniences to the existing commands before creating commands or formats.
- Do not install dependencies, discover production hosts, create credentials,
  choose customer limits, or run a restore implicitly during setup.
- Human text must identify what happened and what to inspect next. JSON and
  report statuses remain authoritative, stable integration contracts.
- Distinguish syntax validation, tool preflight, repository discovery, restore
  execution, recovery proof and policy acceptance. A convenient command cannot
  collapse these into an unsupported green result.
- Preserve explicit mutation, ownership, redaction, cancellation and cleanup
  boundaries. Simpler output does not justify weaker validation.
- Use local files and existing cron/systemd or job runners for the first
  recurring workflow. Do not introduce an embedded scheduler or service database.
- A future shareable report must render validated engine evidence, not recompute
  verdicts. No external fonts, scripts, analytics or hosted report dependency.
- Public instructions remain equivalent in Russian and English. They must work
  from the delivered archive, without source access or a Go toolchain.

## Delivery Order

| Stage | Operator outcome | Smallest implementation | Acceptance evidence | State |
| --- | --- | --- | --- | --- |
| UX1: configuration | Start from the selected provider without hand-assembling YAML or disabling validation to get past an error | `sample-config -provider` and private no-overwrite `-output`; explicit sample connection identities; matched RU/EN instructions | All four templates parse and satisfy config/adapter requirements; defaults retain selected-backup proof; overwrite, symlink, concurrent creation and output-failure tests | Shipped in alpha.32; independent operator trial pending |
| UX2: preflight and diagnosis | Understand why setup cannot proceed and which setting/tool needs attention | Improve existing text diagnostics and context-specific next steps; retain structured results and exit codes | Missing/wrong-version tools, invalid paths, repository access failure and insufficient evidence each have an accurate bounded explanation; no auto-repair or secret disclosure | Doctor scope, tool/configuration hints, catalog diagnosis and RU/EN insufficient-policy-evidence guidance shipped in alpha.32; independent trial pending |
| UX3: reviewable result | A DBA and service owner can independently say what was restored, which claim passed, which checks were absent and what remains | Tighten terminal summary first; add a self-contained report export only if existing text/JSON is insufficient in trials | Same validated report supplies every view; failed/aborted/unknown and unconfigured policy are visible; no stale report selected; export opens offline and makes no broader RTO claim | Shared status/scope, unconfigured-policy, cleanup-verdict and historical-schema text, per-attempt recovery details and policy measurements shipped in alpha.32; independent interpretation trial pending |
| UX4: recurring operation | Repeat and inspect checks without assembling a new orchestration platform | Existing run/history commands, explicit schedules and retention, complete cron/systemd examples, upgrade/removal procedure | Two distinct attempts, lock/overlap refusal, failure diagnosis, history verification and cleanup work from the archive; no maintainer intervention | Examples and maintenance procedure shipped in alpha.32; containerized systemd lifecycle passed; native-host and independent operator trials pending |
| UX5: evaluation package | A prospect can obtain, verify, try and assess a bounded offer | Exact archive/checksum and versioned docs, synthetic demo, technical intake, acceptance record and support boundary | A second DBA installs and completes the scenario without repository access; a buyer accepts or rejects a scoped pilot against the incumbent | Signed alpha.32 assets and bounded compatibility evidence published; archive-only maintainer rehearsal passed; public mirror handoff and external acceptance pending |
| UX6: proven repeat use | Decide whether fleet controls are worth their operating cost | Record repeated unmet workflow needs before choosing a TUI or controller UI | At least two operators need the same multi-domain workflow and the standalone release gates pass | Deferred |

UX1 changes generated examples, not runtime defaults for saved configurations.
WAL-G uses selected-backup WAL verification, pgBackRest uses selected-set
verification, pg_probackup uses selected-chain validation, and Barman uses its
built-in modern selected-backup status check. Optional Barman manifest
generation/verification and pgBackRest source-interacting archive checks are
not enabled by the starter. The example SQL, paths and policy limits still
require operator review.

Barman and pg_probackup starters identify native metadata writes explicitly.
Deployment instructions distinguish payload reads from provider metadata/lock
writes and match configuration ownership to the actual execution account.
This is an access requirement, not automatic permission provisioning or a
claim that provider validation is read-only.

UX2 must not grow a second validation engine. Reuse typed errors, preflight
requirements and report reason codes. Recommend the applicable setting or
inspection command, never blanket privilege changes, disabling checks,
deleting unknown directories, or automatically retrying a mutation.

UX3 is not a web platform. First test whether the existing terminal report is
sufficient. If a shareable document is needed, add a local export over the
current reader and schema. Treat raw SQL and command output as sensitive;
do not include them merely because a browser can display them.

Long-running standalone attempts are observed through existing history stage
events. The view distinguishes saved state from executor liveness and does
not substitute a terminal event for a missing report. Local tests cover a
read during native preflight and its subsequent failed report; they do not
establish operator usability during a large restore.

The maintainer-only `test/integration/scheduling` rehearsal, available in the
source checkout rather than the release archive, executed the alpha.32
archive on Linux/arm64 inside a disposable KinD node:
Debian 12, systemd 252.39, PostgreSQL 15.19 and WAL-G 3.0.8. Two starts and a
post-interruption retry passed; early configuration failure retained the old
report without adding history; repeated and timer-triggered starts did not
duplicate a running attempt. Explicit stop and a shortened execution deadline
produced aborted reports with successful cleanup. All five attempts verified
in history and repository checksums remained unchanged.

This exposed a documentation gap: inactive unit state can be unloaded, so
`systemctl show` cannot provide durable execution correlation. Both guides now
explain journal invocation IDs separately from pgdrill run/attempt IDs. This
follow-up documentation is newer than the immutable alpha.32 archive. The
test uses real systemd but a LinuxKit kernel; native-host service behavior,
reboot/calendar recovery, forced termination and independent operator
acceptance remain unproved.

## Operator Trial

Use synthetic data first, then a separately approved real repository. Record:

1. The exact archive version, commit, checksum and documentation version.
2. OS/architecture, provider/PostgreSQL versions, tools already installed and
   infrastructure prepared before the trial.
3. Time and manual steps for installation, configuration, preflight and report
   interpretation. Record restore time separately: data movement is not setup UX.
4. Every undocumented edit, misleading message, abandoned command and request
   for maintainer help. Do not count assisted completion as independent success.
5. Whether the operator identifies the selected backup, recovery target,
   configured and unconfigured policy, failed/skipped checks, cleanup outcome
   and evidence location without explanation from the author.
6. Whether a second attempt and a deliberate non-destructive failure can be
   diagnosed without source access, plus the agreed handling of interruption.

The first trial establishes a baseline, not a promised onboarding time. An
improvement is accepted when it removes observed friction without hiding a
required operator decision. Local tests establish command behavior; another
person's trial establishes usability. Neither proves willingness to pay.

## Evaluation And Sale

One evaluation packet should answer: what is delivered, what the customer must
provide, what the drill will prove, what it will not prove, how much operator
work remains, who supports failures, and what constitutes acceptance.

Reuse the [technical acceptance record](pilot-acceptance.md),
[deployment intake](deployment-classification.md) and [support policy](../SUPPORT.md).
Do not add a separate sales configuration format or promise an interactive
platform that the distribution does not contain. Published examples and
download instructions must name the same artifact capability boundary.

Commercial terms, seller, title, price, support commitments and customer access
require their existing approvals. Better onboarding can proceed independently;
it does not authorize a sale, license enforcement, publication or production use.
Subscription implementation remains behind the
[entitlement contract](entitlement.md). The
[control-plane roadmap](control-plane-roadmap.md) applies only when its demand
and operational gates are met.

## Completion Boundary

This train is complete only when a separate operator can obtain the exact
distribution, configure a supported provider, explain the preflight result,
complete and interpret a drill, repeat it, handle a failure and remove the
installation using the delivered documentation. Record the actual outcome,
remaining limitations and support burden. A passing unit suite or attractive
report is insufficient on its own.
