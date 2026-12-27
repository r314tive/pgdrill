package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/compatibility"
)

func TestRunWritesAndChecksCompatibilitySummary(t *testing.T) {
	dir := t.TempDir()
	matrixPath := filepath.Join(dir, "matrix.yaml")
	readmePath := filepath.Join(dir, "README.md")
	writeTestFile(t, matrixPath, testMatrix)
	writeTestFile(t, readmePath, "before\n<!-- compatibility-summary:start -->\nstale\n<!-- compatibility-summary:end -->\nafter\n")

	args := []string{"-matrix", matrixPath, "-readme", readmePath}
	var stdout, stderr bytes.Buffer
	if code := run(args, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "is stale") {
		t.Fatalf("stale check code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(append(args, "-write"), &stdout, &stderr); code != 0 {
		t.Fatalf("write code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
	payload, err := os.ReadFile(readmePath)
	if err != nil {
		t.Fatalf("read updated README: %v", err)
	}
	if !strings.Contains(string(payload), "| Barman provider | `3.19.1` | `18.3` | `linux/arm64` | `latest` | 1 | 2026-08-01 |") {
		t.Fatalf("updated README does not contain summary:\n%s", payload)
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(args, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "is current") {
		t.Fatalf("current check code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
}

func TestRunRejectsBadInput(t *testing.T) {
	dir := t.TempDir()
	matrixPath := filepath.Join(dir, "matrix.yaml")
	readmePath := filepath.Join(dir, "README.md")
	writeTestFile(t, matrixPath, "invalid: true\n")
	writeTestFile(t, readmePath, "no markers\n")

	var stdout, stderr bytes.Buffer
	if code := run([]string{"-matrix", matrixPath, "-readme", readmePath}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "parse compatibility matrix") {
		t.Fatalf("invalid matrix code = %d, stderr = %q", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	writeTestFile(t, matrixPath, testMatrix)
	if code := run([]string{"-matrix", matrixPath, "-readme", readmePath}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "marker pair") {
		t.Fatalf("missing markers code = %d, stderr = %q", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"unexpected"}, &stdout, &stderr); code != 2 {
		t.Fatalf("positional argument code = %d", code)
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{
		"-matrix", matrixPath,
		"-candidate-commit", strings.Repeat("a", 40),
	}, &stdout, &stderr); code != 2 ||
		!strings.Contains(stderr.String(), "requires both") {
		t.Fatalf("partial candidate identity code = %d, stderr = %q", code, stderr.String())
	}
}

func TestRunRejectsOversizedMatrixBeforeParsing(t *testing.T) {
	dir := t.TempDir()
	matrixPath := filepath.Join(dir, "matrix.yaml")
	readmePath := filepath.Join(dir, "README.md")
	writeTestFile(t, matrixPath, strings.Repeat("x", compatibility.MaxMatrixBytes+1))
	writeTestFile(t, readmePath, "no markers\n")

	var stdout, stderr bytes.Buffer
	if code := run([]string{"-matrix", matrixPath, "-readme", readmePath}, &stdout, &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "exceeds") {
		t.Fatalf("oversized matrix code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
}

func TestRunAuditsRetainedNativeCandidateAsJSON(t *testing.T) {
	repositoryRoot := filepath.Clean(filepath.Join("..", ".."))
	args := []string{
		"-matrix", filepath.Join(repositoryRoot, "compatibility", "matrix.yaml"),
		"-repository-root", repositoryRoot,
		"-candidate-commit", "b88ac851f47b3e2869c165ac6b418aeabfac9cf4",
		"-candidate-version", "v0.0.0-integration",
		"-format", "json",
	}
	var stdout, stderr bytes.Buffer
	if code := run(args, &stdout, &stderr); code != 0 {
		t.Fatalf("candidate audit code = %d, stderr = %q", code, stderr.String())
	}
	var audit compatibility.CandidateAudit
	if err := json.Unmarshal(stdout.Bytes(), &audit); err != nil {
		t.Fatalf("decode candidate audit: %v\n%s", err, stdout.String())
	}
	if audit.FieldPoints != 26 || len(audit.Providers) != 4 || len(audit.AutomatedGaps) != 2 {
		t.Fatalf("candidate audit = %#v", audit)
	}
	if audit.AutomatedGaps[0].Code != "provider.wal-g.s3_missing" || audit.AutomatedGaps[1].Code != "target.cnpg.missing" {
		t.Fatalf("candidate audit gaps = %#v", audit.AutomatedGaps)
	}
}

func writeTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

const testMatrix = `schema_version: pgdrill.compatibility-matrix/v1
updated_at: "2026-08-01"
entries:
  - id: provider.barman.field
    component: provider
    implementation: barman
    evidence_level: field
    capabilities:
      - end_to_end_restore
    recovery_targets:
      - latest
    implementation_versions:
      - "3.19.1"
    pgdrill_versions:
      - v0.3.0-dev
    pgdrill_commits:
      - aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    postgresql_versions:
      - "18.3"
    platforms:
      - linux/arm64
    observed_at: "2026-08-01"
    evidence:
      - kind: drill_report
        ref: report.json
      - kind: field_note
        ref: README.md#scope
    limitations:
      - One exact field point.
`
