#!/usr/bin/env bash

set -Eeuo pipefail
umask 022

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly SCRIPT_DIR
ROOT="$(cd -- "${SCRIPT_DIR}/../.." && pwd)"
readonly ROOT
readonly MATRIX_DEFINITION="${SCRIPT_DIR}/native-matrix.tsv"

usage() {
  cat <<'EOF'
Usage: test/integration/native-matrix.sh [--list] SCOPE

Scopes:
  current     Current provider releases on the current PostgreSQL release.
  postgresql  Current WAL-G across every pinned supported PostgreSQL major.
  providers   Previous pinned provider releases on PostgreSQL 17.
  full        Union of current, postgresql, and providers without duplicates.
EOF
}

matrix_cells() {
  local matrix_scope="$1"

  case "${matrix_scope}" in
    current | postgresql | providers | full) ;;
    *)
      printf 'unsupported compatibility matrix scope: %s\n' "${matrix_scope}" >&2
      usage >&2
      return 2
      ;;
  esac

  awk -F '\t' -v scope="${matrix_scope}" '
    NR == 1 { next }
    scope == "full" || ("," $5 ",") ~ ("," scope ",") {
      printf "%s|%s|%s|%s\n", $1, $2, $3, $4
    }
  ' "${MATRIX_DEFINITION}"
}

list_only=false
if [[ "${1:-}" == "--list" ]]; then
  list_only=true
  shift
fi
if [[ "$#" -ne 1 ]]; then
  usage >&2
  exit 2
fi
readonly scope="$1"

if [[ "${list_only}" == "true" ]]; then
  printf 'cell_id\tprovider\tprovider_version\tpostgresql_version\n'
  matrix_cells "${scope}" | tr '|' '\t'
  exit 0
fi

for command_name in awk date git go mkdir sed tee; do
  command -v "${command_name}" >/dev/null 2>&1 || {
    printf 'required command is unavailable: %s\n' "${command_name}" >&2
    exit 1
  }
done

[[ -r "${MATRIX_DEFINITION}" ]] || {
  printf 'native compatibility matrix definition is unreadable: %s\n' \
    "${MATRIX_DEFINITION}" >&2
  exit 1
}

expected_go_version="go$(sed -n '1p' "${ROOT}/.go-version")"
readonly expected_go_version
actual_go_version="$(go env GOVERSION)"
readonly actual_go_version
if [[ "${actual_go_version}" != "${expected_go_version}" ]]; then
  printf 'compatibility matrix toolchain mismatch: expected %s, got %s\n' \
    "${expected_go_version}" "${actual_go_version}" >&2
  exit 1
fi

readonly require_clean="${PGDRILL_INTEGRATION_REQUIRE_CLEAN:-true}"
case "${require_clean}" in
  true | false) ;;
  *)
    printf 'PGDRILL_INTEGRATION_REQUIRE_CLEAN must be true or false\n' >&2
    exit 2
    ;;
esac

git -C "${ROOT}" rev-parse --is-inside-work-tree >/dev/null 2>&1 || {
  printf 'compatibility matrix must run from a Git checkout\n' >&2
  exit 1
}
commit="$(git -C "${ROOT}" rev-parse HEAD)"
readonly commit
dirty_tree=false
if [[ -n "$(git -C "${ROOT}" status --porcelain --untracked-files=normal)" ]]; then
  dirty_tree=true
fi
if [[ "${require_clean}" == "true" && "${dirty_tree}" == "true" ]]; then
  printf 'compatibility matrix requires a clean Git worktree\n' >&2
  exit 1
fi
readonly dirty_tree

run_stamp="$(date -u +%Y%m%dT%H%M%SZ)-$$"
readonly run_stamp
readonly output_root="${PGDRILL_INTEGRATION_MATRIX_OUTPUT:-${ROOT}/.cache/integration/matrix/${run_stamp}}"
readonly logs_dir="${output_root}/logs"
readonly summary_path="${output_root}/summary.tsv"
readonly metadata_path="${output_root}/metadata.txt"
mkdir -p "${logs_dir}"

started_at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
readonly started_at
{
  printf 'scope=%s\n' "${scope}"
  printf 'started_at=%s\n' "${started_at}"
  printf 'commit=%s\n' "${commit}"
  printf 'dirty_tree=%s\n' "${dirty_tree}"
  printf 'require_clean=%s\n' "${require_clean}"
  printf 'target_arch=%s\n' "${PGDRILL_INTEGRATION_TARGET_ARCH:-docker-daemon-native}"
  printf 'go_version=%s\n' "${actual_go_version}"
} >"${metadata_path}"
printf 'cell_id\tprovider\tprovider_version\tpostgresql_version\tstatus\texit_code\tduration_seconds\tlog\n' \
  >"${summary_path}"

run_cell() {
  local cell_id="$1"
  local provider="$2"
  local provider_version="$3"
  local postgres_version="$4"
  local provider_version_env provider_script started_epoch finished_epoch duration_seconds
  local command_status status log_path

  case "${provider}" in
    walg)
      provider_version_env="PGDRILL_INTEGRATION_WALG_VERSION=${provider_version}"
      provider_script="${SCRIPT_DIR}/walg/run.sh"
      ;;
    barman)
      provider_version_env="PGDRILL_INTEGRATION_BARMAN_VERSION=${provider_version}"
      provider_script="${SCRIPT_DIR}/barman/run.sh"
      ;;
    pgbackrest)
      provider_version_env="PGDRILL_INTEGRATION_PGBACKREST_VERSION=${provider_version}"
      provider_script="${SCRIPT_DIR}/pgbackrest/run.sh"
      ;;
    pgprobackup)
      provider_version_env="PGDRILL_INTEGRATION_PGPROBACKUP_VERSION=${provider_version}"
      provider_script="${SCRIPT_DIR}/pgprobackup/run.sh"
      ;;
    *)
      printf 'internal error: unsupported matrix provider %s\n' "${provider}" >&2
      return 2
      ;;
  esac

  log_path="${logs_dir}/${cell_id}.log"
  started_epoch="$(date +%s)"
  printf '[integration/matrix] START %s: %s %s, PostgreSQL %s\n' \
    "${cell_id}" "${provider}" "${provider_version}" "${postgres_version}"

  set +e
  env \
    "PGDRILL_INTEGRATION_POSTGRES_VERSION=${postgres_version}" \
    "PGDRILL_INTEGRATION_REQUIRE_CLEAN=${require_clean}" \
    "${provider_version_env}" \
    PGDRILL_INTEGRATION_WALG_STORAGE=file \
    "${provider_script}" 2>&1 | tee "${log_path}"
  command_status="${PIPESTATUS[0]}"
  set -e

  finished_epoch="$(date +%s)"
  duration_seconds="$((finished_epoch - started_epoch))"
  status=pass
  if [[ "${command_status}" -ne 0 ]]; then
    status=fail
  fi
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\tlogs/%s.log\n' \
    "${cell_id}" \
    "${provider}" \
    "${provider_version}" \
    "${postgres_version}" \
    "${status}" \
    "${command_status}" \
    "${duration_seconds}" \
    "${cell_id}" >>"${summary_path}"
  printf '[integration/matrix] %s %s in %ss\n' \
    "$(printf '%s' "${status}" | tr '[:lower:]' '[:upper:]')" \
    "${cell_id}" \
    "${duration_seconds}"

  [[ "${command_status}" -eq 0 ]]
}

failure_count=0
cell_count=0
while IFS='|' read -r cell_id provider provider_version postgres_version; do
  [[ -n "${cell_id}" ]] || continue
  cell_count="$((cell_count + 1))"
  if ! run_cell "${cell_id}" "${provider}" "${provider_version}" "${postgres_version}"; then
    failure_count="$((failure_count + 1))"
  fi
done < <(matrix_cells "${scope}")

finished_at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
{
  printf 'finished_at=%s\n' "${finished_at}"
  printf 'cell_count=%s\n' "${cell_count}"
  printf 'failure_count=%s\n' "${failure_count}"
} >>"${metadata_path}"

printf '[integration/matrix] summary: %s\n' "${summary_path}"
if [[ "${failure_count}" -ne 0 ]]; then
  printf '[integration/matrix] FAIL: %s of %s cells failed\n' \
    "${failure_count}" "${cell_count}" >&2
  exit 1
fi
printf '[integration/matrix] PASS: %s cells passed\n' "${cell_count}"
