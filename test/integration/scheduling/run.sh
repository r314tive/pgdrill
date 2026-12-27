#!/usr/bin/env bash
set -Eeuo pipefail
umask 077

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd -- "$SCRIPT_DIR/../../.." && pwd)"
readonly SCRIPT_DIR ROOT
readonly PGDRILL_INTEGRATION_LOG_PREFIX=integration/scheduling
# shellcheck source=test/integration/lib/runtime.sh
source "$SCRIPT_DIR/../lib/runtime.sh"

[[ -n "${PGDRILL_INTEGRATION_RELEASE_ARCHIVE:-}" ]] ||
  pgdrill_integration_die 'PGDRILL_INTEGRATION_RELEASE_ARCHIVE is required; this test never builds a substitute binary'
[[ -x "${PGDRILL_SYSTEMD_KIND:-}" && -x "${PGDRILL_SYSTEMD_WALG:-}" ]] ||
  pgdrill_integration_die 'PGDRILL_SYSTEMD_KIND and PGDRILL_SYSTEMD_WALG must name the pinned executables; see README.md'
pgdrill_integration_require_commands awk docker find jq mktemp sort tar
arch="$(pgdrill_integration_docker_arch)"
case "$(pgdrill_integration_host_os)/$(pgdrill_integration_host_arch)" in
  darwin/amd64) kind_sha=a8b3cf77b2ad77aec5bf710d1a2589d9117576132af812885cad41e9dede4d4e ;;
  darwin/arm64) kind_sha=88bf554fe9da6311c9f8c2d082613c002911a476f6b5090e9420b35d84e70c5c ;;
  linux/amd64) kind_sha=eb244cbafcc157dff60cf68693c14c9a75c4e6e6fedaf9cd71c58117cb93e3fa ;;
  linux/arm64) kind_sha=8e1014e87c34901cc422a1445866835d1e666f2a61301c27e722bdeab5a1f7e4 ;;
  *) pgdrill_integration_die 'unsupported host platform' ;;
esac
case "$arch" in
  amd64) walg_sha=342574292b1907af738d48ff2d1d771ad90a63e441b40a85208022144253f6b8 ;;
  arm64) walg_sha=a822caafa9ee61c2f96add3e768c06971677d8b7a6781e585253b8735a3bc4f7 ;;
esac
pgdrill_integration_verify_file "$kind_sha" "$PGDRILL_SYSTEMD_KIND" || pgdrill_integration_die 'kind checksum mismatch'
pgdrill_integration_verify_file "$walg_sha" "$PGDRILL_SYSTEMD_WALG" || pgdrill_integration_die 'WAL-G checksum mismatch'
cache="${PGDRILL_INTEGRATION_CACHE:-$ROOT/.cache/integration/scheduling}"
mkdir -p "$cache"
cache="$(cd -- "$cache" && pwd -P)"
run_dir="$(mktemp -d "$cache/run-$(date -u +%Y%m%dT%H%M%SZ).XXXXXX")"
pgdrill_integration_prepare_pgdrill "$ROOT" "$run_dir" "$arch" "${PGDRILL_INTEGRATION_VERSION:-}"
pgdrill_integration_print_runtime_inventory "$arch" >"$run_dir/runtime.txt"
(cd "$SCRIPT_DIR" && find . -type f | sort | while IFS= read -r file; do
  printf '%s  %s\n' "$(pgdrill_integration_sha256_file "$file")" "$file"
done) >"$run_dir/harness.sha256"
cluster="pgdrill-systemd-$(date -u +%Y%m%d%H%M%S)-$$"
node="$cluster-control-plane"
image=kindest/node@sha256:452d707d4862f52530247495d180205e029056831160e22870e37e3f6c1ac31f
printf 'kind_sha256=%s\nwal_g_sha256=%s\nkind_node_image=%s\n' "$kind_sha" "$walg_sha" "$image" >>"$run_dir/runtime.txt"
pgdrill_integration_ensure_image_platform "$image" "$arch" 'systemd test node'
clusters="$("$PGDRILL_SYSTEMD_KIND" get clusters)"
[[ ! $'\n'"$clusters"$'\n' == *$'\n'"$cluster"$'\n'* ]] || pgdrill_integration_die 'test cluster already exists'
created=false
cleanup() {
  status=$?
  trap - EXIT
  if [[ "$created" == true ]]; then
    if ! docker cp "$node:/var/lib/pgdrill/scheduling-evidence" "$run_dir/evidence" >"$run_dir/collect.log" 2>&1; then status=1; fi
    if ! "$PGDRILL_SYSTEMD_KIND" delete cluster --name "$cluster" --kubeconfig "$run_dir/kubeconfig" >"$run_dir/delete.log" 2>&1; then status=1; fi
  fi
  if [[ -d "$run_dir/evidence" ]]; then
    (cd "$run_dir/evidence" && find . -type f ! -name SHA256SUMS | sort | while IFS= read -r file; do
      printf '%s  %s\n' "$(pgdrill_integration_sha256_file "$file")" "$file"
    done) >"$run_dir/evidence/SHA256SUMS" || status=1
  fi
  printf 'exit_status=%s\n' "$status" >"$run_dir/result.txt"
  printf 'Scheduling rehearsal evidence: %s\n' "$run_dir"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
created=true
"$PGDRILL_SYSTEMD_KIND" create cluster --name "$cluster" --image "$image" --kubeconfig "$run_dir/kubeconfig" --wait 120s >"$run_dir/create.log" 2>&1
docker cp "$SCRIPT_DIR/." "$node:/opt/schedule-input"
docker cp "$PGDRILL_INT_RELEASE_ARCHIVE" "$node:/opt/pgdrill.tar.gz"
docker cp "$PGDRILL_SYSTEMD_WALG" "$node:/usr/local/bin/wal-g"
docker exec \
  -e "PGDRILL_SYSTEMD_NODE=$node" -e "PGDRILL_SYSTEMD_ARCH=$arch" \
  -e "PGDRILL_INTEGRATION_VERSION=$PGDRILL_INT_VERSION" \
  -e "PGDRILL_INTEGRATION_COMMIT=$PGDRILL_INT_COMMIT" \
  -e "PGDRILL_INTEGRATION_RELEASE_ARCHIVE_SHA256=$PGDRILL_INT_RELEASE_ARCHIVE_SHA256" \
  "$node" timeout 720 bash /opt/schedule-input/prepare.sh >"$run_dir/lifecycle.log" 2>&1
