#!/usr/bin/env bash

set -Eeuo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly SCRIPT_DIR
readonly CAMPAIGN="${SCRIPT_DIR}/candidate-evidence.sh"
readonly DEFINITION="${SCRIPT_DIR}/candidate-evidence.tsv"

fail() {
  printf '[integration/candidate-evidence-test] FAIL: %s\n' "$*" >&2
  exit 1
}

[[ -r "${DEFINITION}" ]] || fail "candidate evidence definition is unreadable"
output="$(${CAMPAIGN} --list)"
readonly output
[[ "${output%%$'\n'*}" == $'cell_id\tcomponent\timplementation\timplementation_version\tpostgresql_version\tscenario' ]] ||
  fail "candidate evidence header is invalid"
[[ "$(printf '%s\n' "${output}" | awk 'NR > 1 { count++ } END { print count + 0 }')" == "2" ]] ||
  fail "candidate evidence definition must contain exactly two cells"
printf '%s\n' "${output}" |
  grep -Fq $'wal-g-s3-pg18.4\tprovider\twal-g\t3.0.8\t18.4\twal-g-s3' ||
  fail "WAL-G S3 cell is missing"
printf '%s\n' "${output}" |
  grep -Fq $'cnpg-plugin-pg15.17\ttarget\tcnpg\t1.29.2\t15.17\tcnpg-plugin' ||
  fail "CNPG plugin cell is missing"
[[ "$(printf '%s\n' "${output}" | awk 'NR > 1 { print $1 }' | sort -u | wc -l | tr -d ' ')" == "2" ]] ||
  fail "candidate evidence definition contains duplicate cell IDs"

if "${CAMPAIGN}" unexpected >/dev/null 2>&1; then
  fail "unexpected positional argument was accepted"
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
if mismatch_output="$(PATH="${fake_bin}:${PATH}" "${CAMPAIGN}" 2>&1)"; then
  fail "mismatched Go toolchain was accepted"
fi
printf '%s\n' "${mismatch_output}" |
  grep -Fq "candidate evidence toolchain mismatch: expected go$(sed -n '1p' "${SCRIPT_DIR}/../../.go-version"), got go0.0.0" ||
  fail "mismatched Go toolchain diagnostic is invalid"

printf '[integration/candidate-evidence-test] PASS\n'
