#!/usr/bin/env bash

set -Eeuo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir

# Refusal must happen before any daemon operation, including docker info.
docker() {
  case "${1:-}" in
    context)
      [[ "$#" == 5 && "$2" == inspect && "$5" == remote ]] || exit 91
      printf 'ssh://docker@example.invalid\n'
      ;;
    *)
      printf 'unexpected Docker call: %s\n' "$*" >&2
      exit 91
      ;;
  esac
}
export -f docker

assert_refused() {
  local host="$1" context="$2" output status=0
  output="$(DOCKER_HOST="${host}" DOCKER_CONTEXT="${context}" \
    /bin/bash "${script_dir}/run.sh" --demo 2>&1)" || status=$?
  if [[ "${status}" != 1 || "${output}" != 'The demo requires a local Docker Unix socket.'* ]]; then
    printf 'unexpected demo exit %s: %s\n' "${status}" "${output}" >&2
    return 1
  fi
}

assert_refused 'tcp://example.invalid:2376' ''
assert_refused 'unix:///var/run/docker.sock' remote
printf '[integration/walg-demo-test] PASS\n'
