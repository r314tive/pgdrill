#!/usr/bin/env bash

set -Eeuo pipefail
umask 022

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly SCRIPT_DIR
ROOT="$(cd -- "${SCRIPT_DIR}/../.." && pwd)"
readonly ROOT

archive=""
archive_sha256=""
commit=""
provider="${DEMO_PROVIDER:-wal-g}"
runtime_from_archive="${PGDRILL_DEMO_RUNTIME_FROM_ARCHIVE:-false}"
version=""
provider_artifacts=()
provider_checks=()
original_args=("$@")

usage() {
  cat <<'EOF'
Usage:
  rehearse.sh \
    --provider wal-g|pgbackrest \
    --archive PATH \
    --archive-sha256 SHA256 \
    --commit FULL_GIT_OBJECT_ID \
    --version VERSION

Runs the selected real local provider restore drill with an exact Linux
release archive, then verifies the retained report and artifact checksums. The
archive may be a clean local release candidate or a published release.
EOF
}

require_option_argument() {
  [[ "$#" -ge 2 ]] || {
    printf '%s requires a value\n' "$1" >&2
    usage >&2
    exit 2
  }
}

die() {
  printf '[demo/local/%s] ERROR: %s\n' "${provider}" "$*" >&2
  exit 1
}

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

verify_checksums() {
  local directory="$1"

  if command -v sha256sum >/dev/null 2>&1; then
    (
      cd "${directory}"
      sha256sum -c checksums.txt
    )
  else
    (
      cd "${directory}"
      shasum -a 256 -c checksums.txt
    )
  fi
}

while [[ "$#" -gt 0 ]]; do
  case "$1" in
    --provider)
      require_option_argument "$@"
      provider="$2"
      shift 2
      ;;
    --archive)
      require_option_argument "$@"
      archive="$2"
      shift 2
      ;;
    --archive-sha256)
      require_option_argument "$@"
      archive_sha256="$2"
      shift 2
      ;;
    --commit)
      require_option_argument "$@"
      commit="$2"
      shift 2
      ;;
    --version)
      require_option_argument "$@"
      version="$2"
      shift 2
      ;;
    -h | --help)
      usage
      exit 0
      ;;
    *)
      die "unknown argument: $1"
      ;;
  esac
done

case "${provider}" in
  wal-g)
    integration_name="walg"
    provider_label="WAL-G"
    provider_checks=("wal-g-wal-verify-integrity")
    ;;
  pgbackrest)
    integration_name="pgbackrest"
    provider_label="pgBackRest"
    provider_checks=("pgbackrest-check" "pgbackrest-verify")
    provider_artifacts=("pgbackrest-info.json")
    ;;
  *)
    die "--provider must be wal-g or pgbackrest"
    ;;
esac
readonly integration_name provider_label
readonly -a provider_checks
readonly -a provider_artifacts
cache_root="${PGDRILL_INTEGRATION_CACHE:-${ROOT}/.cache/integration/${integration_name}}"
readonly cache_root

case "${runtime_from_archive}" in
  false | true) ;;
  *) die "PGDRILL_DEMO_RUNTIME_FROM_ARCHIVE must be true or false" ;;
esac

for command in awk docker grep mktemp sed tar; do
  command -v "${command}" >/dev/null 2>&1 ||
    die "required command is missing: ${command}"
done
if ! command -v sha256sum >/dev/null 2>&1 && ! command -v shasum >/dev/null 2>&1; then
  die "required SHA-256 tool is missing: install sha256sum or shasum"
fi
[[ -n "${archive}" && -f "${archive}" ]] ||
  die "a readable --archive is required"
[[ "${archive_sha256}" =~ ^[0-9a-f]{64}$ ]] ||
  die "--archive-sha256 must be a lowercase SHA-256 digest"
[[ "${commit}" =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] ||
  die "--commit must be a full lowercase Git object ID"
[[ "${version}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$ ]] ||
  die "--version must be a safe semantic version with a leading v"
[[ "$(sha256_file "${archive}")" == "${archive_sha256}" ]] ||
  die "release archive checksum does not match --archive-sha256"
docker info >/dev/null 2>&1 || die "Docker daemon is unavailable"

archive_dir="$(cd -- "$(dirname -- "${archive}")" && pwd -P)"
archive="${archive_dir}/$(basename -- "${archive}")"

if [[ "${runtime_from_archive}" == "true" ]]; then
  archive_name="$(basename -- "${archive}")"
  archive_root="${archive_name%.tar.gz}"
  case "${archive_name}" in
    "pgdrill_${version#v}_linux_amd64.tar.gz" | "pgdrill_${version#v}_linux_arm64.tar.gz") ;;
    *) die "release archive name does not match the requested Linux version" ;;
  esac

  if ! tar -tzf "${archive}" | awk -v root="${archive_root}/" '
    index($0, root) != 1 || $0 ~ /(^|\/)\.\.($|\/)/ { invalid = 1; exit 1 }
    $0 == root "demo/local/rehearse.sh" { found = 1 }
    END { exit (!invalid && found) ? 0 : 1 }
  '; then
    die "release archive does not contain a safe packaged demo runtime"
  fi

  runtime_dir="$(mktemp -d "${TMPDIR:-/tmp}/pgdrill-demo-runtime.XXXXXX")"
  trap 'rm -rf "${runtime_dir}"' EXIT
  if ! tar -xzf "${archive}" -C "${runtime_dir}"; then
    die "extract packaged demo runtime from release archive"
  fi
  packaged_rehearsal="${runtime_dir}/${archive_root}/demo/local/rehearse.sh"
  [[ -f "${packaged_rehearsal}" && ! -L "${packaged_rehearsal}" && -x "${packaged_rehearsal}" ]] ||
    die "release archive packaged demo runtime is not an executable regular file"

  env \
    PGDRILL_DEMO_RUNTIME_FROM_ARCHIVE=false \
    PGDRILL_INTEGRATION_CACHE="${cache_root}" \
    "${packaged_rehearsal}" "${original_args[@]}"
  exit $?
fi

printf '[demo/local/%s] running exact-release-artifact %s rehearsal\n' \
  "${provider}" "${provider_label}"
receipt_dir="$(mktemp -d "${TMPDIR:-/tmp}/pgdrill-demo-result.XXXXXX")"
trap 'rm -rf "${receipt_dir}"' EXIT
receipt_file="${receipt_dir}/run.txt"
env \
  PGDRILL_INTEGRATION_RUN_RECEIPT="${receipt_file}" \
  PGDRILL_INTEGRATION_COMMIT="${commit}" \
  PGDRILL_INTEGRATION_RELEASE_ARCHIVE="${archive}" \
  PGDRILL_INTEGRATION_RELEASE_ARCHIVE_SHA256="${archive_sha256}" \
  PGDRILL_INTEGRATION_VERSION="${version}" \
  "${ROOT}/test/integration/${integration_name}/run.sh"

[[ -f "${receipt_file}" && ! -L "${receipt_file}" ]] ||
  die "integration drill did not finalize this invocation's result"
awk 'NR != 1 || $0 == "" { invalid = 1 } END { exit (NR == 1 && !invalid) ? 0 : 1 }' \
  "${receipt_file}" || die "integration drill returned an invalid result receipt"
run_dir="$(sed -n '1p' "${receipt_file}")"
run_dir="$(cd -- "${run_dir}" && pwd -P)" ||
  die "integration drill result directory is unavailable"
cache_path="$(cd -- "${cache_root}" && pwd -P)"
case "${run_dir}" in
  "${cache_path}/runs/"* | "${cache_path}/"*/runs/*) ;;
  *) die "integration drill returned an unexpected artifact directory: ${run_dir}" ;;
esac

for artifact in \
  checksums.txt \
  pitr-config.yaml \
  pitr-report.json \
  pitr-report.txt \
  report.json \
  report.txt \
  runtime.txt \
  source-state.txt; do
  [[ -f "${run_dir}/${artifact}" ]] ||
    die "integration drill did not retain ${artifact}"
done
if ((${#provider_artifacts[@]} > 0)); then
  for artifact in "${provider_artifacts[@]}"; do
    [[ -f "${run_dir}/${artifact}" ]] ||
      die "integration drill did not retain ${artifact}"
  done
fi

verify_checksums "${run_dir}" >/dev/null
grep -Eq '^Status[[:space:]]+passed$' "${run_dir}/report.txt" ||
  die "retained report status is not passed"
grep -F "pgdrill ${version} (${commit}," "${run_dir}/report.txt" >/dev/null ||
  die "retained report is not bound to ${version}/${commit}"
grep -Eq '^post_backup_wal_replayed[[:space:]]+sql[[:space:]]+passed' "${run_dir}/report.txt" ||
  die "retained report does not prove post-backup WAL replay"
grep -Eq '^cleanup[[:space:]]+true[[:space:]]+passed' "${run_dir}/report.txt" ||
  die "retained report does not prove owned cleanup"
grep -Eq '^Status[[:space:]]+passed$' "${run_dir}/pitr-report.txt" ||
  die "retained timestamp PITR report status is not passed"
grep -Eq '^Policy[[:space:]]+5 passed, 0 failed, 0 unknown, 0 not configured$' \
  "${run_dir}/pitr-report.txt" ||
  die "retained timestamp PITR policy did not produce five passed verdicts"
grep -Eq '^timestamp_boundary_replayed[[:space:]]+sql[[:space:]]+passed' \
  "${run_dir}/pitr-report.txt" ||
  die "retained timestamp PITR report does not prove the before/after boundary"
grep -Eq '^cleanup[[:space:]]+true[[:space:]]+passed' "${run_dir}/pitr-report.txt" ||
  die "retained timestamp PITR report does not prove owned cleanup"
grep -F '"type": "timestamp"' "${run_dir}/pitr-report.json" >/dev/null ||
  die "retained timestamp PITR report has the wrong recovery target"
for check in "${provider_checks[@]}"; do
  grep -Eq "^${check}[[:space:]]+-[[:space:]]+passed" "${run_dir}/report.txt" ||
    die "retained latest report does not prove ${check}"
  grep -Eq "^${check}[[:space:]]+-[[:space:]]+passed" "${run_dir}/pitr-report.txt" ||
    die "retained timestamp PITR report does not prove ${check}"
done

printf '\n[demo/local/%s] PASS\n' "${provider}"
printf 'provider=%s\n' "${provider}"
printf 'release_archive_sha256=%s\n' "${archive_sha256}"
printf 'latest_report_sha256=%s\n' "$(sha256_file "${run_dir}/report.json")"
printf 'pitr_report_sha256=%s\n' "$(sha256_file "${run_dir}/pitr-report.json")"
printf 'artifacts=%s\n' "${run_dir}"
printf 'latest_report=%s\n' "${run_dir}/report.txt"
printf 'pitr_report=%s\n' "${run_dir}/pitr-report.txt"
