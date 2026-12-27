#!/usr/bin/env bash
set -Eeuo pipefail
export PATH=/usr/local/bin:/usr/lib/postgresql/15/bin:/usr/bin:/bin
export PGHOST=/srv/pgdrill-scheduling/socket PGPORT=55431 PGUSER=postgres PGDATABASE=postgres
export WALG_FILE_PREFIX=/srv/pgdrill-scheduling/repository WALG_COMPRESSION_METHOD=lz4
data=/srv/pgdrill-scheduling/source
initdb -D "$data" --auth-local trust --auth-host reject --data-checksums --locale C.UTF-8
cp /opt/schedule-input/source.conf "$data/postgresql.conf"
pg_ctl -D "$data" -l "$data/server.log" -w -t 30 start
trap 'pg_ctl -D "$data" -m fast -w -t 30 stop' EXIT
psql -X -v ON_ERROR_STOP=1 -f /opt/schedule-input/source.sql
wal-g backup-push "$data"
psql -X -v ON_ERROR_STOP=1 -c "INSERT INTO public.pgdrill_integration_probe VALUES (101, 'post-backup-wal-sentinel');"
wal=$(psql -XAtqc 'select pg_walfile_name(pg_current_wal_lsn())')
psql -XAtqc 'select pg_switch_wal()'
for _ in $(seq 1 60); do
  archived=$(psql -XAtqc "select coalesce(last_archived_wal, '') from pg_stat_archiver")
  if [[ "$archived" == "$wal" || "$archived" > "$wal" ]]; then
    printf 'Sentinel WAL archived: %s\n' "$wal"
    exit 0
  fi
  sleep 1
done
exit 1
