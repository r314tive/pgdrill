package release

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type workflowContract struct {
	Jobs map[string]workflowJob `yaml:"jobs"`
}

type workflowJob struct {
	Needs       any               `yaml:"needs"`
	Permissions map[string]string `yaml:"permissions"`
	Env         map[string]string `yaml:"env"`
	Steps       []workflowStep    `yaml:"steps"`
}

type workflowStep struct {
	Name string            `yaml:"name"`
	Uses string            `yaml:"uses"`
	Env  map[string]string `yaml:"env"`
	Run  string            `yaml:"run"`
	With map[string]string `yaml:"with"`
}

func TestReleasePublishStepHasExplicitRepository(t *testing.T) {
	workflow := readReleaseWorkflow(t)
	publish, ok := workflow.Jobs["publish"]
	if !ok {
		t.Fatal("release workflow has no publish job")
	}
	for _, step := range publish.Steps {
		if strings.HasPrefix(step.Uses, "actions/checkout@") {
			t.Fatal("publish job must not check out unverified repository content")
		}
		if step.Name == "Publish release" {
			if got := step.Env["GH_REPO"]; got != "${{ github.repository }}" {
				t.Fatalf("publish step GH_REPO = %q, want github.repository", got)
			}
			return
		}
	}
	t.Fatal("release workflow has no Publish release step")
}

func TestReleaseBuildPassesFullCommitInput(t *testing.T) {
	workflow := readReleaseWorkflow(t)
	build, ok := workflow.Jobs["build"]
	if !ok {
		t.Fatal("release workflow has no build job")
	}
	for _, step := range build.Steps {
		if step.Name != "Run release-grade checks" {
			continue
		}
		if !strings.Contains(step.Run, `RELEASE_COMMIT="$PGDRILL_COMMIT"`) {
			t.Fatalf("release-grade check does not pass the full commit input: %q", step.Run)
		}
		return
	}
	t.Fatal("release workflow has no Run release-grade checks step")
}

func TestCompatibilityWorkflowBindsExplicitCandidateVersion(t *testing.T) {
	payload, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "compatibility.yml"))
	if err != nil {
		t.Fatalf("read compatibility workflow: %v", err)
	}
	content := string(payload)
	for _, required := range []string{
		"candidate_version:",
		"PGDRILL_INTEGRATION_VERSION: ${{ inputs.candidate_version }}",
	} {
		if !strings.Contains(content, required) {
			t.Fatalf("compatibility workflow does not contain %q", required)
		}
	}
	if strings.Contains(content, "PGDRILL_INTEGRATION_VERSION: v0.0.0-integration") {
		t.Fatal("compatibility workflow still hard-codes the integration version")
	}
}

func TestReleaseSupplyChainJobsUseLeastPrivilege(t *testing.T) {
	workflow := readReleaseWorkflow(t)
	assertPermissions(t, workflow.Jobs["build"], map[string]string{
		"contents": "read",
		"id-token": "write",
	})
	assertPermissions(t, workflow.Jobs["image"], map[string]string{
		"contents": "read",
		"packages": "write",
		"id-token": "write",
	})
	assertPermissions(t, workflow.Jobs["publish"], map[string]string{
		"contents": "write",
	})
}

func TestReleaseSupplyChainActionsArePinned(t *testing.T) {
	workflow := readReleaseWorkflow(t)
	expected := map[string]string{
		"Set up OCI verification Buildx": "docker/setup-buildx-action@" +
			"37fe631027851001ddb9b187196cc803df7f5f0e",
		"Install pinned Syft": "anchore/sbom-action/download-syft@" +
			"e22c389904149dbc22b58101806040fa8d37a610",
		"Install pinned Cosign for release metadata": "sigstore/cosign-installer@" +
			"6f9f17788090df1f26f669e9d70d6ae9567deba6",
		"Set up Docker Buildx": "docker/setup-buildx-action@" +
			"37fe631027851001ddb9b187196cc803df7f5f0e",
		"Log in to GitHub Container Registry": "docker/login-action@" +
			"c94ce9fb468520275223c153574b00df6fe4bcc9",
		"Build and push multi-architecture image": "docker/build-push-action@" +
			"10e90e3645eae34f1e60eeb005ba3a3d33f178e8",
		"Install pinned Cosign for image identity": "sigstore/cosign-installer@" +
			"6f9f17788090df1f26f669e9d70d6ae9567deba6",
	}
	found := make(map[string]string, len(expected))
	for _, jobName := range []string{"build", "image"} {
		for _, step := range workflow.Jobs[jobName].Steps {
			if _, ok := expected[step.Name]; ok {
				found[step.Name] = step.Uses
			}
		}
	}
	for name, want := range expected {
		if got := found[name]; got != want {
			t.Fatalf("release step %q uses %q, want %q", name, got, want)
		}
	}
}

func TestReleaseWorkflowBindsSBOMAndKeylessSignatures(t *testing.T) {
	workflow := readReleaseWorkflow(t)
	build := workflow.Jobs["build"]
	verifyOCI := findWorkflowStep(t, build, "Verify release OCI layout")
	for _, required := range []string{
		"make -s container-check",
		`VERSION="$GITHUB_REF_NAME"`,
		`RELEASE_COMMIT="$PGDRILL_COMMIT"`,
		`RELEASE_DATE="$PGDRILL_DATE"`,
		`RELEASE_EPOCH="${{ steps.release-metadata.outputs.epoch }}"`,
	} {
		if !strings.Contains(verifyOCI.Run, required) {
			t.Fatalf("release OCI verification does not contain %q", required)
		}
	}
	generateSBOM := findWorkflowStep(t, build, "Generate release SPDX SBOM")
	for _, required := range []string{
		"--source-name pgdrill-release",
		`--source-version "$GITHUB_REF_NAME"`,
		"--source-supplier r314tive",
		`.spdxVersion == "SPDX-2.3"`,
	} {
		if !strings.Contains(generateSBOM.Run, required) {
			t.Fatalf("release SBOM generation does not contain %q", required)
		}
	}
	installCosign := findWorkflowStep(t, build, "Install pinned Cosign for release metadata")
	if got := installCosign.With["cosign-release"]; got != "v3.1.3" {
		t.Fatalf("release Cosign version = %q, want v3.1.3", got)
	}
	signMetadata := findWorkflowStep(t, build, "Sign and verify release metadata")
	for _, required := range []string{
		`pgdrill_${VERSION_NAME}_checksums.txt`,
		`pgdrill_${VERSION_NAME}_sbom.spdx.json`,
		`--new-bundle-format=true`,
		`cosign sign-blob`,
		`cosign verify-blob`,
		`--certificate-identity "$identity"`,
		`--certificate-oidc-issuer "$issuer"`,
		`--certificate-github-workflow-repository "$GITHUB_REPOSITORY"`,
		`--certificate-github-workflow-ref "$GITHUB_REF"`,
		`--certificate-github-workflow-sha "$PGDRILL_COMMIT"`,
		`--certificate-github-workflow-trigger push`,
	} {
		if !strings.Contains(signMetadata.Run, required) {
			t.Fatalf("release metadata signing does not contain %q", required)
		}
	}

	image := workflow.Jobs["image"]
	if !needsJobs(image.Needs, "build") {
		t.Fatalf("image job needs = %#v, want build", image.Needs)
	}
	buildImage := findWorkflowStep(t, image, "Build and push multi-architecture image")
	for key, want := range map[string]string{
		"context":   "dist",
		"file":      "packaging/container/Dockerfile",
		"platforms": "linux/amd64,linux/arm64",
		"push":      "true",
	} {
		if got := buildImage.With[key]; got != want {
			t.Fatalf("image build input %s = %q, want %q", key, got, want)
		}
	}
	if got := buildImage.With["provenance"]; got != "mode=max,builder-id=${{ github.server_url }}/${{ github.repository }}/actions/runs/${{ github.run_id }}" {
		t.Fatalf("image provenance identity = %q", got)
	}
	if buildImage.With["attests"] != "type=sbom,generator=${{ env.SBOM_GENERATOR }}" ||
		!strings.Contains(
			image.Env["SBOM_GENERATOR"],
			"docker/buildkit-syft-scanner@sha256:79e7b013",
		) {
		t.Fatalf(
			"image SBOM generator is not digest-pinned: input=%q env=%q",
			buildImage.With["attests"],
			image.Env["SBOM_GENERATOR"],
		)
	}
	imageCosign := findWorkflowStep(t, image, "Install pinned Cosign for image identity")
	if got := imageCosign.With["cosign-release"]; got != "v3.1.3" {
		t.Fatalf("image Cosign version = %q, want v3.1.3", got)
	}
	verifyImage := findWorkflowStep(t, image, "Sign and verify image identity")
	for _, required := range []string{
		`cosign sign`,
		`--new-bundle-format=true`,
		`cosign verify`,
		`--certificate-github-workflow-sha "$COMMIT"`,
		`for attempt in 1 2 3 4 5 6; do`,
		`sleep $((attempt * 2))`,
		`test "$verified" = true`,
		`docker run --rm --platform linux/amd64`,
		`docker logout "$REGISTRY"`,
		`ln -s "$source_config/cli-plugins" "$anonymous_config/cli-plugins"`,
		`DOCKER_CONFIG="$anonymous_config"`,
		`docker buildx imagetools inspect "$image@$IMAGE_DIGEST"`,
	} {
		if !strings.Contains(verifyImage.Run, required) {
			t.Fatalf("image verification does not contain %q", required)
		}
	}
	workflowPayload, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(workflowPayload), "actions/attest@") {
		t.Fatal("release workflow must not depend on plan-gated GitHub artifact attestation storage")
	}

	publish := workflow.Jobs["publish"]
	if !needsJobs(publish.Needs, "build", "image") {
		t.Fatalf("publish job needs = %#v, want build and image", publish.Needs)
	}
	publishStep := findWorkflowStep(t, publish, "Publish release")
	for _, pattern := range []string{
		"*_sbom.spdx.json",
		"*.sigstore.json",
		"*_image.txt",
		"*_image-manifest.json",
	} {
		if !strings.Contains(publishStep.Run, pattern) {
			t.Fatalf("publish assets do not contain %q: %q", pattern, publishStep.Run)
		}
	}
}

func TestReleaseBuildKitGeneratorIsPinned(t *testing.T) {
	workflow := readReleaseWorkflow(t)
	for job, name := range map[string]string{
		"build": "Set up OCI verification Buildx",
		"image": "Set up Docker Buildx",
	} {
		step := findWorkflowStep(t, workflow.Jobs[job], name)
		if step.With["version"] != "v0.37.0" {
			t.Fatalf("%s: unpinned Buildx version %q", job, step.With["version"])
		}
		if step.With["driver-opts"] != "image=moby/buildkit@sha256:28a898719c18a33f4e8000685287fa36fd0dd9560c6440227d3a732d79bb41d8" {
			t.Fatalf("%s: unexpected BuildKit image %q", job, step.With["driver-opts"])
		}
	}
}

func TestContainerPackagingIsMinimalAndPinned(t *testing.T) {
	root := filepath.Join("..", "..")
	dockerfile, err := os.ReadFile(filepath.Join(root, "packaging", "container", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(dockerfile)
	for _, required := range []string{
		"debian:bookworm-slim@sha256:7b140f374b289a7c2befc338f42ebe6441b7ea838a042bbd5acbfca6ec875818",
		"ADD pgdrill_${ARCHIVE_VERSION}_linux_${TARGETARCH}.tar.gz",
		"COPY --from=release --chmod=0755",
		"COPY --from=release /release/pgdrill_${ARCHIVE_VERSION}_linux_${TARGETARCH}/LICENSE /usr/share/doc/pgdrill/LICENSE",
		"org.opencontainers.image.licenses=\"Apache-2.0\"",
		"/usr/share/doc/pgdrill/LICENSES/PolyForm-Noncommercial-1.0.0.txt",
		"/usr/share/doc/pgdrill/LICENSES/pgdrill-Internal-Use-1.0.txt",
		"/usr/share/doc/pgdrill/THIRD_PARTY_NOTICES.md",
		"USER 65532:65532",
		`ENTRYPOINT ["/usr/local/bin/pgdrill"]`,
	} {
		if !strings.Contains(content, required) {
			t.Fatalf("container Dockerfile does not contain %q", required)
		}
	}
	if strings.Contains(content, "\nRUN ") {
		t.Fatal("release Dockerfile must not install or execute an implicit provider toolchain")
	}
	if strings.Contains(content, "COPY --from=release --chmod=0444") {
		t.Fatal("document COPY must preserve archive file modes and searchable parent directories")
	}

	ignore, err := os.ReadFile(filepath.Join(
		root,
		"packaging",
		"container",
		"Dockerfile.dockerignore",
	))
	if err != nil {
		t.Fatal(err)
	}
	ignoreContent := string(ignore)
	if ignoreContent != "**\n!pgdrill_*_linux_*.tar.gz\n" {
		t.Fatalf("Docker build context is not archive-allowlisted:\n%s", ignoreContent)
	}
}

func TestContainerTargetsUseReleaseArchiveDirectoryAsContext(t *testing.T) {
	makefile, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(makefile)
	checkStart := strings.Index(content, "container-check:\n")
	smokeStart := strings.Index(content, "container-smoke:\n")
	nextStart := strings.Index(content, "release-notes:\n")
	if checkStart < 0 || smokeStart <= checkStart || nextStart <= smokeStart {
		t.Fatal("cannot isolate container target recipes")
	}

	checkRecipe := content[checkStart:smokeStart]
	smokeRecipe := content[smokeStart:nextStart]
	if !strings.Contains(checkRecipe, `--provenance "mode=max,builder-id=$(CONTAINER_BUILDER_ID)"`) {
		t.Fatal("container-check must record a non-empty local BuildKit builder identity")
	}
	if !strings.Contains(checkRecipe, "\n\t\t\"$(DISTDIR)\"; \\\n") {
		t.Fatal("container-check must use DISTDIR as the Docker build context")
	}
	if !strings.Contains(smokeRecipe, "\n\t\t\"$(DISTDIR)\"; \\\n") {
		t.Fatal("container-smoke must use DISTDIR as the Docker build context")
	}
	for _, required := range []string{
		`test "$$(id -u)" = 65532`,
		`test "$$(id -g)" = 65532`,
		"test -x /usr/share/doc/pgdrill",
		"test -x /usr/share/doc/pgdrill/LICENSES",
		"head -c 1 \"$$document\" >/dev/null",
	} {
		if !strings.Contains(smokeRecipe, required) {
			t.Fatalf("container-smoke does not verify runtime document access with %q", required)
		}
	}
}

func TestContainerCheckPublishesOCIArchiveAtomically(t *testing.T) {
	makefile, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(makefile)
	checkStart := strings.Index(content, "container-check:\n")
	smokeStart := strings.Index(content, "container-smoke:\n")
	if checkStart < 0 || smokeStart <= checkStart {
		t.Fatal("cannot isolate container-check recipe")
	}

	recipe := content[checkStart:smokeStart]
	for _, required := range []string{
		`tmp_dir="$$(mktemp -d "$(CONTAINER_OUTPUT).tmp.XXXXXX")"`,
		`tmp_output="$$tmp_dir/image.oci"`,
		`cleanup() { rm -f "$$tmp_output"; rmdir "$$tmp_dir" 2>/dev/null || true; }`,
		`trap cleanup EXIT HUP INT TERM`,
		`rm -f "$(CONTAINER_OUTPUT)"`,
		`--output "type=oci,dest=$$tmp_output"`,
		`test -s "$$tmp_output"`,
		`-image "$$tmp_output"`,
		`mv -f "$$tmp_output" "$(CONTAINER_OUTPUT)"`,
	} {
		if !strings.Contains(recipe, required) {
			t.Fatalf("container-check does not contain %q", required)
		}
	}
	if strings.Contains(recipe, `--output "type=oci,dest=$(CONTAINER_OUTPUT)"`) {
		t.Fatal("container-check must not write BuildKit output directly to the published path")
	}

	buildIndex := strings.Index(recipe, "docker buildx build")
	verifyIndex := strings.Index(recipe, "go run ./internal/releasecmd verify-oci")
	moveIndex := strings.Index(recipe, `mv -f "$$tmp_output" "$(CONTAINER_OUTPUT)"`)
	if buildIndex < 0 || verifyIndex <= buildIndex || moveIndex <= verifyIndex {
		t.Fatal("container-check must build, verify, then publish the OCI archive")
	}
}

func TestContainerCheckReproducesReleaseArchivesBeforeImageBuild(t *testing.T) {
	makefile, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(makefile)
	checkStart := strings.Index(content, "container-check:\n")
	smokeStart := strings.Index(content, "container-smoke:\n")
	if checkStart < 0 || smokeStart <= checkStart {
		t.Fatal("cannot isolate container-check recipe")
	}

	recipe := content[checkStart:smokeStart]
	buildIndex := strings.Index(recipe, "docker buildx build")
	if buildIndex < 0 {
		t.Fatal("container-check has no BuildKit invocation")
	}
	for _, required := range []string{
		"$(MAKE) -s release-source-check",
		"$(MAKE) -s release-artifacts",
		`RELEASE_TARGETS="$(RELEASE_TARGETS)"`,
		`DISTDIR="$(DISTDIR)"`,
	} {
		index := strings.Index(recipe, required)
		if index < 0 {
			t.Fatalf("container-check does not contain %q", required)
		}
		if index > buildIndex {
			t.Fatalf("container-check runs %q after BuildKit", required)
		}
	}
}

func assertPermissions(t *testing.T, job workflowJob, want map[string]string) {
	t.Helper()
	if len(job.Permissions) != len(want) {
		t.Fatalf("job permissions = %#v, want %#v", job.Permissions, want)
	}
	for name, permission := range want {
		if job.Permissions[name] != permission {
			t.Fatalf("permission %s = %q, want %q", name, job.Permissions[name], permission)
		}
	}
}

func findWorkflowStep(t *testing.T, job workflowJob, name string) workflowStep {
	t.Helper()
	for _, step := range job.Steps {
		if step.Name == name {
			return step
		}
	}
	t.Fatalf("release workflow has no %q step", name)
	return workflowStep{}
}

func needsJobs(value any, expected ...string) bool {
	var actual []string
	switch typed := value.(type) {
	case string:
		actual = []string{typed}
	case []any:
		for _, item := range typed {
			name, ok := item.(string)
			if !ok {
				return false
			}
			actual = append(actual, name)
		}
	default:
		return false
	}
	if len(actual) != len(expected) {
		return false
	}
	for index := range expected {
		if actual[index] != expected[index] {
			return false
		}
	}
	return true
}

func readReleaseWorkflow(t *testing.T) workflowContract {
	t.Helper()
	path := filepath.Join("..", "..", ".github", "workflows", "release.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read release workflow: %v", err)
	}

	var workflow workflowContract
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatalf("parse release workflow: %v", err)
	}
	return workflow
}
