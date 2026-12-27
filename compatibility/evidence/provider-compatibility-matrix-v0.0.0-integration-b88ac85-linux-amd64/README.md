# Native provider compatibility matrix / v0.0.0-integration / linux/amd64

## Validated Scope

On 2026-08-12, GitHub Actions run [b88ac851f47b](https://github.com/r314tive/pgdrill/actions/runs/31588730216) completed all 13 pinned native provider cells from clean commit `b88ac851f47b3e2869c165ac6b418aeabfac9cf4`. The retained source artifact was `compatibility-31588730216-1-full-amd64`.

Every cell created a checksummed PostgreSQL cluster and a real full backup, archived a post-backup transaction, restored it through the provider, and passed readiness, SQL, `pg_amcheck`, schema-only `pg_dump`, policy, and owned-cleanup checks. Every cell also proved an inclusive timestamp boundary. WAL-G cells additionally exercised killed-attempt reconciliation and a clean retry.

Retained files are limited to campaign metadata, the exact cell summary, latest and timestamp reports, runtime identities, source boundaries, and WAL-G recovery records. Raw logs, container layers, repositories, databases, and private history stores remain in the expiring CI artifact and are not committed. `SHA256SUMS` covers every other retained file.

This is functional evidence from disposable local repositories on one GitHub-hosted native Linux runner. It does not establish remote or cloud repositories, production scale or RTO, other backup modes, non-timestamp PITR, customer readiness, or support for versions between exact observations. The candidate archive was checksummed but was not a published or signed release asset.
