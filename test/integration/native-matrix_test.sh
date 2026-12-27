#!/usr/bin/env bash

set -Eeuo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly SCRIPT_DIR
readonly MATRIX="${SCRIPT_DIR}/native-matrix.sh"
readonly DEFINITION="${SCRIPT_DIR}/native-matrix.tsv"

fail() {
  printf '[integration/matrix-test] FAIL: %s\n' "$*" >&2
  exit 1
}

[[ -r "${DEFINITION}" ]] || fail "native matrix definition is unreadable"
[[ "$(awk -F '\t' 'NR > 1 { count++ } END { print count + 0 }' "${DEFINITION}")" == "12" ]] ||
  fail "native matrix definition must contain 12 cells"
duplicates="$(awk -F '\t' 'NR > 1 { count[$1]++ } END { for (id in count) if (count[id] != 1) print id }' "${DEFINITION}")"
[[ -z "${duplicates}" ]] || fail "native matrix definition has duplicate cell IDs: ${duplicates}"

assert_scope() {
  local scope="$1"
  local expected_count="$2"
  local output row_count unique_count

  output="$(${MATRIX} --list "${scope}")"
  [[ "${output%%$'\n'*}" == $'cell_id\tprovider\tprovider_version\tpostgresql_version' ]] ||
    fail "${scope} header is invalid"
  row_count="$(printf '%s\n' "${output}" | awk 'NR > 1 { count++ } END { print count + 0 }')"
  [[ "${row_count}" == "${expected_count}" ]] ||
    fail "${scope} returned ${row_count} cells; expected ${expected_count}"
  unique_count="$(printf '%s\n' "${output}" | awk 'NR > 1 { print $1 }' | sort -u | wc -l | tr -d ' ')"
  [[ "${unique_count}" == "${expected_count}" ]] ||
    fail "${scope} contains duplicate cell IDs"
}

assert_scope current 4
assert_scope postgresql 5
assert_scope providers 4
assert_scope full 12

full_output="$(${MATRIX} --list full)"
printf '%s\n' "${full_output}" | grep -Fq $'postgresql-14.23-walg-3.0.8\twalg\t3.0.8\t14.23' ||
  fail "full scope does not include the PostgreSQL 14 compatibility floor"
printf '%s\n' "${full_output}" | grep -Fq $'current-pgbackrest-pg18.4\tpgbackrest\t2.59.0\t18.4' ||
  fail "full scope does not include the current pgBackRest cell"
printf '%s\n' "${full_output}" | grep -Fq $'provider-pgprobackup-2.5.15-pg17.10\tpgprobackup\t2.5.15\t17.10' ||
  fail "full scope does not include the previous pg_probackup cell"
if printf '%s\n' "${full_output}" | grep -Fq $'\twalg\t3.0.7\t'; then
  fail "full scope includes WAL-G 3.0.7 without selected-backup validation"
fi

if "${MATRIX}" --list unsupported >/dev/null 2>&1; then
  fail "unsupported scope was accepted"
fi
if "${MATRIX}" --list >/dev/null 2>&1; then
  fail "missing scope was accepted"
fi

fake_bin="$(mktemp -d)"
trap 'rm -rf "${fake_bin}"' EXIT
cat >"${fake_bin}/go" <<'EOF'
#!/usr/bin/env bash
if [[ "$*" == "env GOVERSION" ]]; then
  printf 'go0.0.0\n'
  exit 0
fi
exit 99
EOF
chmod 0755 "${fake_bin}/go"
if mismatch_output="$(PATH="${fake_bin}:${PATH}" "${MATRIX}" current 2>&1)"; then
  fail "mismatched Go toolchain was accepted"
fi
printf '%s\n' "${mismatch_output}" |
  grep -Fq "compatibility matrix toolchain mismatch: expected go$(sed -n '1p' "${SCRIPT_DIR}/../../.go-version"), got go0.0.0" ||
  fail "mismatched Go toolchain diagnostic is invalid"

printf '[integration/matrix-test] PASS\n'
