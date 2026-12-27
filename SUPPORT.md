# Support Policy

## Status

pgdrill is pre-1.0. [Apache-2.0](LICENSE) permits commercial use of this
checkout and builds from it. It carries no production support or SLA.
See the [license history](LICENSING.md) for earlier releases.

## Contact

- Reproducible product or documentation issue: email
  [tanswis42@gmail.com](mailto:tanswis42@gmail.com), or use the repository's
  bug-report form when you have access to it.
- Security vulnerability: follow [SECURITY.md](SECURITY.md). Do not send
  credentials, production backup data, raw provider output, or unredacted
  reports in an issue or email.
- For project or support questions, contact
  [Ilmar Yunusov](mailto:tanswis42@gmail.com).

## Supported Evaluation Boundary

Support and evaluation discussion are limited to all of the following:

- the latest published prerelease archive or image, identified by its exact
  version, checksum or image digest, and source commit;
- the exact provider, PostgreSQL, platform, recovery-target, and topology
  observations recorded in [compatibility/matrix.yaml](compatibility/matrix.yaml);
- the documented CLI, configuration, report, upgrade, and cleanup workflows.

`main` is development source, not a deployable support artifact. Fixture,
controlled, historical, or adjacent-version evidence does not create a support
claim for another version or topology.

Legacy Barman profiles and `pgdrill barman legacy-handoff` are read-only
metadata compatibility utilities. They do not create a managed restore path or
a support claim for Barman 2.4, PostgreSQL 9.4, remote restore, or ZIP-WAL
replay; `pgdrill run` rejects the legacy recovery-only profile.

## What To Include

For a reproducible request, include only redacted material:

1. `pgdrill version` output and archive checksum or OCI digest;
2. operating system and architecture; PostgreSQL, provider, and target
   versions; and the recovery target requested;
3. the smallest safe reproduction and the relevant structured exit status;
4. the terminal report or selected evidence excerpts after removing secrets;
5. whether cleanup completed and whether any owned resources remain.

Do not ask another operator to run an unreviewed cleanup command on a shared
or production target. A failed drill must keep its own evidence and follow the
documented interruption or cleanup procedure.

## Scope And Limits

The current pre-1.0 boundary excludes:

- incident response, managed operation, or 24x7 availability;
- a promise that a backup is recoverable outside the recorded drill;
- customer-specific RTO, RPO, capacity, or data-correctness guarantees;
- an untested provider, PostgreSQL, object store, Kubernetes distribution,
  topology, or custom restore script;
- access to customer infrastructure, backups, credentials, or production data
  without a separately agreed written engagement.

A commercial or pilot agreement must state the licensed version, environment,
scope of work, evidence handling, support contact, escalation path, and any
response commitments. This repository policy does not supply those terms. A
bounded engagement should attach the repository's
[technical pilot acceptance template](docs/pilot-acceptance.md) after customer
and legal review.

## Fix And Maintenance Policy

The project may investigate a reproducible defect and may publish a fix in the
next prerelease. Before `v1.0.0`, there is no backport, response-time, or
availability guarantee. A confirmed regression should have a focused test and
an entry in [CHANGELOG.md](CHANGELOG.md); a release claim changes only after
the required exact-version evidence gate passes.
