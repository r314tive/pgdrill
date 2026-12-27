# Probes

Probes run after the restored PostgreSQL instance starts. They should stay
explicit enough to explain what the drill actually proved.

A full `pgdrill run` requires at least one probe. Starting a PostgreSQL process
without checking it cannot produce a passed recovery-readiness result. CNPG
`target verify` separately proves operator readiness and may add probes for
database-level assertions. A configured probe must return at least one check;
an empty probe report, non-terminal check status, missing check name, or
mismatched probe identity fails the drill. Malformed checks are replaced by a
canonical failed check while their command evidence is retained. Local and CNPG
execution use the same core probe runner, including partial-evidence retention,
ordinary probe-error aggregation, and cancellation semantics.

For a local target, probe commands execute on the pgdrill host against the
disposable server connection string. For CNPG target verification, the same
logical probes execute without a shell inside the restored pod's `postgres`
container through `kubectl exec`. They connect as `postgres` over CNPG's local
Unix socket at `/controller/run`, so the verifier does not read a database
password or Kubernetes Secret. A configured `binary` path is therefore resolved
inside the restored PostgreSQL image for CNPG, not in the pgdrill runner image.
The remote binary version preflight runs after the pod is Ready and before the
first database probe.

## Explicit Probes

Explicit probe config remains the most precise form:

```yaml
probes:
  - type: pg_isready
    timeout: 10s
  - type: sql
    name: row_101_present
    query: "select count(*) = 101 from demo_items"
    expect_true: true
    timeout: 10s
  - type: pg_dump
    mode: schema
    timeout: 30s
```

Use explicit probes when binaries, query text, `pg_amcheck` arguments, or
`pg_dump` mode must differ per probe.

### SQL Assertions

An SQL probe has two deliberately different contracts:

- without `expect_true`, pgdrill proves only that `psql` executed the query and
  returned a successful exit status;
- with `expect_true: true`, use one trusted query valid as a derived table,
  optionally ending in a single semicolon. It must return one row and one
  column of PostgreSQL type `boolean` with value true. A text `t`, a domain
  over boolean, extra rows or columns (including NULL), empty results and
  multiple statements do not satisfy this contract.

The wrapper projects the first column's type OID alongside all result columns
and requests at most two rows. Only the exact unaligned output `16|t` plus
one newline passes. During local timestamp recovery the same statement also
requires paused replay. A successful typed assertion records
`assertion_format=bool-v1` on its check and command. A timestamp assertion
links to the verified PostgreSQL start via `assertion_start_key`.

Boolean assertion mode runs `psql` with user startup files disabled, unaligned
tuples-only output, and `ON_ERROR_STOP=1`. It bounds assertion output to 1 MiB
and evaluates the unredacted result only in process. The durable command
evidence does not retain assertion stdout; it retains byte counts, truncation
state, structured exit status, and
`stdout_policy=assertion_value_not_retained`. Query text remains part of the
immutable probe configuration and command evidence, so do not embed secrets in
SQL literals.

Use a reviewed, read-only predicate whose expected value is meaningful at the
requested recovery point. pgdrill does not parse SQL to prove that it is
read-only and does not automatically compare the restored server with a live
source. Baseline provenance belongs in the agreed recovery claim. See
[assurance-boundary.md](assurance-boundary.md).

Every probe has a command deadline. An omitted timeout defaults to `1h`; set an
explicit value from measured runtime for large `pg_amcheck` or `pg_dump`
checks. See [configuration.md](configuration.md) for the complete deadline
policy.

For `pg_isready`, the configured timeout is an overall readiness deadline.
Exit statuses 1 (rejecting connections) and 2 (no response) are retried once
per second, with each attempt bounded to at most three seconds and retained as
separate command evidence. Invalid parameters and command-start failures stop
immediately.

## Presets

Presets expand into ordinary probes before execution:

- `readiness`: `pg_isready`
- `smoke`: `pg_isready` and a boolean SQL `select 1 = 1` assertion
- `structural`: `pg_isready`, `pg_amcheck`, and schema-only `pg_dump`

The `pg_dump` probe writes its generated payload to the platform null device.
The command still reads and serializes the selected database objects, but schema
or data contents are not copied into the drill report; only command/status
evidence is retained.

Preset config supports only common fields:

- `name`: optional prefix added to generated probe names
- `timeout`: applied to every generated probe
- `redact_values`: copied to every generated probe

The runtime connection string is always redacted from durable command
evidence, including arguments, output, and command-start errors. Use
`redact_values` for additional secrets in custom query text or native options.

Example:

```yaml
probes:
  - preset: smoke
    name: quick
    timeout: 10s
```

This expands to `quick_pg_isready` and `quick_select_1`. The SQL probe uses
boolean assertion mode; a successful `psql` exit with an unexpected result is
not enough to pass it.
