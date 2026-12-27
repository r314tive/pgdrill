#!/usr/bin/env bash

set -Eeuo pipefail
umask 022

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly SCRIPT_DIR
ROOT="$(cd -- "${SCRIPT_DIR}/../../.." && pwd)"
readonly ROOT
readonly CACHE_BASE_DEFAULT="${ROOT}/.cache/integration/barman"
readonly DEFAULT_BARMAN_VERSION="3.19.1"
readonly BARMAN_VERSION="${PGDRILL_INTEGRATION_BARMAN_VERSION:-${DEFAULT_BARMAN_VERSION}}"
case "${BARMAN_VERSION}" in
  3.13.3)
    BARMAN_PACKAGE_VERSION="3.13.3-1"
    ;;
  3.19.1)
    BARMAN_PACKAGE_VERSION="3.19.1-3.pgdg13+1"
    ;;
  *)
    printf 'unsupported PGDRILL_INTEGRATION_BARMAN_VERSION: %s; expected 3.13.3 or 3.19.1\n' \
      "${BARMAN_VERSION}" >&2
    exit 1
    ;;
esac
readonly BARMAN_PACKAGE_VERSION
readonly VERSION_BASE="${PGDRILL_INTEGRATION_VERSION:-v0.0.0-integration}"
readonly PGDRILL_INTEGRATION_LOG_PREFIX="integration/barman-host"

# shellcheck source=test/integration/lib/runtime.sh
source "${SCRIPT_DIR}/../lib/runtime.sh"

POSTGRES_VERSION="$(pgdrill_integration_postgres_version)"
readonly POSTGRES_VERSION
POSTGRES_MAJOR="$(pgdrill_integration_postgres_major "${POSTGRES_VERSION}")"
readonly POSTGRES_MAJOR
if [[ "${BARMAN_VERSION}" == "3.13.3" && "${POSTGRES_MAJOR}" == "18" ]]; then
  pgdrill_integration_die \
    "Barman 3.13.3 compatibility profile is bounded to PostgreSQL 14-17"
fi
cache_base="${PGDRILL_INTEGRATION_CACHE:-${CACHE_BASE_DEFAULT}}"
CACHE_ROOT="$(pgdrill_integration_component_cache_root \
  "${cache_base}" \
  "${POSTGRES_VERSION}" \
  barman \
  "${BARMAN_VERSION}" \
  "${DEFAULT_BARMAN_VERSION}")"
readonly CACHE_ROOT
readonly RUNS_DIR="${CACHE_ROOT}/runs"

log() {
  pgdrill_integration_log "$@"
}

die() {
  pgdrill_integration_die "$@"
}

pgdrill_integration_require_commands awk docker git tar
pgdrill_integration_require_source_build_commands
docker info >/dev/null 2>&1 || die "Docker daemon is unavailable"
git -C "${ROOT}" rev-parse --is-inside-work-tree >/dev/null 2>&1 ||
  die "integration test must run from a Git checkout"

docker_arch="$(docker info --format '{{.Architecture}}')"
arch="$(pgdrill_integration_target_arch)"
readonly arch
POSTGRES_IMAGE="$(pgdrill_integration_postgres_image "${POSTGRES_VERSION}" "${arch}")"
readonly POSTGRES_IMAGE

pgdrill_integration_prepare_pgdrill "${ROOT}" "${CACHE_ROOT}" "${arch}" "${VERSION_BASE}"
readonly PGDRILL_BINARY="${PGDRILL_INT_BINARY}"
readonly version="${PGDRILL_INT_VERSION}"
readonly commit="${PGDRILL_INT_COMMIT}"

pgdrill_integration_prepare_image \
  "${PGDRILL_INTEGRATION_BARMAN_IMAGE:-}" \
  "pgdrill-barman-integration:${BARMAN_VERSION}-postgresql-${POSTGRES_VERSION}-${arch}" \
  "Barman ${BARMAN_VERSION}" \
  "${POSTGRES_VERSION}" \
  "${POSTGRES_IMAGE}" \
  "${SCRIPT_DIR}/Dockerfile" \
  "${SCRIPT_DIR}" \
  "${arch}" \
  "BARMAN_VERSION=${BARMAN_VERSION}" \
  "BARMAN_PACKAGE_VERSION=${BARMAN_PACKAGE_VERSION}"
readonly barman_image="${PGDRILL_INT_CONTAINER_IMAGE}"

run_stamp="$(date -u +%Y%m%dT%H%M%SZ)-$$"
readonly OUTPUT_DIR="${RUNS_DIR}/${run_stamp}"
readonly CONTAINER_NAME="pgdrill-barman-integration-${run_stamp}"
mkdir -p "${OUTPUT_DIR}"
chmod 0777 "${OUTPUT_DIR}"

{
  pgdrill_integration_print_image_inventory "${POSTGRES_IMAGE}"
  printf 'postgresql_version=%s\n' "${POSTGRES_VERSION}"
  printf 'postgresql_major=%s\n' "${POSTGRES_MAJOR}"
  printf 'barman_version=%s\n' "${BARMAN_VERSION}"
  printf 'barman_package_version=%s\n' "${BARMAN_PACKAGE_VERSION}"
  pgdrill_integration_print_runtime_inventory "${docker_arch}"
} >"${OUTPUT_DIR}/runtime.txt"

cleanup_container() {
  docker rm -f "${CONTAINER_NAME}" >/dev/null 2>&1 || true
  chmod 0750 "${OUTPUT_DIR}" >/dev/null 2>&1 || true
}
trap cleanup_container EXIT INT TERM

log "starting network-isolated rootless drill"
pgdrill_integration_docker_run "${CONTAINER_NAME}" "${arch}" 4294967296 \
  --mount "type=bind,src=${PGDRILL_BINARY},dst=/opt/pgdrill/bin/pgdrill,readonly" \
  --mount "type=bind,src=${SCRIPT_DIR}/run-in-container.sh,dst=/opt/pgdrill/test/run-in-container.sh,readonly" \
  --mount "type=bind,src=${SCRIPT_DIR}/../lib/history.sh,dst=/opt/pgdrill/test/history.sh,readonly" \
  --mount "type=bind,src=${SCRIPT_DIR}/pgdrill.yaml,dst=/opt/pgdrill/test/pgdrill.yaml,readonly" \
  --mount "type=bind,src=${SCRIPT_DIR}/pgdrill-pitr.yaml.tmpl,dst=/opt/pgdrill/test/pgdrill-pitr.yaml.tmpl,readonly" \
  --mount "type=bind,src=${SCRIPT_DIR}/barman.conf,dst=/opt/pgdrill/test/barman.conf,readonly" \
  --mount "type=bind,src=${SCRIPT_DIR}/barman.d,dst=/opt/pgdrill/test/barman.d,readonly" \
  --mount "type=bind,src=${OUTPUT_DIR},dst=/output" \
  --env "PGDRILL_EXPECTED_COMMIT=${commit}" \
  --env "PGDRILL_EXPECTED_VERSION=${version}" \
  --env "PGDRILL_EXPECTED_BARMAN_VERSION=${BARMAN_VERSION}" \
  --env "PGDRILL_POSTGRES_VERSION=${POSTGRES_VERSION}" \
  --env "PGDRILL_POSTGRES_MAJOR=${POSTGRES_MAJOR}" \
  "${barman_image}" \
  /opt/pgdrill/test/run-in-container.sh 2>&1 | tee "${OUTPUT_DIR}/container.log"
chmod 0750 "${OUTPUT_DIR}"
trap - EXIT INT TERM

pgdrill_integration_finalize_artifacts "${OUTPUT_DIR}" "${CACHE_ROOT}"

log "PASS: artifacts retained at ${OUTPUT_DIR}"
log "inspect from the source checkout with: go run ./cmd/pgdrill report show ${OUTPUT_DIR}/report.json"
