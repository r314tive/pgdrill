package main

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/preflight"
)

func TestDoctorGuidanceUsesReasonAndConfigReferences(t *testing.T) {
	for reason, want := range map[string]string{
		preflight.ReasonCommandNotStarted:  "execution account's PATH",
		preflight.ReasonCommandTimedOut:    "doctor -timeout (per command)",
		preflight.ReasonCommandCanceled:    "Review partial results",
		preflight.ReasonCommandOutputLimit: "truncated output is not a valid version check",
		preflight.ReasonCommandFailed:      "same execution account and environment",
		preflight.ReasonVersionRejected:    "do not spoof version output or disable required checks",
		"":                                 "Inspect the failed check and its command evidence",
		"future_reason":                    "Inspect the failed check and its command evidence",
	} {
		t.Run(reason, func(t *testing.T) {
			check := model.Check{Name: "tool.barman", Status: model.CheckStatusFailed, Attributes: map[string]string{
				"reason_code": reason, "binary_config_fields": "provider.binary",
				"version_profile": "modern_json", "version_constraint": ">=3.12.0,<4.0.0",
			}}
			var output bytes.Buffer
			if err := writeDoctorGuidance(&output, []model.Check{check}); err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{want, "Configuration: provider.binary", "Required version: >=3.12.0,<4.0.0 (profile modern_json)"} {
				if !strings.Contains(output.String(), text) {
					t.Fatalf("missing %q: %s", text, &output)
				}
			}
			for remaining := range 3 {
				if err := writeDoctorGuidance(&doctorFailAfterWriter{remaining: remaining}, []model.Check{check}); err == nil {
					t.Fatalf("ignored output failure after %d writes", remaining)
				}
			}
		})
	}
}

func TestDoctorGuidanceOmitsSuccessfulChecksAndSanitizesDisplay(t *testing.T) {
	var output bytes.Buffer
	if err := writeDoctorGuidance(&output, []model.Check{
		{Name: "passed", Status: model.CheckStatusPassed},
		{Name: "skipped", Status: model.CheckStatusSkipped},
	}); err != nil || output.Len() != 0 {
		t.Fatalf("unexpected advice: %s, %v", &output, err)
	}
	if err := writeDoctorGuidance(&output, []model.Check{{Name: "tool.\x1bbarman", Status: model.CheckStatusFailed, Attributes: map[string]string{
		"reason_code": "future\x1breason", "binary_config_fields": "provider.\x1bbinary",
		"version_profile": "modern\x1bjson", "version_constraint": ">=3.12.0\x1b",
	}}}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "\x1b") {
		t.Fatal("terminal control escaped display normalization")
	}
}

func TestDoctorGuidanceExplainsProbePresetPathBoundary(t *testing.T) {
	check := model.Check{Name: "tool.psql", Status: model.CheckStatusFailed, Attributes: map[string]string{
		"reason_code":          preflight.ReasonCommandNotStarted,
		"binary_config_fields": "target.psql_binary,probes[].binary",
	}}
	var output bytes.Buffer
	if err := writeDoctorGuidance(&output, []model.Check{check}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Probe presets use PATH and cannot set binary") ||
		!strings.Contains(output.String(), "target.psql_binary,probes[].binary") {
		t.Fatalf("missing preset caveat or merged fields: %s", &output)
	}
	if err := writeDoctorGuidance(&doctorFailAfterWriter{remaining: 2}, []model.Check{check}); err == nil {
		t.Fatal("ignored preset guidance output failure")
	}
}

func TestDoctorMissingToolDiagnosticsMatchJSONAndRemainRedacted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pgdrill.yaml")
	writeFile(t, path, `target:
  type: kubernetes
  redact_values: [private-tool-token]
  kubernetes:
    kubectl_binary: `+filepath.Join(dir, "private-tool-token", "kubectl")+"\n")
	for _, format := range []string{"text", "json"} {
		var stdout, stderr bytes.Buffer
		if code := run([]string{"doctor", "-f", path, "-format", format}, &stdout, &stderr); code != 1 {
			t.Fatalf("%s code=%d stderr=%s", format, code, &stderr)
		}
		if strings.Contains(stdout.String()+stderr.String(), "private-tool-token") {
			t.Fatalf("%s leaked a configured redaction", format)
		}
		if format == "text" {
			for _, want := range []string{"command_not_started", "Configuration: target.kubernetes.kubectl_binary", "Command did not start"} {
				if !strings.Contains(stdout.String(), want) {
					t.Fatalf("missing %q: %s", want, &stdout)
				}
			}
			continue
		}
		var result preflight.Result
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.SchemaVersion != preflight.CurrentSchemaVersion || len(result.Checks) != 1 || len(result.Evidence) != 1 {
			t.Fatalf("unexpected structured result: %#v", result)
		}
		check := result.Checks[0]
		if check.Attributes["reason_code"] != preflight.ReasonCommandNotStarted || check.Attributes["binary_config_fields"] != "target.kubernetes.kubectl_binary" {
			t.Fatalf("missing structured diagnosis: %#v", check)
		}
		if len(check.EvidenceIDs) != 1 || check.EvidenceIDs[0] != result.Evidence[0].ID || result.Evidence[0].Command.ExitStatus.Started {
			t.Fatal("diagnostic disconnected from failed start evidence")
		}
	}
}

type doctorFailAfterWriter struct{ remaining int }

func (w *doctorFailAfterWriter) Write(p []byte) (int, error) {
	if w.remaining == 0 {
		return 0, io.ErrClosedPipe
	}
	w.remaining--
	return len(p), nil
}
