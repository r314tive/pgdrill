package compatibility

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/artifact"
	"github.com/r314tive/pgdrill/internal/history"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

const supplementalTestCommit = "9ea9a3b68ee12a457b1cb2195e9b268a7ea9203c"
const supplementalTestVersion = "v0.3.0-alpha.12"

func TestParseSupplementalMatrixDefinition(t *testing.T) {
	payload := []byte(
		"cell_id\tcomponent\timplementation\timplementation_version\tpostgresql_version\tscenario\n" +
			"wal-g-s3-pg18.3\tprovider\twal-g\t3.0.8\t18.3\twal-g-s3\n" +
			"cnpg-plugin-pg15.17\ttarget\tcnpg\t1.29.2\t15.17\tcnpg-plugin\n",
	)
	cells, err := ParseSupplementalMatrixDefinition(payload)
	if err != nil {
		t.Fatalf("ParseSupplementalMatrixDefinition() error = %v", err)
	}
	if len(cells) != 2 || cells[0].Scenario != SupplementalScenarioWALGS3 ||
		cells[1].Component != ComponentTarget {
		t.Fatalf("ParseSupplementalMatrixDefinition() = %#v", cells)
	}
	for name, invalid := range map[string]string{
		"header":    strings.Replace(string(payload), "cell_id", "id", 1),
		"duplicate": string(payload) + "wal-g-s3-pg18.3\tprovider\twal-g\t3.0.8\t18.3\twal-g-s3\n",
		"scenario":  strings.Replace(string(payload), "wal-g-s3\n", "unknown\n", 1),
		"component": strings.Replace(string(payload), "provider\twal-g", "target\twal-g", 1),
		"version":   strings.Replace(string(payload), "3.0.8", "3.0.8#bad", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseSupplementalMatrixDefinition([]byte(invalid)); err == nil {
				t.Fatalf("ParseSupplementalMatrixDefinition() accepted invalid %s payload", name)
			}
		})
	}
}

func TestIsSHA256ImageIdentity(t *testing.T) {
	digest := strings.Repeat("a", 64)
	for _, test := range []struct {
		name  string
		value string
		want  bool
	}{
		{name: "runtime digest", value: "sha256:" + digest, want: true},
		{name: "pullable identity", value: "registry.example/pg@sha256:" + digest, want: true},
		{name: "missing repository", value: "@sha256:" + digest, want: false},
		{name: "short digest", value: "sha256:abcd", want: false},
		{name: "tag", value: "registry.example/pg:15", want: false},
		{name: "trailing text", value: "registry.example/pg@sha256:" + digest + "-bad", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := isSHA256ImageIdentity(test.value); got != test.want {
				t.Fatalf("isSHA256ImageIdentity(%q) = %v, want %v", test.value, got, test.want)
			}
		})
	}
}

func TestCandidateRuntimeTagDigest(t *testing.T) {
	digest := strings.Repeat("a", 64)
	otherDigest := strings.Repeat("b", 64)
	for _, test := range []struct {
		name    string
		tags    []string
		want    string
		wantErr string
	}{
		{
			name: "digest tag",
			tags: []string{"pgdrill.local/cloudnative-pg:sha256-" + digest},
			want: digest,
		},
		{
			name: "versioned PostgreSQL tag",
			tags: []string{"pgdrill.local/postgresql:15.17-pgdrill-" + digest},
			want: digest,
		},
		{
			name:    "missing local tag",
			tags:    []string{"registry.example/postgresql:15"},
			wantErr: "no content-addressed",
		},
		{
			name: "conflicting local tags",
			tags: []string{
				"pgdrill.local/postgresql:sha256-" + digest,
				"pgdrill.local/postgresql:sha256-" + otherDigest,
			},
			wantErr: "conflicting",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := candidateRuntimeTagDigest(test.tags)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("candidateRuntimeTagDigest() error = %v", err)
				}
				return
			}
			if err != nil || got != test.want {
				t.Fatalf("candidateRuntimeTagDigest() = %q, %v, want %q", got, err, test.want)
			}
		})
	}
}

func TestLoadAndBuildSupplementalCampaign(t *testing.T) {
	root, definition := buildSupplementalTestCampaign(t)
	campaign, err := LoadSupplementalCampaign(root, definition)
	if err != nil {
		t.Fatalf("LoadSupplementalCampaign() error = %v", err)
	}
	if campaign.Commit != supplementalTestCommit || campaign.Version != supplementalTestVersion ||
		campaign.Platform != "linux/arm64" || len(campaign.Cells) != 2 {
		t.Fatalf("LoadSupplementalCampaign() = %#v", campaign)
	}

	repositoryRoot := filepath.Clean(filepath.Join("..", ".."))
	matrixPayload, err := os.ReadFile(filepath.Join(repositoryRoot, "compatibility", "matrix.yaml"))
	if err != nil {
		t.Fatalf("read compatibility matrix: %v", err)
	}
	matrix, err := Parse(matrixPayload)
	if err != nil {
		t.Fatalf("parse compatibility matrix: %v", err)
	}
	bundle, err := BuildSupplementalEvidenceBundle(
		campaign,
		matrix,
		"test-candidate",
		"",
		"https://github.com/r314tive/pgdrill/actions/runs/1",
		"candidate-evidence-1-1-linux-arm64",
	)
	if err != nil {
		t.Fatalf("BuildSupplementalEvidenceBundle() error = %v", err)
	}
	if len(bundle.Entries) != 3 || len(bundle.Files) < 20 {
		t.Fatalf("supplemental bundle entries = %d, files = %d", len(bundle.Entries), len(bundle.Files))
	}
	for _, name := range []string{
		"README.md",
		"SHA256SUMS",
		"wal-g-s3-pg18.3/object-storage.jsonl",
		"cnpg-plugin-pg15.17/recovery-manifest.yaml",
	} {
		if _, exists := bundle.Files[name]; !exists {
			t.Errorf("supplemental bundle lacks %s", name)
		}
	}

	standalone, err := MakeStandaloneCandidateEvidenceBundle(CandidateEvidenceIdentity{
		Commit:  supplementalTestCommit,
		Version: supplementalTestVersion,
	}, bundle)
	if err != nil {
		t.Fatalf("MakeStandaloneCandidateEvidenceBundle() error = %v", err)
	}
	output := filepath.Join(t.TempDir(), "candidate")
	if err := WriteNativeEvidenceBundle(output, standalone); err != nil {
		t.Fatalf("WriteNativeEvidenceBundle() error = %v", err)
	}
	standaloneMatrixPayload, err := os.ReadFile(filepath.Join(output, "matrix.yaml"))
	if err != nil {
		t.Fatalf("read standalone matrix: %v", err)
	}
	standaloneMatrix, err := Parse(standaloneMatrixPayload)
	if err != nil {
		t.Fatalf("parse standalone matrix: %v", err)
	}
	if err := standaloneMatrix.ValidateReferences(output); err != nil {
		t.Fatalf("validate standalone references: %v", err)
	}
}

func TestSupplementalCampaignRejectsTamperingAndUnsafePaths(t *testing.T) {
	t.Run("checksum", func(t *testing.T) {
		root, definition := buildSupplementalTestCampaign(t)
		runtimePath := supplementalTestRunPath(root, "wal-g-s3", "runtime.txt")
		if err := os.WriteFile(runtimePath, []byte("tampered\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadSupplementalCampaign(root, definition); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
			t.Fatalf("tampered campaign error = %v", err)
		}
	})

	t.Run("inner-checksum-rewrite", func(t *testing.T) {
		root, definition := buildSupplementalTestCampaign(t)
		runtimePath := supplementalTestRunPath(root, "wal-g-s3", "runtime.txt")
		replaceSupplementalTestFile(t, runtimePath, "storage_bucket=pgdrill-walg", "storage_bucket=other")
		writeSupplementalChecksums(t, filepath.Dir(runtimePath))
		if _, err := LoadSupplementalCampaign(root, definition); err == nil ||
			!strings.Contains(err.Error(), "campaign checksum mismatch") {
			t.Fatalf("rewritten inner manifest error = %v", err)
		}
	})

	t.Run("duplicate-runtime-key", func(t *testing.T) {
		root, definition := buildSupplementalTestCampaign(t)
		runtimePath := supplementalTestRunPath(root, "cnpg", "runtime.txt")
		payload, err := os.ReadFile(runtimePath)
		if err != nil {
			t.Fatal(err)
		}
		writeNativeTestFile(t, runtimePath, append(payload, []byte("cnpg_version=1.29.2\n")...))
		writeSupplementalChecksums(t, filepath.Dir(runtimePath))
		writeSupplementalChecksums(t, supplementalTestCampaignRoot(root))
		if _, err := LoadSupplementalCampaign(root, definition); err == nil || !strings.Contains(err.Error(), "duplicates key") {
			t.Fatalf("duplicate runtime key error = %v", err)
		}
	})

	t.Run("wal-g-storage-version", func(t *testing.T) {
		root, definition := buildSupplementalTestCampaign(t)
		runtimePath := supplementalTestRunPath(root, "wal-g-s3", "runtime.txt")
		replaceSupplementalTestFile(t, runtimePath, candidateWALGMinIOVersion, "RELEASE.2099-01-01T00-00-00Z")
		writeSupplementalChecksums(t, filepath.Dir(runtimePath))
		writeSupplementalChecksums(t, supplementalTestCampaignRoot(root))
		if _, err := LoadSupplementalCampaign(root, definition); err == nil || !strings.Contains(err.Error(), "minio_image_version") {
			t.Fatalf("wrong MinIO version error = %v", err)
		}
	})

	t.Run("cnpg-plugin-version", func(t *testing.T) {
		root, definition := buildSupplementalTestCampaign(t)
		runtimePath := supplementalTestRunPath(root, "cnpg", "runtime.txt")
		replaceSupplementalTestFile(t, runtimePath, candidateCNPGPluginVersion, "0.99.0")
		writeSupplementalChecksums(t, filepath.Dir(runtimePath))
		writeSupplementalChecksums(t, supplementalTestCampaignRoot(root))
		if _, err := LoadSupplementalCampaign(root, definition); err == nil || !strings.Contains(err.Error(), "barman_cloud_plugin_version") {
			t.Fatalf("wrong plugin version error = %v", err)
		}
	})

	t.Run("report-time-bound", func(t *testing.T) {
		root, definition := buildSupplementalTestCampaign(t)
		reportPath := supplementalTestRunPath(root, "wal-g-s3", "killed-report.json")
		result, err := report.ReadJSONFile(reportPath)
		if err != nil {
			t.Fatal(err)
		}
		shiftSupplementalReport(&result, -24*time.Hour)
		writeSupplementalReport(t, reportPath, result)
		writeSupplementalChecksums(t, filepath.Dir(reportPath))
		writeSupplementalChecksums(t, supplementalTestCampaignRoot(root))
		if _, err := LoadSupplementalCampaign(root, definition); err == nil || !strings.Contains(err.Error(), "outside campaign time bounds") {
			t.Fatalf("out-of-campaign report error = %v", err)
		}
	})

	t.Run("campaign-duration-bound", func(t *testing.T) {
		root, definition := buildSupplementalTestCampaign(t)
		metadataPath := filepath.Join(supplementalTestCampaignRoot(root), "metadata.txt")
		replaceSupplementalTestFile(t, metadataPath, "finished_at=2026-07-28T04:00:00Z", "finished_at=2026-07-28T04:00:01Z")
		writeSupplementalChecksums(t, supplementalTestCampaignRoot(root))
		if _, err := LoadSupplementalCampaign(root, definition); err == nil || !strings.Contains(err.Error(), "four-hour duration bound") {
			t.Fatalf("long campaign error = %v", err)
		}
	})

	t.Run("symlink", func(t *testing.T) {
		root, definition := buildSupplementalTestCampaign(t)
		campaignRoot := supplementalTestCampaignRoot(root)
		runPath := filepath.Join(campaignRoot, "components", "wal-g-s3", "runs", "run")
		moved := runPath + "-real"
		if err := os.Rename(runPath, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(moved, runPath); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadSupplementalCampaign(root, definition); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("symlink campaign error = %v", err)
		}
	})
}

func TestSupplementalCampaignValidatesCNPGRuntimeImageRelationships(t *testing.T) {
	digest := strings.Repeat("b", 64)
	otherDigest := strings.Repeat("c", 64)
	tests := []struct {
		name        string
		old         string
		replacement string
		wantError   string
	}{
		{
			name:        "source-without-digest",
			old:         fmt.Sprintf("image_02=tags=[] id=sha256:%s digests=[\"test@sha256:%s\"]", digest, digest),
			replacement: fmt.Sprintf("image_02=tags=[\"upstream:test\"] id=sha256:%s digests=[]", digest),
			wantError:   "source image has no pullable digest",
		},
		{
			name:        "runtime-without-identity",
			old:         fmt.Sprintf("image_15=tags=[\"pgdrill.local/test:sha256-%s\"] id=sha256:%s digests=[]", digest, digest),
			replacement: fmt.Sprintf("image_15=tags=[] id=sha256:%s digests=[]", digest),
			wantError:   "neither a tag nor a pullable digest",
		},
		{
			name:        "runtime-tag-not-bound-to-source",
			old:         "image_03=tags=[\"pgdrill.local/test:sha256-" + digest + "\"]",
			replacement: "image_03=tags=[\"pgdrill.local/test:sha256-" + otherDigest + "\"]",
			wantError:   "local tag is not bound",
		},
		{
			name:        "direct-runtime-id-drift",
			old:         fmt.Sprintf("image_03=tags=[\"pgdrill.local/test:sha256-%s\"] id=sha256:%s", digest, digest),
			replacement: fmt.Sprintf("image_03=tags=[\"pgdrill.local/test:sha256-%s\"] id=sha256:%s", digest, otherDigest),
			wantError:   "does not resolve to image_02 source image ID",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root, definition := buildSupplementalTestCampaign(t)
			runtimePath := supplementalTestRunPath(root, "cnpg", "runtime.txt")
			replaceSupplementalTestFile(t, runtimePath, test.old, test.replacement)
			writeSupplementalChecksums(t, filepath.Dir(runtimePath))
			writeSupplementalChecksums(t, supplementalTestCampaignRoot(root))
			if _, err := LoadSupplementalCampaign(root, definition); err == nil ||
				!strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("runtime image relationship error = %v", err)
			}
		})
	}
}

func TestSupplementalCampaignRejectsDirtyArtifactVerification(t *testing.T) {
	root, definition := buildSupplementalTestCampaign(t)
	verifyPath := supplementalTestRunPath(root, "cnpg", "artifact-verify.json")
	payload, err := os.ReadFile(verifyPath)
	if err != nil {
		t.Fatal(err)
	}
	var verification artifact.VerificationResult
	if err := json.Unmarshal(payload, &verification); err != nil {
		t.Fatal(err)
	}
	verification.TemporaryFiles = 1
	verification.MaintenanceRequired = true
	payload, err = json.MarshalIndent(verification, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeNativeTestFile(t, verifyPath, append(payload, '\n'))
	writeSupplementalChecksums(t, filepath.Dir(verifyPath))
	writeSupplementalChecksums(t, supplementalTestCampaignRoot(root))
	campaign, err := LoadSupplementalCampaign(root, definition)
	if err != nil {
		t.Fatalf("LoadSupplementalCampaign() error = %v", err)
	}
	matrixPayload, err := os.ReadFile(filepath.Join("..", "..", "compatibility", "matrix.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	matrix, err := Parse(matrixPayload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := BuildSupplementalEvidenceBundle(
		campaign,
		matrix,
		"dirty-artifact",
		"",
		"https://github.com/r314tive/pgdrill/actions/runs/1",
		"candidate-evidence-1-1-linux-arm64",
	); err == nil || !strings.Contains(err.Error(), "not clean and fully referenced") {
		t.Fatalf("dirty artifact verification error = %v", err)
	}
}

func TestValidateSupplementalCNPGManifestRejectsIdentityDrift(t *testing.T) {
	root, _ := buildSupplementalTestCampaign(t)
	run := supplementalTestRunPath(root, "cnpg", "report.json")
	result, err := report.ReadJSONFile(run)
	if err != nil {
		t.Fatal(err)
	}
	manifestPath, err := safeSupplementalFile(filepath.Dir(run), result.Artifacts[0].URI)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateSupplementalCNPGManifest(manifest, result, "15.17"); err != nil {
		t.Fatalf("valid recovery manifest rejected: %v", err)
	}
	tampered := bytes.Replace(manifest, []byte(result.Backup.Metadata["cnpg_backup_id"]), []byte("20990101T000000"), 1)
	if err := validateSupplementalCNPGManifest(tampered, result, "15.17"); err == nil || !strings.Contains(err.Error(), "drill identity") {
		t.Fatalf("tampered recovery manifest error = %v", err)
	}
}

func TestEvidenceBundlePrefixAndMerge(t *testing.T) {
	entry := Entry{ID: "entry.one"}
	left, err := PrefixEvidenceBundleFiles("native", NativeEvidenceBundle{
		Files:   map[string][]byte{"README.md": []byte("native")},
		Entries: []Entry{entry},
	})
	if err != nil {
		t.Fatalf("PrefixEvidenceBundleFiles() error = %v", err)
	}
	right, err := PrefixEvidenceBundleFiles("supplemental", NativeEvidenceBundle{
		Files: map[string][]byte{"README.md": []byte("supplemental")},
	})
	if err != nil {
		t.Fatalf("PrefixEvidenceBundleFiles() error = %v", err)
	}
	merged, err := MergeEvidenceBundles(left, right)
	if err != nil || len(merged.Files) != 2 || len(merged.Entries) != 1 {
		t.Fatalf("MergeEvidenceBundles() = %#v, %v", merged, err)
	}
	if _, err := MergeEvidenceBundles(left, left); err == nil {
		t.Fatal("MergeEvidenceBundles() accepted duplicate files and entries")
	}
	if _, err := PrefixEvidenceBundleFiles("../escape", left); err == nil {
		t.Fatal("PrefixEvidenceBundleFiles() accepted an unsafe prefix")
	}
}

func buildSupplementalTestCampaign(t *testing.T) (string, []SupplementalMatrixCell) {
	t.Helper()
	repositoryRoot := filepath.Clean(filepath.Join("..", ".."))
	root := t.TempDir()
	campaignRoot := supplementalTestCampaignRoot(root)
	walgRun := filepath.Join(campaignRoot, "components", "wal-g-s3", "runs", "run")
	cnpgRun := filepath.Join(campaignRoot, "components", "cnpg", "plugin", "runs", "run")
	for _, directory := range []string{walgRun, cnpgRun} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	s3Source := filepath.Join(
		repositoryRoot,
		"compatibility", "evidence",
		"wal-g-v3.0.8-postgresql-18.3-s3-minio-linux-arm64-pgdrill-v0.3.0-alpha.12",
	)
	for _, name := range []string{
		"report.json", "pitr-report.json", "object-storage-summary.json", "object-storage.jsonl",
	} {
		copySupplementalTestFile(t, filepath.Join(s3Source, name), filepath.Join(walgRun, name), nil)
	}
	sourceState, err := os.ReadFile(filepath.Join(s3Source, "source-state.txt"))
	if err != nil {
		t.Fatal(err)
	}
	sourceState = []byte(strings.Replace(string(sourceState), "\n[{", "\nbackup_catalog=[{", 1))
	writeNativeTestFile(t, filepath.Join(walgRun, "source-state.txt"), sourceState)
	writeNativeTestFile(t, filepath.Join(walgRun, "runtime.txt"), []byte(supplementalWALGRuntime()))

	nativeSource := filepath.Join(
		repositoryRoot,
		"compatibility", "evidence",
		"provider-compatibility-matrix-v0.3.0-alpha.15-linux-arm64", "current-walg-pg18.4",
	)
	for _, name := range []string{"recovery-plan.json", "recovery-result.json"} {
		copySupplementalTestFile(t, filepath.Join(nativeSource, name), filepath.Join(walgRun, name), nil)
	}
	killed, err := report.ReadJSONFile(filepath.Join(nativeSource, "killed-report.json"))
	if err != nil {
		t.Fatal(err)
	}
	latest, err := report.ReadJSONFile(filepath.Join(walgRun, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	shiftSupplementalReport(&killed, latest.StartedAt.Sub(killed.StartedAt))
	killed.PGDrillVersion = "pgdrill " + supplementalTestVersion + " (" + supplementalTestCommit + ", 2026-07-28T03:10:25Z)"
	writeSupplementalReport(t, filepath.Join(walgRun, "killed-report.json"), killed)

	cnpgSource := filepath.Join(
		repositoryRoot,
		"compatibility", "evidence",
		"cnpg-v1.29.2-barman-plugin-v0.13.0-postgresql-15.17-kind-arm64-pgdrill-v0.3.0-alpha.6",
	)
	cnpgReport, err := report.ReadJSONFile(filepath.Join(cnpgSource, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	cnpgReport.PGDrillVersion = "pgdrill " + supplementalTestVersion + " (" + supplementalTestCommit + ", 2026-07-28T03:10:25Z)"
	copySupplementalTestFile(t, filepath.Join(cnpgSource, "source-state.txt"), filepath.Join(cnpgRun, "source-state.txt"), nil)
	writeNativeTestFile(t, filepath.Join(cnpgRun, "runtime.txt"), []byte(supplementalCNPGRuntime()))
	artifactRef := cnpgReport.Artifacts[0]
	oldArtifactID := artifactRef.ID
	manifest, err := os.ReadFile(filepath.Join(cnpgSource, filepath.FromSlash(artifactRef.URI)))
	if err != nil {
		t.Fatal(err)
	}
	manifest = bytes.Replace(
		manifest,
		[]byte("    namespace: pgdrill-cnpg\n"),
		[]byte("    namespace: pgdrill-cnpg\n    annotations:\n        pgdrill.io/recovery-contract-sha256: sha256:"+strings.Repeat("d", 64)+"\n"),
		1,
	)
	manifestDigest := sha256.Sum256(manifest)
	manifestDigestHex := hex.EncodeToString(manifestDigest[:])
	artifactRef.ID = "sha256:" + manifestDigestHex
	artifactRef.SizeBytes = int64(len(manifest))
	artifactRef.URI = "report.json.artifacts/sha256/" + manifestDigestHex[:2] + "/" + manifestDigestHex
	cnpgReport.Artifacts[0] = artifactRef
	for evidenceIndex := range cnpgReport.Evidence {
		evidence := &cnpgReport.Evidence[evidenceIndex]
		for artifactIndex := range evidence.ArtifactIDs {
			if evidence.ArtifactIDs[artifactIndex] == oldArtifactID {
				evidence.ArtifactIDs[artifactIndex] = artifactRef.ID
			}
		}
		if evidence.Attributes["bytes"] != "" {
			evidence.Attributes["bytes"] = strconv.FormatInt(artifactRef.SizeBytes, 10)
		}
	}
	writeSupplementalReport(t, filepath.Join(cnpgRun, "report.json"), cnpgReport)
	writeNativeTestFile(t, filepath.Join(cnpgRun, filepath.FromSlash(artifactRef.URI)), manifest)
	writeSupplementalVerificationFiles(t, cnpgRun, artifactRef)

	writeSupplementalChecksums(t, walgRun)
	writeSupplementalChecksums(t, cnpgRun)
	metadata := strings.Join([]string{
		"scope=supplemental",
		"started_at=2026-07-28T00:00:00Z",
		"commit=" + supplementalTestCommit,
		"version=" + supplementalTestVersion,
		"dirty_tree=false",
		"require_clean=true",
		"target_os=linux",
		"target_arch=arm64",
		"go_version=go1.26.0",
		"finished_at=2026-07-28T04:00:00Z",
		"cell_count=2",
		"failure_count=0",
	}, "\n") + "\n"
	summary := "cell_id\tcomponent\timplementation\timplementation_version\tpostgresql_version\tscenario\tstatus\texit_code\tduration_seconds\trun_dir\tlog\n" +
		"wal-g-s3-pg18.3\tprovider\twal-g\t3.0.8\t18.3\twal-g-s3\tpass\t0\t60\tcomponents/wal-g-s3/runs/run\tlogs/wal-g-s3-pg18.3.log\n" +
		"cnpg-plugin-pg15.17\ttarget\tcnpg\t1.29.2\t15.17\tcnpg-plugin\tpass\t0\t120\tcomponents/cnpg/plugin/runs/run\tlogs/cnpg-plugin-pg15.17.log\n"
	writeNativeTestFile(t, filepath.Join(campaignRoot, "metadata.txt"), []byte(metadata))
	writeNativeTestFile(t, filepath.Join(campaignRoot, "summary.tsv"), []byte(summary))
	writeNativeTestFile(t, filepath.Join(campaignRoot, "logs", "wal-g-s3-pg18.3.log"), []byte("PASS\n"))
	writeNativeTestFile(t, filepath.Join(campaignRoot, "logs", "cnpg-plugin-pg15.17.log"), []byte("PASS\n"))
	writeSupplementalChecksums(t, campaignRoot)

	return root, []SupplementalMatrixCell{
		{
			ID: "wal-g-s3-pg18.3", Component: ComponentProvider, Implementation: "wal-g",
			ImplementationVersion: "3.0.8", PostgreSQLVersion: "18.3", Scenario: SupplementalScenarioWALGS3,
		},
		{
			ID: "cnpg-plugin-pg15.17", Component: ComponentTarget, Implementation: "cnpg",
			ImplementationVersion: "1.29.2", PostgreSQLVersion: "15.17", Scenario: SupplementalScenarioCNPGPlugin,
		},
	}
}

func supplementalTestCampaignRoot(root string) string {
	return filepath.Join(root, "supplemental", "campaign")
}

func supplementalTestRunPath(root, component, name string) string {
	if component == "cnpg" {
		return filepath.Join(supplementalTestCampaignRoot(root), "components", "cnpg", "plugin", "runs", "run", name)
	}
	return filepath.Join(supplementalTestCampaignRoot(root), "components", "wal-g-s3", "runs", "run", name)
}

func supplementalWALGRuntime() string {
	digest := strings.Repeat("a", 64)
	return strings.Join([]string{
		"container_image=postgres@test",
		"container_image_id=sha256:" + digest,
		"container_image_architecture=arm64",
		"postgresql_version=18.3",
		"wal_g_version=3.0.8",
		"wal_g_sha256=" + digest,
		"docker_arch=arm64",
		"build_target=linux/arm64",
		"go=go version go1.26.0 linux/arm64",
		"build_source=release_archive",
		"version=" + supplementalTestVersion,
		"commit=" + supplementalTestCommit,
		"build_date=2026-07-28T03:10:25Z",
		"pgdrill_sha256=" + digest,
		"release_archive=pgdrill_0.3.0-alpha.12_linux_arm64.tar.gz",
		"release_archive_sha256=" + digest,
		"storage_backend=s3-compatible",
		"storage_network=internal",
		"storage_endpoint=http://minio:9000",
		"storage_bucket=pgdrill-walg",
		"minio_image=minio@test",
		"minio_image_id=sha256:" + digest,
		"minio_image_architecture=arm64",
		"minio_image_version=" + candidateWALGMinIOVersion,
		"minio_client_image=minio-client@test",
		"minio_client_image_id=sha256:" + digest,
		"minio_client_image_architecture=arm64",
		"minio_client_image_version=" + candidateWALGMinIOClientVersion,
	}, "\n") + "\n"
}

func supplementalCNPGRuntime() string {
	digest := strings.Repeat("b", 64)
	lines := []string{
		"recovery_mode=plugin",
		"kind=kind v0.31.0 go1.25.5 linux/arm64",
		"kubectl=v1.35.0",
		"cnpg_version=1.29.2",
		"kubernetes_version=" + candidateCNPGKubernetesVersion,
		"postgresql_version=15.17",
		"barman_cloud_plugin_version=" + candidateCNPGPluginVersion,
		"cert_manager=" + candidateCNPGCertManagerVersion,
		"pgdrill=pgdrill " + supplementalTestVersion + " (" + supplementalTestCommit + ", 2026-07-28T03:10:25Z)",
		"kind_binary_sha256=" + digest,
		"kubectl_binary_sha256=" + digest,
		"cnpg_upstream_manifest_sha256=" + digest,
		"cnpg_pinned_manifest_sha256=" + digest,
		"plugin_upstream_manifest_sha256=" + digest,
		"plugin_pinned_manifest_sha256=" + digest,
		"cert_manager_upstream_manifest_sha256=" + digest,
		"cert_manager_pinned_manifest_sha256=" + digest,
		"docker_arch=arm64",
		"build_target=linux/arm64",
		"go=go version go1.26.0 linux/arm64",
		"build_source=release_archive",
		"version=" + supplementalTestVersion,
		"commit=" + supplementalTestCommit,
		"build_date=2026-07-28T03:10:25Z",
		"pgdrill_sha256=" + digest,
		"release_archive=pgdrill_0.3.0-alpha.12_linux_arm64.tar.gz",
		"release_archive_sha256=" + digest,
	}
	for index := 1; index <= candidateCNPGRuntimeImageCount; index++ {
		if index == 1 || index%2 == 0 {
			lines = append(lines, fmt.Sprintf(
				"image_%02d=tags=[] id=sha256:%s digests=[\"test@sha256:%s\"] architecture=arm64",
				index,
				digest,
				digest,
			))
			continue
		}
		lines = append(lines, fmt.Sprintf(
			"image_%02d=tags=[\"pgdrill.local/test:sha256-%s\"] id=sha256:%s digests=[] architecture=arm64",
			index,
			digest,
			digest,
		))
	}
	return strings.Join(lines, "\n") + "\n"
}

func writeSupplementalVerificationFiles(t *testing.T, root string, ref model.ArtifactRef) {
	t.Helper()
	payload, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(ref.URI)))
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := model.NewArtifactMetadata(ref.MediaType, ref.RetentionClass, ref.RedactionState)
	if err != nil {
		t.Fatal(err)
	}
	store := artifact.DirectoryStore{
		Path:    filepath.Join(t.TempDir(), "report.json.artifacts"),
		URIBase: "report.json.artifacts",
	}
	stored, err := store.Put(context.Background(), metadata, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if stored != ref {
		t.Fatalf("stored artifact reference = %#v, want %#v", stored, ref)
	}
	artifactVerification, err := store.Verify(context.Background(), []model.ArtifactRef{ref})
	if err != nil {
		t.Fatal(err)
	}
	historyVerification := history.VerificationResult{
		SchemaVersion: history.CurrentVerificationSchema, CompatibilityFloor: history.PreGACompatibilityFloor,
		StoreSchemaVersion: history.CurrentStoreSchemaVersion, LayoutVersion: history.CurrentLayoutVersion,
		Runs: 1, Attempts: 1, TerminalReports: 1, Events: 16, ArtifactReferences: 1,
		PendingRetentionOperations: []string{}, PendingRetentionCleanup: []string{},
	}
	for name, value := range map[string]any{
		"artifact-verify.json": artifactVerification,
		"history-verify.json":  historyVerification,
	} {
		payload, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		writeNativeTestFile(t, filepath.Join(root, name), append(payload, '\n'))
	}
}

func writeSupplementalReport(t *testing.T, path string, result model.DrillResult) {
	t.Helper()
	payload, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeNativeTestFile(t, path, append(payload, '\n'))
}

func shiftSupplementalReport(result *model.DrillResult, delta time.Duration) {
	result.StartedAt = result.StartedAt.Add(delta)
	result.FinishedAt = result.FinishedAt.Add(delta)
	for _, timestamp := range []*time.Time{
		result.Backup.StartedAt,
		result.Backup.FinishedAt,
		result.Backup.LastModifiedAt,
	} {
		if timestamp != nil {
			*timestamp = timestamp.Add(delta)
		}
	}
	for index := range result.Operations {
		result.Operations[index].StartedAt = result.Operations[index].StartedAt.Add(delta)
		result.Operations[index].UpdatedAt = result.Operations[index].UpdatedAt.Add(delta)
	}
	for index := range result.Evidence {
		evidence := &result.Evidence[index]
		evidence.CollectedAt = evidence.CollectedAt.Add(delta)
		if evidence.Command != nil {
			evidence.Command.StartedAt = evidence.Command.StartedAt.Add(delta)
			evidence.Command.FinishedAt = evidence.Command.FinishedAt.Add(delta)
		}
	}
	if result.PolicyEvaluation != nil {
		result.PolicyEvaluation.EvaluatedAt = result.PolicyEvaluation.EvaluatedAt.Add(delta)
		if result.PolicyEvaluation.RecoveryProvenAt != nil {
			shifted := result.PolicyEvaluation.RecoveryProvenAt.Add(delta)
			result.PolicyEvaluation.RecoveryProvenAt = &shifted
		}
	}
}

func copySupplementalTestFile(t *testing.T, source, target string, transform func([]byte) []byte) {
	t.Helper()
	payload, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("read %s: %v", source, err)
	}
	if transform != nil {
		payload = transform(payload)
	}
	writeNativeTestFile(t, target, payload)
}

func replaceSupplementalTestFile(t *testing.T, path, old, replacement string) {
	t.Helper()
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	updated := bytes.Replace(payload, []byte(old), []byte(replacement), 1)
	if bytes.Equal(updated, payload) {
		t.Fatalf("%q does not contain %q", path, old)
	}
	writeNativeTestFile(t, path, updated)
}

func writeSupplementalChecksums(t *testing.T, root string) {
	t.Helper()
	paths := make([]string, 0)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("test fixture contains symlink %s", path)
		}
		if !entry.IsDir() && entry.Name() != "checksums.txt" {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(paths)
	var output strings.Builder
	for _, path := range paths {
		payload, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(payload)
		relative, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&output, "%s  ./%s\n", hex.EncodeToString(digest[:]), filepath.ToSlash(relative))
	}
	writeNativeTestFile(t, filepath.Join(root, "checksums.txt"), []byte(output.String()))
}

func TestSourceEditionRejectsOtherPublishers(t *testing.T) {
	for _, repository := range []string{"r314tive/pgdrill-public", "r314tive/pgdrill-private", "someone/pgdrill"} {
		run := "https://github.com/" + repository + "/actions/runs/1"
		if validateNativeSourceIdentity(run, "compatibility-1-1-full-amd64", "linux/amd64") == nil {
			t.Errorf("accepted native evidence from %s", repository)
		}
		if validateCandidateEvidenceSourceIdentity(run, "candidate-evidence-1-1-linux-amd64", "linux/amd64") == nil {
			t.Errorf("accepted supplemental evidence from %s", repository)
		}
	}
}
