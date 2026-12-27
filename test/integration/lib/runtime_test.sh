#!/usr/bin/env bash

set -Eeuo pipefail
umask 077

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly SCRIPT_DIR
readonly PGDRILL_INTEGRATION_LOG_PREFIX="integration/runtime-test"

# shellcheck source=test/integration/lib/runtime.sh
source "${SCRIPT_DIR}/runtime.sh"

fail() {
  printf '[integration/runtime-test] FAIL: %s\n' "$*" >&2
  exit 1
}

TEST_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/pgdrill-runtime-test.XXXXXX")"
readonly TEST_ROOT
trap 'rm -rf "${TEST_ROOT}"' EXIT

readonly VERSION="v1.2.3-rc.4"
readonly COMMIT="0123456789abcdef0123456789abcdef01234567"
readonly ARCHIVE_ROOT="pgdrill_1.2.3-rc.4_linux_arm64"
readonly STAGING="${TEST_ROOT}/staging"
readonly ARCHIVE="${TEST_ROOT}/${ARCHIVE_ROOT}.tar.gz"
mkdir -p "${STAGING}/${ARCHIVE_ROOT}"
printf '#!/bin/sh\nprintf "fixture\\n"\n' >"${STAGING}/${ARCHIVE_ROOT}/pgdrill"
chmod 0755 "${STAGING}/${ARCHIVE_ROOT}/pgdrill"
tar -czf "${ARCHIVE}" -C "${STAGING}" "${ARCHIVE_ROOT}/pgdrill"
ARCHIVE_SHA256="$(pgdrill_integration_sha256_file "${ARCHIVE}")"
readonly ARCHIVE_SHA256

PGDRILL_INTEGRATION_RELEASE_ARCHIVE="${ARCHIVE}" \
  pgdrill_integration_require_source_checkout "${TEST_ROOT}"
if (
  unset PGDRILL_INTEGRATION_RELEASE_ARCHIVE
  pgdrill_integration_require_source_checkout "${TEST_ROOT}"
) >/dev/null 2>&1; then
  fail "non-archive integration accepted a directory outside a Git checkout"
fi

target_arch="$(PGDRILL_INTEGRATION_TARGET_ARCH=amd64 pgdrill_integration_target_arch)"
[[ "${target_arch}" == "amd64" ]] ||
  fail "explicit target architecture was not retained"
if (
  export PGDRILL_INTEGRATION_TARGET_ARCH=x86_64
  pgdrill_integration_target_arch
) >/dev/null 2>&1; then
  fail "unsupported target architecture was accepted"
fi

[[ "$(pgdrill_integration_postgres_version)" == "18.4" ]] ||
  fail "unexpected default PostgreSQL version"
[[ "$(PGDRILL_INTEGRATION_POSTGRES_VERSION=17.10 pgdrill_integration_postgres_version)" == "17.10" ]] ||
  fail "explicit PostgreSQL version was not retained"
postgres_profiles=(
  "14.23|14|cc7216822b546330e29c2f91e123c8734a4c41795082145bb962aa712e8c94a5|525844ca03edbc43a4c5fb8ca09ddef2a82bd96a9b4f826542833b7183d44c60|cd81629f1100d56e155f0e16421f04c707cdf9e32a254d6491f0966d3ea7409f"
  "15.18|15|11df0df97fe3ea4ba9a791faaf39cee1d2fe571e78885b5b55d8517d27c323b4|2c64f6d1be50ea37f722d27b936abc6557e5fb95c995514bd9c43490ef8160ef|5708c35fea4837dd0be5d078f3fae751062edf80bc3b5d76a57f11dcfaf86bdb"
  "16.14|16|f6d077142737920858ce958ccdb75c6ee137a63b5b0853c70693d401ac7e3471|670391653713782e51974845b217c56fed4dd8729142299c43c919a8d3e15e00|adb26efde2a5bcee73db894ba3934a30946bc6221a849da3ecd941a50d443105"
  "17.10|17|078a03516dcdbdb705fecaf415ea3d13a956c589e46f09fed68a06fb00598c90|cb875afe6d2e8593c28c22d37d0fd7aaf035c43a42e2f7792cd4c09ceb6beac5|c274743e5423a554d3ebe3fcf73e489460397f538a1383d191a9c54774b04a49"
  "18.3|18|d95663fbbf3a80f81a9d98d895266bdcb74ba274bcc04ef6d76630a72dee016f|a145910d7079e9fbf73e6df19d5fcca0ce59d747cf7d97ac772bff28c3759c32|0c24d31b13a9801233f136bc80e908bda9577ab7e9c622e572eebc13c186ed4d"
  "18.4|18|81a81ec695fb0c7901407defaa1d2f7973617154cf27ba74e3a7ab8e64436094|4cc13dede823cab4e05290c7fb3350fb4e599ecabd9b07e6706b5d5e8f5bc929|0826e5f2996099babb925e09fb72bf2c6eb5d187cfcae20aa9291af1612307e4"
)
for profile in "${postgres_profiles[@]}"; do
  IFS='|' read -r pg_version pg_major source_sha amd64_sha arm64_sha <<<"${profile}"
  [[ "$(pgdrill_integration_postgres_major "${pg_version}")" == "${pg_major}" ]] ||
    fail "unexpected PostgreSQL ${pg_version} major"
  [[ "$(pgdrill_integration_postgres_source_sha256 "${pg_version}")" == "${source_sha}" ]] ||
    fail "unexpected PostgreSQL ${pg_version} source digest"
  [[ "$(pgdrill_integration_postgres_image "${pg_version}" amd64)" == "postgres@sha256:${amd64_sha}" ]] ||
    fail "unexpected linux/amd64 PostgreSQL ${pg_version} image"
  [[ "$(pgdrill_integration_postgres_image "${pg_version}" arm64)" == "postgres@sha256:${arm64_sha}" ]] ||
    fail "unexpected linux/arm64 PostgreSQL ${pg_version} image"
done
[[ "$(pgdrill_integration_postgres_cache_root /cache 18.4)" == "/cache" ]] ||
  fail "default PostgreSQL cache root changed"
[[ "$(pgdrill_integration_postgres_cache_root /cache 17.10)" == "/cache/postgresql-17.10" ]] ||
  fail "alternate PostgreSQL cache root is not isolated"
[[ "$(pgdrill_integration_component_cache_root /cache 18.4 wal-g 3.0.8 3.0.8)" == "/cache" ]] ||
  fail "default component cache root changed"
[[ "$(pgdrill_integration_component_cache_root /cache 17.10 wal-g 3.0.7 3.0.8)" == "/cache/postgresql-17.10/wal-g-3.0.7" ]] ||
  fail "alternate component cache root is not isolated"
if (
  export PGDRILL_INTEGRATION_POSTGRES_VERSION=17
  pgdrill_integration_postgres_version
) >/dev/null 2>&1; then
  fail "unsupported PostgreSQL version was accepted"
fi
if (pgdrill_integration_postgres_image 17.10 ppc64le) >/dev/null 2>&1; then
  fail "unsupported PostgreSQL architecture was accepted"
fi
if (pgdrill_integration_component_cache_root /cache 18.4 '../wal-g' 3.0.8 3.0.8) >/dev/null 2>&1; then
  fail "unsafe component cache name was accepted"
fi
if (pgdrill_integration_component_cache_root /cache 18.4 wal-g '../3.0.8' 3.0.8) >/dev/null 2>&1; then
  fail "unsafe component version was accepted"
fi
if (
  pgdrill_integration_prepare_image \
    "" image runtime 18.4 base Dockerfile . arm64 'lowercase=value'
) >/dev/null 2>&1; then
  fail "unsafe integration image build argument was accepted"
fi

definition_file="${TEST_ROOT}/Dockerfile"
printf 'FROM scratch\n' >"${definition_file}"
definition_v1="$(pgdrill_integration_image_definition_sha256 "${definition_file}" 'TOOL_VERSION=1.0.0')"
definition_v1_repeat="$(pgdrill_integration_image_definition_sha256 "${definition_file}" 'TOOL_VERSION=1.0.0')"
definition_v2="$(pgdrill_integration_image_definition_sha256 "${definition_file}" 'TOOL_VERSION=2.0.0')"
[[ "${definition_v1}" == "${definition_v1_repeat}" ]] ||
  fail "image definition digest is not deterministic"
[[ "${definition_v1}" != "${definition_v2}" ]] ||
  fail "image definition digest does not bind build argument values"

[[ "$(pgdrill_integration_minio_image amd64)" == \
  "quay.io/minio/minio@sha256:3f97c5651cb6662b880c787a232b6b34fec8d8922e08d6617b25d241a21164bb" ]] ||
  fail "unexpected linux/amd64 MinIO image"
[[ "$(pgdrill_integration_minio_image arm64)" == \
  "quay.io/minio/minio@sha256:54d3d6a0a58fb25b4e9943d1db3828d3b4de44666f911381b4fda57175488194" ]] ||
  fail "unexpected linux/arm64 MinIO image"
[[ "$(pgdrill_integration_minio_client_image amd64)" == \
  "quay.io/minio/mc@sha256:2582c2f48b1e31545143ba5285c67d7b38c8b8f6912142d0630686dc7aaac28b" ]] ||
  fail "unexpected linux/amd64 MinIO Client image"
[[ "$(pgdrill_integration_minio_client_image arm64)" == \
  "quay.io/minio/mc@sha256:d798ef4fe8f417b814a8968682c1e172cdfabe59da81b39e4d9cc108a355b271" ]] ||
  fail "unexpected linux/arm64 MinIO Client image"
if (pgdrill_integration_minio_image ppc64le) >/dev/null 2>&1; then
  fail "unsupported MinIO architecture was accepted"
fi

PGDRILL_INT_VERSION="${VERSION}"
PGDRILL_INT_COMMIT="${COMMIT}"
PGDRILL_INT_BUILD_DATE=""
PGDRILL_INT_RUNTIME_DIR="${TEST_ROOT}/runtime"
PGDRILL_INT_BINARY="${PGDRILL_INT_RUNTIME_DIR}/pgdrill"
mkdir -p "${PGDRILL_INT_RUNTIME_DIR}"
pgdrill_integration_use_release_archive \
  "${ARCHIVE}" \
  "${ARCHIVE_SHA256}" \
  linux \
  arm64

[[ "${PGDRILL_INT_BUILD_SOURCE}" == "supplied_release_archive" ]] ||
  fail "successful import did not record supplied_release_archive"
[[ "${PGDRILL_INT_RELEASE_ARCHIVE_SHA256}" == "${ARCHIVE_SHA256}" ]] ||
  fail "successful import did not retain the verified archive digest"
cmp "${STAGING}/${ARCHIVE_ROOT}/pgdrill" "${PGDRILL_INT_BINARY}" >/dev/null ||
  fail "extracted binary differs from the archive member"

(
  PGDRILL_INT_TARGET_OS=linux
  PGDRILL_INT_TARGET_ARCH=arm64
  go() {
    printf 'unexpected Go invocation\n' >"${TEST_ROOT}/go-invoked"
    return 127
  }
  pgdrill_integration_print_runtime_inventory arm64
) >"${TEST_ROOT}/archive-runtime.txt"
[[ ! -e "${TEST_ROOT}/go-invoked" ]] ||
  fail "supplied-archive runtime inventory invoked Go"
grep -Fx 'go=not-used-supplied-release-archive' "${TEST_ROOT}/archive-runtime.txt" >/dev/null ||
  fail "supplied-archive runtime inventory did not identify its build boundary"
pgdrill_integration_validate_runtime_inventory "${TEST_ROOT}/archive-runtime.txt" ||
  fail "supplied-archive runtime inventory is not canonical"

for build_source in dirty_source release_archive; do
  (
    PGDRILL_INT_TARGET_OS=linux
    PGDRILL_INT_TARGET_ARCH=arm64
    PGDRILL_INT_BUILD_SOURCE="${build_source}"
    PGDRILL_INT_GO_TOOLCHAIN=go9.8.7
    export GOTOOLCHAIN=go0.0.0
    export GOWORK=/unexpected/workspace
    go() {
      [[ "$*" == version && "${GOWORK}" == off ]] || return 1
      printf 'go version %s darwin/arm64\n' "${GOTOOLCHAIN}"
    }
    pgdrill_integration_print_runtime_inventory arm64
  ) >"${TEST_ROOT}/${build_source}-runtime.txt"
  grep -Fx 'go=go version go9.8.7 darwin/arm64' "${TEST_ROOT}/${build_source}-runtime.txt" >/dev/null ||
    fail "${build_source} inventory did not use the selected build toolchain"
  pgdrill_integration_validate_runtime_inventory "${TEST_ROOT}/${build_source}-runtime.txt" ||
    fail "${build_source} inventory is not canonical"
done

for toolchain in '' go malformed; do
  if (
    PGDRILL_INT_TARGET_OS=linux
    PGDRILL_INT_TARGET_ARCH=arm64
    PGDRILL_INT_BUILD_SOURCE=dirty_source
    PGDRILL_INT_GO_TOOLCHAIN="${toolchain}"
    go() { printf 'go version go0.0.0 darwin/arm64\n'; }
    pgdrill_integration_print_runtime_inventory arm64
  ) >/dev/null 2>&1; then
    fail "source inventory accepted a missing or invalid selected toolchain"
  fi
done

if (
  PGDRILL_INT_TARGET_OS=linux
  PGDRILL_INT_TARGET_ARCH=arm64
  PGDRILL_INT_BUILD_SOURCE=dirty_source
  PGDRILL_INT_GO_TOOLCHAIN=go9.8.7
  go() { printf 'go version go0.0.0 darwin/arm64\n'; }
  pgdrill_integration_print_runtime_inventory arm64
) >"${TEST_ROOT}/wrong-toolchain.txt" 2>&1; then
  fail "source inventory accepted a toolchain different from the selected build toolchain"
fi

if (
  PGDRILL_INT_TARGET_OS=linux
  PGDRILL_INT_TARGET_ARCH=arm64
  PGDRILL_INT_BUILD_SOURCE=release_archive
  PGDRILL_INT_GO_TOOLCHAIN=go9.8.7
  go() { return 127; }
  pgdrill_integration_print_runtime_inventory arm64
) >"${TEST_ROOT}/missing-toolchain.txt" 2>&1; then
  fail "source-built runtime inventory hid an unavailable Go toolchain"
fi
grep -F 'inspect Go toolchain for source-built runtime inventory' "${TEST_ROOT}/missing-toolchain.txt" >/dev/null ||
  fail "missing source toolchain did not produce an actionable failure"

if (
  PGDRILL_INT_VERSION="${VERSION}"
  PGDRILL_INT_COMMIT="${COMMIT}"
  PGDRILL_INT_RUNTIME_DIR="${TEST_ROOT}/bad-digest"
  PGDRILL_INT_BINARY="${PGDRILL_INT_RUNTIME_DIR}/pgdrill"
  mkdir -p "${PGDRILL_INT_RUNTIME_DIR}"
  pgdrill_integration_use_release_archive \
    "${ARCHIVE}" \
    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" \
    linux \
    arm64
) >/dev/null 2>&1; then
  fail "checksum mismatch was accepted"
fi

if (
  PGDRILL_INT_VERSION="v1.2.3/unsafe"
  PGDRILL_INT_COMMIT="${COMMIT}"
  PGDRILL_INT_RUNTIME_DIR="${TEST_ROOT}/bad-version"
  PGDRILL_INT_BINARY="${PGDRILL_INT_RUNTIME_DIR}/pgdrill"
  mkdir -p "${PGDRILL_INT_RUNTIME_DIR}"
  pgdrill_integration_use_release_archive \
    "${ARCHIVE}" \
    "${ARCHIVE_SHA256}" \
    linux \
    arm64
) >/dev/null 2>&1; then
  fail "unsafe version was accepted"
fi

for length in 8 41 63 65; do
  if (
    PGDRILL_INT_VERSION="${VERSION}"
    PGDRILL_INT_COMMIT="$(printf "%0${length}d" 0)"
    PGDRILL_INT_RUNTIME_DIR="${TEST_ROOT}/invalid-commit-${length}"
    PGDRILL_INT_BINARY="${PGDRILL_INT_RUNTIME_DIR}/pgdrill"
    mkdir -p "${PGDRILL_INT_RUNTIME_DIR}"
    pgdrill_integration_use_release_archive \
      "${ARCHIVE}" \
      "${ARCHIVE_SHA256}" \
      linux \
      arm64
  ) >"${TEST_ROOT}/invalid-commit.log" 2>&1; then
    fail "${length}-character commit was accepted"
  fi
  grep -F 'as a full lowercase Git object ID' "${TEST_ROOT}/invalid-commit.log" >/dev/null ||
    fail "unexpected failure for ${length}-character commit"
done

(
  PGDRILL_INT_COMMIT="$(printf '%064d' 0)"
  pgdrill_integration_use_release_archive "${ARCHIVE}" "${ARCHIVE_SHA256}" linux arm64
) >/dev/null || fail "full 64-character commit was rejected"

readonly RENAMED_ARCHIVE="${TEST_ROOT}/renamed.tar.gz"
cp "${ARCHIVE}" "${RENAMED_ARCHIVE}"
if (
  PGDRILL_INT_VERSION="${VERSION}"
  PGDRILL_INT_COMMIT="${COMMIT}"
  PGDRILL_INT_RUNTIME_DIR="${TEST_ROOT}/bad-name"
  PGDRILL_INT_BINARY="${PGDRILL_INT_RUNTIME_DIR}/pgdrill"
  mkdir -p "${PGDRILL_INT_RUNTIME_DIR}"
  pgdrill_integration_use_release_archive \
    "${RENAMED_ARCHIVE}" \
    "${ARCHIVE_SHA256}" \
    linux \
    arm64
) >/dev/null 2>&1; then
  fail "unexpected archive filename was accepted"
fi

readonly SYMLINK_STAGING="${TEST_ROOT}/symlink-staging"
readonly SYMLINK_ARCHIVE="${TEST_ROOT}/symlink/${ARCHIVE_ROOT}.tar.gz"
mkdir -p "${SYMLINK_STAGING}/${ARCHIVE_ROOT}" "$(dirname -- "${SYMLINK_ARCHIVE}")"
ln -s /bin/sh "${SYMLINK_STAGING}/${ARCHIVE_ROOT}/pgdrill"
tar -czf "${SYMLINK_ARCHIVE}" -C "${SYMLINK_STAGING}" "${ARCHIVE_ROOT}/pgdrill"
SYMLINK_SHA256="$(pgdrill_integration_sha256_file "${SYMLINK_ARCHIVE}")"
readonly SYMLINK_SHA256
if (
  PGDRILL_INT_VERSION="${VERSION}"
  PGDRILL_INT_COMMIT="${COMMIT}"
  PGDRILL_INT_RUNTIME_DIR="${TEST_ROOT}/symlink-runtime"
  PGDRILL_INT_BINARY="${PGDRILL_INT_RUNTIME_DIR}/pgdrill"
  mkdir -p "${PGDRILL_INT_RUNTIME_DIR}"
  pgdrill_integration_use_release_archive \
    "${SYMLINK_ARCHIVE}" \
    "${SYMLINK_SHA256}" \
    linux \
    arm64
) >/dev/null 2>&1; then
  fail "symlink pgdrill payload was accepted"
fi

readonly ARTIFACT_CACHE="${TEST_ROOT}/artifact-cache"
readonly ARTIFACT_OUTPUT="${ARTIFACT_CACHE}/runs/run-1"
mkdir -p "${ARTIFACT_OUTPUT}/state"
printf 'evidence\n' >"${ARTIFACT_OUTPUT}/evidence.txt"
printf 'host_context_before=none\nimage_01=tags=[] id=sha256:fixture\n' \
  >"${ARTIFACT_OUTPUT}/runtime.txt"
: >"${ARTIFACT_OUTPUT}/state/.lock"
chmod 000 "${ARTIFACT_OUTPUT}/state/.lock"
pgdrill_integration_finalize_artifacts "${ARTIFACT_OUTPUT}" "${ARTIFACT_CACHE}"
[[ -f "${ARTIFACT_OUTPUT}/state/.lock" && ! -s "${ARTIFACT_OUTPUT}/state/.lock" ]] ||
  fail "empty artifact lock was not retained"
grep -Fq './evidence.txt' "${ARTIFACT_OUTPUT}/checksums.txt" ||
  fail "visible artifact was not checksummed"
if grep -Fq './state/.lock' "${ARTIFACT_OUTPUT}/checksums.txt"; then
  fail "local artifact lock was included in the evidence manifest"
fi
readonly ARTIFACT_ROUNDTRIP="${TEST_ROOT}/artifact-roundtrip"
mkdir -p "${ARTIFACT_ROUNDTRIP}"
while IFS= read -r line; do
  path="${line#*  }"
  mkdir -p "${ARTIFACT_ROUNDTRIP}/$(dirname -- "${path}")"
  cp "${ARTIFACT_OUTPUT}/${path}" "${ARTIFACT_ROUNDTRIP}/${path}"
done <"${ARTIFACT_OUTPUT}/checksums.txt"
cp "${ARTIFACT_OUTPUT}/checksums.txt" "${ARTIFACT_ROUNDTRIP}/checksums.txt"
(
  cd "${ARTIFACT_ROUNDTRIP}"
  while IFS= read -r line; do
    expected="${line%%  *}"
    path="${line#*  }"
    [[ "$(pgdrill_integration_sha256_file "${path}")" == "${expected}" ]] || exit 1
  done <checksums.txt
) || fail "finalized artifact checksums do not survive a hidden-omitting round trip"
[[ "$(cat "${ARTIFACT_CACHE}/latest-run.txt")" == "${ARTIFACT_OUTPUT}" ]] ||
  fail "finalized artifact latest-run pointer is invalid"

receipt="${TEST_ROOT}/run-receipt.txt"
PGDRILL_INTEGRATION_RUN_RECEIPT="${receipt}" \
  pgdrill_integration_finalize_artifacts "${ARTIFACT_OUTPUT}" "${ARTIFACT_CACHE}"
[[ "$(cat "${receipt}")" == "${ARTIFACT_OUTPUT}" ]] ||
  fail "finalized artifact receipt did not identify its exact run"

for receipt_kind in existing-file symlink dangling-symlink missing-parent directory; do
  receipt="${TEST_ROOT}/receipt-${receipt_kind}"
  case "${receipt_kind}" in
    existing-file) printf 'preserved receipt\n' >"${receipt}" ;;
    symlink) ln -s "${TEST_ROOT}/run-receipt.txt" "${receipt}" ;;
    dangling-symlink) ln -s "${TEST_ROOT}/missing-receipt-target" "${receipt}" ;;
    missing-parent) receipt="${receipt}/run.txt" ;;
    directory) mkdir "${receipt}" ;;
  esac
  printf 'preserved latest\n' >"${ARTIFACT_CACHE}/latest-run.txt"
  if (
    PGDRILL_INTEGRATION_RUN_RECEIPT="${receipt}" \
      pgdrill_integration_finalize_artifacts "${ARTIFACT_OUTPUT}" "${ARTIFACT_CACHE}"
  ) >"${TEST_ROOT}/receipt-error.txt" 2>&1; then
    fail "accepted ${receipt_kind} as a new run receipt"
  fi
  grep -F 'integration run receipt' "${TEST_ROOT}/receipt-error.txt" >/dev/null ||
    fail "unexpected failure for ${receipt_kind} run receipt"
  [[ "$(cat "${ARTIFACT_CACHE}/latest-run.txt")" == 'preserved latest' ]] ||
    fail "failed run receipt advanced the latest-run pointer"
done
[[ "$(cat "${TEST_ROOT}/receipt-existing-file")" == 'preserved receipt' ]] ||
  fail "existing receipt was overwritten"
[[ "$(cat "${TEST_ROOT}/run-receipt.txt")" == "${ARTIFACT_OUTPUT}" ]] ||
  fail "symlink receipt target was overwritten"
[[ ! -e "${TEST_ROOT}/missing-receipt-target" ]] ||
  fail "dangling receipt symlink was followed"

for invalid_runtime in empty-value invalid-key duplicate-key empty; do
  runtime_path="${TEST_ROOT}/runtime-${invalid_runtime}.txt"
  case "${invalid_runtime}" in
    empty-value) printf 'host_context_before=\n' >"${runtime_path}" ;;
    invalid-key) printf 'HostContext=none\n' >"${runtime_path}" ;;
    duplicate-key) printf 'version=v1\nversion=v2\n' >"${runtime_path}" ;;
    empty) : >"${runtime_path}" ;;
  esac
  if pgdrill_integration_validate_runtime_inventory "${runtime_path}"; then
    fail "${invalid_runtime} runtime inventory was accepted"
  fi
done

readonly INVALID_RUNTIME_OUTPUT="${TEST_ROOT}/invalid-runtime/runs/run-1"
mkdir -p "${INVALID_RUNTIME_OUTPUT}"
printf 'host_context_before=\n' >"${INVALID_RUNTIME_OUTPUT}/runtime.txt"
if (
  export PGDRILL_INTEGRATION_RUN_RECEIPT="${TEST_ROOT}/invalid-runtime-receipt"
  pgdrill_integration_finalize_artifacts \
    "${INVALID_RUNTIME_OUTPUT}" \
    "${TEST_ROOT}/invalid-runtime"
) >/dev/null 2>&1; then
  fail "artifact with a noncanonical runtime inventory was finalized"
fi
[[ ! -e "${INVALID_RUNTIME_OUTPUT}/checksums.txt" ]] ||
  fail "invalid runtime inventory received an artifact manifest"
[[ ! -e "${TEST_ROOT}/invalid-runtime-receipt" ]] ||
  fail "invalid runtime inventory received a completion receipt"

readonly NONEMPTY_LOCK_OUTPUT="${TEST_ROOT}/nonempty-lock/runs/run-1"
mkdir -p "${NONEMPTY_LOCK_OUTPUT}/state"
printf 'active\n' >"${NONEMPTY_LOCK_OUTPUT}/state/.lock"
if (
  pgdrill_integration_finalize_artifacts \
    "${NONEMPTY_LOCK_OUTPUT}" \
    "${TEST_ROOT}/nonempty-lock"
) >/dev/null 2>&1; then
  fail "nonempty artifact lock was accepted"
fi

readonly HIDDEN_OUTPUT="${TEST_ROOT}/hidden/runs/run-1"
mkdir -p "${HIDDEN_OUTPUT}"
printf 'unexpected\n' >"${HIDDEN_OUTPUT}/.unexpected"
if (
  pgdrill_integration_finalize_artifacts \
    "${HIDDEN_OUTPUT}" \
    "${TEST_ROOT}/hidden"
) >/dev/null 2>&1; then
  fail "hidden artifact path was accepted"
fi

readonly UNREADABLE_OUTPUT="${TEST_ROOT}/unreadable/runs/run-1"
mkdir -p "${UNREADABLE_OUTPUT}"
printf 'private evidence\n' >"${UNREADABLE_OUTPUT}/evidence.txt"
chmod 000 "${UNREADABLE_OUTPUT}/evidence.txt"
if (
  pgdrill_integration_finalize_artifacts \
    "${UNREADABLE_OUTPUT}" \
    "${TEST_ROOT}/unreadable"
) >/dev/null 2>&1; then
  fail "unreadable artifact evidence was accepted"
fi
chmod 600 "${UNREADABLE_OUTPUT}/evidence.txt"

printf '[integration/runtime-test] PASS\n'
