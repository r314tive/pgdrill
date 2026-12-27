package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/compatibility"
)

func TestRunRequiresArgumentsInStableOrder(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(nil, &stdout, &stderr); code != 2 || stderr.String() != "compatibility-retain-native requires -artifact\n" {
		t.Fatalf("run() code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
}

func TestRunRejectsRepositoryEscape(t *testing.T) {
	root := t.TempDir()
	args := []string{
		"-artifact", "artifact",
		"-artifact-name", "compatibility-1-1-full-amd64",
		"-campaign", "candidate",
		"-output", filepath.Join("..", "outside"),
		"-repository-root", root,
		"-run-url", "https://github.example/actions/runs/1",
	}
	var stdout, stderr bytes.Buffer
	if code := run(args, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "must remain inside") {
		t.Fatalf("run() code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
}

func TestRunRequiresCompleteStandaloneSupplementalArguments(t *testing.T) {
	base := []string{
		"-artifact", "artifact",
		"-artifact-name", "compatibility-1-1-full-amd64",
		"-campaign", "candidate",
		"-output", "output",
		"-run-url", "https://github.com/r314tive/pgdrill-public/actions/runs/1",
		"-supplemental-artifact", "supplemental",
	}
	var stdout, stderr bytes.Buffer
	if code := run(base, &stdout, &stderr); code != 2 ||
		!strings.Contains(stderr.String(), "supported only with -standalone") {
		t.Fatalf("run() code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	base = append(base, "-standalone")
	if code := run(base, &stdout, &stderr); code != 2 ||
		!strings.Contains(stderr.String(), "requires -supplemental-artifact-name") {
		t.Fatalf("run() code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
}

func TestRunRequiresOneCandidateWorkflowRun(t *testing.T) {
	args := []string{
		"-artifact", "artifact",
		"-artifact-name", "compatibility-1-1-full-amd64",
		"-campaign", "candidate",
		"-output", "output",
		"-run-url", "https://github.com/r314tive/pgdrill-public/actions/runs/1",
		"-supplemental-artifact", "supplemental",
		"-supplemental-artifact-name", "candidate-evidence-2-1-linux-amd64",
		"-supplemental-run-url", "https://github.com/r314tive/pgdrill-public/actions/runs/2",
		"-standalone",
	}
	var stdout, stderr bytes.Buffer
	if code := run(args, &stdout, &stderr); code != 2 ||
		!strings.Contains(stderr.String(), "same GitHub Actions run") {
		t.Fatalf("run() code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
}

func TestWriteFileAtomicallyPreservesMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "matrix.yaml")
	if err := os.WriteFile(path, []byte("old\n"), 0o640); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	if err := writeFileAtomically(path, []byte("new\n")); err != nil {
		t.Fatalf("writeFileAtomically() error = %v", err)
	}
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read result: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat result: %v", err)
	}
	if string(payload) != "new\n" || info.Mode().Perm() != 0o640 {
		t.Fatalf("result payload = %q, mode = %o", payload, info.Mode().Perm())
	}
}

func TestRunPackagesStandaloneNativeEvidence(t *testing.T) {
	repositoryRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	// The simulated campaign must use the release toolchain, including
	// when the test itself runs on the minimum supported Go version.
	pin, err := os.ReadFile(filepath.Join(repositoryRoot, ".go-version"))
	if err != nil {
		t.Fatal(err)
	}
	candidateGo := "go" + strings.TrimSpace(string(pin))
	sourceRoot := filepath.Join(
		repositoryRoot,
		"compatibility",
		"evidence",
		"provider-compatibility-matrix-v0.3.0-alpha.15-linux-arm64",
		"current-walg-pg18.4",
	)
	artifactRoot := t.TempDir()
	runDirectory := filepath.Join(artifactRoot, "walg", "runs", "run")
	for _, name := range []string{
		"report.json",
		"pitr-report.json",
		"runtime.txt",
		"source-state.txt",
		"killed-report.json",
		"recovery-plan.json",
		"recovery-result.json",
	} {
		payload, readErr := os.ReadFile(filepath.Join(sourceRoot, name))
		if readErr != nil {
			t.Fatalf("read retained %s fixture: %v", name, readErr)
		}
		if name == "runtime.txt" {
			// The temporary artifact models a new candidate; the retained fixture
			// itself remains an exact historical Go 1.26.5 observation.
			payload = []byte(strings.Replace(
				string(payload),
				"go version go1.26.5",
				"go version "+candidateGo,
				1,
			))
		}
		writeNativeCommandTestFile(t, filepath.Join(runDirectory, name), payload)
	}
	writeNativeCommandChecksums(t, runDirectory)

	metadata := strings.Join([]string{
		"scope=full",
		"started_at=2026-08-12T02:54:44Z",
		"commit=86edac84934de470e71234dde2390359099c82cf",
		"dirty_tree=false",
		"require_clean=true",
		"target_arch=arm64",
		"go_version=" + candidateGo,
		"finished_at=2026-08-12T02:55:44Z",
		"cell_count=1",
		"failure_count=0",
	}, "\n") + "\n"
	writeNativeCommandTestFile(t, filepath.Join(artifactRoot, "matrix", "campaign", "metadata.txt"), []byte(metadata))
	summary := "cell_id\tprovider\tprovider_version\tpostgresql_version\tstatus\texit_code\tduration_seconds\tlog\n" +
		"current-walg-pg18.4\twalg\t3.0.8\t18.4\tpass\t0\t60\tlogs/current-walg-pg18.4.log\n"
	writeNativeCommandTestFile(t, filepath.Join(artifactRoot, "matrix", "campaign", "summary.tsv"), []byte(summary))
	definitionPath := filepath.Join(t.TempDir(), "native-matrix.tsv")
	definition := "cell_id\tprovider\tprovider_version\tpostgresql_version\tscopes\n" +
		"current-walg-pg18.4\twalg\t3.0.8\t18.4\tcurrent,postgresql\n"
	writeNativeCommandTestFile(t, definitionPath, []byte(definition))

	outputPath := filepath.Join(t.TempDir(), "candidate-overlay")
	args := []string{
		"-artifact", artifactRoot,
		"-artifact-name", "compatibility-1-1-full-arm64",
		"-campaign", "test-native",
		"-definition", definitionPath,
		"-output", outputPath,
		"-repository-root", repositoryRoot,
		"-run-url", "https://github.com/r314tive/pgdrill-public/actions/runs/1",
		"-standalone",
	}
	var stdout, stderr bytes.Buffer
	if code := run(args, &stdout, &stderr); code != 0 ||
		!strings.Contains(stdout.String(), "dry run only") || stderr.Len() != 0 {
		t.Fatalf("standalone dry run code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
	if _, statErr := os.Lstat(outputPath); !os.IsNotExist(statErr) {
		t.Fatalf("dry run created output: %v", statErr)
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(append(args, "-write"), &stdout, &stderr); code != 0 ||
		!strings.Contains(stdout.String(), "packaged standalone native evidence") || stderr.Len() != 0 {
		t.Fatalf("standalone write code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
	matrixPayload, err := os.ReadFile(filepath.Join(outputPath, "matrix.yaml"))
	if err != nil {
		t.Fatalf("read standalone matrix: %v", err)
	}
	matrix, err := compatibility.Parse(matrixPayload)
	if err != nil {
		t.Fatalf("parse standalone matrix: %v", err)
	}
	if err := matrix.ValidateReferences(outputPath); err != nil {
		t.Fatalf("validate standalone references: %v", err)
	}
	if len(matrix.Entries) != 2 {
		t.Fatalf("standalone entries = %d, want 2", len(matrix.Entries))
	}
	for _, entry := range matrix.Entries {
		if len(entry.PGDrillCommits) != 1 || entry.PGDrillCommits[0] != "86edac84934de470e71234dde2390359099c82cf" ||
			len(entry.PGDrillVersions) != 1 || entry.PGDrillVersions[0] != "v0.3.0-alpha.15" {
			t.Fatalf("standalone entry does not retain exact candidate identity: %#v", entry)
		}
	}
	for _, name := range []string{"SHA256SUMS", "candidate-audit.json", "candidate-audit.txt", "README.md"} {
		if _, statErr := os.Stat(filepath.Join(outputPath, name)); statErr != nil {
			t.Fatalf("standalone output %s: %v", name, statErr)
		}
	}
}

func writeNativeCommandTestFile(t *testing.T, path string, payload []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create parent for %s: %v", path, err)
	}
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func writeNativeCommandChecksums(t *testing.T, root string) {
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
		t.Fatalf("walk checksum fixture: %v", err)
	}
	sort.Strings(paths)
	var output strings.Builder
	for _, path := range paths {
		payload, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("read checksum fixture %s: %v", path, readErr)
		}
		relative, relErr := filepath.Rel(root, path)
		if relErr != nil {
			t.Fatalf("rel checksum fixture %s: %v", path, relErr)
		}
		digest := sha256.Sum256(payload)
		fmt.Fprintf(&output, "%x  ./%s\n", digest, filepath.ToSlash(relative))
	}
	writeNativeCommandTestFile(t, filepath.Join(root, "checksums.txt"), []byte(output.String()))
}
