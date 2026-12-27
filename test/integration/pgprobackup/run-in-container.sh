#!/usr/bin/env bash

set -Eeuo pipefail
umask 022

# shellcheck source=test/integration/lib/history.sh
source /opt/pgdrill/test/history.sh

readonly POSTGRES_VERSION="${PGDRILL_POSTGRES_VERSION:?PGDRILL_POSTGRES_VERSION is required}"
readonly POSTGRES_MAJOR="${PGDRILL_POSTGRES_MAJOR:?PGDRILL_POSTGRES_MAJOR is required}"
readonly POSTGRES_SOURCE_SHA256="${PGDRILL_POSTGRES_SOURCE_SHA256:?PGDRILL_POSTGRES_SOURCE_SHA256 is required}"
readonly PGBIN="/opt/postgresql/bin"
readonly PGDRILL="/opt/pgdrill/bin/pgdrill"
readonly PGPROBACKUP="${PGBIN}/pg_probackup"
readonly CONFIG="/opt/pgdrill/test/pgdrill.yaml"
readonly PITR_CONFIG_TEMPLATE="/opt/pgdrill/test/pgdrill-pitr.yaml.tmpl"
readonly ROOT="/validation"
readonly PITR_CONFIG="${ROOT}/pgdrill-pitr.yaml"
readonly SOURCE_DATA="${ROOT}/source-data"
readonly SOURCE_SOCKET="${ROOT}/source-socket"
readonly SOURCE_LOG="${ROOT}/source.log"
readonly BACKUP_DIR="${ROOT}/backup"
readonly ARCHIVE_GET_DATA="${ROOT}/archive-get-data"
readonly HISTORY="${ROOT}/history"
readonly INSTANCE="integration"
readonly WORK_DIR="${ROOT}/work/restore"
readonly SOURCE_PORT="55431"
readonly EXPECTED_COMMIT="${PGDRILL_EXPECTED_COMMIT:?PGDRILL_EXPECTED_COMMIT is required}"
readonly EXPECTED_VERSION="${PGDRILL_EXPECTED_VERSION:?PGDRILL_EXPECTED_VERSION is required}"
readonly EXPECTED_PGPROBACKUP_VERSION="${PGDRILL_EXPECTED_PGPROBACKUP_VERSION:?PGDRILL_EXPECTED_PGPROBACKUP_VERSION is required}"
readonly EXPECTED_PGPROBACKUP_COMMIT="${PGDRILL_EXPECTED_PGPROBACKUP_COMMIT:?PGDRILL_EXPECTED_PGPROBACKUP_COMMIT is required}"

export HOME="${ROOT}/home"
export TMPDIR="${ROOT}/tmp"
export PATH="/opt/pgdrill/bin:${PGBIN}:${PATH}"
export PGHOST="${SOURCE_SOCKET}"
export PGPORT="${SOURCE_PORT}"
export PGDATABASE="postgres"
export PGUSER="postgres"

log() {
  printf '[integration/pgprobackup] %s\n' "$*"
}

die() {
  printf '[integration/pgprobackup] ERROR: %s\n' "$*" >&2
  exit 1
}

retrieve_archived_wal() {
  local wal_name="$1"
  local archive_get_log="$2"
  local archive_get_wal="${ARCHIVE_GET_DATA}/pg_wal/${wal_name}"
  local archived=false

  rm -rf "${ARCHIVE_GET_DATA}"
  mkdir -p "${ARCHIVE_GET_DATA}/global" "${ARCHIVE_GET_DATA}/pg_wal"
  cp "${SOURCE_DATA}/global/pg_control" "${ARCHIVE_GET_DATA}/global/pg_control"
  : >"${archive_get_log}"
  for attempt in $(seq 1 60); do
    rm -f "${archive_get_wal}"
    printf 'attempt=%s wal=%s\n' "${attempt}" "${wal_name}" >>"${archive_get_log}"
    if (
      cd "${ARCHIVE_GET_DATA}"
      "${PGPROBACKUP}" archive-get \
        -B "${BACKUP_DIR}" \
        --instance="${INSTANCE}" \
        --wal-file-path="pg_wal/${wal_name}" \
        --wal-file-name="${wal_name}" >>"${archive_get_log}" 2>&1
    ); then
      archived=true
      break
    fi
    sleep 1
  done
  [[ "${archived}" == "true" && -s "${archive_get_wal}" ]] ||
    die "WAL ${wal_name} was not retrievable from pg_probackup"
  cmp -s "${BACKUP_DIR}/wal/${INSTANCE}/${wal_name}" "${archive_get_wal}" ||
    die "retrieved WAL ${wal_name} differs from the archive"
  rm -rf "${ARCHIVE_GET_DATA}"
}

source_running=false
cleanup() {
  status="$?"
  trap - EXIT
  set +e
  if [[ "${source_running}" == "true" ]]; then
    "${PGBIN}/pg_ctl" -D "${SOURCE_DATA}" -m fast -w -t 30 stop >/dev/null 2>&1
  fi
  if [[ -f "${SOURCE_LOG}" ]]; then
    cp "${SOURCE_LOG}" /output/source-postgres.log
  fi
  instance_config="${BACKUP_DIR}/backups/${INSTANCE}/pg_probackup.conf"
  if [[ -f "${instance_config}" ]]; then
    cp "${instance_config}" /output/pg_probackup.conf
  fi
  if ! pgdrill_integration_publish_output_tree /output; then
    status=1
  fi
  exit "${status}"
}
trap cleanup EXIT

[[ "$(id -u)" == "999" ]] || die "container must run as the postgres UID 999"
[[ -x "${PGDRILL}" ]] || die "pgdrill binary is not executable"
[[ -x "${PGPROBACKUP}" ]] || die "pg_probackup binary is not executable"
[[ -r "${CONFIG}" ]] || die "pgdrill config is not readable"
[[ -r "${PITR_CONFIG_TEMPLATE}" ]] || die "pgdrill PITR config template is not readable"
command -v perl >/dev/null 2>&1 || die "Perl is required for structured pg_probackup JSON parsing"

mkdir -p \
  "${HOME}" \
  "${TMPDIR}" \
  "${SOURCE_DATA}" \
  "${SOURCE_SOCKET}" \
  "${ROOT}/work"
chmod 0700 "${HOME}" "${TMPDIR}" "${SOURCE_DATA}" "${SOURCE_SOCKET}" "${ROOT}/work"

pgdrill_version="$(${PGDRILL} version)"
expected_version_prefix="pgdrill ${EXPECTED_VERSION} (${EXPECTED_COMMIT}, "
[[ "${pgdrill_version}" == "${expected_version_prefix}"* ]] ||
  die "pgdrill version is not bound to expected version/commit ${EXPECTED_VERSION}/${EXPECTED_COMMIT}"
pgprobackup_version="$(${PGPROBACKUP} version | tr '\n' ' ' | sed 's/[[:space:]]*$//')"
[[ "${pgprobackup_version}" == *"${EXPECTED_PGPROBACKUP_VERSION}"* ]] ||
  die "unexpected pg_probackup version: ${pgprobackup_version}; expected ${EXPECTED_PGPROBACKUP_VERSION}"
postgres_version="$("${PGBIN}/postgres" --version)"
[[ "${postgres_version}" == "postgres (PostgreSQL) ${POSTGRES_VERSION}"* ]] ||
  die "unexpected PostgreSQL version: ${postgres_version}"

{
  printf 'pg_probackup_source_commit=%s\n' "${EXPECTED_PGPROBACKUP_COMMIT}"
  printf 'postgresql_major=%s\n' "${POSTGRES_MAJOR}"
  printf 'postgresql_source_sha256=%s\n' "${POSTGRES_SOURCE_SHA256}"
  printf 'pg_configure=%s\n' "$("${PGBIN}/pg_config" --configure)"
} >/output/source-build.txt
sha256sum \
  "${PGPROBACKUP}" \
  "${PGBIN}/postgres" \
  "${PGBIN}/pg_amcheck" \
  "${PGBIN}/pg_dump" > /output/provider-binaries.sha256

log "initializing checksummed PostgreSQL source and backup catalog"
"${PGBIN}/initdb" \
  --pgdata "${SOURCE_DATA}" \
  --auth-local trust \
  --auth-host trust \
  --encoding UTF8 \
  --locale C.UTF-8 \
  --data-checksums >/output/initdb.log
"${PGPROBACKUP}" init -B "${BACKUP_DIR}" 2>&1 | tee /output/catalog-init.log
"${PGPROBACKUP}" add-instance \
  -B "${BACKUP_DIR}" \
  --instance="${INSTANCE}" \
  -D "${SOURCE_DATA}" 2>&1 | tee /output/add-instance.log

cat >>"${SOURCE_DATA}/postgresql.conf" <<EOF
listen_addresses = '127.0.0.1'
port = 55431
unix_socket_directories = '/validation/source-socket'
archive_mode = on
archive_command = '${PGPROBACKUP} archive-push -B /validation/backup --instance=integration --wal-file-path=%p --wal-file-name=%f'
archive_timeout = '10s'
wal_level = replica
max_wal_senders = 5
shared_buffers = '32MB'
log_min_messages = info
EOF

"${PGBIN}/pg_ctl" -D "${SOURCE_DATA}" -l "${SOURCE_LOG}" -w -t 30 start
source_running=true

log "creating the 100-row base-backup boundary"
"${PGBIN}/psql" --set ON_ERROR_STOP=1 <<'SQL'
CREATE EXTENSION amcheck;
CREATE TABLE public.pgdrill_integration_probe (
  id integer PRIMARY KEY,
  payload text NOT NULL,
  committed_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
INSERT INTO public.pgdrill_integration_probe (id, payload)
SELECT id, 'base-backup-row-' || id
FROM generate_series(1, 100) AS id;
CHECKPOINT;
SQL

log "taking a compressed pg_probackup full STREAM backup"
"${PGPROBACKUP}" backup \
  -B "${BACKUP_DIR}" \
  --instance="${INSTANCE}" \
  -b FULL \
  --stream \
  --temp-slot \
  --compress \
  --pghost="${SOURCE_SOCKET}" \
  --pgport="${SOURCE_PORT}" \
  --pgdatabase=postgres \
  --pguser=postgres \
  -j 2 2>&1 | tee /output/backup.log

backup_list_json="$(${PGPROBACKUP} show -B "${BACKUP_DIR}" --instance="${INSTANCE}" --format=json)"
backup_id="$(
  perl -MJSON::PP -0777 -e '
    my $data = decode_json(<>);
    die "expected one instance\n" unless ref($data) eq "ARRAY" && @$data == 1;
    my $backups = $data->[0]{backups};
    die "expected one backup\n" unless ref($backups) eq "ARRAY" && @$backups == 1;
    die "backup id is missing\n" unless defined $backups->[0]{id} && length $backups->[0]{id};
    print $backups->[0]{id};
  ' <<<"${backup_list_json}"
)"
[[ -n "${backup_id}" ]] || die "pg_probackup did not return a backup ID"

log "committing and archiving the post-backup WAL sentinel"
"${PGBIN}/psql" --set ON_ERROR_STOP=1 --command \
  "INSERT INTO public.pgdrill_integration_probe (id, payload) VALUES (101, 'post-backup-wal-sentinel');"
sentinel_wal="$("${PGBIN}/psql" -Atqc 'SELECT pg_walfile_name(pg_current_wal_lsn());')"
"${PGBIN}/psql" -Atqc 'SELECT pg_switch_wal();' >/dev/null

retrieve_archived_wal "${sentinel_wal}" /output/archive-get-sentinel.log
find "${BACKUP_DIR}/wal/${INSTANCE}" -type f -print | sort >/output/archive-files.txt

log "validating the native backup and WAL archive"
"${PGPROBACKUP}" validate \
  -B "${BACKUP_DIR}" \
  --instance="${INSTANCE}" \
  -i "${backup_id}" \
  -j 2 \
  --wal \
  --recovery-target=latest 2>&1 | tee /output/validate-before-drill.log

latest_row_count="$("${PGBIN}/psql" -Atqc 'SELECT count(*) FROM public.pgdrill_integration_probe;')"
[[ "${latest_row_count}" == "101" ]] ||
  die "source row count is ${latest_row_count}, expected 101 before latest recovery"
pitr_target_time="$(
  "${PGBIN}/psql" -Atqc \
    "SELECT to_char((date_trunc('second', clock_timestamp()) + interval '1 second') AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS\"Z\"');"
)"

log "capturing read-only preflight and catalog evidence"
"${PGDRILL}" doctor -f "${CONFIG}" -format json >/output/doctor.json
"${PGDRILL}" catalog list -f "${CONFIG}" -format json -evidence >/output/catalog.json

latest_run_id="integration-pgprobackup-latest-$(date -u +%Y%m%dT%H%M%SZ)"
log "running latest-recovery attempt ${latest_run_id}/attempt-1"
"${PGDRILL}" run \
  -f "${CONFIG}" \
  -run-id "${latest_run_id}" \
  -attempt-id attempt-1 \
  -history-dir "${HISTORY}" 2>&1 | tee /output/run.log

[[ -f /output/report.json ]] || die "pgdrill did not persist report.json"
"${PGDRILL}" report show /output/report.json | tee /output/report.txt

grep -Eq '^Status[[:space:]]+passed$' /output/report.txt || die "report status is not passed"
grep -Eq '^Policy[[:space:]]+5 passed, 0 failed, 0 unknown, 0 not configured$' /output/report.txt ||
  die "recovery policy did not produce five passed verdicts"
grep -Eq '^pg-probackup-validate[[:space:]]+-[[:space:]]+passed' /output/report.txt ||
  die "pg_probackup validate did not pass"
grep -Eq '^post_backup_wal_replayed[[:space:]]+sql[[:space:]]+passed' /output/report.txt ||
  die "post-backup WAL sentinel probe did not pass"
grep -Eq '^structural_amcheck[[:space:]]+amcheck[[:space:]]+passed' /output/report.txt ||
  die "pg_amcheck probe did not pass"
grep -Eq '^schema_dump[[:space:]]+pg_dump[[:space:]]+passed' /output/report.txt ||
  die "pg_dump probe did not pass"
grep -Eq '^cleanup[[:space:]]+true[[:space:]]+passed' /output/report.txt ||
  die "cleanup policy did not pass"
grep -F '"archive_mode": "off"' /output/report.json >/dev/null ||
  die "report does not retain the local-target archive_mode override"
[[ ! -e "${WORK_DIR}" ]] || die "owned restore work directory remains after cleanup"
pgdrill_integration_verify_history_attempt \
  "${PGDRILL}" \
  "${HISTORY}" \
  "${latest_run_id}" \
  attempt-1 \
  /output/latest-history

log "committing and archiving a transaction after the PITR boundary"
target_reached=false
for _ in $(seq 1 100); do
  if [[ "$("${PGBIN}/psql" -Atqc "SELECT clock_timestamp() > '${pitr_target_time}'::timestamptz;")" == "t" ]]; then
    target_reached=true
    break
  fi
  sleep 0.1
done
[[ "${target_reached}" == "true" ]] ||
  die "source clock did not pass PITR boundary ${pitr_target_time}"
"${PGBIN}/psql" --set ON_ERROR_STOP=1 --command \
  "INSERT INTO public.pgdrill_integration_probe (id, payload) VALUES (102, 'post-target-wal-sentinel');"
post_target_wal="$("${PGBIN}/psql" -Atqc 'SELECT pg_walfile_name(pg_current_wal_lsn());')"
"${PGBIN}/psql" -Atqc 'SELECT pg_switch_wal();' >/dev/null
retrieve_archived_wal "${post_target_wal}" /output/archive-get-post-target.log
find "${BACKUP_DIR}/wal/${INSTANCE}" -type f -print | sort >/output/archive-files.txt

source_row_count="$("${PGBIN}/psql" -Atqc 'SELECT count(*) FROM public.pgdrill_integration_probe;')"
[[ "${source_row_count}" == "102" ]] ||
  die "source row count is ${source_row_count}, expected 102 before timestamp recovery"

sed "s|__RECOVERY_TARGET_TIME__|${pitr_target_time}|g" \
  "${PITR_CONFIG_TEMPLATE}" >"${PITR_CONFIG}"
if grep -F '__RECOVERY_TARGET_TIME__' "${PITR_CONFIG}" >/dev/null; then
  die "PITR recovery timestamp placeholder was not resolved"
fi
cp "${PITR_CONFIG}" /output/pitr-config.yaml
"${PGDRILL}" doctor -f "${PITR_CONFIG}" -format json >/output/pitr-doctor.json

pitr_run_id="integration-pgprobackup-pitr-$(date -u +%Y%m%dT%H%M%SZ)"
log "running timestamp-PITR attempt ${pitr_run_id}/attempt-1 to ${pitr_target_time}"
"${PGDRILL}" run \
  -f "${PITR_CONFIG}" \
  -run-id "${pitr_run_id}" \
  -attempt-id attempt-1 \
  -history-dir "${HISTORY}" 2>&1 | tee /output/pitr-run.log

[[ -f /output/pitr-report.json ]] || die "pgdrill did not persist pitr-report.json"
"${PGDRILL}" report show /output/pitr-report.json | tee /output/pitr-report.txt

grep -Eq '^Status[[:space:]]+passed$' /output/pitr-report.txt ||
  die "timestamp PITR report status is not passed"
grep -Eq '^Policy[[:space:]]+5 passed, 0 failed, 0 unknown, 0 not configured$' \
  /output/pitr-report.txt ||
  die "timestamp PITR policy did not produce five passed verdicts"
grep -Eq '^pg-probackup-validate[[:space:]]+-[[:space:]]+passed' \
  /output/pitr-report.txt ||
  die "timestamp PITR pg_probackup validate did not pass"
grep -Eq '^timestamp_boundary_replayed[[:space:]]+sql[[:space:]]+passed' \
  /output/pitr-report.txt ||
  die "timestamp PITR did not prove the before/after transaction boundary"
grep -Eq '^structural_amcheck[[:space:]]+amcheck[[:space:]]+passed' \
  /output/pitr-report.txt ||
  die "timestamp PITR pg_amcheck probe did not pass"
grep -Eq '^schema_dump[[:space:]]+pg_dump[[:space:]]+passed' /output/pitr-report.txt ||
  die "timestamp PITR pg_dump probe did not pass"
grep -Eq '^cleanup[[:space:]]+true[[:space:]]+passed' /output/pitr-report.txt ||
  die "timestamp PITR cleanup policy did not pass"
grep -F '"type": "timestamp"' /output/pitr-report.json >/dev/null ||
  die "timestamp PITR report does not retain the recovery target type"
grep -F "\"value\": \"${pitr_target_time}\"" /output/pitr-report.json >/dev/null ||
  die "timestamp PITR report does not retain the exact recovery target"
grep -F '"inclusive": true' /output/pitr-report.json >/dev/null ||
  die "timestamp PITR report does not retain inclusive recovery semantics"
[[ ! -e "${WORK_DIR}" ]] || die "owned PITR restore work directory remains after cleanup"
pgdrill_integration_verify_history_attempt \
  "${PGDRILL}" \
  "${HISTORY}" \
  "${pitr_run_id}" \
  attempt-1 \
  /output/pitr-history
pgdrill_integration_capture_history_store "${PGDRILL}" "${HISTORY}" /output 2

{
  printf 'pgdrill=%s\n' "${pgdrill_version}"
  printf 'pg_probackup=%s\n' "${pgprobackup_version}"
  printf 'postgresql=%s\n' "${postgres_version}"
  printf 'latest_recovery_source_rows=%s\n' "${latest_row_count}"
  printf 'timestamp_recovery_target=%s\n' "${pitr_target_time}"
  printf 'source_rows_after_target=%s\n' "${source_row_count}"
  printf 'backup_id=%s\n' "${backup_id}"
  printf 'sentinel_wal=%s\n' "${sentinel_wal}"
  printf 'post_target_wal=%s\n' "${post_target_wal}"
  "${PGPROBACKUP}" show -B "${BACKUP_DIR}" --instance="${INSTANCE}" --format=json
} >/output/source-state.txt

log "PASS: latest recovery, timestamp PITR, native validation, probes, policy, and cleanup completed"
