-- Run once in the source database before taking the first eligible backup.
-- Use a trusted owner and keep the marker table append-only during the drill.
\set ON_ERROR_STOP on
BEGIN;
CREATE SCHEMA pgdrill;
CREATE TABLE pgdrill.freshness_marker (
    token pg_catalog.uuid PRIMARY KEY,
    marked_at pg_catalog.timestamptz NOT NULL
);
COMMIT;
