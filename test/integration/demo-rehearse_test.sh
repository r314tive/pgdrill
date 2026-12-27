#!/usr/bin/env bash

set -Eeuo pipefail
umask 077

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly SCRIPT_DIR
ROOT="$(cd -- "${SCRIPT_DIR}/../.." && pwd)"
readonly ROOT

fail() {
  printf '[integration/demo-rehearse-test] FAIL: %s\n' "$*" >&2
  exit 1
}

TEST_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/pgdrill-demo-rehearse-test.XXXXXX")"
readonly TEST_ROOT
trap 'rm -rf "${TEST_ROOT}"' EXIT

readonly VERSION="v1.2.3-rc.4"
readonly COMMIT="0123456789abcdef0123456789abcdef01234567"
readonly ARCHIVE_ROOT="pgdrill_1.2.3-rc.4_linux_arm64"
readonly STAGING="${TEST_ROOT}/staging"
readonly BUNDLE="${STAGING}/${ARCHIVE_ROOT}"
readonly ARCHIVE="${TEST_ROOT}/${ARCHIVE_ROOT}.tar.gz"
readonly CACHE="${TEST_ROOT}/cache"
readonly FAKE_BIN="${TEST_ROOT}/bin"
readonly OUTPUT="${TEST_ROOT}/output.txt"

mkdir -p \
  "${BUNDLE}/demo/local" \
  "${BUNDLE}/test/integration/lib" \
  "${BUNDLE}/test/integration/walg" \
  "${FAKE_BIN}"
cp "${ROOT}/demo/local/rehearse.sh" "${BUNDLE}/demo/local/rehearse.sh"
cp "${ROOT}/test/integration/lib/runtime.sh" "${BUNDLE}/test/integration/lib/runtime.sh"
chmod 0755 "${BUNDLE}/demo/local/rehearse.sh"

cat >"${BUNDLE}/test/integration/walg/run.sh" <<'EOF'
#!/usr/bin/env bash

set -Eeuo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=test/integration/lib/runtime.sh
source "${SCRIPT_DIR}/../lib/runtime.sh"
export PGDRILL_INTEGRATION_LOG_PREFIX=integration/demo-fixture
cache_root="$(pgdrill_integration_component_cache_root \
  "${PGDRILL_INTEGRATION_CACHE:?}" \
  "$(pgdrill_integration_postgres_version)" wal-g 3.0.8 3.0.8)"
mkdir -p "${cache_root}/runs"
run_dir="$(mktemp -d "${cache_root}/runs/fixture.XXXXXX")"
printf '%s\n' "${run_dir}" >"${FIXTURE_CURRENT_RUN:?}"

cat >"${run_dir}/report.txt" <<EOF_REPORT
pgdrill ${PGDRILL_INTEGRATION_VERSION:?} (${PGDRILL_INTEGRATION_COMMIT:?}, fixture)
Status passed
wal-g-wal-verify-integrity - passed
post_backup_wal_replayed sql passed
cleanup true passed
EOF_REPORT
cat >"${run_dir}/pitr-report.txt" <<'EOF_PITR'
Status passed
Policy 5 passed, 0 failed, 0 unknown, 0 not configured
wal-g-wal-verify-integrity - passed
timestamp_boundary_replayed sql passed
cleanup true passed
EOF_PITR
printf '{"status":"passed"}\n' >"${run_dir}/report.json"
printf '{"type": "timestamp"}\n' >"${run_dir}/pitr-report.json"
printf 'fixture\n' >"${run_dir}/pitr-config.yaml"
printf 'fixture=true\n' >"${run_dir}/runtime.txt"
printf 'fixture\n' >"${run_dir}/source-state.txt"
if [[ "${FIXTURE_MODE:-}" != skip-finalize ]]; then
  pgdrill_integration_finalize_artifacts "${run_dir}" "${cache_root}"
fi
case "${FIXTURE_MODE:-}" in
  replace-latest) printf 'not-this-invocation\n' >"${cache_root}/latest-run.txt" ;;
  multiline-receipt) printf 'unexpected second line\n' >>"${PGDRILL_INTEGRATION_RUN_RECEIPT:?}" ;;
  outside-receipt) printf '%s\n' "${cache_root}/.." >"${PGDRILL_INTEGRATION_RUN_RECEIPT:?}" ;;
esac
EOF
chmod 0755 "${BUNDLE}/test/integration/walg/run.sh"

cat >"${FAKE_BIN}/docker" <<'EOF'
#!/usr/bin/env sh

[ "${1:-}" = "info" ]
EOF
chmod 0755 "${FAKE_BIN}/docker"

cat >"${FAKE_BIN}/git" <<'EOF'
#!/usr/bin/env sh

printf 'unexpected Git invocation: %s\n' "$*" >&2
exit 127
EOF
chmod 0755 "${FAKE_BIN}/git"

cat >"${FAKE_BIN}/go" <<'EOF'
#!/usr/bin/env sh

printf 'unexpected Go invocation: %s\n' "$*" >&2
exit 127
EOF
chmod 0755 "${FAKE_BIN}/go"

tar -czf "${ARCHIVE}" -C "${STAGING}" "${ARCHIVE_ROOT}"
ARCHIVE_SHA256="$(shasum -a 256 "${ARCHIVE}" | awk '{print $1}')"
readonly ARCHIVE_SHA256

readonly TEST_PATH="${FAKE_BIN}:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
export FIXTURE_CURRENT_RUN="${TEST_ROOT}/current-run.txt"
if ! PATH="${TEST_PATH}" \
  PGDRILL_DEMO_RUNTIME_FROM_ARCHIVE=true \
  PGDRILL_INTEGRATION_CACHE="${CACHE}" \
  /bin/bash "${ROOT}/demo/local/rehearse.sh" \
  --provider wal-g \
  --archive "${ARCHIVE}" \
  --archive-sha256 "${ARCHIVE_SHA256}" \
  --commit "${COMMIT}" \
  --version "${VERSION}" >"${OUTPUT}" 2>&1; then
  cat "${OUTPUT}" >&2
  fail "archive-only WAL-G rehearsal failed without Git or Go"
fi

grep -F 'provider=wal-g' "${OUTPUT}" >/dev/null ||
  fail "archive-only WAL-G rehearsal did not report its provider"
grep -F 'release_archive_sha256=' "${OUTPUT}" >/dev/null ||
  fail "archive-only WAL-G rehearsal did not report its archive digest"

if ! PATH="${TEST_PATH}" \
  PGDRILL_DEMO_RUNTIME_FROM_ARCHIVE=true \
  PGDRILL_INTEGRATION_POSTGRES_VERSION=17.10 \
  PGDRILL_INTEGRATION_CACHE="${CACHE}" \
  /bin/bash "${ROOT}/demo/local/rehearse.sh" \
  --provider wal-g \
  --archive "${ARCHIVE}" \
  --archive-sha256 "${ARCHIVE_SHA256}" \
  --commit "${COMMIT}" \
  --version "${VERSION}" >"${OUTPUT}" 2>&1; then
  cat "${OUTPUT}" >&2
  fail "versioned rehearsal failed with a previous default-version result"
fi
expected_run="$(cd -- "$(cat "${FIXTURE_CURRENT_RUN}")" && pwd -P)"
grep -Fx "artifacts=${expected_run}" "${OUTPUT}" >/dev/null ||
  fail "versioned rehearsal reported stale default-version evidence"

if PATH="${TEST_PATH}" \
  FIXTURE_MODE=skip-finalize \
  PGDRILL_DEMO_RUNTIME_FROM_ARCHIVE=true \
  PGDRILL_INTEGRATION_CACHE="${CACHE}" \
  /bin/bash "${ROOT}/demo/local/rehearse.sh" \
  --provider wal-g \
  --archive "${ARCHIVE}" \
  --archive-sha256 "${ARCHIVE_SHA256}" \
  --commit "${COMMIT}" \
  --version "${VERSION}" >"${OUTPUT}" 2>&1; then
  fail "rehearsal accepted stale evidence without finalizing the current run"
fi
grep -F "integration drill did not finalize this invocation's result" "${OUTPUT}" >/dev/null ||
  fail "missing finalization did not produce an actionable error"

for mode in replace-latest multiline-receipt outside-receipt; do
  if PATH="${TEST_PATH}" \
    FIXTURE_MODE="${mode}" \
    PGDRILL_DEMO_RUNTIME_FROM_ARCHIVE=true \
    PGDRILL_INTEGRATION_CACHE="${CACHE}" \
    /bin/bash "${ROOT}/demo/local/rehearse.sh" \
    --provider wal-g \
    --archive "${ARCHIVE}" \
    --archive-sha256 "${ARCHIVE_SHA256}" \
    --commit "${COMMIT}" \
    --version "${VERSION}" >"${OUTPUT}" 2>&1; then
    [[ "${mode}" == replace-latest ]] || fail "accepted ${mode}"
    expected_run="$(cd -- "$(cat "${FIXTURE_CURRENT_RUN}")" && pwd -P)"
    grep -Fx "artifacts=${expected_run}" "${OUTPUT}" >/dev/null ||
      fail "replaced latest-run pointer changed the selected result"
  else
    case "${mode}" in
      multiline-receipt) expected_error='invalid result receipt' ;;
      outside-receipt) expected_error='unexpected artifact directory' ;;
      *) cat "${OUTPUT}" >&2; fail "replaced shared pointer invalidated the current result" ;;
    esac
    grep -F "${expected_error}" "${OUTPUT}" >/dev/null ||
      fail "unexpected failure for ${mode}"
  fi
done

if PATH="${TEST_PATH}" \
  PGDRILL_DEMO_RUNTIME_FROM_ARCHIVE=true \
  PGDRILL_INTEGRATION_CACHE="${TEST_ROOT}/invalid-commit-cache" \
  /bin/bash "${ROOT}/demo/local/rehearse.sh" \
  --provider wal-g \
  --archive "${ARCHIVE}" \
  --archive-sha256 "${ARCHIVE_SHA256}" \
  --commit "${COMMIT}0" \
  --version "${VERSION}" >"${OUTPUT}" 2>&1; then
  fail "archive-only rehearsal accepted a 41-character commit"
fi
grep -F -- '--commit must be a full lowercase Git object ID' "${OUTPUT}" >/dev/null ||
  fail "unexpected failure for invalid commit length"
[[ ! -e "${TEST_ROOT}/invalid-commit-cache" ]] ||
  fail "invalid commit reached the provider harness"

printf 'unrelated fixture\n' >"${STAGING}/outside.txt"
tar -czf "${ARCHIVE}" -C "${STAGING}" "${ARCHIVE_ROOT}" outside.txt
outside_sha256="$(shasum -a 256 "${ARCHIVE}" | awk '{print $1}')"
if PATH="${TEST_PATH}" \
  PGDRILL_DEMO_RUNTIME_FROM_ARCHIVE=true \
  PGDRILL_INTEGRATION_CACHE="${TEST_ROOT}/outside-cache" \
  /bin/bash "${ROOT}/demo/local/rehearse.sh" \
  --provider wal-g \
  --archive "${ARCHIVE}" \
  --archive-sha256 "${outside_sha256}" \
  --commit "${COMMIT}" \
  --version "${VERSION}" >"${OUTPUT}" 2>&1; then
  fail "archive-only rehearsal accepted a member outside the package root"
fi
grep -F 'release archive does not contain a safe packaged demo runtime' "${OUTPUT}" >/dev/null ||
  fail "unexpected failure for out-of-root archive member"
[[ ! -e "${TEST_ROOT}/outside-cache" ]] ||
  fail "out-of-root archive reached the provider harness"

printf '[integration/demo-rehearse-test] PASS\n'
