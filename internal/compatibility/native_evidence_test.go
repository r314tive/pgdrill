package compatibility

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseNativeMatrixDefinition(t *testing.T) {
	payload := []byte("cell_id\tprovider\tprovider_version\tpostgresql_version\tscopes\n" +
		"current-walg-pg18.4\twalg\t3.0.8\t18.4\tcurrent,postgresql\n" +
		"provider-barman-3.13.3-pg17.10\tbarman\t3.13.3\t17.10\tproviders\n")
	cells, err := ParseNativeMatrixDefinition(payload)
	if err != nil {
		t.Fatalf("ParseNativeMatrixDefinition() error = %v", err)
	}
	if len(cells) != 2 || cells[0].ID != "current-walg-pg18.4" || len(cells[0].Scopes) != 2 {
		t.Fatalf("ParseNativeMatrixDefinition() = %#v", cells)
	}

	for name, invalid := range map[string]string{
		"header":    strings.Replace(string(payload), "cell_id", "id", 1),
		"duplicate": string(payload) + "current-walg-pg18.4\twalg\t3.0.8\t18.4\tcurrent\n",
		"provider":  strings.Replace(string(payload), "\twalg\t", "\tunknown\t", 1),
		"scope":     strings.Replace(string(payload), "current,postgresql", "current,unknown", 1),
		"version":   strings.Replace(string(payload), "\t3.0.8\t", "\t3.0.8#forged\t", 1),
		"whitespace": strings.Replace(
			string(payload),
			"\t3.0.8\t",
			"\t 3.0.8\t",
			1,
		),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseNativeMatrixDefinition([]byte(invalid)); err == nil {
				t.Fatalf("ParseNativeMatrixDefinition() accepted invalid %s payload", name)
			}
		})
	}
}

func TestRenderStandaloneCandidateEvidenceREADME(t *testing.T) {
	readme := renderStandaloneCandidateEvidenceREADME(
		CandidateEvidenceIdentity{
			Commit:  strings.Repeat("a", 40),
			Version: "v0.3.0-alpha.26",
		},
		map[string][]byte{
			"native/README.md":       []byte("native"),
			"supplemental/README.md": []byte("supplemental"),
		},
		CandidateAudit{AutomatedGaps: []CandidateAuditGap{{Code: "provider.missing"}}},
	)
	for _, want := range []string{
		"Exact candidate: `v0.3.0-alpha.26`",
		strings.Repeat("a", 40),
		"[`native`](native/README.md)",
		"[`supplemental`](supplemental/README.md)",
		"Automated compatibility gaps at packaging time: **1**.",
	} {
		if !strings.Contains(readme, want) {
			t.Fatalf("standalone README lacks %q:\n%s", want, readme)
		}
	}
}

func TestLoadAndBuildNativeCampaignFromRetainedReport(t *testing.T) {
	repositoryRoot := filepath.Clean(filepath.Join("..", ".."))
	sourceRoot := filepath.Join(
		repositoryRoot,
		"compatibility",
		"evidence",
		"provider-compatibility-matrix-v0.3.0-alpha.15-linux-arm64",
	)
	artifactRoot := t.TempDir()
	matrixRun := filepath.Join(artifactRoot, "matrix", "campaign")
	runDirectory := filepath.Join(artifactRoot, "walg", "runs", "run")
	for _, directory := range []string{matrixRun, runDirectory} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatalf("create fixture directory: %v", err)
		}
	}

	metadata := strings.Join([]string{
		"scope=full",
		"started_at=2026-08-12T02:54:44Z",
		"commit=86edac84934de470e71234dde2390359099c82cf",
		"dirty_tree=false",
		"require_clean=true",
		"target_arch=arm64",
		"go_version=go1.26.5",
		"finished_at=2026-08-12T02:55:44Z",
		"cell_count=1",
		"failure_count=0",
	}, "\n") + "\n"
	summary := "cell_id\tprovider\tprovider_version\tpostgresql_version\tstatus\texit_code\tduration_seconds\tlog\n" +
		"current-walg-pg18.4\twalg\t3.0.8\t18.4\tpass\t0\t60\tlogs/current-walg-pg18.4.log\n"
	writeNativeTestFile(t, filepath.Join(matrixRun, "metadata.txt"), []byte(metadata))
	writeNativeTestFile(t, filepath.Join(matrixRun, "summary.tsv"), []byte(summary))
	for _, name := range []string{
		"report.json",
		"pitr-report.json",
		"runtime.txt",
		"source-state.txt",
		"killed-report.json",
		"recovery-plan.json",
		"recovery-result.json",
	} {
		payload, err := os.ReadFile(filepath.Join(sourceRoot, "current-walg-pg18.4", name))
		if err != nil {
			t.Fatalf("read retained fixture %s: %v", name, err)
		}
		writeNativeTestFile(t, filepath.Join(runDirectory, name), payload)
	}
	writeSupplementalChecksums(t, runDirectory)

	definition := []NativeMatrixCell{{
		ID:                "current-walg-pg18.4",
		Provider:          "walg",
		ProviderVersion:   "3.0.8",
		PostgreSQLVersion: "18.4",
		Scopes:            []string{"current", "postgresql"},
	}}
	campaign, err := LoadNativeCampaign(artifactRoot, definition)
	if err != nil {
		t.Fatalf("LoadNativeCampaign() error = %v", err)
	}
	if campaign.Version != "v0.3.0-alpha.15" || campaign.Platform != "linux/arm64" || len(campaign.Cells) != 1 {
		t.Fatalf("LoadNativeCampaign() = %#v", campaign)
	}
	runtimePath := filepath.Join(runDirectory, "runtime.txt")
	runtimePayload, err := os.ReadFile(runtimePath)
	if err != nil {
		t.Fatalf("read runtime fixture: %v", err)
	}
	writeNativeTestFile(t, runtimePath, append(append([]byte(nil), runtimePayload...), '\n'))
	if _, err := LoadNativeCampaign(artifactRoot, definition); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("tampered native campaign error = %v", err)
	}
	writeNativeTestFile(t, runtimePath, runtimePayload)

	matrixPayload, err := os.ReadFile(filepath.Join(repositoryRoot, "compatibility", "matrix.yaml"))
	if err != nil {
		t.Fatalf("read compatibility matrix: %v", err)
	}
	matrix, err := Parse(matrixPayload)
	if err != nil {
		t.Fatalf("parse compatibility matrix: %v", err)
	}
	bundle, err := BuildNativeEvidenceBundle(
		campaign,
		matrix,
		"test-native",
		"compatibility/evidence/test-native",
		"https://github.com/r314tive/pgdrill-public/actions/runs/1",
		"compatibility-1-1-full-arm64",
	)
	if err != nil {
		t.Fatalf("BuildNativeEvidenceBundle() error = %v", err)
	}
	if len(bundle.Entries) != 2 || len(bundle.Files) != 11 {
		t.Fatalf("BuildNativeEvidenceBundle() entries = %d, files = %d", len(bundle.Entries), len(bundle.Files))
	}
	if !strings.Contains(string(bundle.Files["README.md"]), "## Validated Scope") || len(bundle.Files["SHA256SUMS"]) == 0 {
		t.Fatal("native evidence bundle lacks field note or checksums")
	}
	merged, err := MergeNativeFieldEntries(matrix, bundle.Entries, campaign.ObservedAt)
	if err != nil {
		t.Fatalf("MergeNativeFieldEntries() error = %v", err)
	}
	if len(merged.Entries) != len(matrix.Entries)+2 || merged.UpdatedAt < campaign.ObservedAt {
		t.Fatalf("MergeNativeFieldEntries() = %d entries, updated_at %s", len(merged.Entries), merged.UpdatedAt)
	}
	for index := 1; index < len(merged.Entries); index++ {
		if merged.Entries[index-1].ID >= merged.Entries[index].ID {
			t.Fatalf("merged entries are not strictly sorted at %q", merged.Entries[index].ID)
		}
	}
	if _, err := MergeNativeFieldEntries(merged, bundle.Entries, campaign.ObservedAt); err == nil || !strings.Contains(err.Error(), "duplicate id") {
		t.Fatalf("duplicate MergeNativeFieldEntries() error = %v", err)
	}

	output := filepath.Join(t.TempDir(), "bundle")
	if err := WriteNativeEvidenceBundle(output, bundle); err != nil {
		t.Fatalf("WriteNativeEvidenceBundle() error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(output, "current-walg-pg18.4", "pitr-report.json")); err != nil {
		t.Fatalf("retained PITR report: %v", err)
	}
	if err := WriteNativeEvidenceBundle(output, bundle); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("duplicate WriteNativeEvidenceBundle() error = %v", err)
	}

	standaloneBundle, err := BuildNativeEvidenceBundle(
		campaign,
		matrix,
		"test-native-overlay",
		"",
		"https://github.com/r314tive/pgdrill-public/actions/runs/1",
		"compatibility-1-1-full-arm64",
	)
	if err != nil {
		t.Fatalf("BuildNativeEvidenceBundle(standalone) error = %v", err)
	}
	standaloneBundle, err = MakeStandaloneNativeEvidenceBundle(campaign, standaloneBundle)
	if err != nil {
		t.Fatalf("MakeStandaloneNativeEvidenceBundle() error = %v", err)
	}
	standaloneOutput := filepath.Join(t.TempDir(), "standalone")
	if err := WriteNativeEvidenceBundle(standaloneOutput, standaloneBundle); err != nil {
		t.Fatalf("WriteNativeEvidenceBundle(standalone) error = %v", err)
	}
	standaloneMatrixPayload, err := os.ReadFile(filepath.Join(standaloneOutput, "matrix.yaml"))
	if err != nil {
		t.Fatalf("read standalone matrix: %v", err)
	}
	standaloneMatrix, err := Parse(standaloneMatrixPayload)
	if err != nil {
		t.Fatalf("parse standalone matrix: %v", err)
	}
	if err := standaloneMatrix.ValidateReferences(standaloneOutput); err != nil {
		t.Fatalf("validate standalone matrix references: %v", err)
	}
	for _, name := range []string{"candidate-audit.json", "candidate-audit.txt", "matrix.yaml", "SHA256SUMS"} {
		if _, err := os.Stat(filepath.Join(standaloneOutput, name)); err != nil {
			t.Fatalf("standalone output %s: %v", name, err)
		}
	}

	recoveryResultPath := filepath.Join(runDirectory, "recovery-result.json")
	recoveryResult, err := os.ReadFile(recoveryResultPath)
	if err != nil {
		t.Fatalf("read recovery result for corruption test: %v", err)
	}
	recoveryResult = []byte(strings.Replace(string(recoveryResult), `"target_ready_for_retry": true`, `"target_ready_for_retry": false`, 1))
	writeNativeTestFile(t, recoveryResultPath, recoveryResult)
	if _, err := BuildNativeEvidenceBundle(
		campaign,
		matrix,
		"test-native-corrupt",
		"compatibility/evidence/test-native-corrupt",
		"https://github.com/r314tive/pgdrill-public/actions/runs/1",
		"compatibility-1-1-full-arm64",
	); err == nil || !strings.Contains(err.Error(), "retry readiness") {
		t.Fatalf("corrupt recovery result error = %v", err)
	}
}

func TestLoadNativeCampaignRejectsFailedOrAmbiguousInput(t *testing.T) {
	definition := []NativeMatrixCell{{
		ID:                "current-walg-pg18.4",
		Provider:          "walg",
		ProviderVersion:   "3.0.8",
		PostgreSQLVersion: "18.4",
	}}
	root := t.TempDir()
	matrixRun := filepath.Join(root, "matrix", "campaign")
	if err := os.MkdirAll(matrixRun, 0o700); err != nil {
		t.Fatalf("create matrix fixture: %v", err)
	}
	metadata := "scope=full\nstarted_at=2026-08-12T00:00:00Z\ncommit=" + strings.Repeat("a", 40) +
		"\ndirty_tree=false\nrequire_clean=true\ntarget_arch=amd64\ngo_version=go1.26.5\n" +
		"finished_at=2026-08-12T00:01:00Z\ncell_count=1\nfailure_count=0\n"
	writeNativeTestFile(t, filepath.Join(matrixRun, "metadata.txt"), []byte(metadata))
	failedSummary := "cell_id\tprovider\tprovider_version\tpostgresql_version\tstatus\texit_code\tduration_seconds\tlog\n" +
		"current-walg-pg18.4\twalg\t3.0.8\t18.4\tfail\t1\t1\tlogs/current-walg-pg18.4.log\n"
	writeNativeTestFile(t, filepath.Join(matrixRun, "summary.tsv"), []byte(failedSummary))
	if _, err := LoadNativeCampaign(root, definition); err == nil || !strings.Contains(err.Error(), "did not pass") {
		t.Fatalf("failed campaign error = %v", err)
	}

	passedSummary := strings.Replace(failedSummary, "\tfail\t1\t", "\tpass\t0\t", 1)
	writeNativeTestFile(t, filepath.Join(matrixRun, "summary.tsv"), []byte(passedSummary))
	if _, err := LoadNativeCampaign(root, definition); err == nil || !strings.Contains(err.Error(), "no runtime inventories") {
		t.Fatalf("missing runtime error = %v", err)
	}
}

func TestLoadNativeCampaignRejectsInvalidTimeRangeAndExtraRuntime(t *testing.T) {
	definition := []NativeMatrixCell{{
		ID:                "current-walg-pg18.4",
		Provider:          "walg",
		ProviderVersion:   "3.0.8",
		PostgreSQLVersion: "18.4",
	}}
	root := t.TempDir()
	matrixRun := filepath.Join(root, "matrix", "campaign")
	summary := "cell_id\tprovider\tprovider_version\tpostgresql_version\tstatus\texit_code\tduration_seconds\tlog\n" +
		"current-walg-pg18.4\twalg\t3.0.8\t18.4\tpass\t0\t1\tlogs/current-walg-pg18.4.log\n"
	writeNativeTestFile(t, filepath.Join(matrixRun, "summary.tsv"), []byte(summary))

	metadata := "scope=full\nstarted_at=2026-08-12T00:01:00Z\ncommit=" + strings.Repeat("a", 40) +
		"\ndirty_tree=false\nrequire_clean=true\ntarget_arch=amd64\ngo_version=go1.26.5\n" +
		"finished_at=2026-08-12T00:00:00Z\ncell_count=1\nfailure_count=0\n"
	writeNativeTestFile(t, filepath.Join(matrixRun, "metadata.txt"), []byte(metadata))
	if _, err := LoadNativeCampaign(root, definition); err == nil || !strings.Contains(err.Error(), "precedes started_at") {
		t.Fatalf("invalid time range error = %v", err)
	}

	metadata = strings.Replace(metadata, "finished_at=2026-08-12T00:00:00Z", "finished_at=2026-08-12T00:02:00Z", 1)
	writeNativeTestFile(t, filepath.Join(matrixRun, "metadata.txt"), []byte(metadata))
	for _, run := range []string{"one", "two"} {
		writeNativeTestFile(t, filepath.Join(root, run, "runtime.txt"), []byte("version=v0.3.0-alpha.18\n"))
	}
	if _, err := LoadNativeCampaign(root, definition); err == nil || !strings.Contains(err.Error(), "want exactly 1") {
		t.Fatalf("extra runtime error = %v", err)
	}
}

func TestWriteNativeEvidenceBundleRejectsUnsafeOrOversizedFiles(t *testing.T) {
	chunk := make([]byte, maxNativeEvidenceFileBytes)
	for name, files := range map[string]map[string][]byte{
		"escape": {"../report.json": []byte("{}")},
		"backslash": {
			`cell\report.json`: []byte("{}"),
		},
		"file_size": {
			"report.json": make([]byte, maxNativeEvidenceFileBytes+1),
		},
		"total_size": {
			"one":   chunk,
			"two":   chunk,
			"three": chunk,
			"four":  chunk,
			"five":  chunk,
		},
	} {
		t.Run(name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "bundle")
			err := WriteNativeEvidenceBundle(output, NativeEvidenceBundle{Files: files})
			if err == nil {
				t.Fatal("WriteNativeEvidenceBundle() accepted invalid files")
			}
			if _, statErr := os.Lstat(output); !os.IsNotExist(statErr) {
				t.Fatalf("invalid bundle created output: %v", statErr)
			}
		})
	}

	tooMany := make(map[string][]byte, maxNativeEvidenceFiles+1)
	for index := 0; index <= maxNativeEvidenceFiles; index++ {
		tooMany[fmt.Sprintf("file-%03d", index)] = []byte("x")
	}
	if err := WriteNativeEvidenceBundle(filepath.Join(t.TempDir(), "bundle"), NativeEvidenceBundle{Files: tooMany}); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("too-many-files error = %v", err)
	}
}

func TestValidateNativeSourceIdentity(t *testing.T) {
	validURL := "https://github.com/r314tive/pgdrill-public/actions/runs/31588730216"
	validArtifact := "compatibility-31588730216-1-full-amd64"
	if err := validateNativeSourceIdentity(validURL, validArtifact, "linux/amd64"); err != nil {
		t.Fatalf("validateNativeSourceIdentity() error = %v", err)
	}
	for name, input := range map[string]struct {
		runURL   string
		artifact string
		platform string
	}{
		"scheme":       {runURL: strings.Replace(validURL, "https://", "http://", 1), artifact: validArtifact, platform: "linux/amd64"},
		"host":         {runURL: strings.Replace(validURL, "github.com", "example.com", 1), artifact: validArtifact, platform: "linux/amd64"},
		"repository":   {runURL: strings.Replace(validURL, "r314tive/pgdrill-public", "someone/fork", 1), artifact: validArtifact, platform: "linux/amd64"},
		"query":        {runURL: validURL + "?token=redacted", artifact: validArtifact, platform: "linux/amd64"},
		"run_id":       {runURL: validURL, artifact: "compatibility-1-1-full-amd64", platform: "linux/amd64"},
		"architecture": {runURL: validURL, artifact: validArtifact, platform: "linux/arm64"},
		"artifact":     {runURL: validURL, artifact: "compatibility-invalid", platform: "linux/amd64"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateNativeSourceIdentity(input.runURL, input.artifact, input.platform); err == nil {
				t.Fatal("validateNativeSourceIdentity() accepted invalid provenance")
			}
		})
	}
}

func writeNativeTestFile(t *testing.T, path string, payload []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create parent for %s: %v", path, err)
	}
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
