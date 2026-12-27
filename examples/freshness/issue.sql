-- Run on the primary in a dedicated session with psql -X -qAt -f issue.sql.
-- Retain stdout separately from the archive only on successful exit.
\set ON_ERROR_STOP on
BEGIN;
SET LOCAL search_path = pg_catalog;
SET LOCAL synchronous_commit = on;

-- Sample the source clock before commit. This gives a conservative bound on
-- the marker's age. A receipt must never be published for a failed commit.
INSERT INTO pgdrill.freshness_marker (token, marked_at)
SELECT gen_random_uuid(), clock_timestamp()
FROM pg_class
WHERE oid = 'pgdrill.freshness_marker'::regclass
  AND relkind = 'r' AND relpersistence = 'p'
  AND NOT pg_is_in_recovery()
RETURNING json_build_object(
    'schema_version', 'pgdrill.marker/v1',
    'system_identifier', (SELECT system_identifier::text FROM pg_control_system()),
    'database', current_database(),
    'token', token,
    'marked_at', to_char(marked_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
)::text AS receipt
\gset
COMMIT;
SELECT :'receipt';
