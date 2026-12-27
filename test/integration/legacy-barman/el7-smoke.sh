#!/usr/bin/env bash

set -Eeuo pipefail
umask 077

readonly IMAGE="centos@sha256:be65f488b7764ad3638f236b7b515b3678369a5124c47b8d32916d6487418ea4"
readonly PLATFORM="linux/amd64"

fail() {
  printf '[integration/legacy-barman-el7] FAIL: %s\n' "$*" >&2
  exit 1
}

if [[ "$#" -lt 3 || "$#" -gt 4 ]]; then
  fail "usage: $0 <linux-amd64-archive> <version> <full-commit> [archive-root]"
fi

readonly ARCHIVE="$1"
readonly VERSION="$2"
readonly COMMIT="$3"
readonly ARCHIVE_VERSION="${VERSION#v}"
readonly ARCHIVE_ROOT="${4:-pgdrill_${ARCHIVE_VERSION}_linux_amd64}"

[[ -f "${ARCHIVE}" ]] || fail "release archive is unreadable: ${ARCHIVE}"
[[ "${VERSION}" == v* ]] || fail "release version must begin with v: ${VERSION}"
[[ "${COMMIT}" =~ ^[0-9a-f]{40}$ ]] || fail "release commit must be a full lowercase object ID"
[[ "${ARCHIVE_ROOT}" =~ ^pgdrill_[A-Za-z0-9._-]+_linux_amd64$ ]] ||
  fail "archive root is unsafe: ${ARCHIVE_ROOT}"

TEST_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/pgdrill-legacy-barman-el7.XXXXXX")"
readonly TEST_ROOT
trap 'rm -rf "${TEST_ROOT}"' EXIT

tar -xzf "${ARCHIVE}" -C "${TEST_ROOT}"
readonly BUNDLE="${TEST_ROOT}/${ARCHIVE_ROOT}"
readonly BINARY="${BUNDLE}/pgdrill"
readonly RECOVERY_INFO="${TEST_ROOT}/.barman-recover.info"

[[ -f "${BINARY}" && ! -L "${BINARY}" && -x "${BINARY}" ]] ||
  fail "release archive does not contain an executable regular pgdrill payload"
printf '%s\n' 'begin_wal=000000010000000A0000000B' >"${RECOVERY_INFO}"
chmod 0600 "${RECOVERY_INFO}"

docker_args=(
  run
  --rm
  --platform "${PLATFORM}"
  --mount "type=bind,src=${TEST_ROOT},dst=/bundle,readonly"
  "${IMAGE}"
)
readonly -a docker_args

version_output="$(docker "${docker_args[@]}" "/bundle/${ARCHIVE_ROOT}/pgdrill" version)"
[[ "${version_output}" == "pgdrill ${VERSION} (${COMMIT},"* ]] ||
  fail "CentOS 7 userspace reported unexpected version: ${version_output}"

handoff_output="$(docker "${docker_args[@]}" \
  "/bundle/${ARCHIVE_ROOT}/pgdrill" \
  barman legacy-handoff \
  -recovery-info /bundle/.barman-recover.info \
  -format json)"
printf '%s\n' "${handoff_output}" | grep -Fq '"schema_version": "pgdrill.barman-legacy-handoff/v1"' ||
  fail "legacy handoff schema was not emitted"
printf '%s\n' "${handoff_output}" | grep -Fq '"wal_archive_name": "000000010000000A.zip"' ||
  fail "legacy handoff archive identity was not emitted"
printf '%s\n' "${handoff_output}" | grep -Fq '"scope": "derived_metadata_only"' ||
  fail "legacy handoff scope was not emitted"

printf '[integration/legacy-barman-el7] PASS\n'
