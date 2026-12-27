package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/model"
)

func catalogFixtureConfig(t *testing.T, script string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	binary := filepath.Join(dir, "wal-g")
	writeExecutable(t, binary, "#!/bin/sh\nprintf 'called\\n' >> invocations\n"+script)
	path := filepath.Join(dir, "pgdrill.yaml")
	writeFile(t, path, fmt.Sprintf(`cluster:
  name: test-catalog
provider:
  type: wal-g
  binary: %q
  work_dir: %q
  redact_values: [catalog-test-secret]
target:
  type: local
`, binary, dir))
	return path, filepath.Join(dir, "invocations")
}

func TestCatalogFormatRejectedBeforeLoadingConfigOrInvokingProvider(t *testing.T) {
	path, marker := catalogFixtureConfig(t, "exit 99\n")
	for _, configPath := range []string{path, filepath.Join(t.TempDir(), "missing.yaml")} {
		var stdout, stderr bytes.Buffer
		code := run([]string{"catalog", "list", "-f", configPath, "-format", "yaml"}, &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "unsupported format: yaml") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, &stdout, &stderr)
		}
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("provider ran for invalid format: %v", err)
	}
}

func TestCatalogFailureGuidanceFromNativeCommand(t *testing.T) {
	for _, tc := range []struct {
		name, script, reason string
		providerDetail       bool
	}{
		{"failed", "printf 'catalog-test-secret: permission refused\\nsecond-line-not-shown\\n' >&2\nexit 17\n", "command_failed", true},
		{"malformed", "printf 'stdout-only-marker\\n'\n", "catalog_rejected", false},
		{"duplicate", `printf '[{"name":"base_duplicate"},{"name":"base_duplicate"}]\n'` + "\n", "catalog_rejected", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, marker := catalogFixtureConfig(t, tc.script)
			var stdout, stderr bytes.Buffer
			code := run([]string{"catalog", "list", "-f", path, "-format", "json", "-evidence"}, &stdout, &stderr)
			if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "Catalog diagnosis ["+tc.reason+"]") {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, &stdout, &stderr)
			}
			for _, forbidden := range []string{"catalog-test-secret", "second-line-not-shown", "stdout-only-marker"} {
				if strings.Contains(stderr.String(), forbidden) {
					t.Fatalf("unexpected diagnostic content %q: %s", forbidden, &stderr)
				}
			}
			if strings.Contains(stderr.String(), "Provider detail:") != tc.providerDetail {
				t.Fatalf("unexpected provider detail: %s", &stderr)
			}
			if tc.providerDetail && !strings.Contains(stderr.String(), "permission refused") {
				t.Fatalf("redaction removed the useful failure detail: %s", &stderr)
			}
			calls, err := os.ReadFile(marker)
			if err != nil || string(calls) != "called\n" {
				t.Fatalf("discovery must not retry: calls=%q err=%v", calls, err)
			}
		})
	}
}

func TestCatalogMissingExecutableAndCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pgdrill.yaml")
	writeFile(t, path, fmt.Sprintf("provider:\n  type: wal-g\n  binary: %q\n  redact_values: [catalog-test-secret]\ntarget:\n  type: local\n", filepath.Join(t.TempDir(), "catalog-test-secret", "wal-g")))
	for _, interrupted := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		if interrupted {
			cancel()
		}
		var stdout, stderr bytes.Buffer
		code := runContext(ctx, []string{"catalog", "list", "-f", path}, &stdout, &stderr)
		cancel()
		wantCode, reason := 1, "command_not_started"
		if interrupted {
			wantCode, reason = exitCodeInterrupted, "discovery_interrupted"
		}
		if code != wantCode || stdout.Len() != 0 || !strings.Contains(stderr.String(), "["+reason+"]") || strings.Contains(stderr.String(), "catalog-test-secret") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, &stdout, &stderr)
		}
	}
}

func TestCatalogEmptySuccessAndNormalizedFormat(t *testing.T) {
	for _, format := range []string{" TeXt ", " JSON "} {
		path, _ := catalogFixtureConfig(t, "printf '[]\\n'\n")
		var stdout, stderr bytes.Buffer
		code := run([]string{"catalog", "list", "-f", path, "-format", format}, &stdout, &stderr)
		if code != 0 || stderr.Len() != 0 {
			t.Fatalf("code=%d stderr=%s", code, &stderr)
		}
		if strings.Contains(format, "JSON") {
			var output map[string]json.RawMessage
			if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
				t.Fatal(err)
			}
			if len(output) != 4 || string(output["backup_count"]) != "0" || string(output["provider"]) != `"wal-g"` {
				t.Fatalf("unexpected empty JSON catalog: %s", &stdout)
			}
		} else {
			for _, want := range []string{"test-catalog", "0 listed, 0 available in provider metadata", "No backups returned", "not backup-integrity or recovery proof"} {
				if !strings.Contains(stdout.String(), want) {
					t.Fatalf("missing %q: %s", want, &stdout)
				}
			}
		}
	}
}

func TestCatalogGuidanceClassifiesObservedFacts(t *testing.T) {
	failed := model.ExitStatus{Started: true, Exited: true, ExitCode: 1}
	passed := model.ExitStatus{Started: true, Exited: true, Success: true}
	for _, tc := range []struct {
		name       string
		status     *model.ExitStatus
		err        error
		contextErr error
		rejected   bool
		want       string
	}{
		{name: "no evidence", want: "discovery_failed"},
		{name: "validation only", rejected: true, want: "catalog_rejected"},
		{name: "started failure", status: &failed, want: "command_failed"},
		{name: "not started", status: &model.ExitStatus{}, want: "command_not_started"},
		{name: "successful command rejected", status: &passed, want: "catalog_rejected"},
		{name: "timeout", status: &model.ExitStatus{TimedOut: true}, want: "command_timed_out"},
		{name: "canceled", status: &model.ExitStatus{Canceled: true}, want: "discovery_interrupted"},
		{name: "output limit with successful exit", status: &passed, err: fmt.Errorf("discover: %w", &command.OutputLimitError{}), want: "command_output_limit"},
		{name: "parent cancellation precedes output limit", status: &failed, err: &command.OutputLimitError{}, contextErr: context.Canceled, want: "discovery_interrupted"},
		{name: "parent deadline", contextErr: context.DeadlineExceeded, want: "discovery_interrupted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := model.BackupCatalog{Evidence: []model.EvidenceRecord{{}}}
			if tc.status != nil {
				catalog.Evidence = append(catalog.Evidence, model.EvidenceRecord{Command: &model.CommandEvidence{ExitStatus: *tc.status}})
			}
			var output bytes.Buffer
			if err := writeCatalogFailureGuidance(&output, model.ProviderWALG, catalog, tc.err, tc.contextErr, tc.rejected); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"[" + tc.want + "]", "No backup was selected or restore started", "No automatic retry was made"} {
				if !strings.Contains(output.String(), want) {
					t.Fatalf("missing %q: %s", want, &output)
				}
			}
		})
	}
}

func TestCatalogGuidanceBoundsDetailAndPropagatesWriteFailure(t *testing.T) {
	catalog := model.BackupCatalog{Evidence: []model.EvidenceRecord{
		{Command: &model.CommandEvidence{ExitStatus: model.ExitStatus{Started: true, Success: true}, Stderr: "successful-command-detail"}},
		{Command: &model.CommandEvidence{ExitStatus: model.ExitStatus{Started: true}, Stderr: "\n\x1b\u202e" + strings.Repeat("\u0431", 600) + "\nsecond-line"}},
		{Command: &model.CommandEvidence{Stderr: "later-detail"}},
	}}
	var output bytes.Buffer
	if err := writeCatalogFailureGuidance(&output, model.ProviderBarman, catalog, nil, nil, false); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"\x1b", "\u202e", "successful-command-detail", "second-line", "later-detail"} {
		if strings.Contains(output.String(), forbidden) {
			t.Fatalf("unsafe or wrong command detail %q: %s", forbidden, &output)
		}
	}
	if !utf8.Valid(output.Bytes()) || !strings.Contains(output.String(), "...") {
		t.Fatalf("missing valid bounded detail: %s", &output)
	}
	for _, line := range strings.Split(output.String(), "\n") {
		if strings.HasPrefix(line, "Provider detail:") && len(line) > len("Provider detail: ")+515 {
			t.Fatal("provider detail exceeded its display bound")
		}
	}
	for remaining := range 3 {
		if err := writeCatalogFailureGuidance(&doctorFailAfterWriter{remaining: remaining}, model.ProviderBarman, catalog, nil, nil, false); err == nil {
			t.Fatalf("ignored output failure after %d writes", remaining)
		}
	}
}

func TestCatalogSummaryAvailabilityAndProviderSettings(t *testing.T) {
	for provider, fields := range map[model.ProviderType]string{
		model.ProviderWALG: "provider.env", model.ProviderBarman: "provider.barman_profile",
		model.ProviderPGBackRest: "provider.repo", model.ProviderPGProbackup: "provider.instance",
		"future_provider": "provider configuration",
	} {
		if !strings.Contains(catalogConfigurationFields(provider), fields) {
			t.Fatalf("missing configuration hint for %s", provider)
		}
	}
	for _, available := range []bool{false, true} {
		backups := []model.Backup{{ID: "pending", Status: model.BackupStatusUnknown}}
		want := "1 listed, 0 available in provider metadata"
		if available {
			backups = append(backups, model.Backup{ID: "ready", Status: model.BackupStatusAvailable})
			want = "2 listed, 1 available in provider metadata"
		}
		var output bytes.Buffer
		catalog := catalogListOutput{Cluster: "cluster\x1b\u202e-a", Provider: model.ProviderWALG, Backups: backups}
		if err := writeCatalogListText(&output, catalog); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(output.String(), want) || strings.Contains(output.String(), "No listed backup is marked available") == available || strings.ContainsAny(output.String(), "\x1b\u202e") {
			t.Fatalf("incorrect summary: %s", &output)
		}
		if err := writeCatalogListText(failingOutputWriter{}, catalog); err == nil {
			t.Fatal("ignored summary output failure")
		}
	}
}
