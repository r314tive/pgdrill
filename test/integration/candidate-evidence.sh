#!/usr/bin/env bash

set -Eeuo pipefail
umask 022

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly SCRIPT_DIR
ROOT="$(cd -- "${SCRIPT_DIR}/../.." && pwd)"
readonly ROOT
readonly DEFINITION="${SCRIPT_DIR}/candidate-evidence.tsv"
readonly PGDRILL_INTEGRATION_LOG_PREFIX="integration/candidate-evidence"

# shellcheck source=test/integration/lib/runtime.sh
source "${SCRIPT_DIR}/lib/runtime.sh"

usage() {
  cat <<'EOF'
Usage: test/integration/candidate-evidence.sh [--list]

Runs the exact-candidate WAL-G S3-compatible and CNPG Barman Cloud Plugin
evidence cells on the native host architecture.
EOF
}

candidate_cells() {
  awk -F '\t' 'NR > 1 { printf "%s|%s|%s|%s|%s|%s\n", $1, $2, $3, $4, $5, $6 }' \
    "${DEFINITION}"
}

if [[ "${1:-}" == "--list" ]]; then
  [[ "$#" -eq 1 ]] || { usage >&2; exit 2; }
  printf 'cell_id\tcomponent\timplementation\timplementation_version\tpostgresql_version\tscenario\n'
  candidate_cells | tr '|' '\t'
  exit 0
fi
if [[ "$#" -ne 0 ]]; then
  usage >&2
  exit 2
fi

pgdrill_integration_require_commands awk date docker git go mkdir sed tee tr uname
[[ -r "${DEFINITION}" ]] || pgdrill_integration_die "candidate evidence definition is unreadable"

expected_go_version="go$(sed -n '1p' "${ROOT}/.go-version")"
readonly expected_go_version
actual_go_version="$(go env GOVERSION)"
readonly actual_go_version
[[ "${actual_go_version}" == "${expected_go_version}" ]] ||
  pgdrill_integration_die \
    "candidate evidence toolchain mismatch: expected ${expected_go_version}, got ${actual_go_version}"

readonly require_clean="${PGDRILL_INTEGRATION_REQUIRE_CLEAN:-true}"
case "${require_clean}" in
  true | false) ;;
  *) pgdrill_integration_die "PGDRILL_INTEGRATION_REQUIRE_CLEAN must be true or false" ;;
esac

git -C "${ROOT}" rev-parse --is-inside-work-tree >/dev/null 2>&1 ||
  pgdrill_integration_die "candidate evidence campaign must run from a Git checkout"
commit="$(git -C "${ROOT}" rev-parse HEAD)"
readonly commit
dirty_tree=false
if [[ -n "$(git -C "${ROOT}" status --porcelain --untracked-files=normal)" ]]; then
  dirty_tree=true
fi
if [[ "${require_clean}" == "true" && "${dirty_tree}" == "true" ]]; then
  pgdrill_integration_die "candidate evidence campaign requires a clean Git worktree"
fi
readonly dirty_tree

host_os="$(pgdrill_integration_host_os)"
readonly host_os
host_arch="$(pgdrill_integration_host_arch)"
readonly host_arch
docker_arch="$(pgdrill_integration_docker_arch)"
readonly docker_arch
[[ "${docker_arch}" == "${host_arch}" ]] ||
  pgdrill_integration_die \
    "Docker architecture ${docker_arch} does not match host architecture ${host_arch}"

readonly candidate_version="${PGDRILL_INTEGRATION_VERSION:-v0.0.0-integration}"
run_stamp="$(date -u +%Y%m%dT%H%M%SZ)-$$"
readonly run_stamp
readonly campaign_base="${PGDRILL_INTEGRATION_CANDIDATE_CACHE:-${ROOT}/.cache/integration/supplemental}"
readonly output_root="${PGDRILL_INTEGRATION_CANDIDATE_OUTPUT:-${campaign_base}/${run_stamp}}"
readonly logs_dir="${output_root}/logs"
readonly components_dir="${output_root}/components"
readonly summary_path="${output_root}/summary.tsv"
readonly metadata_path="${output_root}/metadata.txt"
mkdir -p "${logs_dir}" "${components_dir}"

started_at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
readonly started_at
{
  printf 'scope=supplemental\n'
  printf 'started_at=%s\n' "${started_at}"
  printf 'commit=%s\n' "${commit}"
  printf 'version=%s\n' "${candidate_version}"
  printf 'dirty_tree=%s\n' "${dirty_tree}"
  printf 'require_clean=%s\n' "${require_clean}"
  printf 'target_os=%s\n' "${host_os}"
  printf 'target_arch=%s\n' "${host_arch}"
  printf 'go_version=%s\n' "${actual_go_version}"
} >"${metadata_path}"
printf 'cell_id\tcomponent\timplementation\timplementation_version\tpostgresql_version\tscenario\tstatus\texit_code\tduration_seconds\trun_dir\tlog\n' \
  >"${summary_path}"

run_cell() {
  local cell_id="$1"
  local component="$2"
  local implementation="$3"
  local implementation_version="$4"
  local postgresql_version="$5"
  local scenario="$6"
  local cache_root latest_file expected_run_dir script_path absolute_run_dir
  local started_epoch finished_epoch duration_seconds command_status status run_dir log_path
  local -a scenario_env

  case "${scenario}" in
    wal-g-s3)
      cache_root="${components_dir}/wal-g-s3"
      latest_file="${cache_root}/latest-run.txt"
      expected_run_dir="components/wal-g-s3/runs/unavailable"
      script_path="${SCRIPT_DIR}/walg/run.sh"
      scenario_env=(
        "PGDRILL_INTEGRATION_CACHE=${cache_root}"
        "PGDRILL_INTEGRATION_POSTGRES_VERSION=${postgresql_version}"
        "PGDRILL_INTEGRATION_TARGET_ARCH=${host_arch}"
        "PGDRILL_INTEGRATION_WALG_STORAGE=s3"
        "PGDRILL_INTEGRATION_WALG_VERSION=${implementation_version}"
      )
      ;;
    cnpg-plugin)
      cache_root="${components_dir}/cnpg"
      latest_file="${cache_root}/plugin/latest-run.txt"
      expected_run_dir="components/cnpg/plugin/runs/unavailable"
      script_path="${SCRIPT_DIR}/cnpg/run.sh"
      scenario_env=(
        "PGDRILL_INTEGRATION_CACHE=${cache_root}"
        "PGDRILL_CNPG_RECOVERY_MODE=plugin"
      )
      ;;
    *)
      pgdrill_integration_die "unsupported candidate evidence scenario ${scenario}"
      ;;
  esac

  log_path="${logs_dir}/${cell_id}.log"
  started_epoch="$(date +%s)"
  printf '[integration/candidate-evidence] START %s\n' "${cell_id}"
  set +e
  env \
    "PGDRILL_INTEGRATION_VERSION=${candidate_version}" \
    "PGDRILL_INTEGRATION_REQUIRE_CLEAN=${require_clean}" \
    "${scenario_env[@]}" \
    "${script_path}" 2>&1 | tee "${log_path}"
  command_status="${PIPESTATUS[0]}"
  set -e
  finished_epoch="$(date +%s)"
  duration_seconds="$((finished_epoch - started_epoch))"
  status=pass
  run_dir="${expected_run_dir}"
  if [[ "${command_status}" -ne 0 ]]; then
    status=fail
  elif [[ ! -r "${latest_file}" ]]; then
    status=fail
    command_status=1
  else
    absolute_run_dir="$(sed -n '1p' "${latest_file}")"
    case "${absolute_run_dir}" in
      "${output_root}"/*) run_dir="${absolute_run_dir#"${output_root}"/}" ;;
      *)
        status=fail
        command_status=1
        ;;
    esac
  fi

  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\tlogs/%s.log\n' \
    "${cell_id}" "${component}" "${implementation}" "${implementation_version}" \
    "${postgresql_version}" "${scenario}" "${status}" "${command_status}" \
    "${duration_seconds}" "${run_dir}" "${cell_id}" >>"${summary_path}"
  printf '[integration/candidate-evidence] %s %s in %ss\n' \
    "$(printf '%s' "${status}" | tr '[:lower:]' '[:upper:]')" \
    "${cell_id}" "${duration_seconds}"
  [[ "${command_status}" -eq 0 ]]
}

failure_count=0
cell_count=0
while IFS='|' read -r cell_id component implementation implementation_version postgresql_version scenario; do
  [[ -n "${cell_id}" ]] || continue
  cell_count="$((cell_count + 1))"
  if ! run_cell \
    "${cell_id}" "${component}" "${implementation}" "${implementation_version}" \
    "${postgresql_version}" "${scenario}"; then
    failure_count="$((failure_count + 1))"
  fi
done < <(candidate_cells)

finished_at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
{
  printf 'finished_at=%s\n' "${finished_at}"
  printf 'cell_count=%s\n' "${cell_count}"
  printf 'failure_count=%s\n' "${failure_count}"
} >>"${metadata_path}"

pgdrill_integration_finalize_artifacts "${output_root}" "${campaign_base}"
printf '[integration/candidate-evidence] summary: %s\n' "${summary_path}"
if [[ "${failure_count}" -ne 0 ]]; then
  pgdrill_integration_die "${failure_count} of ${cell_count} candidate evidence cells failed"
fi
printf '[integration/candidate-evidence] PASS: %s cells passed\n' "${cell_count}"
