#!/usr/bin/env bash

# Shared host-side mechanics for disposable native-provider drills. Provider
# setup and assertions remain in each scenario.

readonly PGDRILL_INTEGRATION_VERSION_PKG="github.com/r314tive/pgdrill/internal/version"

pgdrill_integration_log() {
  printf '[%s] %s\n' "${PGDRILL_INTEGRATION_LOG_PREFIX:?integration log prefix is required}" "$*"
}

pgdrill_integration_die() {
  printf '[%s] ERROR: %s\n' "${PGDRILL_INTEGRATION_LOG_PREFIX:?integration log prefix is required}" "$*" >&2
  exit 1
}

pgdrill_integration_require_commands() {
  local command
  for command in "$@"; do
    command -v "${command}" >/dev/null 2>&1 ||
      pgdrill_integration_die "required command is missing: ${command}"
  done
  if ! command -v sha256sum >/dev/null 2>&1 && ! command -v shasum >/dev/null 2>&1; then
    pgdrill_integration_die "required SHA-256 tool is missing: install sha256sum or shasum"
  fi
}

pgdrill_integration_require_source_build_commands() {
  if [[ -z "${PGDRILL_INTEGRATION_RELEASE_ARCHIVE:-}" ]]; then
    pgdrill_integration_require_commands go
  fi
}

pgdrill_integration_require_source_checkout() {
  local root="${1:-}"

  [[ -n "${root}" ]] || pgdrill_integration_die "integration source root is required"
  if [[ -n "${PGDRILL_INTEGRATION_RELEASE_ARCHIVE:-}" ]]; then
    return
  fi
  pgdrill_integration_require_commands git
  git -C "${root}" rev-parse --is-inside-work-tree >/dev/null 2>&1 ||
    pgdrill_integration_die "integration test must run from a Git checkout"
}

pgdrill_integration_sha256_file() {
  local path="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "${path}" | awk '{print $1}'
  else
    shasum -a 256 "${path}" | awk '{print $1}'
  fi
}

pgdrill_integration_sha256_stream() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum | awk '{print $1}'
  else
    shasum -a 256 | awk '{print $1}'
  fi
}

pgdrill_integration_validate_runtime_inventory() {
  local path="$1"

  [[ -f "${path}" && -r "${path}" ]] || return 1
  awk '
    {
      line = $0
      sub(/\r$/, "", line)
      if (line == "") {
        next
      }
      separator = index(line, "=")
      key = substr(line, 1, separator - 1)
      value = substr(line, separator + 1)
      if (separator == 0 || key !~ /^[a-z][a-z0-9_]*$/ || value == "") {
        invalid = 1
        exit 1
      }
      if (seen[key]++) {
        invalid = 1
        exit 1
      }
      records++
    }
    END {
      if (!invalid && records == 0) {
        exit 1
      }
    }
  ' "${path}"
}

pgdrill_integration_image_definition_sha256() {
  local dockerfile="$1"
  local build_arg
  shift

  {
    printf 'dockerfile_sha256=%s\n' "$(pgdrill_integration_sha256_file "${dockerfile}")"
    for build_arg in "$@"; do
      printf 'build_arg=%s\n' "${build_arg}"
    done
  } | pgdrill_integration_sha256_stream
}

pgdrill_integration_verify_file() {
  local expected="$1"
  local path="$2"
  local actual
  actual="$(pgdrill_integration_sha256_file "${path}")"
  [[ "${actual}" == "${expected}" ]]
}

pgdrill_integration_docker_arch() {
  local docker_arch
  docker_arch="$(docker info --format '{{.Architecture}}')"
  case "${docker_arch}" in
    amd64 | x86_64)
      printf 'amd64\n'
      ;;
    arm64 | aarch64)
      printf 'arm64\n'
      ;;
    *)
      pgdrill_integration_die "unsupported Docker daemon architecture: ${docker_arch}"
      ;;
  esac
}

pgdrill_integration_target_arch() {
  local configured_arch="${PGDRILL_INTEGRATION_TARGET_ARCH:-}"
  if [[ -z "${configured_arch}" ]]; then
    pgdrill_integration_docker_arch
    return
  fi
  case "${configured_arch}" in
    amd64 | arm64)
      printf '%s\n' "${configured_arch}"
      ;;
    *)
      pgdrill_integration_die \
        "unsupported PGDRILL_INTEGRATION_TARGET_ARCH: ${configured_arch}; expected amd64 or arm64"
      ;;
  esac
}

pgdrill_integration_ensure_image_platform() {
  local image="$1"
  local target_arch="$2"
  local description="$3"
  local image_arch

  image_arch="$(docker image inspect --format '{{.Architecture}}' "${image}" 2>/dev/null || true)"
  if [[ "${image_arch}" != "${target_arch}" ]]; then
    pgdrill_integration_log "pulling immutable ${description} image for linux/${target_arch}"
    docker pull --platform "linux/${target_arch}" "${image}" >/dev/null
    image_arch="$(docker image inspect --format '{{.Architecture}}' "${image}" 2>/dev/null || true)"
  else
    pgdrill_integration_log "using cached immutable ${description} image for linux/${target_arch}"
  fi
  [[ "${image_arch}" == "${target_arch}" ]] ||
    pgdrill_integration_die \
      "${description} image architecture ${image_arch:-unknown} does not match linux/${target_arch}"
}

pgdrill_integration_postgres_version() {
  local configured_version="${PGDRILL_INTEGRATION_POSTGRES_VERSION:-18.4}"

  case "${configured_version}" in
    14.23 | 15.18 | 16.14 | 17.10 | 18.3 | 18.4)
      printf '%s\n' "${configured_version}"
      ;;
    *)
      pgdrill_integration_die \
        "unsupported PGDRILL_INTEGRATION_POSTGRES_VERSION: ${configured_version}; expected 14.23, 15.18, 16.14, 17.10, 18.3, or 18.4"
      ;;
  esac
}

pgdrill_integration_postgres_major() {
  local postgres_version="$1"

  case "${postgres_version}" in
    14.23)
      printf '14\n'
      ;;
    15.18)
      printf '15\n'
      ;;
    16.14)
      printf '16\n'
      ;;
    17.10)
      printf '17\n'
      ;;
    18.3 | 18.4)
      printf '18\n'
      ;;
    *)
      pgdrill_integration_die \
        "PostgreSQL major is not defined for version ${postgres_version}"
      ;;
  esac
}

pgdrill_integration_postgres_source_sha256() {
  local postgres_version="$1"

  case "${postgres_version}" in
    14.23)
      printf '%s\n' \
        "cc7216822b546330e29c2f91e123c8734a4c41795082145bb962aa712e8c94a5"
      ;;
    15.18)
      printf '%s\n' \
        "11df0df97fe3ea4ba9a791faaf39cee1d2fe571e78885b5b55d8517d27c323b4"
      ;;
    16.14)
      printf '%s\n' \
        "f6d077142737920858ce958ccdb75c6ee137a63b5b0853c70693d401ac7e3471"
      ;;
    17.10)
      printf '%s\n' \
        "078a03516dcdbdb705fecaf415ea3d13a956c589e46f09fed68a06fb00598c90"
      ;;
    18.3)
      printf '%s\n' \
        "d95663fbbf3a80f81a9d98d895266bdcb74ba274bcc04ef6d76630a72dee016f"
      ;;
    18.4)
      printf '%s\n' \
        "81a81ec695fb0c7901407defaa1d2f7973617154cf27ba74e3a7ab8e64436094"
      ;;
    *)
      pgdrill_integration_die \
        "PostgreSQL source digest is not pinned for version ${postgres_version}"
      ;;
  esac
}

pgdrill_integration_postgres_image() {
  local postgres_version="$1"
  local target_arch="$2"

  case "${postgres_version}/${target_arch}" in
    14.23/amd64)
      printf '%s\n' \
        "postgres@sha256:525844ca03edbc43a4c5fb8ca09ddef2a82bd96a9b4f826542833b7183d44c60"
      ;;
    14.23/arm64)
      printf '%s\n' \
        "postgres@sha256:cd81629f1100d56e155f0e16421f04c707cdf9e32a254d6491f0966d3ea7409f"
      ;;
    15.18/amd64)
      printf '%s\n' \
        "postgres@sha256:2c64f6d1be50ea37f722d27b936abc6557e5fb95c995514bd9c43490ef8160ef"
      ;;
    15.18/arm64)
      printf '%s\n' \
        "postgres@sha256:5708c35fea4837dd0be5d078f3fae751062edf80bc3b5d76a57f11dcfaf86bdb"
      ;;
    16.14/amd64)
      printf '%s\n' \
        "postgres@sha256:670391653713782e51974845b217c56fed4dd8729142299c43c919a8d3e15e00"
      ;;
    16.14/arm64)
      printf '%s\n' \
        "postgres@sha256:adb26efde2a5bcee73db894ba3934a30946bc6221a849da3ecd941a50d443105"
      ;;
    17.10/amd64)
      printf '%s\n' \
        "postgres@sha256:cb875afe6d2e8593c28c22d37d0fd7aaf035c43a42e2f7792cd4c09ceb6beac5"
      ;;
    17.10/arm64)
      printf '%s\n' \
        "postgres@sha256:c274743e5423a554d3ebe3fcf73e489460397f538a1383d191a9c54774b04a49"
      ;;
    18.3/amd64)
      printf '%s\n' \
        "postgres@sha256:a145910d7079e9fbf73e6df19d5fcca0ce59d747cf7d97ac772bff28c3759c32"
      ;;
    18.3/arm64)
      printf '%s\n' \
        "postgres@sha256:0c24d31b13a9801233f136bc80e908bda9577ab7e9c622e572eebc13c186ed4d"
      ;;
    18.4/amd64)
      printf '%s\n' \
        "postgres@sha256:4cc13dede823cab4e05290c7fb3350fb4e599ecabd9b07e6706b5d5e8f5bc929"
      ;;
    18.4/arm64)
      printf '%s\n' \
        "postgres@sha256:0826e5f2996099babb925e09fb72bf2c6eb5d187cfcae20aa9291af1612307e4"
      ;;
    *)
      pgdrill_integration_die \
        "PostgreSQL ${postgres_version} image is not pinned for linux/${target_arch}"
      ;;
  esac
}

pgdrill_integration_postgres_cache_root() {
  local default_root="$1"
  local postgres_version="$2"

  if [[ "${postgres_version}" == "18.4" ]]; then
    printf '%s\n' "${default_root}"
    return
  fi
  printf '%s/postgresql-%s\n' "${default_root}" "${postgres_version}"
}

pgdrill_integration_component_cache_root() {
  local default_root="$1"
  local postgres_version="$2"
  local component="$3"
  local component_version="$4"
  local default_component_version="$5"
  local postgres_root

  case "${component}" in
    *[!a-z0-9-]* | "")
      pgdrill_integration_die "invalid integration component cache name: ${component}"
      ;;
  esac
  case "${component_version}" in
    *[!0-9A-Za-z._-]* | "")
      pgdrill_integration_die "invalid integration component version: ${component_version}"
      ;;
  esac

  postgres_root="$(pgdrill_integration_postgres_cache_root "${default_root}" "${postgres_version}")"
  if [[ "${component_version}" == "${default_component_version}" ]]; then
    printf '%s\n' "${postgres_root}"
    return
  fi
  printf '%s/%s-%s\n' "${postgres_root}" "${component}" "${component_version}"
}

pgdrill_integration_minio_image() {
  local target_arch="$1"
  case "${target_arch}" in
    amd64)
      printf '%s\n' \
        "quay.io/minio/minio@sha256:3f97c5651cb6662b880c787a232b6b34fec8d8922e08d6617b25d241a21164bb"
      ;;
    arm64)
      printf '%s\n' \
        "quay.io/minio/minio@sha256:54d3d6a0a58fb25b4e9943d1db3828d3b4de44666f911381b4fda57175488194"
      ;;
    *)
      pgdrill_integration_die \
        "MinIO image is not pinned for linux/${target_arch}"
      ;;
  esac
}

pgdrill_integration_minio_client_image() {
  local target_arch="$1"
  case "${target_arch}" in
    amd64)
      printf '%s\n' \
        "quay.io/minio/mc@sha256:2582c2f48b1e31545143ba5285c67d7b38c8b8f6912142d0630686dc7aaac28b"
      ;;
    arm64)
      printf '%s\n' \
        "quay.io/minio/mc@sha256:d798ef4fe8f417b814a8968682c1e172cdfabe59da81b39e4d9cc108a355b271"
      ;;
    *)
      pgdrill_integration_die \
        "MinIO Client image is not pinned for linux/${target_arch}"
      ;;
  esac
}

pgdrill_integration_host_os() {
  case "$(uname -s)" in
    Darwin)
      printf 'darwin\n'
      ;;
    Linux)
      printf 'linux\n'
      ;;
    *)
      pgdrill_integration_die "unsupported integration host OS: $(uname -s)"
      ;;
  esac
}

pgdrill_integration_host_arch() {
  case "$(uname -m)" in
    amd64 | x86_64)
      printf 'amd64\n'
      ;;
    arm64 | aarch64)
      printf 'arm64\n'
      ;;
    *)
      pgdrill_integration_die "unsupported integration host architecture: $(uname -m)"
      ;;
  esac
}

pgdrill_integration_prepare_pgdrill() {
  local root="$1"
  local cache_root="$2"
  local target_arch="$3"
  local version_base="$4"

  pgdrill_integration_prepare_pgdrill_for_target "${root}" "${cache_root}" linux "${target_arch}" "${version_base}"
}

pgdrill_integration_prepare_host_pgdrill() {
  local root="$1"
  local cache_root="$2"
  local version_base="$3"

  pgdrill_integration_prepare_pgdrill_for_target \
    "${root}" \
    "${cache_root}" \
    "$(pgdrill_integration_host_os)" \
    "$(pgdrill_integration_host_arch)" \
    "${version_base}"
}

pgdrill_integration_prepare_pgdrill_for_target() {
  local root="$1"
  local cache_root="$2"
  local target_os="$3"
  local target_arch="$4"
  local version_base="$5"
  local head_commit supplied_archive

  PGDRILL_INT_TARGET_OS="${target_os}"
  PGDRILL_INT_TARGET_ARCH="${target_arch}"
  PGDRILL_INT_GO_TOOLCHAIN=""
  PGDRILL_INT_RUNTIME_DIR="${cache_root}/runtime/${target_os}/${target_arch}"
  PGDRILL_INT_BINARY="${PGDRILL_INT_RUNTIME_DIR}/pgdrill"
  mkdir -p "${PGDRILL_INT_RUNTIME_DIR}" "${cache_root}/runs"

  supplied_archive="${PGDRILL_INTEGRATION_RELEASE_ARCHIVE:-}"
  if [[ -n "${supplied_archive}" ]]; then
    PGDRILL_INT_VERSION="${version_base}"
    PGDRILL_INT_COMMIT="${PGDRILL_INTEGRATION_COMMIT:-}"
    PGDRILL_INT_BUILD_DATE="${PGDRILL_INTEGRATION_BUILD_DATE:-}"
    PGDRILL_INT_DIRTY_TREE=false
    pgdrill_integration_use_release_archive \
      "${supplied_archive}" \
      "${PGDRILL_INTEGRATION_RELEASE_ARCHIVE_SHA256:-}" \
      "${target_os}" \
      "${target_arch}"
    return
  fi

  PGDRILL_INT_GO_TOOLCHAIN="go$(sed -n '1p' "${root}/.go-version")" ||
    pgdrill_integration_die "read integration build toolchain from .go-version"
  [[ "${PGDRILL_INT_GO_TOOLCHAIN}" =~ ^go[0-9]+\.[0-9]+(\.[0-9]+)?((beta|rc)[0-9]+)?$ ]] ||
    pgdrill_integration_die "invalid integration build toolchain in .go-version"

  head_commit="$(git -C "${root}" rev-parse HEAD)"
  PGDRILL_INT_VERSION="${version_base}"
  PGDRILL_INT_COMMIT="${head_commit}"
  PGDRILL_INT_BUILD_DATE="$(git -C "${root}" show -s --format=%cI HEAD)"
  PGDRILL_INT_DIRTY_TREE=false
  if [[ -n "$(git -C "${root}" status --porcelain --untracked-files=normal)" ]]; then
    PGDRILL_INT_DIRTY_TREE=true
    if [[ "${PGDRILL_INTEGRATION_REQUIRE_CLEAN:-false}" == "true" ]]; then
      pgdrill_integration_die "release-candidate integration requires a clean Git worktree"
    fi
    PGDRILL_INT_COMMIT="${head_commit}-dirty"
    PGDRILL_INT_BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    if [[ "${PGDRILL_INT_VERSION}" == *-* ]]; then
      PGDRILL_INT_VERSION="${PGDRILL_INT_VERSION}.dirty"
    else
      PGDRILL_INT_VERSION="${PGDRILL_INT_VERSION}-dirty"
    fi
  fi

  PGDRILL_INT_RELEASE_ARCHIVE=""
  PGDRILL_INT_RELEASE_ARCHIVE_SHA256=""
  PGDRILL_INT_BUILD_SOURCE="dirty_source"
  if [[ "${PGDRILL_INT_DIRTY_TREE}" == "true" ]]; then
    pgdrill_integration_build_dirty_binary "${root}" "${target_os}" "${target_arch}"
  else
    pgdrill_integration_build_release_binary "${root}" "${cache_root}" "${target_os}" "${target_arch}"
  fi
}

pgdrill_integration_use_release_archive() {
  local archive="$1"
  local expected_sha256="$2"
  local target_os="$3"
  local target_arch="$4"
  local archive_dir archive_name archive_root extract_dir extracted_binary

  [[ "${PGDRILL_INT_VERSION}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$ ]] ||
    pgdrill_integration_die "supplied release archive requires a safe semantic version"
  [[ "${PGDRILL_INT_COMMIT}" =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] ||
    pgdrill_integration_die "supplied release archive requires PGDRILL_INTEGRATION_COMMIT as a full lowercase Git object ID"
  [[ "${expected_sha256}" =~ ^[0-9a-f]{64}$ ]] ||
    pgdrill_integration_die "supplied release archive requires a lowercase SHA-256 digest"
  [[ -f "${archive}" ]] ||
    pgdrill_integration_die "supplied release archive does not exist: ${archive}"

  archive_dir="$(cd -- "$(dirname -- "${archive}")" && pwd -P)"
  archive_name="$(basename -- "${archive}")"
  archive_root="pgdrill_${PGDRILL_INT_VERSION#v}_${target_os}_${target_arch}"
  [[ "${archive_name}" == "${archive_root}.tar.gz" ]] ||
    pgdrill_integration_die "supplied release archive must be named ${archive_root}.tar.gz"

  PGDRILL_INT_RELEASE_ARCHIVE="${archive_dir}/${archive_name}"
  pgdrill_integration_verify_file "${expected_sha256}" "${PGDRILL_INT_RELEASE_ARCHIVE}" ||
    pgdrill_integration_die "supplied release archive checksum verification failed"
  PGDRILL_INT_RELEASE_ARCHIVE_SHA256="${expected_sha256}"
  PGDRILL_INT_BUILD_SOURCE="supplied_release_archive"

  pgdrill_integration_log "using supplied ${PGDRILL_INT_VERSION} release archive for ${target_os}/${target_arch} from ${PGDRILL_INT_COMMIT}"
  extract_dir="$(mktemp -d "${PGDRILL_INT_RUNTIME_DIR}/release.extract.XXXXXX")"
  if ! tar -xzf "${PGDRILL_INT_RELEASE_ARCHIVE}" -C "${extract_dir}" "${archive_root}/pgdrill"; then
    rm -rf "${extract_dir}"
    pgdrill_integration_die "extract release binary from ${PGDRILL_INT_RELEASE_ARCHIVE}"
  fi
  extracted_binary="${extract_dir}/${archive_root}/pgdrill"
  if [[ ! -f "${extracted_binary}" || -L "${extracted_binary}" ]]; then
    rm -rf "${extract_dir}"
    pgdrill_integration_die "supplied release archive does not contain a regular pgdrill binary"
  fi
  cp "${extracted_binary}" "${PGDRILL_INT_BINARY}"
  chmod 0755 "${PGDRILL_INT_BINARY}"
  rm -rf "${extract_dir}"
}

pgdrill_integration_build_dirty_binary() {
  local root="$1"
  local target_os="$2"
  local target_arch="$3"
  local tmp_binary

  pgdrill_integration_log "building dirty ${PGDRILL_INT_VERSION} developer binary for ${target_os}/${target_arch} from ${PGDRILL_INT_COMMIT}"
  tmp_binary="$(mktemp "${PGDRILL_INT_RUNTIME_DIR}/pgdrill.build.XXXXXX")"
  if ! (
    cd "${root}"
    env \
      -u GOAMD64 \
      -u GOARM64 \
      CGO_ENABLED=0 \
      GOARCH="${target_arch}" \
      GOENV=off \
      GOEXPERIMENT= \
      GOFLAGS= \
      GOOS="${target_os}" \
      GOTOOLCHAIN="${PGDRILL_INT_GO_TOOLCHAIN}" \
      GOWORK=off \
      go build \
        -mod=readonly \
        -trimpath \
        -buildvcs=false \
        -ldflags "-s -w -buildid= -X ${PGDRILL_INTEGRATION_VERSION_PKG}.Version=${PGDRILL_INT_VERSION} -X ${PGDRILL_INTEGRATION_VERSION_PKG}.Commit=${PGDRILL_INT_COMMIT} -X ${PGDRILL_INTEGRATION_VERSION_PKG}.Date=${PGDRILL_INT_BUILD_DATE}" \
        -o "${tmp_binary}" \
        ./cmd/pgdrill
  ); then
    rm -f "${tmp_binary}"
    pgdrill_integration_die "dirty pgdrill build failed"
  fi
  chmod 0755 "${tmp_binary}"
  mv "${tmp_binary}" "${PGDRILL_INT_BINARY}"
}

pgdrill_integration_build_release_binary() {
  local root="$1"
  local cache_root="$2"
  local target_os="$3"
  local target_arch="$4"
  local release_dir archive_root extract_dir

  PGDRILL_INT_BUILD_SOURCE="release_archive"
  release_dir="${cache_root}/release/${PGDRILL_INT_VERSION}/${PGDRILL_INT_COMMIT}"
  archive_root="pgdrill_${PGDRILL_INT_VERSION#v}_${target_os}_${target_arch}"
  PGDRILL_INT_RELEASE_ARCHIVE="${release_dir}/${archive_root}.tar.gz"
  pgdrill_integration_log "building deterministic ${PGDRILL_INT_VERSION} release archive for ${target_os}/${target_arch} from ${PGDRILL_INT_COMMIT}"
  if ! (
    cd "${root}"
    GOTOOLCHAIN="${PGDRILL_INT_GO_TOOLCHAIN}" \
      GOWORK=off \
      go run ./internal/releasecmd artifacts \
        -version "${PGDRILL_INT_VERSION}" \
        -commit "${PGDRILL_INT_COMMIT}" \
        -date "${PGDRILL_INT_BUILD_DATE}" \
        -output "${release_dir}" \
        -targets "${target_os}/${target_arch}"
  ); then
    pgdrill_integration_die "release archive build failed"
  fi
  [[ -f "${PGDRILL_INT_RELEASE_ARCHIVE}" ]] ||
    pgdrill_integration_die "release builder did not create ${PGDRILL_INT_RELEASE_ARCHIVE}"
  PGDRILL_INT_RELEASE_ARCHIVE_SHA256="$(pgdrill_integration_sha256_file "${PGDRILL_INT_RELEASE_ARCHIVE}")"

  extract_dir="$(mktemp -d "${PGDRILL_INT_RUNTIME_DIR}/release.extract.XXXXXX")"
  if ! tar -xzf "${PGDRILL_INT_RELEASE_ARCHIVE}" -C "${extract_dir}" "${archive_root}/pgdrill"; then
    rm -rf "${extract_dir}"
    pgdrill_integration_die "extract release binary from ${PGDRILL_INT_RELEASE_ARCHIVE}"
  fi
  cp "${extract_dir}/${archive_root}/pgdrill" "${PGDRILL_INT_BINARY}"
  chmod 0755 "${PGDRILL_INT_BINARY}"
  rm -rf "${extract_dir}"
}

pgdrill_integration_print_runtime_inventory() {
  local runtime_docker_arch="$1"
  local go_version

  printf 'docker_arch=%s\n' "${runtime_docker_arch}"
  printf 'build_target=%s/%s\n' "${PGDRILL_INT_TARGET_OS}" "${PGDRILL_INT_TARGET_ARCH}"
  if [[ "${PGDRILL_INT_BUILD_SOURCE}" == "supplied_release_archive" ]]; then
    printf 'go=not-used-supplied-release-archive\n'
  else
    [[ -n "${PGDRILL_INT_GO_TOOLCHAIN:-}" ]] ||
      pgdrill_integration_die "source-built runtime inventory requires the selected build toolchain"
    go_version="$(GOTOOLCHAIN="${PGDRILL_INT_GO_TOOLCHAIN}" GOWORK=off go version)" ||
      pgdrill_integration_die "inspect Go toolchain for source-built runtime inventory"
    [[ "${go_version}" == "go version ${PGDRILL_INT_GO_TOOLCHAIN} "* && "${go_version}" != *$'\n'* ]] ||
      pgdrill_integration_die "runtime inventory Go version differs from the selected build toolchain"
    printf 'go=%s\n' "${go_version}"
  fi
  printf 'build_source=%s\n' "${PGDRILL_INT_BUILD_SOURCE}"
  printf 'version=%s\n' "${PGDRILL_INT_VERSION}"
  printf 'commit=%s\n' "${PGDRILL_INT_COMMIT}"
  if [[ -n "${PGDRILL_INT_BUILD_DATE}" ]]; then
    printf 'build_date=%s\n' "${PGDRILL_INT_BUILD_DATE}"
  fi
  printf 'pgdrill_sha256=%s\n' "$(pgdrill_integration_sha256_file "${PGDRILL_INT_BINARY}")"
  if [[ -n "${PGDRILL_INT_RELEASE_ARCHIVE}" ]]; then
    printf 'release_archive=%s\n' "${PGDRILL_INT_RELEASE_ARCHIVE##*/}"
    printf 'release_archive_sha256=%s\n' "${PGDRILL_INT_RELEASE_ARCHIVE_SHA256}"
  fi
}

pgdrill_integration_prepare_image() {
  local explicit_image="$1"
  local default_image="$2"
  local runtime_name="$3"
  local postgres_version="$4"
  local base_image="$5"
  local dockerfile="$6"
  local build_context="$7"
  local target_arch="$8"
  shift 8
  local cached_arch cached_base_image cached_definition postgres_major postgres_source_sha256
  local build_arg
  local -a extra_build_args=()

  for build_arg in "$@"; do
    case "${build_arg}" in
      [A-Z][A-Z0-9_]*=*)
        extra_build_args+=(--build-arg "${build_arg}")
        ;;
      *)
        pgdrill_integration_die "invalid integration image build argument: ${build_arg}"
        ;;
    esac
  done

  postgres_major="$(pgdrill_integration_postgres_major "${postgres_version}")"
  postgres_source_sha256="$(pgdrill_integration_postgres_source_sha256 "${postgres_version}")"

  PGDRILL_INT_IMAGE_DEFINITION_SHA256="$(
    pgdrill_integration_image_definition_sha256 "${dockerfile}" "$@"
  )"
  PGDRILL_INT_IMAGE_SOURCE="pinned_build"
  if [[ -n "${explicit_image}" ]]; then
    PGDRILL_INT_CONTAINER_IMAGE="${explicit_image}"
    PGDRILL_INT_IMAGE_SOURCE="explicit_override"
    docker image inspect "${PGDRILL_INT_CONTAINER_IMAGE}" >/dev/null 2>&1 ||
      pgdrill_integration_die "explicit ${runtime_name} image is not present locally: ${PGDRILL_INT_CONTAINER_IMAGE}"
  else
    PGDRILL_INT_CONTAINER_IMAGE="${default_image}"
    cached_definition="$(docker image inspect --format '{{ index .Config.Labels "org.pgdrill.integration.definition-sha" }}' "${PGDRILL_INT_CONTAINER_IMAGE}" 2>/dev/null || true)"
    cached_base_image="$(docker image inspect --format '{{ index .Config.Labels "org.pgdrill.integration.base-image" }}' "${PGDRILL_INT_CONTAINER_IMAGE}" 2>/dev/null || true)"
    cached_arch="$(docker image inspect --format '{{.Architecture}}' "${PGDRILL_INT_CONTAINER_IMAGE}" 2>/dev/null || true)"
    if [[ "${cached_definition}" != "${PGDRILL_INT_IMAGE_DEFINITION_SHA256}" ||
      "${cached_base_image}" != "${base_image}" ||
      "${cached_arch}" != "${target_arch}" ]]; then
      pgdrill_integration_ensure_image_platform \
        "${base_image}" \
        "${target_arch}" \
        "PostgreSQL ${postgres_version} base"
      pgdrill_integration_log "building pinned ${runtime_name} runtime for linux/${target_arch}"
      docker build \
        --pull=false \
        --platform "linux/${target_arch}" \
        --build-arg "POSTGRES_IMAGE=${base_image}" \
        --build-arg "POSTGRES_VERSION=${postgres_version}" \
        --build-arg "POSTGRES_MAJOR=${postgres_major}" \
        --build-arg "POSTGRES_SOURCE_SHA256=${postgres_source_sha256}" \
        --build-arg "PGDRILL_INTEGRATION_DEFINITION_SHA=${PGDRILL_INT_IMAGE_DEFINITION_SHA256}" \
        "${extra_build_args[@]}" \
        --tag "${PGDRILL_INT_CONTAINER_IMAGE}" \
        --file "${dockerfile}" \
        "${build_context}"
    else
      pgdrill_integration_log "using cached pinned ${runtime_name} runtime for linux/${target_arch}"
    fi
  fi
  PGDRILL_INT_CONTAINER_IMAGE_ID="$(docker image inspect --format '{{.Id}}' "${PGDRILL_INT_CONTAINER_IMAGE}")"
  PGDRILL_INT_CONTAINER_IMAGE_ARCH="$(docker image inspect --format '{{.Architecture}}' "${PGDRILL_INT_CONTAINER_IMAGE}")"
  PGDRILL_INT_IMAGE_DEFINITION_LABEL="$(docker image inspect --format '{{ index .Config.Labels "org.pgdrill.integration.definition-sha" }}' "${PGDRILL_INT_CONTAINER_IMAGE}")"
  PGDRILL_INT_IMAGE_BASE_LABEL="$(docker image inspect --format '{{ index .Config.Labels "org.pgdrill.integration.base-image" }}' "${PGDRILL_INT_CONTAINER_IMAGE}")"
  if [[ "${PGDRILL_INT_CONTAINER_IMAGE_ARCH}" != "${target_arch}" ]]; then
    pgdrill_integration_die \
      "${runtime_name} image architecture ${PGDRILL_INT_CONTAINER_IMAGE_ARCH} does not match linux/${target_arch}"
  fi
  if [[ "${PGDRILL_INT_IMAGE_SOURCE}" == "pinned_build" && "${PGDRILL_INT_IMAGE_DEFINITION_LABEL}" != "${PGDRILL_INT_IMAGE_DEFINITION_SHA256}" ]]; then
    pgdrill_integration_die "built ${runtime_name} image definition label does not match ${PGDRILL_INT_IMAGE_DEFINITION_SHA256}"
  fi
  if [[ "${PGDRILL_INT_IMAGE_SOURCE}" == "pinned_build" && "${PGDRILL_INT_IMAGE_BASE_LABEL}" != "${base_image}" ]]; then
    pgdrill_integration_die "built ${runtime_name} image base label does not match ${base_image}"
  fi
}

pgdrill_integration_print_image_inventory() {
  local base_image="$1"

  printf 'container_image=%s\n' "${PGDRILL_INT_CONTAINER_IMAGE}"
  printf 'container_image_id=%s\n' "${PGDRILL_INT_CONTAINER_IMAGE_ID}"
  printf 'container_image_architecture=%s\n' "${PGDRILL_INT_CONTAINER_IMAGE_ARCH}"
  printf 'container_image_source=%s\n' "${PGDRILL_INT_IMAGE_SOURCE}"
  printf 'container_expected_definition_sha256=%s\n' "${PGDRILL_INT_IMAGE_DEFINITION_SHA256}"
  printf 'container_image_definition_sha256=%s\n' "${PGDRILL_INT_IMAGE_DEFINITION_LABEL}"
  printf 'container_image_base_label=%s\n' "${PGDRILL_INT_IMAGE_BASE_LABEL}"
  printf 'container_base_image=%s\n' "${base_image}"
}

pgdrill_integration_docker_run() {
  local container_name="$1"
  local target_arch="$2"
  local validation_size="$3"
  shift 3

  pgdrill_integration_docker_run_on_network \
    "${container_name}" \
    "${target_arch}" \
    "${validation_size}" \
    none \
    "$@"
}

pgdrill_integration_docker_run_on_network() {
  local container_name="$1"
  local target_arch="$2"
  local validation_size="$3"
  local network="$4"
  shift 4

  docker run \
    --rm \
    --pull never \
    --name "${container_name}" \
    --platform "linux/${target_arch}" \
    --network "${network}" \
    --user 999:999 \
    --read-only \
    --cap-drop ALL \
    --security-opt no-new-privileges=true \
    --pids-limit 256 \
    --tmpfs "/validation:rw,exec,nosuid,nodev,uid=999,gid=999,mode=0700,size=${validation_size}" \
    --tmpfs /tmp:rw,exec,nosuid,nodev,uid=999,gid=999,mode=1777,size=268435456 \
    "$@"
}

pgdrill_integration_finalize_artifacts() {
  local output_dir="$1"
  local cache_root="$2"
  local actual checksums_tmp digest expected files_tmp hidden hidden_tmp latest_tmp path symlink

  if ! symlink="$(find "${output_dir}" -type l -print -quit)"; then
    pgdrill_integration_die "inspect integration artifact symlinks"
  fi
  [[ -z "${symlink}" ]] || pgdrill_integration_die "artifact tree contains a symlink: ${symlink}"

  if [[ -e "${output_dir}/runtime.txt" ]] &&
    ! pgdrill_integration_validate_runtime_inventory "${output_dir}/runtime.txt"; then
    pgdrill_integration_die "runtime inventory is not canonical key=value evidence"
  fi

  # A rootless container can leave an empty store lock owned by its mapped UID.
  # Preserve that local coordination record without opening or mutating it, but
  # exclude it from the evidence projection uploaded by GitHub Actions. Any
  # state-bearing lock or other hidden path fails closed.
  hidden_tmp="$(mktemp "${cache_root}/hidden-paths.XXXXXX")"
  if ! find "${output_dir}" -mindepth 1 -name '.*' -print0 >"${hidden_tmp}"; then
    rm -f "${hidden_tmp}"
    pgdrill_integration_die "inspect integration artifact hidden paths"
  fi
  while IFS= read -r -d '' hidden; do
    if [[ "$(basename -- "${hidden}")" == .lock && -f "${hidden}" ]]; then
      [[ ! -s "${hidden}" ]] ||
        pgdrill_integration_die "artifact lock file is not empty: ${hidden}"
      continue
    fi
    pgdrill_integration_die "artifact tree contains an unexpected hidden path: ${hidden}"
  done <"${hidden_tmp}"
  rm -f "${hidden_tmp}"

  files_tmp="$(mktemp "${cache_root}/artifact-files.XXXXXX")"
  if ! (
    cd "${output_dir}"
    find . -type f ! -name .lock ! -name checksums.txt -print | LC_ALL=C sort
  ) >"${files_tmp}"; then
    rm -f "${files_tmp}"
    pgdrill_integration_die "enumerate integration artifact files"
  fi
  checksums_tmp="$(mktemp "${cache_root}/checksums.XXXXXX")"
  if ! (
    cd "${output_dir}"
    while IFS= read -r path; do
      digest="$(pgdrill_integration_sha256_file "${path}")" || exit 1
      printf '%s  %s\n' "${digest}" "${path}"
    done <"${files_tmp}"
  ) >"${checksums_tmp}"; then
    rm -f "${checksums_tmp}" "${files_tmp}"
    pgdrill_integration_die "calculate integration artifact checksums"
  fi
  rm -f "${files_tmp}"
  mv "${checksums_tmp}" "${output_dir}/checksums.txt"

  (
    cd "${output_dir}"
    while IFS= read -r line; do
      expected="${line%%  *}"
      path="${line#*  }"
      actual="$(pgdrill_integration_sha256_file "${path}")" || exit 1
      [[ "${actual}" == "${expected}" ]] || exit 1
    done <checksums.txt
  ) || pgdrill_integration_die "verify integration artifact checksums"

  # A caller-owned receipt binds a wrapper to this run even when versioned
  # cache roots differ or another successful run updates latest-run.txt.
  if [[ -n "${PGDRILL_INTEGRATION_RUN_RECEIPT:-}" ]]; then
    [[ ! -e "${PGDRILL_INTEGRATION_RUN_RECEIPT}" && ! -L "${PGDRILL_INTEGRATION_RUN_RECEIPT}" ]] ||
      pgdrill_integration_die "integration run receipt already exists"
    (
      set -o noclobber
      printf '%s\n' "${output_dir}" >"${PGDRILL_INTEGRATION_RUN_RECEIPT}"
    ) || pgdrill_integration_die "write integration run receipt"
  fi

  latest_tmp="$(mktemp "${cache_root}/latest-run.XXXXXX")"
  printf '%s\n' "${output_dir}" >"${latest_tmp}"
  mv "${latest_tmp}" "${cache_root}/latest-run.txt"
}
