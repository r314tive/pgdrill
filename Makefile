.PHONY: build check clean compatibility-audit compatibility-package-candidate compatibility-package-native compatibility-retain-native compatibility-summary compatibility-summary-check container-check container-smoke coverage cross-compile-check demo-check demo-infra-check demo-rehearsal demo-rehearsal-pgbackrest docs-check fmt format fuzz help integration-check integration-runtime-test integration-syntax-check legacy-el7-smoke mod-check mod-verify public-docs-build public-docs-check public-docs-serve public-docs-setup race release-artifacts release-candidate-check release-check release-notes release-snapshot release-source-check security-check shellcheck smoke staticcheck stress test test-integration-all test-integration-barman test-integration-candidate-evidence test-integration-cnpg test-integration-cnpg-plugin test-integration-compatibility-matrix test-integration-current-matrix test-integration-native test-integration-pgbackrest test-integration-pgprobackup test-integration-postgresql-17 test-integration-postgresql-current-majors test-integration-provider-versions test-integration-walg test-integration-walg-s3 test-local toolchain-check torture vet workflow-check

VERSION ?= v0.3.0-dev
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
RELEASE_COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
RELEASE_DATE ?= $(shell git show -s --format=%cI HEAD 2>/dev/null || date -u +%Y-%m-%dT%H:%M:%SZ)
RELEASE_EPOCH ?= $(shell git show -s --format=%ct HEAD 2>/dev/null || date -u +%s)
RELEASE_TARGETS ?= linux/amd64,linux/arm64,darwin/amd64,darwin/arm64
RELEASE_GO_VERSION ?= $(shell sed -n '1p' .go-version)
CONTAINER_PLATFORMS ?= linux/amd64,linux/arm64
CONTAINER_NATIVE_PLATFORM ?= linux/$(GOARCH)
CONTAINER_IMAGE ?= pgdrill-local:$(VERSION)
CONTAINER_OUTPUT ?= $(DISTDIR)/pgdrill_$(patsubst v%,%,$(VERSION))_image.oci.tar
CONTAINER_SBOM_GENERATOR ?= docker.io/docker/buildkit-syft-scanner@sha256:79e7b013cbec16bbb436f312819a49a4a57752b2270c1a9332ae1a10fcc82a68
CONTAINER_BUILDER_ID ?= urn:pgdrill:builder:local-buildkit
GOOS ?= $(shell go env GOOS)
GOARCH ?= $(shell go env GOARCH)
BINDIR ?= bin
DISTDIR ?= dist
SHELLCHECK ?= shellcheck
TERRAFORM ?= terraform
DEMO_RELEASE_ARCHIVE ?=
DEMO_RELEASE_COMMIT ?=
DEMO_RELEASE_SHA256 ?=
DEMO_PROVIDER ?= wal-g
FUZZ_TIME ?= 10s
FUZZ_PARALLEL ?= 4
FUZZ_CACHE ?= $(abspath .cache/go-fuzz)
FUZZ_TEST = GOCACHE="$(FUZZ_CACHE)" go test -run='^$$' -parallel="$(FUZZ_PARALLEL)" -fuzztime="$(FUZZ_TIME)"
STRESS_COUNT ?= 10
STRESS_TIMEOUT ?= 20m
COVERAGE_MIN ?= 75.0
COVERAGE_PROFILE ?= .cache/coverage.out
COVERAGE_RAW_PROFILE ?= .cache/coverage.raw.out
CANDIDATE_COMMIT ?= $(RELEASE_COMMIT)
CANDIDATE_VERSION ?= $(VERSION)
CANDIDATE_AUDIT_FORMAT ?= text
COMPATIBILITY_MATRIX ?= compatibility/matrix.yaml
PUBLIC_DOCS_VENV ?= .cache/public-docs-venv
PUBLIC_DOCS_MKDOCS := $(PUBLIC_DOCS_VENV)/bin/mkdocs
PUBLIC_DOCS_PIP := $(PUBLIC_DOCS_VENV)/bin/pip
COMPATIBILITY_REPOSITORY_ROOT ?= .
NATIVE_ARTIFACT_ROOT ?=
NATIVE_ARTIFACT_NAME ?=
NATIVE_CAMPAIGN ?=
NATIVE_EVIDENCE_OUTPUT ?=
NATIVE_RUN_URL ?=
SUPPLEMENTAL_ARTIFACT_ROOT ?=
SUPPLEMENTAL_ARTIFACT_NAME ?=
SUPPLEMENTAL_RUN_URL ?=
BINARY := pgdrill
DEMO_TERRAFORM_DIR := demo/yandex-cloud/terraform
VERSION_PKG := github.com/r314tive/pgdrill/internal/version
LDFLAGS := -X $(VERSION_PKG).Version=$(VERSION) -X $(VERSION_PKG).Commit=$(COMMIT) -X $(VERSION_PKG).Date=$(DATE)

check: fmt mod-check mod-verify vet staticcheck test docs-check cross-compile-check demo-check integration-runtime-test

help:
	@printf '%s\n' \
		'Core targets:' \
		'  make build             build bin/pgdrill' \
		'  make demo              restore synthetic PostgreSQL data with WAL-G in local Docker' \
		'  make check             run deterministic local quality gates' \
		'  make security-check    query the current Go vulnerability database' \
		'  make compatibility-audit  report exact-candidate evidence gaps' \
		'  make compatibility-package-candidate  combine native and supplemental candidate evidence' \
		'  make compatibility-package-native  build a standalone candidate evidence overlay' \
		'  make compatibility-summary  update README from exact field evidence' \
		'  make docs-check        validate repository-local Markdown links' \
		'  make public-docs-setup install the pinned public-docs toolchain locally' \
		'  make public-docs-check verify and build both allowlisted locales' \
		'  make public-docs-serve serve both locales for local review' \
		'  make test-local        add race, smoke, and native Docker drills' \
		'  make legacy-el7-smoke  run the general archive in CentOS 7 userspace' \
		'  make test-integration-compatibility-matrix  run every pinned native compatibility cell' \
		'  make torture           add coverage, stress, and fuzz campaigns' \
		'  make release-check     verify and package a release candidate' \
		'  make demo-infra-check  lint demo shell and validate Terraform' \
		'  make clean             remove reproducible local build/test caches'

clean:
	rm -rf bin dist .cache demo/yandex-cloud/terraform/.terraform
	rm -f demo/yandex-cloud/terraform/*.plan
	rm -f demo/yandex-cloud/terraform/*.tfplan
	rm -f demo/yandex-cloud/terraform/.terraform.tfstate.lock.info
	rm -f demo/yandex-cloud/terraform/crash.log
	rm -f demo/yandex-cloud/terraform/crash.*.log

compatibility-summary:
	go run ./internal/compatibilitycmd -write

compatibility-summary-check:
	go run ./internal/compatibilitycmd

compatibility-audit:
	go run ./internal/compatibilitycmd \
		-matrix "$(COMPATIBILITY_MATRIX)" \
		-repository-root "$(COMPATIBILITY_REPOSITORY_ROOT)" \
		-candidate-commit "$(CANDIDATE_COMMIT)" \
		-candidate-version "$(CANDIDATE_VERSION)" \
		-format "$(CANDIDATE_AUDIT_FORMAT)"

compatibility-retain-native:
	@test -n "$(NATIVE_ARTIFACT_ROOT)" || { printf 'NATIVE_ARTIFACT_ROOT is required\n'; exit 2; }
	@test -n "$(NATIVE_ARTIFACT_NAME)" || { printf 'NATIVE_ARTIFACT_NAME is required\n'; exit 2; }
	@test -n "$(NATIVE_CAMPAIGN)" || { printf 'NATIVE_CAMPAIGN is required\n'; exit 2; }
	@test -n "$(NATIVE_EVIDENCE_OUTPUT)" || { printf 'NATIVE_EVIDENCE_OUTPUT is required\n'; exit 2; }
	@test -n "$(NATIVE_RUN_URL)" || { printf 'NATIVE_RUN_URL is required\n'; exit 2; }
	go run ./internal/compatibilitynativecmd \
		-artifact "$(NATIVE_ARTIFACT_ROOT)" \
		-artifact-name "$(NATIVE_ARTIFACT_NAME)" \
		-campaign "$(NATIVE_CAMPAIGN)" \
		-output "$(NATIVE_EVIDENCE_OUTPUT)" \
		-run-url "$(NATIVE_RUN_URL)" \
		-write

compatibility-package-native:
	@test -n "$(NATIVE_ARTIFACT_ROOT)" || { printf 'NATIVE_ARTIFACT_ROOT is required\n'; exit 2; }
	@test -n "$(NATIVE_ARTIFACT_NAME)" || { printf 'NATIVE_ARTIFACT_NAME is required\n'; exit 2; }
	@test -n "$(NATIVE_CAMPAIGN)" || { printf 'NATIVE_CAMPAIGN is required\n'; exit 2; }
	@test -n "$(NATIVE_EVIDENCE_OUTPUT)" || { printf 'NATIVE_EVIDENCE_OUTPUT is required\n'; exit 2; }
	@test -n "$(NATIVE_RUN_URL)" || { printf 'NATIVE_RUN_URL is required\n'; exit 2; }
	go run ./internal/compatibilitynativecmd \
		-artifact "$(NATIVE_ARTIFACT_ROOT)" \
		-artifact-name "$(NATIVE_ARTIFACT_NAME)" \
		-campaign "$(NATIVE_CAMPAIGN)" \
		-output "$(NATIVE_EVIDENCE_OUTPUT)" \
		-run-url "$(NATIVE_RUN_URL)" \
		-standalone \
		-write

compatibility-package-candidate:
	@test -n "$(NATIVE_ARTIFACT_ROOT)" || { printf 'NATIVE_ARTIFACT_ROOT is required\n'; exit 2; }
	@test -n "$(NATIVE_ARTIFACT_NAME)" || { printf 'NATIVE_ARTIFACT_NAME is required\n'; exit 2; }
	@test -n "$(NATIVE_CAMPAIGN)" || { printf 'NATIVE_CAMPAIGN is required\n'; exit 2; }
	@test -n "$(NATIVE_EVIDENCE_OUTPUT)" || { printf 'NATIVE_EVIDENCE_OUTPUT is required\n'; exit 2; }
	@test -n "$(NATIVE_RUN_URL)" || { printf 'NATIVE_RUN_URL is required\n'; exit 2; }
	@test -n "$(SUPPLEMENTAL_ARTIFACT_ROOT)" || { printf 'SUPPLEMENTAL_ARTIFACT_ROOT is required\n'; exit 2; }
	@test -n "$(SUPPLEMENTAL_ARTIFACT_NAME)" || { printf 'SUPPLEMENTAL_ARTIFACT_NAME is required\n'; exit 2; }
	@test -n "$(SUPPLEMENTAL_RUN_URL)" || { printf 'SUPPLEMENTAL_RUN_URL is required\n'; exit 2; }
	go run ./internal/compatibilitynativecmd \
		-artifact "$(NATIVE_ARTIFACT_ROOT)" \
		-artifact-name "$(NATIVE_ARTIFACT_NAME)" \
		-campaign "$(NATIVE_CAMPAIGN)" \
		-output "$(NATIVE_EVIDENCE_OUTPUT)" \
		-run-url "$(NATIVE_RUN_URL)" \
		-supplemental-artifact "$(SUPPLEMENTAL_ARTIFACT_ROOT)" \
		-supplemental-artifact-name "$(SUPPLEMENTAL_ARTIFACT_NAME)" \
		-supplemental-run-url "$(SUPPLEMENTAL_RUN_URL)" \
		-standalone \
		-write

docs-check: compatibility-summary-check
	go test -count=1 ./internal/doccheck
	go test -count=1 ./internal/release -run '^TestReleaseSupportFilesAreSelfContained$$'

public-docs-setup:
	python3 -m venv "$(PUBLIC_DOCS_VENV)"
	"$(PUBLIC_DOCS_PIP)" install --disable-pip-version-check --requirement docs/requirements-public-docs.lock

public-docs-check: docs-check
	@test -x "$(PUBLIC_DOCS_MKDOCS)" || { printf 'public docs toolchain is missing; run make public-docs-setup\n'; exit 2; }
	NO_MKDOCS_2_WARNING=1 "$(PUBLIC_DOCS_MKDOCS)" build --config-file mkdocs.public.yml --strict --clean
	NO_MKDOCS_2_WARNING=1 "$(PUBLIC_DOCS_MKDOCS)" build --config-file mkdocs.public.en.yml --strict --clean

public-docs-build: public-docs-check

public-docs-serve: public-docs-check
	cd dist/public-docs && python3 -m http.server 8000 --bind 127.0.0.1

build:
	mkdir -p $(BINDIR)
	go build -mod=readonly -trimpath -buildvcs=false -ldflags "$(LDFLAGS)" -o $(BINDIR)/$(BINARY) ./cmd/pgdrill

fmt:
	@files="$$(gofmt -l .)"; \
	if [ -n "$$files" ]; then \
		printf 'gofmt required:\n%s\n' "$$files"; \
		exit 1; \
	fi

format:
	gofmt -w .

mod-check:
	go mod tidy -diff

mod-verify:
	go mod verify

vet:
	go vet ./...

staticcheck:
	mkdir -p .cache/staticcheck
	STATICCHECK_CACHE="$(CURDIR)/.cache/staticcheck" go tool staticcheck ./...

security-check: toolchain-check
	go run golang.org/x/vuln/cmd/govulncheck@v1.6.0 ./...

test:
	go test ./...

coverage:
	mkdir -p "$(dir $(COVERAGE_RAW_PROFILE))" "$(dir $(COVERAGE_PROFILE))"
	go test -count=1 -covermode=atomic -coverpkg=./... -coverprofile="$(COVERAGE_RAW_PROFILE)" ./...
	go run ./internal/covermergecmd -input "$(COVERAGE_RAW_PROFILE)" -output "$(COVERAGE_PROFILE)"
	@coverage="$$(go tool cover -func="$(COVERAGE_PROFILE)" | awk '/^total:/ { gsub(/%/, "", $$3); print $$3 }')"; \
	test -n "$$coverage"; \
	printf 'total statement coverage: %s%% (minimum %s%%)\n' "$$coverage" "$(COVERAGE_MIN)"; \
	awk -v actual="$$coverage" -v minimum="$(COVERAGE_MIN)" 'BEGIN { exit !(actual + 0 >= minimum + 0) }'

fuzz:
	GOCACHE="$(FUZZ_CACHE)" go clean -fuzzcache
	$(FUZZ_TEST) -fuzz='^FuzzDecodeOne$$' ./internal/jsonutil
	$(FUZZ_TEST) -fuzz='^FuzzDecodeOneCaseFoldOracle$$' ./internal/jsonutil
	$(FUZZ_TEST) -fuzz='^FuzzDecodeOneUTF16Oracle$$' ./internal/jsonutil
	$(FUZZ_TEST) -fuzz='^FuzzDecodeOneInvalidUTF8Oracle$$' ./internal/jsonutil
	$(FUZZ_TEST) -fuzz='^FuzzParseBackupList$$' ./internal/adapters/walg
	$(FUZZ_TEST) -fuzz='^FuzzParseBackupList$$' ./internal/adapters/barman
	$(FUZZ_TEST) -fuzz='^FuzzShowBackupAttributes$$' ./internal/adapters/barman
	$(FUZZ_TEST) -fuzz='^FuzzParseLegacyBackupList$$' ./internal/adapters/barman
	$(FUZZ_TEST) -fuzz='^FuzzLegacyShowBackupAttributes$$' ./internal/adapters/barman
	$(FUZZ_TEST) -fuzz='^FuzzParseLegacyRecoveryInfo$$' ./internal/adapters/barman
	$(FUZZ_TEST) -fuzz='^FuzzParseInfo$$' ./internal/adapters/pgbackrest
	$(FUZZ_TEST) -fuzz='^FuzzParseShow$$' ./internal/adapters/pgprobackup
	$(FUZZ_TEST) -fuzz='^FuzzEvidenceOutput$$' ./internal/command
	$(FUZZ_TEST) -fuzz='^FuzzLoad$$' ./internal/config
	$(FUZZ_TEST) -fuzz='^FuzzCanonicalValidators$$' ./internal/model
	$(FUZZ_TEST) -fuzz='^FuzzParse$$' ./internal/runspec
	$(FUZZ_TEST) -fuzz='^FuzzReadJSON$$' ./internal/report
	$(FUZZ_TEST) -fuzz='^FuzzIdentifyProduced$$' ./internal/report
	$(FUZZ_TEST) -fuzz='^FuzzParseObservation$$' ./internal/recoveryproof
	$(FUZZ_TEST) -fuzz='^FuzzLoad$$' ./internal/planner
	$(FUZZ_TEST) -fuzz='^FuzzPrepareInventoryResource$$' ./internal/controllerstore
	$(FUZZ_TEST) -fuzz='^FuzzCanonicalizeAdmittedRunInput$$' ./internal/controllerstore
	$(FUZZ_TEST) -fuzz='^FuzzAttemptIdentityAndScopeValidation$$' ./internal/controllerstore
	$(FUZZ_TEST) -fuzz='^FuzzAttemptClaimResolutionSnapshot$$' ./internal/controllerstore
	$(FUZZ_TEST) -fuzz='^FuzzLeaseExpirySelection$$' ./internal/controllerstore
	$(FUZZ_TEST) -fuzz='^FuzzNextAttemptHeartbeatSequence$$' ./internal/controllerstore
	$(FUZZ_TEST) -fuzz='^FuzzReconciliationGateValidation$$' ./internal/controllerstore
	$(FUZZ_TEST) -fuzz='^FuzzClaimOutcomeAcknowledgementRoundTrip$$' ./internal/controllerstore
	$(FUZZ_TEST) -fuzz='^FuzzClaimOutcomeAcknowledgementReceiptRoundTrip$$' ./internal/controllerstore
	$(FUZZ_TEST) -fuzz='^FuzzRetiredClaimAcknowledgementReceiptRoundTrip$$' ./internal/controllerstore
	$(FUZZ_TEST) -fuzz='^FuzzUnavailableClaimAcknowledgementReceiptRoundTrip$$' ./internal/controllerstore
	$(FUZZ_TEST) -fuzz='^FuzzClaimRetirementPlanRoundTrip$$' ./internal/controllerstore
	$(FUZZ_TEST) -fuzz='^FuzzClaimRetirementCheckpointRoundTrip$$' ./internal/controllerstore
	$(FUZZ_TEST) -fuzz='^FuzzRetiredClaimReceiptRoundTrip$$' ./internal/controllerstore
	$(FUZZ_TEST) -fuzz='^FuzzAssignmentClaimRow$$' ./internal/executor
	$(FUZZ_TEST) -fuzz='^FuzzAssignmentSnapshotRoundTrip$$' ./internal/executor
	$(FUZZ_TEST) -fuzz='^FuzzHeartbeatReceiptRoundTrip$$' ./internal/executor
	$(FUZZ_TEST) -fuzz='^FuzzBackupManifestRoundTrip$$' ./internal/executor
	$(FUZZ_TEST) -fuzz='^FuzzRestoreMarkerRoundTrip$$' ./internal/executor
	$(FUZZ_TEST) -fuzz='^FuzzStartupObservationRoundTrip$$' ./internal/executor
	$(FUZZ_TEST) -fuzz='^FuzzValidateReconciliationSnapshot$$' ./internal/executor
	$(FUZZ_TEST) -fuzz='^FuzzObservationValidation$$' ./internal/application/executionreconcile
	$(FUZZ_TEST) -fuzz='^FuzzObservationValidation$$' ./internal/application/resourcereconcile
	$(FUZZ_TEST) -fuzz='^FuzzParse$$' ./internal/compatibility

stress:
	go test -timeout="$(STRESS_TIMEOUT)" -shuffle=on -count="$(STRESS_COUNT)" ./...

torture: check race coverage stress fuzz

cross-compile-check:
	@tmp="$$(mktemp -d)"; \
	trap 'rm -rf "$$tmp"' EXIT; \
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build \
		-mod=readonly -trimpath -buildvcs=false \
		-ldflags "$(LDFLAGS)" \
		-o "$$tmp/pgdrill.exe" ./cmd/pgdrill

.PHONY: demo
demo:
	@/bin/bash test/integration/walg/run.sh --demo

demo-check:
	@for script in $$(find demo -type f -name '*.sh' -print | sort); do \
		bash -n "$$script" || exit 1; \
	done
	@for script in $$(find demo -type f -name '*.sh' -print | sort); do \
		if grep -En 'wal-g[[:space:]]+version([[:space:]"|;]|$$)' "$$script"; then \
			printf 'invalid WAL-G version invocation in %s; use wal-g --version\n' "$$script"; \
			exit 1; \
		fi; \
	done

shellcheck: demo-check integration-syntax-check
	$(SHELLCHECK) -x $$(find demo test/integration -type f -name '*.sh' -print | sort)

demo-infra-check: shellcheck
	$(TERRAFORM) -chdir=$(DEMO_TERRAFORM_DIR) init -backend=false -input=false -lockfile=readonly
	$(TERRAFORM) -chdir=$(DEMO_TERRAFORM_DIR) fmt -check -recursive
	$(TERRAFORM) -chdir=$(DEMO_TERRAFORM_DIR) validate

demo-rehearsal: demo-check integration-syntax-check
	@test -n "$(DEMO_RELEASE_ARCHIVE)" || { printf 'DEMO_RELEASE_ARCHIVE is required\n'; exit 2; }
	@test -n "$(DEMO_RELEASE_COMMIT)" || { printf 'DEMO_RELEASE_COMMIT is required\n'; exit 2; }
	@test -n "$(DEMO_RELEASE_SHA256)" || { printf 'DEMO_RELEASE_SHA256 is required\n'; exit 2; }
	PGDRILL_DEMO_RUNTIME_FROM_ARCHIVE=true demo/local/rehearse.sh \
		--provider "$(DEMO_PROVIDER)" \
		--archive "$(DEMO_RELEASE_ARCHIVE)" \
		--archive-sha256 "$(DEMO_RELEASE_SHA256)" \
		--commit "$(DEMO_RELEASE_COMMIT)" \
		--version "$(VERSION)"

demo-rehearsal-pgbackrest:
	$(MAKE) -s demo-rehearsal DEMO_PROVIDER=pgbackrest

integration-syntax-check:
	@for script in $$(find test/integration -type f -name '*.sh' -print | sort); do \
		bash -n "$$script" || exit 1; \
	done

integration-runtime-test: integration-syntax-check
	test/integration/lib/runtime_test.sh
	test/integration/lib/history_test.sh
	/bin/bash test/integration/demo-rehearse_test.sh
	/bin/bash test/integration/walg/demo_test.sh
	test/integration/native-matrix_test.sh
	test/integration/candidate-evidence_test.sh

integration-check: integration-syntax-check
	$(SHELLCHECK) -x $$(find test/integration -type f -name '*.sh' -print | sort)

test-integration-walg: integration-syntax-check
	test/integration/walg/run.sh

test-integration-walg-s3: integration-syntax-check
	PGDRILL_INTEGRATION_WALG_STORAGE=s3 test/integration/walg/run.sh

test-integration-barman: integration-syntax-check
	test/integration/barman/run.sh

test-integration-pgbackrest: integration-syntax-check
	test/integration/pgbackrest/run.sh

test-integration-pgprobackup: integration-syntax-check
	test/integration/pgprobackup/run.sh

test-integration-cnpg: integration-syntax-check
	test/integration/cnpg/run.sh

test-integration-cnpg-plugin: integration-syntax-check
	PGDRILL_CNPG_RECOVERY_MODE=plugin test/integration/cnpg/run.sh

test-integration-candidate-evidence: toolchain-check integration-syntax-check
	test/integration/candidate-evidence.sh

test-integration-native: test-integration-walg test-integration-barman test-integration-pgbackrest test-integration-pgprobackup

test-integration-current-matrix: toolchain-check integration-syntax-check
	test/integration/native-matrix.sh current

test-integration-postgresql-current-majors: toolchain-check integration-syntax-check
	test/integration/native-matrix.sh postgresql

test-integration-provider-versions: toolchain-check integration-syntax-check
	test/integration/native-matrix.sh providers

test-integration-compatibility-matrix: toolchain-check integration-syntax-check
	test/integration/native-matrix.sh full

test-integration-postgresql-17: integration-syntax-check
	PGDRILL_INTEGRATION_POSTGRES_VERSION=17.10 test/integration/walg/run.sh
	PGDRILL_INTEGRATION_POSTGRES_VERSION=17.10 test/integration/barman/run.sh
	PGDRILL_INTEGRATION_POSTGRES_VERSION=17.10 test/integration/pgbackrest/run.sh
	PGDRILL_INTEGRATION_POSTGRES_VERSION=17.10 test/integration/pgprobackup/run.sh

test-integration-all: test-integration-native test-integration-postgresql-17 test-integration-walg-s3 test-integration-cnpg test-integration-cnpg-plugin

test-local: check race smoke test-integration-native

race:
	go test -race ./...

toolchain-check:
	@actual="$$(go env GOVERSION)"; expected="go$(RELEASE_GO_VERSION)"; \
	if [ "$$actual" != "$$expected" ]; then \
		printf 'release toolchain mismatch: expected %s, got %s\n' "$$expected" "$$actual"; \
		exit 1; \
	fi

release-source-check:
	@actual="$$(git rev-parse HEAD)"; expected="$(RELEASE_COMMIT)"; \
	if [ "$$actual" != "$$expected" ]; then \
		printf 'release source mismatch: expected %s, got HEAD %s\n' "$$expected" "$$actual"; \
		exit 1; \
	fi
	@test -z "$$(git status --porcelain=v1 --untracked-files=normal --ignore-submodules=none)" || { \
		printf 'release source must be a clean checkout of %s\n' "$(RELEASE_COMMIT)"; \
		exit 1; \
	}

workflow-check:
	go tool actionlint

smoke: build
	$(BINDIR)/$(BINARY) version
	$(BINDIR)/$(BINARY) explain -format json >/dev/null
	$(BINDIR)/$(BINARY) sample-config >/dev/null
	$(BINDIR)/$(BINARY) doctor -h >/dev/null
	$(BINDIR)/$(BINARY) catalog help >/dev/null
	$(BINDIR)/$(BINARY) barman help >/dev/null
	$(BINDIR)/$(BINARY) barman legacy-handoff -h >/dev/null 2>&1
	$(BINDIR)/$(BINARY) target help >/dev/null
	$(BINDIR)/$(BINARY) target manifest -h >/dev/null
	$(BINDIR)/$(BINARY) target verify -h >/dev/null
	$(BINDIR)/$(BINARY) plan help >/dev/null
	$(BINDIR)/$(BINARY) plan validate -f examples/fleet.yaml >/dev/null
	$(BINDIR)/$(BINARY) history help >/dev/null
	$(BINDIR)/$(BINARY) history migrate -h >/dev/null
	$(BINDIR)/$(BINARY) history verify -h >/dev/null
	$(BINDIR)/$(BINARY) history prune -h >/dev/null
	$(BINDIR)/$(BINARY) artifact help >/dev/null
	$(BINDIR)/$(BINARY) artifact verify -h >/dev/null
	$(BINDIR)/$(BINARY) artifact gc -h >/dev/null
	$(BINDIR)/$(BINARY) attempt help >/dev/null
	$(BINDIR)/$(BINARY) attempt recover -h >/dev/null
	$(BINDIR)/$(BINARY) state help >/dev/null
	$(BINDIR)/$(BINARY) state inspect -h >/dev/null 2>&1
	$(BINDIR)/$(BINARY) report help >/dev/null
	$(BINDIR)/$(BINARY) run -h >/dev/null

release-artifacts: toolchain-check
	go run ./internal/releasecmd artifacts \
		-version "$(VERSION)" \
		-commit "$(RELEASE_COMMIT)" \
		-date "$(RELEASE_DATE)" \
		-output "$(DISTDIR)" \
		-targets "$(RELEASE_TARGETS)"

container-check:
	@test "$(patsubst v%,%,$(VERSION))" != "$(VERSION)" || { \
		printf 'container version must start with v: %s\n' "$(VERSION)"; \
		exit 2; \
	}
	$(MAKE) -s release-source-check RELEASE_COMMIT="$(RELEASE_COMMIT)"
	@test -f "$(DISTDIR)/pgdrill_$(patsubst v%,%,$(VERSION))_linux_amd64.tar.gz" || { \
		printf 'missing linux/amd64 release archive for %s\n' "$(VERSION)"; \
		exit 2; \
	}
	@test -f "$(DISTDIR)/pgdrill_$(patsubst v%,%,$(VERSION))_linux_arm64.tar.gz" || { \
		printf 'missing linux/arm64 release archive for %s\n' "$(VERSION)"; \
		exit 2; \
	}
	$(MAKE) -s release-artifacts \
		VERSION="$(VERSION)" \
		RELEASE_COMMIT="$(RELEASE_COMMIT)" \
		RELEASE_DATE="$(RELEASE_DATE)" \
		RELEASE_TARGETS="$(RELEASE_TARGETS)" \
		DISTDIR="$(DISTDIR)"
	mkdir -p "$(dir $(CONTAINER_OUTPUT))"
	@set -eu; \
	tmp_dir="$$(mktemp -d "$(CONTAINER_OUTPUT).tmp.XXXXXX")"; \
	tmp_output="$$tmp_dir/image.oci"; \
	cleanup() { rm -f "$$tmp_output"; rmdir "$$tmp_dir" 2>/dev/null || true; }; \
	trap cleanup EXIT HUP INT TERM; \
	rm -f "$(CONTAINER_OUTPUT)"; \
	docker buildx build \
		--file packaging/container/Dockerfile \
		--platform "$(CONTAINER_PLATFORMS)" \
		--build-arg "ARCHIVE_VERSION=$(patsubst v%,%,$(VERSION))" \
		--build-arg "VERSION=$(VERSION)" \
		--build-arg "COMMIT=$(RELEASE_COMMIT)" \
		--build-arg "CREATED=$(RELEASE_DATE)" \
		--build-arg "SOURCE_DATE_EPOCH=$(RELEASE_EPOCH)" \
		--tag "$(CONTAINER_IMAGE)" \
		--provenance "mode=max,builder-id=$(CONTAINER_BUILDER_ID)" \
		--attest "type=sbom,generator=$(CONTAINER_SBOM_GENERATOR)" \
		--output "type=oci,dest=$$tmp_output" \
		"$(DISTDIR)"; \
	test -s "$$tmp_output"; \
	go run ./internal/releasecmd verify-oci \
		-image "$$tmp_output" \
		-dist "$(DISTDIR)" \
		-version "$(VERSION)" \
		-commit "$(RELEASE_COMMIT)" \
		-date "$(RELEASE_DATE)"; \
	mv -f "$$tmp_output" "$(CONTAINER_OUTPUT)"
	@printf 'oci image layout: %s\n' "$(CONTAINER_OUTPUT)"

container-smoke:
	@test -f "$(DISTDIR)/pgdrill_$(patsubst v%,%,$(VERSION))_linux_$(GOARCH).tar.gz" || { \
		printf 'missing native Linux release archive for %s/%s\n' "$(VERSION)" "$(GOARCH)"; \
		exit 2; \
	}
	@set -eu; \
	trap 'docker image rm -f "$(CONTAINER_IMAGE)" >/dev/null 2>&1 || true' EXIT; \
	docker buildx build \
		--file packaging/container/Dockerfile \
		--platform "$(CONTAINER_NATIVE_PLATFORM)" \
		--build-arg "ARCHIVE_VERSION=$(patsubst v%,%,$(VERSION))" \
		--build-arg "VERSION=$(VERSION)" \
		--build-arg "COMMIT=$(RELEASE_COMMIT)" \
		--build-arg "CREATED=$(RELEASE_DATE)" \
		--build-arg "SOURCE_DATE_EPOCH=$(RELEASE_EPOCH)" \
		--tag "$(CONTAINER_IMAGE)" \
		--load \
		"$(DISTDIR)"; \
	output="$$(docker run --rm --platform "$(CONTAINER_NATIVE_PLATFORM)" "$(CONTAINER_IMAGE)" version)"; \
	expected="pgdrill $(VERSION) ($(RELEASE_COMMIT),"; \
	case "$$output" in \
		"$$expected"*) printf '%s\n' "$$output" ;; \
		*) printf 'unexpected container version: %s\n' "$$output"; exit 1 ;; \
	esac; \
	docker run --rm --platform "$(CONTAINER_NATIVE_PLATFORM)" \
		--entrypoint /bin/sh "$(CONTAINER_IMAGE)" -eu -c ' \
			test "$$(id -u)" = 65532; \
			test "$$(id -g)" = 65532; \
			test -x /usr/share/doc/pgdrill; \
			test -x /usr/share/doc/pgdrill/LICENSES; \
			for document in \
				/usr/share/doc/pgdrill/LICENSE \
				/usr/share/doc/pgdrill/LICENSING.md \
				/usr/share/doc/pgdrill/NOTICE \
				/usr/share/doc/pgdrill/THIRD_PARTY_NOTICES.md \
				/usr/share/doc/pgdrill/LICENSES/Apache-2.0.txt \
				/usr/share/doc/pgdrill/LICENSES/PolyForm-Noncommercial-1.0.0.txt \
				/usr/share/doc/pgdrill/LICENSES/pgdrill-Internal-Use-1.0.txt; do \
				test -r "$$document"; \
				head -c 1 "$$document" >/dev/null; \
			done \
		'

legacy-el7-smoke:
	@test "$(patsubst v%,%,$(VERSION))" != "$(VERSION)" || { \
		printf 'legacy EL7 smoke version must start with v: %s\n' "$(VERSION)"; \
		exit 2; \
	}
	@test -f "$(DISTDIR)/pgdrill_$(patsubst v%,%,$(VERSION))_linux_amd64.tar.gz" || { \
		printf 'missing linux/amd64 release archive for %s\n' "$(VERSION)"; \
		exit 2; \
	}
	test/integration/legacy-barman/el7-smoke.sh \
		"$(DISTDIR)/pgdrill_$(patsubst v%,%,$(VERSION))_linux_amd64.tar.gz" \
		"$(VERSION)" \
		"$(RELEASE_COMMIT)"

release-notes:
	go run ./internal/releasecmd notes \
		-version "$(VERSION)" \
		-changelog CHANGELOG.md \
		-output "$(DISTDIR)/RELEASE_NOTES.md"

release-check:
	$(MAKE) -s release-source-check
	$(MAKE) -s toolchain-check
	$(MAKE) -s check
	$(MAKE) -s workflow-check
	$(MAKE) -s shellcheck
	$(MAKE) -s race
	$(MAKE) -s coverage
	$(MAKE) -s smoke VERSION="$(VERSION)" COMMIT="$(RELEASE_COMMIT)" DATE="$(RELEASE_DATE)"
	$(MAKE) -s release-artifacts VERSION="$(VERSION)" RELEASE_COMMIT="$(RELEASE_COMMIT)" RELEASE_DATE="$(RELEASE_DATE)" RELEASE_TARGETS="$(RELEASE_TARGETS)"

release-candidate-check:
	@test -z "$$(git status --porcelain --untracked-files=normal)" || { \
		printf 'release-candidate check requires a clean Git worktree\n'; \
		exit 1; \
	}
	$(MAKE) -s release-check VERSION="$(VERSION)"
	$(MAKE) -s container-check VERSION="$(VERSION)"
	$(MAKE) -s container-smoke VERSION="$(VERSION)"
	$(MAKE) -s legacy-el7-smoke VERSION="$(VERSION)" RELEASE_COMMIT="$(RELEASE_COMMIT)"
	$(MAKE) -s integration-check
	PGDRILL_INTEGRATION_VERSION="$(VERSION)" \
		PGDRILL_INTEGRATION_REQUIRE_CLEAN=true \
		$(MAKE) -s test-integration-all

release-snapshot: toolchain-check check
	mkdir -p $(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)
	go build -mod=readonly -trimpath -buildvcs=false -ldflags "$(LDFLAGS)" -o $(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) ./cmd/pgdrill
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) version
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) explain -format json >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) sample-config >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) doctor -h >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) catalog help >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) barman help >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) barman legacy-handoff -h >/dev/null 2>&1
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) target help >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) target manifest -h >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) target verify -h >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) plan help >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) plan validate -f examples/fleet.yaml >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) history help >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) history migrate -h >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) history verify -h >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) history prune -h >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) artifact help >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) artifact verify -h >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) artifact gc -h >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) attempt help >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) attempt recover -h >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) report help >/dev/null
	$(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY) run -h >/dev/null
	@echo "snapshot: $(DISTDIR)/$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)/$(BINARY)"
