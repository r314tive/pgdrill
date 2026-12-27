package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/artifact"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/evidence/catalog"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/policy"
	"github.com/r314tive/pgdrill/internal/preflight"
	"github.com/r314tive/pgdrill/internal/recoveryproof"
	"github.com/r314tive/pgdrill/internal/report"
	"github.com/r314tive/pgdrill/internal/runspec"
	"gopkg.in/yaml.v3"
)

type failingOutputWriter struct{}

const cliTestPGDrillBuildIdentity = "pgdrill v0.3.0-test (0123456789abcdef0123456789abcdef01234567, 2026-07-20T12:00:00Z)"

const (
	cliTestWALGSystemIdentifier = "7723738027298107433"
	cliTestWALGPrefix           = "/archives/source-a"
)

func cliTestWALGEnv() map[string]string {
	return map[string]string{"WALG_FILE_PREFIX": cliTestWALGPrefix}
}

func (failingOutputWriter) Write([]byte) (int, error) {
	return 0, errors.New("injected output failure")
}

func TestVersionCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"version"}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("expected exit code 0, got %d: %s", code, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got == "" {
		t.Fatal("expected version output")
	}
}

func TestInformationalCommandsReportOutputFailures(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "version", args: []string{"version"}, want: "write version output"},
		{name: "sample config", args: []string{"sample-config"}, want: "write sample-config output"},
		{name: "text explain", args: []string{"explain"}, want: "write explain output"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stderr bytes.Buffer
			if code := run(test.args, failingOutputWriter{}, &stderr); code != 1 {
				t.Fatalf("exit code = %d, want 1; stderr = %q", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), test.want) ||
				!strings.Contains(stderr.String(), "injected output failure") {
				t.Fatalf("stderr = %q, want contextual output error", stderr.String())
			}
		})
	}
}

func TestSampleConfigCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"sample-config"}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("expected exit code 0, got %d: %s", code, stderr.String())
	}
	for _, want := range []string{"provider:", "target:", "probes:", "report:"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("sample config missing %q:\n%s", want, stdout.String())
		}
	}
	cfg, err := config.Load(bytes.NewReader(stdout.Bytes()), "yaml")
	if err != nil {
		t.Fatalf("parse sample config: %v", err)
	}
	foundBooleanSmoke := false
	for _, probe := range cfg.Probes {
		if probe.Name == "boolean_smoke" && probe.Type == model.ProbeSQL && probe.ExpectTrue {
			foundBooleanSmoke = true
			break
		}
	}
	if !foundBooleanSmoke {
		t.Fatalf("sample config does not contain an explicit boolean SQL assertion: %#v", cfg.Probes)
	}
}

func TestExplainJSONCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"explain", "-format", "json"}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("expected exit code 0, got %d: %s", code, stderr.String())
	}
	var overview model.Overview
	if err := json.Unmarshal(stdout.Bytes(), &overview); err != nil {
		t.Fatalf("parse explain output: %v\n%s", err, stdout.String())
	}
	if len(overview.Providers) == 0 {
		t.Fatalf("expected providers in json output, got: %s", stdout.String())
	}
	if got, want := overview.PolicyAssertions, model.RecoveryPolicyAssertions(); !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected policy assertions: got %#v want %#v", got, want)
	}
	if got, want := overview.TargetCapabilities.Run, []model.RestoreTargetType{model.RestoreTargetLocal}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected run target capabilities: got %#v want %#v", got, want)
	}
	if got, want := overview.TargetCapabilities.Verify, []model.RestoreTargetType{model.RestoreTargetKubernetes}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected verify target capabilities: got %#v want %#v", got, want)
	}
}

func TestExplainTextDistinguishesImplementedTargetPaths(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"explain"}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("expected exit code 0, got %d: %s", code, stderr.String())
	}
	for _, want := range []string{
		"pgdrill run              local",
		"pgdrill target verify    kubernetes (CloudNativePG)",
		"Canonical but not yet executable target type: container.",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("expected %q in explain output:\n%s", want, stdout.String())
		}
	}
}

func TestRunRejectsKubernetesTargetBeforeNativePreflight(t *testing.T) {
	dir := t.TempDir()
	invokedPath := filepath.Join(dir, "native-invoked")
	nativePath := filepath.Join(dir, "native")
	writeExecutable(t, nativePath, `#!/bin/sh
printf 'invoked\n' > "`+invokedPath+`"
exit 0
`)
	configPath := filepath.Join(dir, "pgdrill.yaml")
	writeFile(t, configPath, `
provider:
  type: wal-g
  binary: `+nativePath+`
target:
  type: kubernetes
probes:
  - preset: readiness
report:
  path: `+filepath.Join(dir, "report.json")+`
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "-f", configPath}, &stdout, &stderr)

	if code != 1 || !strings.Contains(stderr.String(), `full restore drills support target.type "local"`) {
		t.Fatalf("expected full-drill target validation, code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(invokedPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("run invoked native preflight before target validation, stat err=%v", err)
	}
}

func TestUnknownCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"missing"}, &stdout, &stderr)

	if code != 2 {
		t.Fatalf("expected exit code 2, got %d", code)
	}
	if got := stderr.String(); !strings.Contains(got, "unknown command") {
		t.Fatalf("expected unknown command error, got: %s", got)
	}
}

func TestSubcommandHelpReturnsSuccess(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		want       string
		fromStderr bool
	}{
		{name: "run", args: []string{"run", "-h"}, want: "Usage of run", fromStderr: true},
		{name: "report", args: []string{"report", "help"}, want: "pgdrill report <command>"},
		{name: "catalog", args: []string{"catalog", "help"}, want: "pgdrill catalog <command>"},
		{name: "barman", args: []string{"barman", "help"}, want: "pgdrill barman <command>"},
		{name: "target", args: []string{"target", "help"}, want: "pgdrill target <command>"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(test.args, &stdout, &stderr)
			if code != 0 {
				t.Fatalf("expected exit code 0, got %d: %s", code, stderr.String())
			}
			output := stdout.String()
			if test.fromStderr {
				output = stderr.String()
			}
			if !strings.Contains(output, test.want) {
				t.Fatalf("help output missing %q: %s", test.want, output)
			}
		})
	}
}

func TestCommandsRejectInvalidIdentityFlagsBeforeReadingConfig(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{
			name: "run id",
			args: []string{"run", "-f", "missing.yaml", "-run-id", "run\n1"},
			want: "invalid -run-id",
		},
		{
			name: "run attempt id",
			args: []string{"run", "-f", "missing.yaml", "-attempt-id", " attempt-1 "},
			want: "invalid -attempt-id",
		},
		{
			name: "manifest drill id",
			args: []string{"target", "manifest", "-f", "missing.yaml", "-drill-id", " drill-1 "},
			want: "invalid -drill-id",
		},
		{
			name: "verify attempt id",
			args: []string{"target", "verify", "-f", "missing.yaml", "-attempt-id", "attempt\n1"},
			want: "invalid -attempt-id",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)
			if code != 2 || !strings.Contains(stderr.String(), tt.want) {
				t.Fatalf("code=%d stdout=%q stderr=%q, want usage error containing %q", code, stdout.String(), stderr.String(), tt.want)
			}
			if strings.Contains(stderr.String(), "load config") {
				t.Fatalf("command read config before rejecting invalid identity: %s", stderr.String())
			}
		})
	}
}

func TestOneLineRemovesTerminalControlAndFormatCharacters(t *testing.T) {
	input := "  line\tone\n\u001b[31mred\u001b[0m\u202etwo  "
	if got, want := oneLine(input), "line one  [31mred [0m two"; got != want {
		t.Fatalf("oneLine() = %q, want %q", got, want)
	}
	if got := oneLine("\n\t\u202e"); got != "-" {
		t.Fatalf("oneLine(control only) = %q, want dash", got)
	}
}

func TestDoctorCommandJSONChecksKubernetesClientWithoutServer(t *testing.T) {
	dir := t.TempDir()
	kubectlPath := filepath.Join(dir, "kubectl")
	configPath := filepath.Join(dir, "pgdrill.yaml")
	writeExecutable(t, kubectlPath, `#!/bin/sh
if [ "$1" != "version" ] || [ "$2" != "--client" ] || [ "$3" != "--output=json" ]; then
  echo "unexpected args: $*" >&2
  exit 64
fi
printf '%s\n' '{"clientVersion":{"gitVersion":"v1.34.1"}}'
`)
	writeFile(t, configPath, `
target:
  type: kubernetes
  kubernetes:
    kubectl_binary: `+kubectlPath+`
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"doctor", "-f", configPath, "-format", "json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d: %s", code, stderr.String())
	}
	var result preflight.Result
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("parse doctor output: %v\n%s", err, stdout.String())
	}
	if result.SchemaVersion != preflight.CurrentSchemaVersion || result.Status != model.DrillStatusPassed {
		t.Fatalf("unexpected doctor result %#v", result)
	}
	if result.PGDrillVersion == "" || result.Target != model.RestoreTargetKubernetes || result.Provider != "" {
		t.Fatalf("unexpected doctor subject %#v", result)
	}
	if len(result.Checks) != 1 || result.Checks[0].Attributes["version"] != "v1.34.1" {
		t.Fatalf("unexpected doctor checks %#v", result.Checks)
	}
	if len(result.Evidence) != 1 || result.Evidence[0].Command == nil || result.Evidence[0].Command.ResolvedPath == "" {
		t.Fatalf("expected resolved command evidence, got %#v", result.Evidence)
	}
}

func TestDoctorCommandReportsMissingTool(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "pgdrill.yaml")
	writeFile(t, configPath, `
target:
  type: kubernetes
  kubernetes:
    kubectl_binary: /definitely/missing/kubectl
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"doctor", "-f", configPath}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit code 1, got %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Status    failed") || !strings.Contains(stdout.String(), "kubectl") {
		t.Fatalf("unexpected doctor output:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "1 failed tool check") {
		t.Fatalf("unexpected doctor error: %s", stderr.String())
	}
}

func TestDoctorCommandEnforcesBarmanProfileVersion(t *testing.T) {
	// VersionConstraint tests cover every boundary. Keep this CLI path focused on
	// the default modern profile and the explicit legacy compatibility profile.
	tests := []struct {
		name           string
		version        string
		profile        string
		timeZone       string
		wantConstraint string
		wantNormalized string
		wantCode       int
		wantStatus     model.DrillStatus
	}{
		{name: "below modern floor", version: "3.11.1", wantConstraint: ">=3.12.0,<4.0.0", wantNormalized: "3.11.1", wantCode: 1, wantStatus: model.DrillStatusFailed},
		{name: "legacy line", version: "2.4", profile: "legacy_2_4_recovery_only", timeZone: "UTC", wantConstraint: ">=2.4.0,<2.5.0", wantNormalized: "2.4.0", wantCode: 0, wantStatus: model.DrillStatusPassed},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			barmanPath := filepath.Join(dir, "barman")
			postgresPath := filepath.Join(dir, "postgres")
			psqlPath := filepath.Join(dir, "psql")
			configPath := filepath.Join(dir, "pgdrill.yaml")
			writeExecutable(t, barmanPath, "#!/bin/sh\n"+
				"[ \"$1\" = \"--version\" ] || exit 64\n"+
				"printf '%s\\n' '"+test.version+" Barman by EnterpriseDB'\n")
			writeExecutable(t, postgresPath, "#!/bin/sh\nprintf '%s\\n' 'postgres (PostgreSQL) 18.4'\n")
			writeExecutable(t, psqlPath, "#!/bin/sh\nprintf '%s\\n' 'psql (PostgreSQL) 18.4'\n")
			profileConfig := ""
			if test.profile != "" {
				profileConfig = "  barman_profile: " + test.profile + "\n" +
					"  barman_list_time_zone: " + test.timeZone + "\n"
			}
			writeFile(t, configPath, `
provider:
  type: barman
  binary: `+barmanPath+`
  server: test-main
`+profileConfig+`target:
  type: local
  work_dir: `+filepath.Join(dir, "restore")+`
  postgres_binary: `+postgresPath+`
  psql_binary: `+psqlPath+`
probes:
  - type: sql
    binary: `+psqlPath+`
    query: SELECT 1
`)

			var stdout, stderr bytes.Buffer
			code := run([]string{"doctor", "-f", configPath, "-format", "json"}, &stdout, &stderr)
			if code != test.wantCode {
				t.Fatalf("doctor exit code = %d, want %d: stdout=%s stderr=%s", code, test.wantCode, stdout.String(), stderr.String())
			}
			var result preflight.Result
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatalf("parse doctor output: %v\n%s", err, stdout.String())
			}
			if result.Status != test.wantStatus {
				t.Fatalf("doctor status = %q, want %q: %#v", result.Status, test.wantStatus, result)
			}
			var barmanCheck *model.Check
			for index := range result.Checks {
				if result.Checks[index].Name == "tool.barman" {
					barmanCheck = &result.Checks[index]
					break
				}
			}
			if barmanCheck == nil {
				t.Fatalf("doctor result has no Barman check: %#v", result.Checks)
			}
			wantReason := ""
			if test.wantCode != 0 {
				wantReason = preflight.ReasonVersionRejected
			}
			if barmanCheck.Attributes["reason_code"] != wantReason || barmanCheck.Attributes["binary_config_fields"] != "provider.binary" {
				t.Fatalf("unexpected Barman diagnosis: %#v", barmanCheck)
			}
			if got := barmanCheck.Attributes["version_constraint"]; got != test.wantConstraint {
				t.Fatalf("Barman version constraint = %q, want %q", got, test.wantConstraint)
			}
			if got := barmanCheck.Attributes["normalized_version"]; got != test.wantNormalized {
				t.Fatalf("normalized Barman version = %q, want %q: check=%#v evidence=%#v", got, test.wantNormalized, barmanCheck, result.Evidence)
			}
		})
	}
}

func TestDoctorCommandEnforcesWALGVerifyScopeVersion(t *testing.T) {
	tests := []struct {
		name           string
		version        string
		scope          string
		wantConstraint string
		wantProfile    string
		wantCode       int
		wantStatus     model.DrillStatus
	}{
		{name: "selected backup below floor", version: "3.0.7", wantConstraint: ">=3.0.8,<4.0.0", wantProfile: "wal_verify.selected_backup", wantCode: 1, wantStatus: model.DrillStatusFailed},
		{name: "selected backup floor", version: "3.0.8", scope: "selected_backup", wantConstraint: ">=3.0.8,<4.0.0", wantProfile: "wal_verify.selected_backup", wantStatus: model.DrillStatusPassed},
		{name: "selected backup future major", version: "4.0.0", scope: "selected_backup", wantConstraint: ">=3.0.8,<4.0.0", wantProfile: "wal_verify.selected_backup", wantCode: 1, wantStatus: model.DrillStatusFailed},
		{name: "current cluster floor", version: "3.0.7", scope: "current_cluster", wantConstraint: ">=3.0.7,<4.0.0", wantProfile: "wal_verify.current_cluster", wantStatus: model.DrillStatusPassed},
		{name: "current cluster below floor", version: "3.0.6", scope: "current_cluster", wantConstraint: ">=3.0.7,<4.0.0", wantProfile: "wal_verify.current_cluster", wantCode: 1, wantStatus: model.DrillStatusFailed},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			walgPath := filepath.Join(dir, "wal-g")
			postgresPath := filepath.Join(dir, "postgres")
			psqlPath := filepath.Join(dir, "psql")
			configPath := filepath.Join(dir, "pgdrill.yaml")
			writeExecutable(t, walgPath, "#!/bin/sh\n"+
				"[ \"$1\" = \"--version\" ] || exit 64\n"+
				"printf '%s\\n' 'wal-g version v"+test.version+" fixture PostgreSQL'\n")
			writeExecutable(t, postgresPath, "#!/bin/sh\nprintf '%s\\n' 'postgres (PostgreSQL) 18.4'\n")
			writeExecutable(t, psqlPath, "#!/bin/sh\nprintf '%s\\n' 'psql (PostgreSQL) 18.4'\n")
			scopeConfig := ""
			if test.scope != "" {
				scopeConfig = "    scope: " + test.scope + "\n"
			}
			writeFile(t, configPath, `
provider:
  type: wal-g
  binary: `+walgPath+`
  wal_verify:
    enabled: true
`+scopeConfig+`target:
  type: local
  work_dir: `+filepath.Join(dir, "restore")+`
  postgres_binary: `+postgresPath+`
  psql_binary: `+psqlPath+`
probes:
  - type: sql
    binary: `+psqlPath+`
    query: SELECT 1
`)

			var stdout, stderr bytes.Buffer
			code := run([]string{"doctor", "-f", configPath, "-format", "json"}, &stdout, &stderr)
			if code != test.wantCode {
				t.Fatalf("doctor exit code = %d, want %d: stdout=%s stderr=%s", code, test.wantCode, stdout.String(), stderr.String())
			}
			var result preflight.Result
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatalf("parse doctor output: %v\n%s", err, stdout.String())
			}
			if result.Status != test.wantStatus {
				t.Fatalf("doctor status = %q, want %q: %#v", result.Status, test.wantStatus, result)
			}
			var walgCheck *model.Check
			for index := range result.Checks {
				if result.Checks[index].Name == "tool.wal-g" {
					walgCheck = &result.Checks[index]
					break
				}
			}
			if walgCheck == nil {
				t.Fatalf("doctor result has no WAL-G check: %#v", result.Checks)
			}
			if got := walgCheck.Attributes["version_constraint"]; got != test.wantConstraint {
				t.Fatalf("WAL-G version constraint = %q, want %q", got, test.wantConstraint)
			}
			if got := walgCheck.Attributes["version_profile"]; got != test.wantProfile {
				t.Fatalf("WAL-G version profile = %q, want %q", got, test.wantProfile)
			}
			if got := walgCheck.Attributes["normalized_version"]; got != test.version {
				t.Fatalf("normalized WAL-G version = %q, want %q", got, test.version)
			}
		})
	}
}

func TestDoctorCommandRequiresProviderForLocalDrill(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "pgdrill.yaml")
	writeFile(t, configPath, `
target:
  type: local
  work_dir: /tmp/pgdrill
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"doctor", "-f", configPath}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "provider.type is required") {
		t.Fatalf("expected local provider validation, code=%d stderr=%s", code, stderr.String())
	}
}

func TestDoctorCommandRejectsNonEmptyLocalWorkDirBeforeNativePreflight(t *testing.T) {
	dir := t.TempDir()
	workDir := filepath.Join(dir, "restore")
	if err := os.Mkdir(workDir, 0o700); err != nil {
		t.Fatalf("create workdir: %v", err)
	}
	writeFile(t, filepath.Join(workDir, "important.txt"), "keep\n")
	invokedPath := filepath.Join(dir, "native-invoked")
	nativePath := filepath.Join(dir, "native")
	writeExecutable(t, nativePath, `#!/bin/sh
printf 'invoked\n' > "`+invokedPath+`"
exit 0
`)
	configPath := filepath.Join(dir, "pgdrill.yaml")
	writeFile(t, configPath, `
provider:
  type: wal-g
  binary: `+nativePath+`
target:
  type: local
  work_dir: `+workDir+`
  postgres_binary: `+nativePath+`
probes:
  - type: pg_isready
    binary: `+nativePath+`
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"doctor", "-f", configPath}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "work_dir must be empty") {
		t.Fatalf("expected read-only target validation, code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(invokedPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("doctor ran native preflight before target validation, stat err=%v", err)
	}
}

func TestCommandsRejectInvalidProbeBeforeNativePreflight(t *testing.T) {
	tests := []struct {
		name string
		args func(string) []string
	}{
		{name: "run", args: func(path string) []string { return []string{"run", "-f", path} }},
		{name: "doctor", args: func(path string) []string { return []string{"doctor", "-f", path} }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			invokedPath := filepath.Join(dir, "native-invoked")
			nativePath := filepath.Join(dir, "native")
			writeExecutable(t, nativePath, `#!/bin/sh
printf 'invoked\n' > "`+invokedPath+`"
exit 0
`)
			configPath := filepath.Join(dir, "pgdrill.yaml")
			writeFile(t, configPath, `
provider:
  type: wal-g
  binary: `+nativePath+`
target:
  type: local
  work_dir: `+filepath.Join(dir, "restore")+`
  postgres_binary: `+nativePath+`
probes:
  - type: pg_dump
    binary: `+nativePath+`
    mode: custom
report:
  path: `+filepath.Join(dir, "report.json")+`
`)

			var stdout, stderr bytes.Buffer
			code := run(tt.args(configPath), &stdout, &stderr)
			if code != 1 || !strings.Contains(stderr.String(), `unsupported pg_dump mode "custom"`) {
				t.Fatalf("expected semantic config failure, code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
			}
			if _, err := os.Stat(invokedPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("native command ran before semantic validation, stat err=%v", err)
			}
		})
	}
}

func TestDoctorCommandReturnsInterruptedExitCode(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "pgdrill.yaml")
	writeFile(t, configPath, `
target:
  type: kubernetes
`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var stdout, stderr bytes.Buffer
	code := runContext(ctx, []string{"doctor", "-f", configPath, "-format", "json"}, &stdout, &stderr)
	if code != exitCodeInterrupted {
		t.Fatalf("expected interrupted exit code, got %d: %s", code, stderr.String())
	}
	var result preflight.Result
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("parse doctor output: %v\n%s", err, stdout.String())
	}
	if result.Status != model.DrillStatusAborted || len(result.Checks) != 0 {
		t.Fatalf("unexpected aborted doctor result %#v", result)
	}
}

func TestCatalogListCommandJSON(t *testing.T) {
	dir := t.TempDir()
	walgPath := filepath.Join(dir, "wal-g")
	configPath := filepath.Join(dir, "pgdrill.yaml")

	writeExecutable(t, walgPath, `#!/bin/sh
if [ "$1" != "backup-list" ] || [ "$2" != "--detail" ] || [ "$3" != "--json" ]; then
  echo "unexpected args: $*" >&2
  exit 64
fi
cat <<'JSON'
[
  {
    "name": "base_00000001000000000000007F",
    "start_time": "2026-07-06T01:02:03Z",
    "finish_time": "2026-07-06T01:03:03Z",
    "wal_segment_backup_start": "00000001000000000000007F",
    "pg_version": 160005
  }
]
JSON
`)

	writeFile(t, configPath, `
cluster:
  name: test-main
provider:
  type: wal-g
  binary: `+walgPath+`
target:
  type: local
  work_dir: `+dir+`
recovery:
  target: latest
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"catalog", "list", "-f", configPath, "-format", "json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d: %s", code, stderr.String())
	}

	var output catalogListOutput
	if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
		t.Fatalf("parse catalog output: %v\n%s", err, stdout.String())
	}
	if output.Cluster != "test-main" {
		t.Fatalf("unexpected cluster %q", output.Cluster)
	}
	if output.Provider != model.ProviderWALG {
		t.Fatalf("unexpected provider %q", output.Provider)
	}
	if output.BackupCount != 1 || len(output.Backups) != 1 {
		t.Fatalf("unexpected backups: count=%d backups=%#v", output.BackupCount, output.Backups)
	}
	if output.Backups[0].ID != "wal-g:base_00000001000000000000007F" {
		t.Fatalf("unexpected backup id %q", output.Backups[0].ID)
	}
	if len(output.Evidence) != 0 {
		t.Fatalf("expected evidence to be omitted by default, got %#v", output.Evidence)
	}
	var text bytes.Buffer
	if err := writeCatalogListText(&text, output); err != nil {
		t.Fatalf("format catalog list: %v", err)
	}
	for _, want := range []string{
		"PROVIDER",
		"wal-g:base_00000001000000000000007F",
		"2026-07-06T01:02:03Z",
	} {
		if !strings.Contains(text.String(), want) {
			t.Fatalf("catalog list text missing %q:\n%s", want, text.String())
		}
	}
}

func TestCatalogListRejectsDuplicateCanonicalBackupID(t *testing.T) {
	dir := t.TempDir()
	walgPath := filepath.Join(dir, "wal-g")
	configPath := filepath.Join(dir, "pgdrill.yaml")
	writeExecutable(t, walgPath, `#!/bin/sh
cat <<'JSON'
[
  {"name":"base_duplicate","start_time":"2026-07-06T01:02:03Z"},
  {"name":"base_duplicate","start_time":"2026-07-06T01:02:03Z"}
]
JSON
`)
	writeFile(t, configPath, `
provider:
  type: wal-g
  binary: `+walgPath+`
target:
  type: local
  work_dir: `+dir+`
`)

	var stdout, stderr bytes.Buffer
	code := run(
		[]string{"catalog", "list", "-f", configPath, "-format", "json"},
		&stdout,
		&stderr,
	)
	if code != 1 || !strings.Contains(stderr.String(), "duplicate backup id") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("invalid canonical catalog was emitted: %s", stdout.String())
	}
}

func TestCatalogListCommandSupportsBarman24RecoveryOnlyProfile(t *testing.T) {
	dir := t.TempDir()
	barmanPath := filepath.Join(dir, "barman")
	configPath := filepath.Join(dir, "pgdrill.yaml")

	writeExecutable(t, barmanPath, `#!/bin/sh
if [ "$1" != "list-backup" ] || [ "$2" != "legacy-demo" ] || [ "$#" -ne 2 ]; then
  echo "unexpected args: $*" >&2
  exit 64
fi
cat <<'TEXT'
legacy-demo 20260103T040002 - Sat Jan  3 01:05:38 2026 - Size: 12.3 GiB - WAL Size: 0 B
legacy-demo 20260102T040002 - Fri Jan  2 01:05:30 2026 - Size: 12.1 GiB - WAL Size: 0 B
TEXT
`)

	writeFile(t, configPath, `
cluster:
  name: legacy-demo
provider:
  type: barman
  binary: `+barmanPath+`
  server: legacy-demo
  barman_profile: legacy_2_4_recovery_only
  barman_list_time_zone: UTC
target:
  type: local
recovery:
  target: latest
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"catalog", "list", "-f", configPath, "-format", "json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d: %s", code, stderr.String())
	}

	var output catalogListOutput
	if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
		t.Fatalf("parse catalog output: %v\n%s", err, stdout.String())
	}
	if output.Provider != model.ProviderBarman || output.BackupCount != 2 {
		t.Fatalf("unexpected catalog output %#v", output)
	}
	backup := output.Backups[0]
	if backup.ID != "barman:legacy-demo/20260103T040002" || backup.FinishedAt == nil ||
		backup.FinishedAt.UTC().Format(time.RFC3339) != "2026-01-03T01:05:38Z" {
		t.Fatalf("unexpected legacy backup %#v", backup)
	}
}

func TestCatalogListCommandJSONPgBackRest(t *testing.T) {
	dir := t.TempDir()
	pgBackRestPath := filepath.Join(dir, "pgbackrest")
	configPath := filepath.Join(dir, "pgdrill.yaml")

	writeExecutable(t, pgBackRestPath, `#!/bin/sh
if [ "$1" != "--config=/etc/pgbackrest.conf" ] || [ "$2" != "--stanza=main" ] || [ "$3" != "--repo=1" ] || [ "$4" != "info" ] || [ "$5" != "--output=json" ]; then
  echo "unexpected args: $*" >&2
  exit 64
fi
cat <<'JSON'
[
  {
    "name": "main",
    "status": {"code": 0, "message": "ok"},
    "db": [{"id": 1, "system-id": 73924987654321, "version": "16"}],
    "backup": [
      {
        "label": "20240502-030405F",
        "type": "full",
        "error": false,
        "database": {"id": 1, "repo-key": 1},
        "archive": {"start": "0000000100000000000000A1", "stop": "0000000100000000000000A2"},
        "lsn": {"start": "0/A1000028", "stop": "0/A2000028"},
        "timestamp": {"start": 1714619045, "stop": 1714619645}
      }
    ]
  }
]
JSON
`)

	writeFile(t, configPath, `
cluster:
  name: test-main
provider:
  type: pgbackrest
  binary: `+pgBackRestPath+`
  config_path: /etc/pgbackrest.conf
  stanza: main
  repo: "1"
target:
  type: local
  work_dir: `+dir+`
recovery:
  target: latest
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"catalog", "list", "-f", configPath, "-format", "json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d: %s", code, stderr.String())
	}

	var output catalogListOutput
	if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
		t.Fatalf("parse catalog output: %v\n%s", err, stdout.String())
	}
	if output.Provider != model.ProviderPGBackRest {
		t.Fatalf("unexpected provider %q", output.Provider)
	}
	if output.BackupCount != 1 || len(output.Backups) != 1 {
		t.Fatalf("unexpected backups: count=%d backups=%#v", output.BackupCount, output.Backups)
	}
	if output.Backups[0].ID != "pgbackrest:main/20240502-030405F" {
		t.Fatalf("unexpected backup id %q", output.Backups[0].ID)
	}
	if output.Backups[0].PostgreSQLVersion != "16" {
		t.Fatalf("unexpected postgres version %q", output.Backups[0].PostgreSQLVersion)
	}
}

func TestCatalogListRequiresConfig(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"catalog", "list"}, &stdout, &stderr)

	if code != 2 {
		t.Fatalf("expected exit code 2, got %d", code)
	}
	if got := stderr.String(); !strings.Contains(got, "requires -f or -config") {
		t.Fatalf("expected missing config error, got: %s", got)
	}
}

func TestReportShowJSONPreservesLegacyReaderCompatibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-report.json")
	writeFile(t, path, `{
  "schema_version": "pgdrill.report/v1alpha1",
  "id": "legacy-failed",
  "target": {"type": "local"},
  "recovery_target": {"type": "latest"},
  "started_at": "2026-07-20T11:59:00Z",
  "finished_at": "2026-07-20T12:00:00Z",
  "status": "failed",
  "failure": {"stage": "backup_selection", "message": "no backup"}
}`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"report", "show", "-format", "json", path}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, stderr.String())
	}
	decoded, err := report.ReadJSON(bytes.NewReader(stdout.Bytes()))
	if err != nil {
		t.Fatalf("ReadJSON(re-encoded legacy report) error = %v\n%s", err, stdout.String())
	}
	if decoded.SchemaVersion != model.LegacyReportSchemaVersion || decoded.ID != "legacy-failed" {
		t.Fatalf("unexpected re-encoded report %#v", decoded)
	}
}

func TestTargetManifestCommandRendersCNPGManifest(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "pgdrill.yaml")
	writeFile(t, configPath, `
cluster:
  name: source-db
target:
  type: kubernetes
  labels:
    env: demo
  kubernetes:
    namespace: pgdrill-demo
  cnpg:
    source_cluster: source-db
    backup_name: source-db-backup-20260707
    image_name: ghcr.io/cloudnative-pg/postgresql:16
    storage_size: 20Gi
    cpu_request: 500m
    memory_request: 1Gi
    node_label_key: node-role.kubernetes.io/database
    node_label_value: "true"
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"target", "manifest", "-f", configPath, "-drill-id", "drill-1"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d: %s", code, stderr.String())
	}

	var manifest map[string]any
	if err := yaml.Unmarshal(stdout.Bytes(), &manifest); err != nil {
		t.Fatalf("parse manifest yaml: %v\n%s", err, stdout.String())
	}

	metadata := requireMap(t, manifest["metadata"])
	spec := requireMap(t, manifest["spec"])
	labels := requireMap(t, metadata["labels"])
	bootstrap := requireMap(t, spec["bootstrap"])
	recovery := requireMap(t, bootstrap["recovery"])
	backup := requireMap(t, recovery["backup"])
	storage := requireMap(t, spec["storage"])
	resources := requireMap(t, spec["resources"])
	requests := requireMap(t, resources["requests"])

	if manifest["apiVersion"] != "postgresql.cnpg.io/v1" || manifest["kind"] != "Cluster" {
		t.Fatalf("unexpected manifest identity %#v", manifest)
	}
	if metadata["namespace"] != "pgdrill-demo" {
		t.Fatalf("unexpected metadata %#v", metadata)
	}
	name, ok := metadata["name"].(string)
	if !ok || !strings.HasPrefix(name, "verify-source-db-") {
		t.Fatalf("unexpected generated name %#v", metadata["name"])
	}
	if labels["app.kubernetes.io/managed-by"] != "pgdrill" || labels["env"] != "demo" {
		t.Fatalf("unexpected labels %#v", labels)
	}
	if spec["imageName"] != "ghcr.io/cloudnative-pg/postgresql:16" {
		t.Fatalf("unexpected image name %#v", spec["imageName"])
	}
	if backup["name"] != "source-db-backup-20260707" {
		t.Fatalf("unexpected recovery backup %#v", backup)
	}
	if storage["size"] != "20Gi" {
		t.Fatalf("unexpected storage %#v", storage)
	}
	if requests["cpu"] != "500m" || requests["memory"] != "1Gi" {
		t.Fatalf("unexpected requests %#v", requests)
	}
	if !strings.Contains(stdout.String(), "node-role.kubernetes.io/database") {
		t.Fatalf("expected node affinity in manifest:\n%s", stdout.String())
	}
}

func TestTargetManifestCommandDiscoversCNPGInputs(t *testing.T) {
	dir := t.TempDir()
	kubectlPath := filepath.Join(dir, "kubectl")
	configPath := filepath.Join(dir, "pgdrill.yaml")

	writeExecutable(t, kubectlPath, `#!/bin/sh
case "$*" in
  *"get backups.postgresql.cnpg.io -o json"*)
    cat <<'JSON'
{
  "items": [
    {
      "metadata": {"name": "source-db-old", "creationTimestamp": "2026-07-06T01:00:00Z"},
      "spec": {"cluster": {"name": "source-db"}},
      "status": {"phase": "completed"}
    },
    {
      "metadata": {"name": "source-db-new", "creationTimestamp": "2026-07-07T01:00:00Z"},
      "spec": {"cluster": {"name": "source-db"}},
      "status": {"phase": "completed"}
    }
  ]
}
JSON
    ;;
  *"get cluster.postgresql.cnpg.io source-db -o json"*)
    cat <<'JSON'
{"spec":{"imageName":"ghcr.io/cloudnative-pg/postgresql:16.4"}}
JSON
    ;;
  *)
    echo "unexpected kubectl args: $*" >&2
    exit 64
    ;;
esac
`)
	writeFile(t, configPath, `
cluster:
  name: source-db
target:
  type: kubernetes
  kubernetes:
    namespace: pgdrill-demo
    kubectl_binary: `+kubectlPath+`
  cnpg:
    source_cluster: source-db
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"target", "manifest", "-f", configPath, "-discover", "-drill-id", "drill-1"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d: %s", code, stderr.String())
	}

	var manifest map[string]any
	if err := yaml.Unmarshal(stdout.Bytes(), &manifest); err != nil {
		t.Fatalf("parse manifest yaml: %v\n%s", err, stdout.String())
	}

	spec := requireMap(t, manifest["spec"])
	bootstrap := requireMap(t, spec["bootstrap"])
	recovery := requireMap(t, bootstrap["recovery"])
	backup := requireMap(t, recovery["backup"])
	if backup["name"] != "source-db-new" {
		t.Fatalf("unexpected discovered backup %#v", backup)
	}
	if spec["imageName"] != "ghcr.io/cloudnative-pg/postgresql:16.4" {
		t.Fatalf("unexpected discovered image %#v", spec["imageName"])
	}
}

func TestTargetVerifyRequiresCreateConfirmation(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"target", "verify", "-f", "pgdrill.yaml"}, &stdout, &stderr)

	if code != 2 {
		t.Fatalf("expected exit code 2, got %d", code)
	}
	if got := stderr.String(); !strings.Contains(got, "requires -confirm-create") {
		t.Fatalf("expected confirmation error, got: %s", got)
	}
}

func TestTargetVerifyCommandRunsCNPGLifecycleAndProbes(t *testing.T) {
	dir := t.TempDir()
	kubectlPath := filepath.Join(dir, "kubectl")
	configPath := filepath.Join(dir, "pgdrill.yaml")
	reportPath := filepath.Join(dir, "cnpg-report.json")
	clusterStatePath := filepath.Join(dir, "cnpg-cluster-created")
	manifestStatePath := filepath.Join(dir, "cnpg-created-manifest.yaml")

	writeExecutable(t, kubectlPath, `#!/bin/sh
cluster_state='`+clusterStatePath+`'
manifest_state='`+manifestStatePath+`'
case "$*" in
  "version --client --output=json")
    echo '{"clientVersion":{"gitVersion":"v1.34.1"}}'
    ;;
  *" get backups.postgresql.cnpg.io -o json"*)
    cat <<'JSON'
{"items":[{"metadata":{"name":"source-db-backup-20260707","creationTimestamp":"2026-07-07T01:00:00Z"},"spec":{"cluster":{"name":"source-db"}},"status":{"phase":"completed"}}]}
JSON
    ;;
  *" get cluster.postgresql.cnpg.io source-db -o json"*)
    echo '{"spec":{"imageName":"ghcr.io/cloudnative-pg/postgresql:16"}}'
    ;;
	  *" create -f -"*)
	    manifest="$(cat)"
	    case "$manifest" in
	      *"name: source-db-backup-20260707"*)
	        printf '%s\n' "$manifest" > "$manifest_state"
	        touch "$cluster_state"
	        exit 0
	        ;;
	      *) echo "manifest did not contain expected backup" >&2; exit 64 ;;
	    esac
    ;;
  *" get pods -l cnpg.io/cluster=verify-source-db-test,cnpg.io/jobRole=full-recovery,pgdrill.io/ownership-id="*" -o json"*)
    cat <<'JSON'
{"items":[]}
JSON
    ;;
  *" get pod verify-source-db-test-1 --ignore-not-found=true -o json"*)
    contract_digest="$(awk '$1 == "pgdrill.io/recovery-contract-sha256:" { print $2; exit }' "$manifest_state")"
    ownership_id="$(awk '$1 == "pgdrill.io/ownership-id:" { print $2; exit }' "$manifest_state")"
    printf '%s\n' '{"metadata":{"name":"verify-source-db-test-1","uid":"pod-uid-1","labels":{"cnpg.io/cluster":"verify-source-db-test","pgdrill.io/ownership-id":"'"$ownership_id"'"},"annotations":{"cnpg.io/operatorVersion":"1.26.3","pgdrill.io/recovery-contract-sha256":"'"$contract_digest"'"},"ownerReferences":[{"apiVersion":"postgresql.cnpg.io/v1","kind":"Cluster","name":"verify-source-db-test","uid":"cluster-uid-1"}]},"status":{"conditions":[{"type":"Ready","status":"True"}]}}'
    ;;
  *" exec verify-source-db-test-1 -c postgres -- postgres --version"*)
    echo "postgres (PostgreSQL) 16.4"
    ;;
  *" exec verify-source-db-test-1 -c postgres -- /usr/local/bin/psql --version"*)
    echo "psql (PostgreSQL) 16.4"
    ;;
  *"pgdrill.recovery-observation/v2"*)
    cat <<'JSON'
{"schema_version":"pgdrill.recovery-observation/v2","in_recovery":false,"replay_paused":false,"replay_pause_state":"not paused","recovery_target":"","recovery_target_time":"","recovery_target_lsn":"","recovery_target_xid":"","recovery_target_name":"","recovery_target_timeline":"latest","recovery_target_inclusive":"on","recovery_target_action":"pause"}
JSON
    ;;
  *" exec verify-source-db-test-1 -c postgres -- /usr/local/bin/psql -X -v ON_ERROR_STOP=1 -d host=/controller/run dbname=postgres user=postgres -c select 1"*)
    echo "1"
    ;;
  *" get cluster.postgresql.cnpg.io verify-source-db-test -o yaml"*)
    echo "kind: Cluster"
    ;;
  *" get pods -l cnpg.io/cluster=verify-source-db-test -o wide"*)
    echo "verify-source-db-test-1 Running"
    ;;
  *" describe pod verify-source-db-test-1"*)
    echo "pod description"
    ;;
  *" get pvc -l cnpg.io/cluster=verify-source-db-test -o wide"*)
    echo "verify-source-db-test-1 pvc"
    ;;
  *" get events --sort-by=.metadata.creationTimestamp"*)
    echo "Normal Ready"
    ;;
  *" describe job/verify-source-db-test-1-full-recovery"*)
    echo "full recovery job description"
    ;;
  *" logs job/verify-source-db-test-1-full-recovery --timestamps --tail=25"*)
    echo "full recovery complete"
    ;;
  *" logs job/verify-source-db-test-1-full-recovery -c bootstrap-controller --timestamps --tail=25"*)
    echo "full recovery bootstrap complete"
    ;;
  *" logs verify-source-db-test-1 -c postgres --timestamps --tail=25"*)
    echo "postgres ready"
    ;;
  *" logs verify-source-db-test-1 -c bootstrap-controller --timestamps --tail=25"*)
    echo "postgres bootstrap ready"
    ;;
	  *" delete --raw=/apis/postgresql.cnpg.io/v1/namespaces/pgdrill-demo/clusters/verify-source-db-test -f -"*)
	    rm -f "$cluster_state"
	    echo "cluster deleted"
	    ;;
	  *" wait --for=delete cluster.postgresql.cnpg.io/verify-source-db-test --timeout=5s"*)
	    echo "cluster deletion observed"
	    ;;
	  *" get cluster.postgresql.cnpg.io -l pgdrill.io/ownership-id="*" -o json"*)
	    if [ -f "$cluster_state" ]; then
	      contract_digest="$(awk '$1 == "pgdrill.io/recovery-contract-sha256:" { print $2; exit }' "$manifest_state")"
	      printf '%s\n' '{"items":[{"metadata":{"name":"verify-source-db-test","uid":"cluster-uid-1","annotations":{"pgdrill.io/recovery-contract-sha256":"'"$contract_digest"'"}}}]}'
	    else
	      echo '{"items":[]}'
	    fi
	    ;;
  *" delete pvc -l cnpg.io/cluster=verify-source-db-test,pgdrill.io/ownership-id="*" --ignore-not-found=true --wait=true --timeout=5s"*)
    echo "pvc deleted"
    ;;
  *" get pvc -l cnpg.io/cluster=verify-source-db-test,pgdrill.io/ownership-id="*" -o json"*)
    echo '{"items":[]}'
    ;;
  *)
    echo "unexpected kubectl args: $*" >&2
    exit 64
    ;;
esac
`)
	writeFile(t, configPath, `
cluster:
  name: source-db
provider:
  type: wal-g
target:
  type: kubernetes
  psql_binary: /usr/local/bin/psql
  labels:
    env: demo
  kubernetes:
    namespace: pgdrill-demo
    kubectl_binary: `+kubectlPath+`
    command_timeout: 5s
    wait_timeout: 5s
    cleanup_pvc: true
    capture_logs: true
    events_tail: 10
    postgres_log_tail: 25
  cnpg:
    source_cluster: source-db
    verify_cluster_name: verify-source-db-test
probes:
  - type: sql
    name: select_1
    binary: /usr/local/bin/psql
    query: "select 1"
    timeout: 5s
report:
  format: json
  path: `+reportPath+`
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"target", "verify", "-f", configPath, "-discover", "-confirm-create", "-drill-id", "cnpg-drill-1"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if output := stdout.String(); !strings.Contains(output, "Status       passed") || !strings.Contains(output, "Report       "+reportPath) {
		t.Fatalf("unexpected verify summary:\n%s", output)
	}

	result, err := report.ReadJSONFile(reportPath)
	if err != nil {
		t.Fatalf("read report: %v", err)
	}
	if result.ID != "cnpg-drill-1" || result.Status != model.DrillStatusPassed {
		t.Fatalf("unexpected result id/status %#v", result)
	}
	if result.Cluster != "source-db" || !strings.Contains(stdout.String(), "Cluster      source-db") {
		t.Fatalf("expected configured cluster in report and summary: cluster=%q summary=%s", result.Cluster, stdout.String())
	}
	if result.SchemaVersion != model.CurrentReportSchemaVersion {
		t.Fatalf("unexpected report schema version %q", result.SchemaVersion)
	}
	if result.Backup.ID != "cnpg:source-db-backup-20260707" {
		t.Fatalf("unexpected backup %#v", result.Backup)
	}
	if result.Provider != "" || result.Backup.Provider != "" {
		t.Fatalf("target verification must not claim its unused configured provider: %#v", result)
	}
	if !hasCheckNamed(result.Checks, "cnpg-instance-ready", model.CheckStatusPassed) {
		t.Fatalf("expected cnpg readiness check, got %#v", result.Checks)
	}
	if !hasCheck(result.Checks, model.ProbeSQL, model.CheckStatusPassed) {
		t.Fatalf("expected sql probe check, got %#v", result.Checks)
	}
	for _, name := range []string{"tool.kubectl", "tool.postgres", "tool.psql"} {
		if !hasCheckNamed(result.Checks, name, model.CheckStatusPassed) {
			t.Fatalf("expected passed preflight check %q, got %#v", name, result.Checks)
		}
	}
	for _, operation := range []string{
		"kubectl-discover-cnpg-backups",
		"kubectl-discover-cnpg-source-image",
		"cnpg-manifest-render",
		"kubectl-create-cluster",
		"kubectl-check-full-recovery",
		"kubectl-check-instance-ready",
		"kubectl-capture-instance-describe",
		"kubectl-capture-full-recovery-describe",
		"kubectl-capture-full-recovery-bootstrap-log",
		"kubectl-capture-postgres-log",
		"kubectl-capture-postgres-bootstrap-log",
		"kubectl-find-owned-cluster",
		"kubectl-find-owned-pvcs",
		"kubectl-delete-cluster",
		"kubectl-wait-cluster-delete",
	} {
		if !hasEvidenceOperation(result.Evidence, operation) {
			t.Fatalf("expected evidence operation %q, got %#v", operation, result.Evidence)
		}
	}
	if len(result.Artifacts) != 1 || result.Artifacts[0].MediaType != "application/yaml" {
		t.Fatalf("expected one CNPG manifest artifact, got %#v", result.Artifacts)
	}
	manifestArtifact, err := (artifact.DirectoryStore{Path: artifact.PathForReport(reportPath)}).Read(context.Background(), result.Artifacts[0])
	if err != nil {
		t.Fatalf("read persisted CNPG manifest artifact: %v", err)
	}
	if !strings.Contains(string(manifestArtifact), "kind: Cluster") || !strings.Contains(string(manifestArtifact), "source-db-backup-20260707") {
		t.Fatalf("unexpected persisted CNPG manifest:\n%s", manifestArtifact)
	}

	configData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read config for remote preflight failure: %v", err)
	}
	writeFile(t, configPath, strings.ReplaceAll(string(configData), "/usr/local/bin/psql", "/missing/psql"))
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"target", "verify", "-f", configPath, "-discover", "-confirm-create", "-drill-id", "cnpg-drill-preflight-failure"}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected remote preflight failure exit code 1, got %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	result, err = report.ReadJSONFile(reportPath)
	if err != nil {
		t.Fatalf("read remote preflight failure report: %v", err)
	}
	if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != model.DrillStageProbeExecution {
		t.Fatalf("unexpected remote preflight failure result %#v", result)
	}
	if !hasCheckNamed(result.Checks, "tool.psql", model.CheckStatusFailed) {
		t.Fatalf("expected failed restored-target psql preflight, got %#v", result.Checks)
	}
	for _, operation := range []string{
		"kubectl-find-owned-cluster",
		"kubectl-find-owned-pvcs",
		"kubectl-delete-cluster",
		"kubectl-wait-cluster-delete",
	} {
		if !hasEvidenceOperation(result.Evidence, operation) {
			t.Fatalf("expected cleanup evidence %q after remote preflight failure, got %#v", operation, result.Evidence)
		}
	}
}

func TestTargetVerifyWritesDiscoveryFailureReport(t *testing.T) {
	dir := t.TempDir()
	kubectlPath := filepath.Join(dir, "kubectl")
	configPath := filepath.Join(dir, "pgdrill.yaml")
	reportPath := filepath.Join(dir, "cnpg-report.json")

	writeExecutable(t, kubectlPath, `#!/bin/sh
if [ "$*" = "version --client --output=json" ]; then
  echo '{"clientVersion":{"gitVersion":"v1.34.1"}}'
  exit 0
fi
echo "forbidden" >&2
exit 42
`)
	writeFile(t, configPath, `
target:
  type: kubernetes
  kubernetes:
    namespace: pgdrill-demo
    kubectl_binary: `+kubectlPath+`
  cnpg:
    source_cluster: source-db
    image_name: ghcr.io/cloudnative-pg/postgresql:16
probes:
  - type: sql
    query: "select 1"
report:
  format: json
  path: `+reportPath+`
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"target", "verify", "-f", configPath, "-discover", "-confirm-create", "-drill-id", "cnpg-discovery-failure"}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit code 1, got %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "discover target verify inputs") {
		t.Fatalf("expected discovery failure, got %q", stderr.String())
	}

	result, err := report.ReadJSONFile(reportPath)
	if err != nil {
		t.Fatalf("read discovery failure report: %v", err)
	}
	if result.ID != "cnpg-discovery-failure" || result.Status != model.DrillStatusFailed {
		t.Fatalf("unexpected failure result %#v", result)
	}
	if result.Failure == nil || result.Failure.Stage != model.DrillStageTargetDiscovery {
		t.Fatalf("expected target discovery failure, got %#v", result.Failure)
	}
	if !hasCheckNamed(result.Checks, "cnpg-input-discovery", model.CheckStatusFailed) {
		t.Fatalf("expected failed discovery check, got %#v", result.Checks)
	}
	if !hasEvidenceOperation(result.Evidence, "kubectl-discover-cnpg-backups") {
		t.Fatalf("expected discovery command evidence, got %#v", result.Evidence)
	}
	discoveryExitFound := false
	for _, evidence := range result.Evidence {
		if evidence.Attributes["operation"] == "kubectl-discover-cnpg-backups" &&
			evidence.Command != nil && evidence.Command.ExitStatus.ExitCode == 42 {
			discoveryExitFound = true
		}
	}
	if !discoveryExitFound {
		t.Fatalf("expected preflight and structured discovery exit evidence, got %#v", result.Evidence)
	}
}

func TestTargetVerifyWritesAbortedDiscoveryReport(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "pgdrill.yaml")
	reportPath := filepath.Join(dir, "cnpg-report.json")
	writeFile(t, configPath, `
target:
  type: kubernetes
  kubernetes:
    namespace: pgdrill-demo
    kubectl_binary: kubectl
  cnpg:
    source_cluster: source-db
    image_name: ghcr.io/cloudnative-pg/postgresql:16
probes:
  - type: sql
    query: "select 1"
report:
  format: json
  path: `+reportPath+`
`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var stdout, stderr bytes.Buffer
	code := runContext(ctx, []string{"target", "verify", "-f", configPath, "-discover", "-confirm-create", "-drill-id", "cnpg-discovery-aborted"}, &stdout, &stderr)

	if code != exitCodeInterrupted {
		t.Fatalf("expected exit code %d, got %d\nstdout:\n%s\nstderr:\n%s", exitCodeInterrupted, code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "target verify aborted") {
		t.Fatalf("expected aborted message, got %q", stderr.String())
	}
	result, err := report.ReadJSONFile(reportPath)
	if err != nil {
		t.Fatalf("read aborted discovery report: %v", err)
	}
	if result.Status != model.DrillStatusAborted {
		t.Fatalf("expected aborted report, got %#v", result)
	}
	if result.Failure == nil || result.Failure.Stage != model.DrillStageRequestValidation {
		t.Fatalf("expected aborted request validation failure, got %#v", result.Failure)
	}
	if len(result.Evidence) != 1 ||
		result.Evidence[0].Attributes[model.ProofRoleAttribute] != model.ProofRoleBuildIdentity ||
		result.Evidence[0].Command != nil {
		t.Fatalf("context canceled before command start must retain only build identity evidence, got %#v", result.Evidence)
	}
}

func TestRunCommandExecutesWALLocalDrill(t *testing.T) {
	dir := t.TempDir()
	walgPath := filepath.Join(dir, "wal-g")
	pgVerifyBackupPath := filepath.Join(dir, "pg_verifybackup")
	postgresPath := filepath.Join(dir, "postgres")
	pgIsReadyPath := filepath.Join(dir, "pg_isready")
	psqlPath := filepath.Join(dir, "psql")
	pgAMCheckPath := filepath.Join(dir, "pg_amcheck")
	pgDumpPath := filepath.Join(dir, "pg_dump")
	configPath := filepath.Join(dir, "pgdrill.yaml")
	reportPath := filepath.Join(dir, "report.json")
	workDir := filepath.Join(dir, "restore")
	stopFile := filepath.Join(dir, "postgres-stopped")

	writeExecutable(t, walgPath, `#!/bin/sh
case "$1" in
  --version)
    echo "wal-g version v3.0.8 fixture PostgreSQL"
    ;;
  backup-list)
    cat <<'JSON'
[
  {
    "name": "base_00000001000000000000007F",
    "system_identifier": `+cliTestWALGSystemIdentifier+`,
    "start_time": "2026-07-06T01:02:03Z",
    "finish_time": "2026-07-06T01:03:03Z",
    "wal_segment_backup_start": "00000001000000000000007F",
    "pg_version": 160005
  }
]
JSON
    ;;
  backup-fetch)
    mkdir -p "$2"
    printf '16\n' > "$2/PG_VERSION"
    ;;
  wal-verify)
    shift
    if [ "$1" != "--json" ] || [ "$2" != "--backup-name" ] || [ "$3" != "base_00000001000000000000007F" ] || [ "$4" != "integrity" ]; then
      echo "unexpected wal-g wal-verify args: $*" >&2
      exit 64
    fi
    cat <<'JSON'
{"integrity":{"status":"OK","details":[]}}
JSON
    ;;
  *)
    echo "unexpected wal-g args: $*" >&2
    exit 64
    ;;
esac
`)
	writeExecutable(t, pgVerifyBackupPath, `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "pg_verifybackup (PostgreSQL) 16.4"
  exit 0
fi
if [ "$1" != "--exit-on-error" ] || [ "$2" != "--quiet" ]; then
  echo "unexpected pg_verifybackup args: $*" >&2
  exit 64
fi
last=""
for arg in "$@"; do last="$arg"; done
if [ "$last" != "$PGDRILL_EXPECT_DATA_DIR" ]; then
  echo "unexpected pg_verifybackup data dir: $last" >&2
  exit 64
fi
exit 0
`)
	writeExecutable(t, postgresPath, `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "postgres (PostgreSQL) 16.4"
  exit 0
fi
data_dir=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -D) data_dir="$2"; shift 2 ;;
    *) shift ;;
  esac
done
printf '%s\n' "$$" "$data_dir" 0 15432 127.0.0.1 127.0.0.1 '0 0' ready > "$data_dir/postmaster.pid"
trap 'rm -f "$data_dir/postmaster.pid"; echo stopped > "$PGDRILL_STOP_FILE"; exit 0' TERM
while true; do sleep 1; done
`)
	writeExecutable(t, pgIsReadyPath, `#!/bin/sh
if [ "$1" = "--version" ]; then echo "pg_isready (PostgreSQL) 16.4"; fi
exit 0
`)
	writeExecutable(t, psqlPath, `#!/bin/sh
case "$*" in
  "--version") echo "psql (PostgreSQL) 16.4" ;;
  *"pg_catalog.pg_control_system()"*"current_setting('data_directory')"*"pg_catalog.inet_server_port()"*"pgdrill.recovery-observation/v2"*)
    printf '%s\n' '{"system_identifier":"`+cliTestWALGSystemIdentifier+`","data_directory":"'"$PGDRILL_EXPECT_DATA_DIR"'","port":"15432","schema_version":"pgdrill.recovery-observation/v2","in_recovery":false,"replay_paused":false,"replay_pause_state":"not paused","recovery_target":"","recovery_target_time":"","recovery_target_lsn":"","recovery_target_xid":"","recovery_target_name":"","recovery_target_timeline":"latest","recovery_target_inclusive":"on","recovery_target_action":"pause"}'
    ;;
  *"select 1"*) exit 0 ;;
  *) echo "unexpected psql args: $*" >&2; exit 64 ;;
esac
`)
	writeExecutable(t, pgAMCheckPath, `#!/bin/sh
case "$*" in
  "--version") echo "pg_amcheck (PostgreSQL) 16.4" ;;
  *"postgresql://127.0.0.1:15432/postgres?application_name=pgdrill-local-v2&options=-c%20session_preload_libraries%3D%20-c%20local_preload_libraries%3D%20-c%20temp_tablespaces%3D&sslmode=disable"*) exit 0 ;;
  *) echo "unexpected pg_amcheck args: $*" >&2; exit 64 ;;
esac
`)
	writeExecutable(t, pgDumpPath, `#!/bin/sh
case "$*" in
  "--version") echo "pg_dump (PostgreSQL) 16.4" ;;
  *"--schema-only"*) exit 0 ;;
  *) echo "unexpected pg_dump args: $*" >&2; exit 64 ;;
esac
`)
	writeFile(t, configPath, `
cluster:
  name: test-main
provider:
  type: wal-g
  binary: `+walgPath+`
  env:
    WALG_FILE_PREFIX: `+cliTestWALGPrefix+`
  wal_verify:
    enabled: true
restore:
  verify_backup:
    enabled: true
    binary: `+pgVerifyBackupPath+`
    timeout: 5s
    exit_on_error: true
    quiet: true
target:
  type: local
  work_dir: `+workDir+`
  postgres_binary: `+postgresPath+`
  psql_binary: `+psqlPath+`
  postgres_port: 15432
  startup_timeout: 100ms
  shutdown_timeout: 5s
  env:
    PGDRILL_EXPECT_DATA_DIR: `+filepath.Join(workDir, "data")+`
    PGDRILL_STOP_FILE: `+stopFile+`
recovery:
  target: latest
probes:
  - type: pg_isready
    binary: `+pgIsReadyPath+`
    timeout: 5s
  - type: sql
    name: select_1
    binary: `+psqlPath+`
    query: "select 1"
    timeout: 5s
  - type: amcheck
    binary: `+pgAMCheckPath+`
    timeout: 5s
  - type: pg_dump
    binary: `+pgDumpPath+`
    mode: schema
    timeout: 5s
report:
  format: json
  path: `+reportPath+`
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "-f", configPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if output := stdout.String(); !strings.Contains(output, "Status       passed") || !strings.Contains(output, "Report       "+reportPath) {
		t.Fatalf("unexpected run summary:\n%s", output)
	}
	result, err := report.ReadJSONFile(reportPath)
	if err != nil {
		t.Fatalf("read report: %v", err)
	}
	if result.Status != model.DrillStatusPassed {
		t.Fatalf("expected passed report, got %#v", result)
	}
	if result.PGDrillVersion == "" {
		t.Fatal("expected pgdrill version in report")
	}
	for _, name := range []string{"tool.wal-g", "tool.postgres", "tool.pg_verifybackup", "tool.pg_isready", "tool.psql", "tool.pg_amcheck", "tool.pg_dump"} {
		if !hasCheckNamed(result.Checks, name, model.CheckStatusPassed) {
			t.Fatalf("expected passed preflight check %q, got %#v", name, result.Checks)
		}
	}
	if result.Backup.ID != "wal-g:base_00000001000000000000007F" {
		t.Fatalf("unexpected backup %q", result.Backup.ID)
	}
	if result.Backup.SystemIdentifier != cliTestWALGSystemIdentifier ||
		result.Spec == nil || result.Spec.Source.ArchiveDigest != catalog.RepositoryDigest(cliTestWALGEnv()) {
		t.Fatal("WAL-G report did not retain the selected system identifier and repository digest")
	}
	if !hasCheck(result.Checks, model.ProbePGIsReady, model.CheckStatusPassed) {
		t.Fatalf("expected passed pg_isready check, got %#v", result.Checks)
	}
	if !hasCheck(result.Checks, model.ProbeSQL, model.CheckStatusPassed) {
		t.Fatalf("expected passed sql check, got %#v", result.Checks)
	}
	if !hasCheck(result.Checks, model.ProbeAMCheck, model.CheckStatusPassed) {
		t.Fatalf("expected passed amcheck check, got %#v", result.Checks)
	}
	if !hasCheck(result.Checks, model.ProbePGDump, model.CheckStatusPassed) {
		t.Fatalf("expected passed pg_dump check, got %#v", result.Checks)
	}
	if !hasCheckNamed(result.Checks, "wal-g-wal-verify-integrity", model.CheckStatusPassed) {
		t.Fatalf("expected passed wal-g wal-verify check, got %#v", result.Checks)
	}
	if !hasEvidenceKind(result.Evidence, model.EvidenceRuntime) {
		t.Fatalf("expected runtime evidence, got %#v", result.Evidence)
	}
	if !hasEvidenceKind(result.Evidence, model.EvidenceFile) {
		t.Fatalf("expected file evidence, got %#v", result.Evidence)
	}
	if !hasCommandEvidencePath(result.Evidence, pgVerifyBackupPath) {
		t.Fatalf("expected pg_verifybackup command evidence, got %#v", result.Evidence)
	}
	recoveryConfig, err := os.ReadFile(filepath.Join(workDir, "data", "postgresql.auto.conf"))
	if err != nil {
		t.Fatalf("read recovery config: %v", err)
	}
	if !strings.Contains(string(recoveryConfig), "restore_command") || !strings.Contains(string(recoveryConfig), "wal-fetch") {
		t.Fatalf("unexpected recovery config:\n%s", string(recoveryConfig))
	}
	if _, err := os.Stat(filepath.Join(workDir, "data", "recovery.signal")); err != nil {
		t.Fatalf("expected recovery.signal: %v", err)
	}
}

func TestRunCommandExecutesBarmanLocalDrill(t *testing.T) {
	dir := t.TempDir()
	barmanPath := filepath.Join(dir, "barman")
	postgresPath := filepath.Join(dir, "postgres")
	pgIsReadyPath := filepath.Join(dir, "pg_isready")
	psqlPath := filepath.Join(dir, "psql")
	configPath := filepath.Join(dir, "pgdrill.yaml")
	reportPath := filepath.Join(dir, "report.json")
	workDir := filepath.Join(dir, "restore")

	writeExecutable(t, barmanPath, `#!/bin/sh
if [ "$1" = "--config" ]; then
  shift 2
fi
case "$1" in
  --version)
    echo "3.17.0"
    ;;
  --format)
    if [ "$2" != "json" ]; then
      echo "unexpected barman format args: $*" >&2
      exit 64
    fi
    case "$3" in
      list-backups)
        if [ "$4" != "main" ]; then
          echo "unexpected barman list args: $*" >&2
          exit 64
        fi
        cat <<'JSON'
{
  "main": [
    {
    "backup_id": "20240502T030405",
    "server_name": "main",
    "status": "DONE",
    "backup_type": "full",
    "begin_time": "2024-05-02T03:04:05Z",
    "end_time": "2024-05-02T03:14:05Z"
    }
  ]
}
JSON
        ;;
      show-backup)
        if [ "$4" != "main" ] || [ "$5" != "20240502T030405" ]; then
          echo "unexpected barman show-backup args: $*" >&2
          exit 64
        fi
        cat <<'JSON'
{
  "backup_id": "20240502T030405",
  "server_name": "main",
  "status": "DONE",
  "backup_type": "full",
  "begin_wal": "0000000100000000000000A1",
  "end_wal": "0000000100000000000000A2"
}
JSON
        ;;
      *)
        echo "unexpected barman json command: $*" >&2
        exit 64
        ;;
    esac
    ;;
  check)
    if [ "$2" != "main" ]; then
      echo "unexpected barman check args: $*" >&2
      exit 64
    fi
    ;;
  check-backup)
    if [ "$2" != "main" ] || [ "$3" != "20240502T030405" ]; then
      echo "unexpected barman check-backup args: $*" >&2
      exit 64
    fi
    ;;
  verify-backup)
    if [ "$2" != "main" ] || [ "$3" != "20240502T030405" ]; then
      echo "unexpected barman verify-backup args: $*" >&2
      exit 64
    fi
    ;;
  generate-manifest)
    if [ "$2" != "main" ] || [ "$3" != "20240502T030405" ]; then
      echo "unexpected barman generate-manifest args: $*" >&2
      exit 64
    fi
    ;;
  restore)
    dest=""
    for arg in "$@"; do dest="$arg"; done
    mkdir -p "$dest"
    printf '16\n' > "$dest/PG_VERSION"
    ;;
  *)
    echo "unexpected barman args: $*" >&2
    exit 64
    ;;
esac
`)
	writeExecutable(t, postgresPath, `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "postgres (PostgreSQL) 16.4"
  exit 0
fi
data_dir=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -D) data_dir="$2"; shift 2 ;;
    *) shift ;;
  esac
done
echo 'pgdrill[123:startup] LOG:  recovery stopping before commit of transaction 740, time 2026-07-06 01:02:04+00'
echo 'pgdrill[123:startup] LOG:  pausing at the end of recovery'
printf '%s\n' "$$" "$data_dir" 0 15434 127.0.0.1 127.0.0.1 '0 0' ready > "$data_dir/postmaster.pid"
trap 'rm -f "$data_dir/postmaster.pid"; exit 0' TERM
while true; do sleep 1; done
`)
	writeExecutable(t, pgIsReadyPath, `#!/bin/sh
if [ "$1" = "--version" ]; then echo "pg_isready (PostgreSQL) 16.4"; fi
exit 0
`)
	writeExecutable(t, psqlPath, `#!/bin/sh
case "$*" in
  "--version") echo "psql (PostgreSQL) 16.4" ;;
  *"pgdrill.recovery-observation/v2"*)
    echo '{"schema_version":"pgdrill.recovery-observation/v2","in_recovery":true,"replay_paused":true,"replay_pause_state":"paused","recovery_target":"","recovery_target_time":"2026-07-06 01:02:03+00","recovery_target_lsn":"","recovery_target_xid":"","recovery_target_name":"","recovery_target_timeline":"latest","recovery_target_inclusive":"on","recovery_target_action":"pause"}'
    ;;
  *) echo "unexpected psql args: $*" >&2; exit 64 ;;
esac
`)
	writeFile(t, configPath, `
cluster:
  name: test-main
provider:
  type: barman
  binary: `+barmanPath+`
  config_path: /etc/barman.conf
  server: main
  barman_verify_backup:
    enabled: true
  barman_generate_manifest:
    enabled: true
target:
  type: local
  work_dir: `+workDir+`
  postgres_binary: `+postgresPath+`
  psql_binary: `+psqlPath+`
  postgres_port: 15434
  startup_timeout: 100ms
  shutdown_timeout: 5s
recovery:
  target: timestamp
  value: "2026-07-06T01:02:03Z"
  timeline: latest
probes:
  - type: pg_isready
    binary: `+pgIsReadyPath+`
    timeout: 5s
report:
  format: json
  path: `+reportPath+`
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "-f", configPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}

	result, err := report.ReadJSONFile(reportPath)
	if err != nil {
		t.Fatalf("read report: %v", err)
	}
	if result.Status != model.DrillStatusPassed {
		t.Fatalf("expected passed report, got %#v", result)
	}
	for _, name := range []string{"tool.barman", "tool.postgres", "tool.psql", "tool.pg_isready"} {
		if !hasCheckNamed(result.Checks, name, model.CheckStatusPassed) {
			t.Fatalf("expected passed preflight check %q, got %#v", name, result.Checks)
		}
	}
	if result.Provider != model.ProviderBarman {
		t.Fatalf("unexpected provider %q", result.Provider)
	}
	if result.Backup.ID != "barman:main/20240502T030405" {
		t.Fatalf("unexpected backup %q", result.Backup.ID)
	}
	if !hasCheckNamed(result.Checks, "barman-check", model.CheckStatusPassed) {
		t.Fatalf("expected passed barman check, got %#v", result.Checks)
	}
	if !hasCheckNamed(result.Checks, "barman-check-backup", model.CheckStatusPassed) {
		t.Fatalf("expected passed barman check-backup, got %#v", result.Checks)
	}
	if !hasCheckNamed(result.Checks, "barman-show-backup", model.CheckStatusPassed) {
		t.Fatalf("expected passed barman show-backup, got %#v", result.Checks)
	}
	if !hasCheckNamed(result.Checks, "barman-generate-manifest", model.CheckStatusPassed) {
		t.Fatalf("expected passed barman generate-manifest, got %#v", result.Checks)
	}
	if !hasCheckNamed(result.Checks, "barman-verify-backup", model.CheckStatusPassed) {
		t.Fatalf("expected passed barman verify-backup, got %#v", result.Checks)
	}
	if !hasCheck(result.Checks, model.ProbePGIsReady, model.CheckStatusPassed) {
		t.Fatalf("expected passed pg_isready check, got %#v", result.Checks)
	}
}

func TestRunCommandExecutesPgBackRestLocalDrill(t *testing.T) {
	dir := t.TempDir()
	pgBackRestPath := filepath.Join(dir, "pgbackrest")
	postgresPath := filepath.Join(dir, "postgres")
	pgIsReadyPath := filepath.Join(dir, "pg_isready")
	psqlPath := filepath.Join(dir, "psql")
	configPath := filepath.Join(dir, "pgdrill.yaml")
	reportPath := filepath.Join(dir, "report.json")
	workDir := filepath.Join(dir, "restore")

	writeExecutable(t, pgBackRestPath, `#!/bin/sh
while [ $# -gt 0 ]; do
  case "$1" in
    --config=/etc/pgbackrest.conf|--stanza=main|--repo=1)
      shift
      ;;
    *)
      break
      ;;
  esac
done

case "$1" in
  version)
    echo "pgBackRest 2.57.0"
    ;;
  info)
    if [ "$2" != "--output=json" ]; then
      echo "unexpected pgbackrest info args: $*" >&2
      exit 64
    fi
    cat <<'JSON'
[
  {
    "name": "main",
    "status": {"code": 0, "message": "ok"},
    "db": [{"id": 1, "system-id": 73924987654321, "version": "16"}],
    "backup": [
      {
        "label": "20240502-030405F",
        "type": "full",
        "error": false,
        "database": {"id": 1, "repo-key": 1},
        "archive": {"start": "0000000100000000000000A1", "stop": "0000000100000000000000A2"},
        "lsn": {"start": "0/A1000028", "stop": "0/A2000028"},
        "timestamp": {"start": 1714619045, "stop": 1714619645}
      }
    ]
  }
]
JSON
    ;;
  check)
    exit 0
    ;;
  verify)
    set=""
    saw_output=0
    for arg in "$@"; do
      case "$arg" in
        --set=*) set="${arg#--set=}" ;;
        --output=text) saw_output=1 ;;
      esac
    done
    if [ "$set" != "20240502-030405F" ] || [ "$saw_output" != "1" ]; then
      echo "unexpected pgbackrest verify args: $*" >&2
      exit 64
    fi
    ;;
  restore)
    dest=""
    set=""
    saw_reset=0
    saw_type=0
    saw_target=0
    saw_action=0
    for arg in "$@"; do
      case "$arg" in
        --set=*) set="${arg#--set=}" ;;
        --pg1-path=*) dest="${arg#--pg1-path=}" ;;
        --reset-pg1-host) saw_reset=1 ;;
        --type=time) saw_type=1 ;;
        "--target=2026-07-06 01:02:03+00:00") saw_target=1 ;;
        --target-action=pause) saw_action=1 ;;
      esac
    done
    if [ "$set" != "20240502-030405F" ] || [ -z "$dest" ] || [ "$saw_reset" != "1" ] || [ "$saw_type" != "1" ] || [ "$saw_target" != "1" ] || [ "$saw_action" != "1" ]; then
      echo "unexpected pgbackrest restore args: $*" >&2
      exit 64
    fi
    mkdir -p "$dest"
    printf '16\n' > "$dest/PG_VERSION"
    ;;
  *)
    echo "unexpected pgbackrest args: $*" >&2
    exit 64
    ;;
esac
`)
	writeExecutable(t, postgresPath, `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "postgres (PostgreSQL) 16.4"
  exit 0
fi
data_dir=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -D) data_dir="$2"; shift 2 ;;
    *) shift ;;
  esac
done
echo 'pgdrill[123:startup] LOG:  recovery stopping before commit of transaction 740, time 2026-07-06 01:02:04+00'
echo 'pgdrill[123:startup] LOG:  pausing at the end of recovery'
printf '%s\n' "$$" "$data_dir" 0 15435 127.0.0.1 127.0.0.1 '0 0' ready > "$data_dir/postmaster.pid"
trap 'rm -f "$data_dir/postmaster.pid"; exit 0' TERM
while true; do sleep 1; done
`)
	writeExecutable(t, pgIsReadyPath, `#!/bin/sh
if [ "$1" = "--version" ]; then echo "pg_isready (PostgreSQL) 16.4"; fi
exit 0
`)
	writeExecutable(t, psqlPath, `#!/bin/sh
case "$*" in
  "--version") echo "psql (PostgreSQL) 16.4" ;;
  *"pgdrill.recovery-observation/v2"*)
    echo '{"schema_version":"pgdrill.recovery-observation/v2","in_recovery":true,"replay_paused":true,"replay_pause_state":"paused","recovery_target":"","recovery_target_time":"2026-07-06 01:02:03+00","recovery_target_lsn":"","recovery_target_xid":"","recovery_target_name":"","recovery_target_timeline":"latest","recovery_target_inclusive":"on","recovery_target_action":"pause"}'
    ;;
  *) echo "unexpected psql args: $*" >&2; exit 64 ;;
esac
`)
	writeFile(t, configPath, `
cluster:
  name: test-main
provider:
  type: pgbackrest
  binary: `+pgBackRestPath+`
  config_path: /etc/pgbackrest.conf
  stanza: main
  repo: "1"
  pgbackrest_check:
    enabled: true
  pgbackrest_verify:
    enabled: true
target:
  type: local
  work_dir: `+workDir+`
  postgres_binary: `+postgresPath+`
  psql_binary: `+psqlPath+`
  postgres_port: 15435
  startup_timeout: 100ms
  shutdown_timeout: 5s
recovery:
  target: timestamp
  value: "2026-07-06T01:02:03Z"
  timeline: latest
probes:
  - type: pg_isready
    binary: `+pgIsReadyPath+`
    timeout: 5s
report:
  format: json
  path: `+reportPath+`
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "-f", configPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}

	result, err := report.ReadJSONFile(reportPath)
	if err != nil {
		t.Fatalf("read report: %v", err)
	}
	if result.Status != model.DrillStatusPassed {
		t.Fatalf("expected passed report, got %#v", result)
	}
	if result.Cluster != "test-main" || !strings.Contains(stdout.String(), "Cluster      test-main") {
		t.Fatalf("expected configured cluster in report and summary: cluster=%q summary=%s", result.Cluster, stdout.String())
	}
	for _, name := range []string{"tool.pgbackrest", "tool.postgres", "tool.psql", "tool.pg_isready"} {
		if !hasCheckNamed(result.Checks, name, model.CheckStatusPassed) {
			t.Fatalf("expected passed preflight check %q, got %#v", name, result.Checks)
		}
	}
	if result.Provider != model.ProviderPGBackRest {
		t.Fatalf("unexpected provider %q", result.Provider)
	}
	if result.Backup.ID != "pgbackrest:main/20240502-030405F" {
		t.Fatalf("unexpected backup %q", result.Backup.ID)
	}
	if result.RecoveryTarget.Type != model.RecoveryTargetTimestamp ||
		result.RecoveryTarget.Value != "2026-07-06T01:02:03Z" {
		t.Fatalf("unexpected canonical recovery target %#v", result.RecoveryTarget)
	}
	if !hasCheckNamed(result.Checks, "pgbackrest-check", model.CheckStatusPassed) {
		t.Fatalf("expected passed pgbackrest check, got %#v", result.Checks)
	}
	if !hasCheckNamed(result.Checks, "pgbackrest-verify", model.CheckStatusPassed) {
		t.Fatalf("expected passed pgbackrest verify, got %#v", result.Checks)
	}
	if !hasCheck(result.Checks, model.ProbePGIsReady, model.CheckStatusPassed) {
		t.Fatalf("expected passed pg_isready check, got %#v", result.Checks)
	}
}

func TestRunCommandWritesPreflightFailureBeforeCatalogAccess(t *testing.T) {
	dir := t.TempDir()
	const secret = "binary-secret"
	postgresPath := filepath.Join(dir, "postgres")
	pgIsReadyPath := filepath.Join(dir, "pg_isready")
	configPath := filepath.Join(dir, "pgdrill.yaml")
	reportPath := filepath.Join(dir, "report.json")
	writeExecutable(t, postgresPath, `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "postgres (PostgreSQL) 16.4"
  exit 0
fi
exit 64
`)
	writeExecutable(t, pgIsReadyPath, `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "pg_isready (PostgreSQL) 16.4"
  exit 0
fi
exit 64
`)
	writeFile(t, configPath, `
provider:
  type: wal-g
  binary: /definitely/missing/`+secret+`
  redact_values:
    - `+secret+`
target:
  type: local
  work_dir: `+filepath.Join(dir, "restore")+`
  postgres_binary: `+postgresPath+`
probes:
  - type: pg_isready
    binary: `+pgIsReadyPath+`
report:
  format: json
  path: `+reportPath+`
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "-f", configPath}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit code 1, got %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	result, err := report.ReadJSONFile(reportPath)
	if err != nil {
		t.Fatalf("read preflight failure report: %v", err)
	}
	if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != model.DrillStagePreflight {
		t.Fatalf("unexpected preflight failure %#v", result)
	}
	if result.Backup.ID != "" {
		t.Fatalf("preflight must stop before backup selection, got %#v", result.Backup)
	}
	if !hasCheckNamed(result.Checks, "tool.wal-g", model.CheckStatusFailed) || !hasCheckNamed(result.Checks, "tool.postgres", model.CheckStatusPassed) {
		t.Fatalf("expected complete tool outcomes, got %#v", result.Checks)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("encode result: %v", err)
	}
	if strings.Contains(string(encoded), secret) {
		t.Fatalf("preflight report leaked redacted value:\n%s", encoded)
	}
}

func TestRunCommandRejectsIncompatibleBarmanBeforeCatalogAccess(t *testing.T) {
	dir := t.TempDir()
	catalogInvokedPath := filepath.Join(dir, "catalog-invoked")
	barmanPath := filepath.Join(dir, "barman")
	postgresPath := filepath.Join(dir, "postgres")
	psqlPath := filepath.Join(dir, "psql")
	configPath := filepath.Join(dir, "pgdrill.yaml")
	reportPath := filepath.Join(dir, "report.json")
	writeExecutable(t, barmanPath, `#!/bin/sh
if [ "$1" = "--version" ]; then
  printf '%s\n' '3.11.1 Barman by EnterpriseDB'
  exit 0
fi
printf 'invoked\n' > "`+catalogInvokedPath+`"
exit 64
`)
	writeExecutable(t, postgresPath, "#!/bin/sh\nprintf '%s\\n' 'postgres (PostgreSQL) 18.4'\n")
	writeExecutable(t, psqlPath, "#!/bin/sh\nprintf '%s\\n' 'psql (PostgreSQL) 18.4'\n")
	writeFile(t, configPath, `
provider:
  type: barman
  binary: `+barmanPath+`
  server: test-main
target:
  type: local
  work_dir: `+filepath.Join(dir, "restore")+`
  postgres_binary: `+postgresPath+`
  psql_binary: `+psqlPath+`
probes:
  - type: sql
    binary: `+psqlPath+`
    query: SELECT 1
report:
  format: json
  path: `+reportPath+`
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "-f", configPath}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("run exit code = %d, want 1: stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	result, err := report.ReadJSONFile(reportPath)
	if err != nil {
		t.Fatalf("read preflight failure report: %v", err)
	}
	if result.Failure == nil || result.Failure.Stage != model.DrillStagePreflight ||
		!hasCheckNamed(result.Checks, "tool.barman", model.CheckStatusFailed) {
		t.Fatalf("unexpected Barman preflight result %#v", result)
	}
	if result.Backup.ID != "" {
		t.Fatalf("incompatible Barman reached backup selection: %#v", result.Backup)
	}
	if _, err := os.Stat(catalogInvokedPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("incompatible Barman reached catalog command, stat error = %v", err)
	}
}

func TestRunCommandRejectsNonEmptyWorkDirBeforeNativePreflight(t *testing.T) {
	dir := t.TempDir()
	workDir := filepath.Join(dir, "restore")
	if err := os.Mkdir(workDir, 0o700); err != nil {
		t.Fatalf("create existing workdir: %v", err)
	}
	importantPath := filepath.Join(workDir, "important.txt")
	writeFile(t, importantPath, "keep\n")
	invokedPath := filepath.Join(dir, "wal-g-invoked")
	walgPath := filepath.Join(dir, "wal-g")
	writeExecutable(t, walgPath, `#!/bin/sh
printf 'invoked\n' > "`+invokedPath+`"
exit 0
`)
	reportPath := filepath.Join(dir, "report.json")
	configPath := filepath.Join(dir, "pgdrill.yaml")
	writeFile(t, configPath, `
provider:
  type: wal-g
  binary: `+walgPath+`
target:
  type: local
  work_dir: `+workDir+`
  remove_work_dir: true
probes:
  - preset: readiness
report:
  format: json
  path: `+reportPath+`
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "-f", configPath}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit code 1, got %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	result, err := report.ReadJSONFile(reportPath)
	if err != nil {
		t.Fatalf("read target validation report: %v", err)
	}
	if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != model.DrillStageRequestValidation {
		t.Fatalf("unexpected target validation report %#v", result)
	}
	if !strings.Contains(result.Failure.Message, "work_dir must be empty") {
		t.Fatalf("unexpected target validation failure %#v", result.Failure)
	}
	if _, err := os.Stat(invokedPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("native preflight ran before target validation, stat err=%v", err)
	}
	data, err := os.ReadFile(importantPath)
	if err != nil || string(data) != "keep\n" {
		t.Fatalf("existing workdir data changed: data=%q err=%v", data, err)
	}
}

func TestRunCommandRequiresReportPath(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "pgdrill.yaml")
	writeFile(t, configPath, `
provider:
  type: wal-g
target:
  type: local
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "-f", configPath}, &stdout, &stderr)

	if code != 2 {
		t.Fatalf("expected exit code 2, got %d", code)
	}
	if got := stderr.String(); !strings.Contains(got, "requires report.path") {
		t.Fatalf("expected report path error, got: %s", got)
	}
}

func TestRunCommandRequiresProbe(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "pgdrill.yaml")
	writeFile(t, configPath, `
provider:
  type: wal-g
target:
  type: local
  work_dir: `+filepath.Join(dir, "restore")+`
report:
  path: `+filepath.Join(dir, "report.json")+`
`)

	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "-f", configPath}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit code 1, got %d", code)
	}
	if got := stderr.String(); !strings.Contains(got, "at least one probe is required") {
		t.Fatalf("expected probe requirement, got: %s", got)
	}
}

func TestRunCommandWritesAbortedReportForCanceledContext(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "pgdrill.yaml")
	reportPath := filepath.Join(dir, "report.json")
	writeFile(t, configPath, `
provider:
  type: wal-g
target:
  type: local
  work_dir: `+filepath.Join(dir, "restore")+`
probes:
  - preset: readiness
report:
  format: json
  path: `+reportPath+`
`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var stdout, stderr bytes.Buffer
	code := runContext(ctx, []string{"run", "-f", configPath}, &stdout, &stderr)

	if code != exitCodeInterrupted {
		t.Fatalf("expected exit code %d, got %d: %s", exitCodeInterrupted, code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "run aborted") {
		t.Fatalf("expected aborted error, got %q", stderr.String())
	}
	result, err := report.ReadJSONFile(reportPath)
	if err != nil {
		t.Fatalf("read aborted report: %v", err)
	}
	if result.Status != model.DrillStatusAborted {
		t.Fatalf("expected aborted report, got %#v", result)
	}
	if result.Failure == nil || result.Failure.Stage != model.DrillStageRequestValidation {
		t.Fatalf("expected request validation failure, got %#v", result.Failure)
	}
}

func TestReadmeShowsRecordedPITRReport(t *testing.T) {
	root := filepath.Join("..", "..")
	var stdout, stderr bytes.Buffer
	if code := runReportShow([]string{filepath.Join(root, "examples", "pitr-report.json")}, &stdout, &stderr); code != 0 {
		t.Fatalf("report show exit %d: %s", code, &stderr)
	}
	for _, line := range []string{
		"Recovery     timestamp ",
		"timestamp_boundary_replayed  sql         passed ",
	} {
		if !strings.Contains(stdout.String(), line) {
			t.Errorf("sample report does not show %q", line)
		}
	}
	readme, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, after, ok := strings.Cut(string(readme), "```text\n")
	excerpt, _, end := strings.Cut(after, "\n```")
	if !ok || !end || excerpt == "" {
		t.Fatal("README report excerpt is missing")
	}
	for _, line := range strings.Split(excerpt, "\n") {
		if !strings.Contains("\n"+stdout.String(), "\n"+line+"\n") {
			t.Errorf("README excerpt differs from report show: %q", line)
		}
	}
}

func TestReportShowCommandText(t *testing.T) {
	reportPath := filepath.Join(t.TempDir(), "drill.json")
	writeDrillReport(t, reportPath, model.DrillResult{
		ID:             "drill-1",
		PGDrillVersion: "pgdrill v0.1.0-test",
		Cluster:        "production-main",
		Provider:       model.ProviderWALG,
		Backup: model.Backup{
			ID:         "wal-g:base_1",
			Provider:   model.ProviderWALG,
			ProviderID: "base_1",
			Kind:       model.BackupKindFull,
			Status:     model.BackupStatusAvailable,
		},
		Target:         model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: "/tmp/pgdrill/main"},
		RecoveryTarget: model.RecoveryTarget{Type: model.RecoveryTargetLatest},
		StartedAt:      mustTime(t, "2026-07-06T01:02:03Z"),
		FinishedAt:     mustTime(t, "2026-07-06T01:03:03Z"),
		Status:         model.DrillStatusFailed,
		Failure: &model.DrillFailure{
			Stage:   model.DrillStageProbeExecution,
			Message: "one or more probes failed",
		},
		Checks: []model.Check{
			{Name: "catalog", Status: model.CheckStatusPassed},
			{Name: "select_1", Probe: model.ProbeSQL, Status: model.CheckStatusFailed, Message: "query failed\nconnection closed"},
		},
		Evidence: []model.EvidenceRecord{{
			ID:          "evidence-1",
			Kind:        model.EvidenceCheck,
			Source:      "test",
			CollectedAt: mustTime(t, "2026-07-06T01:03:03Z"),
		}},
	})

	var stdout, stderr bytes.Buffer
	code := run([]string{"report", "show", reportPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d: %s", code, stderr.String())
	}

	output := stdout.String()
	for _, expected := range []string{
		model.CurrentReportSchemaVersion,
		"pgdrill      pgdrill v0.1.0-test",
		"ID           drill-1",
		"Attempt      attempt-1",
		"Spec digest  sha256:",
		"Cluster      production-main",
		"Status       failed",
		"Stage        probe_execution",
		"Error        one or more probes failed",
		"Backup       wal-g:base_1",
		"Checks       1 passed, 1 failed",
		"POLICY",
		"not_configured",
		"select_1",
		"query failed connection closed",
	} {
		if !strings.Contains(output, expected) {
			t.Fatalf("expected output to contain %q, got:\n%s", expected, output)
		}
	}
}

func TestReportShowCommandJSON(t *testing.T) {
	reportPath := filepath.Join(t.TempDir(), "drill.json")
	writeDrillReport(t, reportPath, model.DrillResult{
		ID:             "drill-json",
		Provider:       model.ProviderBarman,
		Target:         model.TargetSpec{Type: model.RestoreTargetLocal},
		RecoveryTarget: model.RecoveryTarget{Type: model.RecoveryTargetLatest},
		StartedAt:      mustTime(t, "2026-07-06T01:02:03Z"),
		FinishedAt:     mustTime(t, "2026-07-06T01:03:03Z"),
		Status:         model.DrillStatusPassed,
	})

	var stdout, stderr bytes.Buffer
	code := run([]string{"report", "show", "-format", "json", reportPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d: %s", code, stderr.String())
	}

	var result model.DrillResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("parse report json output: %v\n%s", err, stdout.String())
	}
	if result.ID != "drill-json" {
		t.Fatalf("unexpected report id %q", result.ID)
	}
	if result.Provider != model.ProviderBarman {
		t.Fatalf("unexpected provider %q", result.Provider)
	}
}

func TestReportMetricsCommandPrometheus(t *testing.T) {
	reportPath := filepath.Join(t.TempDir(), "drill.json")
	writeDrillReport(t, reportPath, model.DrillResult{
		ID:       "drill-metrics",
		Cluster:  "production-main",
		Provider: model.ProviderPGBackRest,
		Target: model.TargetSpec{
			Type: model.RestoreTargetLocal,
		},
		RecoveryTarget: model.RecoveryTarget{
			Type: model.RecoveryTargetImmediate,
		},
		StartedAt:  mustTime(t, "2026-07-06T01:02:03Z"),
		FinishedAt: mustTime(t, "2026-07-06T01:04:03Z"),
		Status:     model.DrillStatusPassed,
		Checks: []model.Check{
			{Name: "pgbackrest-check", Status: model.CheckStatusPassed},
		},
	})

	var stdout, stderr bytes.Buffer
	code := run([]string{"report", "metrics", reportPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d: %s", code, stderr.String())
	}

	output := stdout.String()
	for _, expected := range []string{
		`pgdrill_report_info{cluster="production-main",schema_version="` + model.CurrentReportSchemaVersion + `"} 1`,
		"# TYPE pgdrill_drill_status gauge",
		`pgdrill_drill_status{cluster="production-main",provider="pgbackrest",target_type="local",recovery_target="immediate",status="passed"} 1`,
		`pgdrill_drill_duration_seconds{cluster="production-main",provider="pgbackrest",target_type="local",recovery_target="immediate",status="passed"} 120`,
		`pgdrill_checks_total{cluster="production-main",provider="pgbackrest",check="pgbackrest-check",probe="unknown",status="passed"} 1`,
	} {
		if !strings.Contains(output, expected) {
			t.Fatalf("expected metrics output to contain %q, got:\n%s", expected, output)
		}
	}
}

func TestReportShowRequiresPath(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"report", "show"}, &stdout, &stderr)

	if code != 2 {
		t.Fatalf("expected exit code 2, got %d", code)
	}
	if got := stderr.String(); !strings.Contains(got, "requires exactly one report path") {
		t.Fatalf("expected missing path error, got: %s", got)
	}
}

func requireMap(t *testing.T, value any) map[string]any {
	t.Helper()
	result, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("expected map, got %#v", value)
	}
	return result
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func writeExecutable(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("write executable %s: %v", path, err)
	}
}

func writeDrillReport(t *testing.T, path string, result model.DrillResult) {
	t.Helper()
	atPercent := func(percent int) time.Time {
		return result.StartedAt.Add(result.FinishedAt.Sub(result.StartedAt) * time.Duration(percent) / 100)
	}
	probeEvidenceAt := atPercent(60)
	recoveryProofAt := atPercent(55)
	if result.Status == model.DrillStatusPassed && result.Backup.ID == "" {
		name := "test-backup"
		if result.Provider == model.ProviderWALG {
			name = "base_00000001000000000000007F"
		}
		result.Backup = model.Backup{
			ID:         model.ProviderScopedID(result.Provider, name),
			Provider:   result.Provider,
			ProviderID: name,
			Kind:       model.BackupKindFull,
			Status:     model.BackupStatusAvailable,
		}
		if result.Provider == model.ProviderWALG {
			result.Backup.SystemIdentifier = cliTestWALGSystemIdentifier
		}
	}
	if result.Status == model.DrillStatusPassed {
		if result.PGDrillVersion == "" {
			result.PGDrillVersion = cliTestPGDrillBuildIdentity
		}
		proofCheck, proofEvidence := testRecoveryProof(
			t,
			result,
			recoveryProofAt,
		)
		result.Checks = append(result.Checks, proofCheck)
		result.Evidence = append(result.Evidence, proofEvidence)

		const probeEvidenceID = "probe:test-select-1"
		probeProven := false
		for index := range result.Checks {
			if result.Checks[index].Probe != model.ProbeSQL ||
				result.Checks[index].Name != "select_1" {
				continue
			}
			attributes := make(map[string]string, len(result.Checks[index].Attributes)+1)
			for key, value := range result.Checks[index].Attributes {
				attributes[key] = value
			}
			attributes[model.ProbeNameAttribute] = "select_1"
			result.Checks[index].Attributes = attributes
			if result.Checks[index].Status == model.CheckStatusPassed {
				result.Checks[index].EvidenceIDs = []string{probeEvidenceID}
				probeProven = true
			}
		}
		if !probeProven {
			result.Checks = append(result.Checks, model.Check{
				Name:        "select_1",
				Probe:       model.ProbeSQL,
				Status:      model.CheckStatusPassed,
				EvidenceIDs: []string{probeEvidenceID},
				Attributes:  map[string]string{model.ProbeNameAttribute: "select_1"},
			})
		}
		result.Evidence = append(result.Evidence, model.EvidenceRecord{
			ID:          probeEvidenceID,
			Kind:        model.EvidenceCheck,
			Source:      "test",
			CollectedAt: probeEvidenceAt,
			Attributes:  map[string]string{model.ProbeNameAttribute: "select_1"},
		})
	}
	selection := model.BackupSelection{Type: model.BackupSelectionLatestAvailable}
	if result.Backup.ID != "" {
		selection = model.BackupSelection{Type: model.BackupSelectionByID, BackupID: result.Backup.ID}
	}
	targetID := result.Target.WorkDir
	if targetID == "" {
		targetID = "test-target"
	}
	var archiveDigest string
	if result.Provider == model.ProviderWALG {
		archiveDigest = catalog.RepositoryDigest(cliTestWALGEnv())
	}
	spec, err := runspec.New(model.DrillSpec{
		Mode:    model.DrillModeNative,
		Cluster: result.Cluster,
		Source: model.BackupSourceSpec{
			Ref:           model.ComponentRef{ID: "test-source", Driver: string(result.Provider), Revision: "sha256:" + strings.Repeat("a", 64)},
			Provider:      result.Provider,
			ArchiveDigest: archiveDigest,
		},
		BackupSelection: selection,
		Target: model.RestoreTargetSpec{
			Ref:  model.ComponentRef{ID: targetID, Driver: string(result.Target.Type), Revision: "sha256:" + strings.Repeat("b", 64)},
			Spec: result.Target,
		},
		RecoveryTarget: result.RecoveryTarget,
		ProbeProfile: model.ProbeProfileSpec{
			Ref:    model.ComponentRef{ID: "test-probes", Driver: "inline", Revision: "sha256:" + strings.Repeat("c", 64)},
			Probes: []model.ProbeDescriptor{{Type: model.ProbeSQL, Name: "select_1"}},
		},
	})
	if err != nil {
		t.Fatalf("create drill spec: %v", err)
	}
	document := spec.Document()
	result.AttemptID = "attempt-1"
	result.SpecDigest = spec.Digest()
	result.Spec = &document
	if result.Status == model.DrillStatusPassed {
		identity := model.AttemptIdentity{
			RunID:      result.ID,
			AttemptID:  result.AttemptID,
			SpecDigest: result.SpecDigest,
		}
		definitions := []struct {
			stage   model.DrillStage
			kind    model.OperationKind
			name    string
			ordinal int
		}{
			{model.DrillStageTargetPreparation, model.OperationTargetPrepare, "prepare-target", 0},
			{model.DrillStageRestoreExecution, model.OperationRestoreStep, "restore-backup", 1},
			{model.DrillStagePostgresStart, model.OperationPostgresStart, "start-postgres", 2},
			{model.DrillStageTargetCleanup, model.OperationTargetCleanup, "cleanup-target", 3},
		}
		result.Operations = make([]model.OperationCheckpoint, 0, len(definitions))
		for index, definition := range definitions {
			operation, err := model.NewOperation(
				identity,
				definition.stage,
				definition.kind,
				definition.name,
				definition.ordinal,
			)
			if err != nil {
				t.Fatalf("create test operation: %v", err)
			}
			result.Operations = append(result.Operations, model.OperationCheckpoint{
				SchemaVersion: model.CurrentOperationCheckpointSchemaVersion,
				Operation:     operation,
				State:         model.OperationStateSucceeded,
				StartedAt:     atPercent(5 + index*20),
				UpdatedAt:     atPercent(10 + index*20),
			})
		}
		attachTestAssuranceProof(t, &result, atPercent(20))
	}
	var recoveryProvenAt time.Time
	if result.Status == model.DrillStatusPassed {
		recoveryProvenAt = probeEvidenceAt
	}
	evaluation, err := policy.Evaluate(document.Policy, document.RecoveryTarget, policy.Facts{
		StartedAt:        result.StartedAt,
		EvaluatedAt:      result.FinishedAt,
		RecoveryProvenAt: recoveryProvenAt,
		Backup:           result.Backup,
		Operations:       result.Operations,
	})
	if err != nil {
		t.Fatalf("evaluate recovery policy: %v", err)
	}
	result.PolicyEvaluation = &evaluation
	if err := (report.JSONFileSink{Path: path}).Write(context.Background(), result); err != nil {
		t.Fatalf("write drill report %s: %v", path, err)
	}
}

func attachTestAssuranceProof(t *testing.T, result *model.DrillResult, collectedAt time.Time) {
	t.Helper()
	provider := result.Provider
	providerTool := model.ToolType(provider)
	discoveryOperation := ""
	catalogEvidenceOperation := ""
	catalogCheckOperation := ""
	switch provider {
	case model.ProviderWALG:
		providerTool = model.ToolWALG
		discoveryOperation = "backup-list"
		catalogEvidenceOperation = "wal-verify"
		catalogCheckOperation = "wal-verify"
	case model.ProviderBarman:
		providerTool = model.ToolBarman
		discoveryOperation = "list-backups"
		catalogEvidenceOperation = "barman-show-backup"
		catalogCheckOperation = "barman-show-backup"
	case model.ProviderPGBackRest:
		providerTool = model.ToolPGBackRest
		discoveryOperation = "info"
		catalogEvidenceOperation = "verify"
		catalogCheckOperation = "pgbackrest-verify"
	case model.ProviderPGProbackup:
		providerTool = model.ToolPGProbackup
		discoveryOperation = "show"
		catalogEvidenceOperation = "validate"
		catalogCheckOperation = "validate"
	}
	proofAttributes := func(role, operation string, backupBound bool) map[string]string {
		attributes := map[string]string{
			model.ProofSchemaAttribute:   model.CurrentAssuranceProofSchema,
			model.ProofRoleAttribute:     role,
			model.ProofProviderAttribute: string(provider),
			"operation":                  operation,
		}
		if role == model.ProofRoleProviderVersion {
			attributes["tool"] = string(providerTool)
			attributes["version"] = "test 1.0.0"
		}
		if backupBound {
			attributes[model.ProofBackupIDAttribute] = result.Backup.ID
		}
		return attributes
	}
	proofCommand := func(id, role, source, path, operation string, at time.Time, backupBound bool) model.EvidenceRecord {
		if provider == model.ProviderWALG {
			switch role {
			case model.ProofRoleProviderVersion:
				at = result.StartedAt.Add(time.Millisecond)
			case model.ProofRoleBackupDiscovery:
				at = result.StartedAt.Add(2 * time.Millisecond)
			case model.ProofRoleCatalogValidation:
				at = result.StartedAt.Add(3 * time.Millisecond)
			}
		}
		startedAt := at.Add(-time.Millisecond)
		record := model.EvidenceRecord{
			ID:          id,
			Kind:        model.EvidenceCommand,
			Source:      source,
			CollectedAt: at,
			Command: &model.CommandEvidence{
				Path:           path,
				StartedAt:      startedAt,
				FinishedAt:     at,
				DurationMillis: at.Sub(startedAt).Milliseconds(),
				ExitStatus: model.ExitStatus{
					Started:  true,
					Exited:   true,
					Success:  true,
					ExitCode: 0,
				},
			},
			Attributes: proofAttributes(role, operation, backupBound),
		}
		if provider == model.ProviderWALG {
			record.Command.Path = "/usr/local/bin/wal-g"
			record.Command.ResolvedPath = record.Command.Path
			record.Command.WorkDir = "/var/lib/pgdrill"
			record.Command.Env = cliTestWALGEnv()
			switch role {
			case model.ProofRoleBackupDiscovery:
				record.Command.Args = []string{"backup-list", "--detail", "--json"}
				payload, err := json.Marshal([]map[string]any{{
					"backup_name":       result.Backup.ProviderID,
					"system_identifier": json.Number(result.Backup.SystemIdentifier),
				}})
				if err != nil {
					t.Fatal(err)
				}
				record.Command.Stdout = string(payload)
			case model.ProofRoleCatalogValidation:
				record.Command.Args = []string{"wal-verify", "--json", "--backup-name", result.Backup.ProviderID, "integrity"}
				record.Command.Stdout = `{"integrity":{"status":"OK"}}`
				record.Attributes["scope"] = "selected_backup"
				record.Attributes["backup_provider_id"] = result.Backup.ProviderID
			case model.ProofRoleRestoreExecution:
				record.Command.Args = []string{"backup-fetch", filepath.Join(result.Target.WorkDir, "data"), result.Backup.ProviderID}
			}
			record.Command.StdoutBytes = int64(len(record.Command.Stdout))
		}
		if role == model.ProofRoleProviderVersion {
			if provider == model.ProviderWALG {
				record.Attributes["version"] = "wal-g version v3.0.8"
				record.Command.Args = []string{"--version"}
			}
			record.Command.Stdout = record.Attributes["version"] + "\n"
			record.Command.StdoutBytes = int64(len(record.Command.Stdout))
		}
		return record
	}
	result.Evidence = append(
		result.Evidence,
		model.EvidenceRecord{
			ID:          "proof:build-identity",
			Kind:        model.EvidenceRuntime,
			Source:      "pgdrill",
			CollectedAt: result.StartedAt,
			Attributes: map[string]string{
				model.ProofSchemaAttribute: model.CurrentAssuranceProofSchema,
				model.ProofRoleAttribute:   model.ProofRoleBuildIdentity,
				"operation":                "build-identity",
				"version":                  result.PGDrillVersion,
			},
		},
		proofCommand("proof:provider-version", model.ProofRoleProviderVersion, string(provider), string(providerTool), "version", collectedAt, false),
		proofCommand("proof:backup-discovery", model.ProofRoleBackupDiscovery, string(provider), string(providerTool), discoveryOperation, collectedAt, false),
		proofCommand("proof:catalog-validation", model.ProofRoleCatalogValidation, string(provider), string(providerTool), catalogEvidenceOperation, collectedAt, true),
	)
	for _, checkpoint := range result.Operations {
		midpoint := checkpoint.StartedAt.Add(checkpoint.UpdatedAt.Sub(checkpoint.StartedAt) / 2)
		switch checkpoint.Operation.Kind {
		case model.OperationRestoreStep:
			record := proofCommand(
				"proof:restore:"+checkpoint.Operation.Name,
				model.ProofRoleRestoreExecution,
				string(result.Target.Type),
				string(result.Target.Type),
				"execute:"+checkpoint.Operation.Name,
				midpoint,
				true,
			)
			record.Attributes[model.ProofOperationAttribute] = checkpoint.Operation.Name
			result.Evidence = append(result.Evidence, record)
		case model.OperationPostgresStart:
			launch := model.EvidenceRecord{
				ID:          "proof:postgres-start",
				Kind:        model.EvidenceRuntime,
				Source:      string(result.Target.Type),
				CollectedAt: midpoint,
				Attributes: map[string]string{
					model.ProofSchemaAttribute:    model.CurrentAssuranceProofSchema,
					model.ProofRoleAttribute:      model.ProofRolePostgresStart,
					model.ProofProviderAttribute:  string(provider),
					model.ProofBackupIDAttribute:  result.Backup.ID,
					model.ProofOperationAttribute: checkpoint.Operation.Name,
					"operation":                   "postgres-start",
				},
			}
			if provider == model.ProviderWALG {
				launch.Attributes["data_directory"] = filepath.Join(result.Target.WorkDir, "data")
				launch.Attributes["port"] = "15432"
				launch.Attributes["archive_digest"] = result.Spec.Source.ArchiveDigest
			}
			result.Evidence = append(result.Evidence, launch)
		}
	}
	catalogAttributes := map[string]string{
		"operation":                  catalogCheckOperation,
		"backup_provider_id":         result.Backup.ProviderID,
		model.ProofSchemaAttribute:   model.CurrentAssuranceProofSchema,
		model.ProofRoleAttribute:     model.ProofRoleCatalogValidation,
		model.ProofProviderAttribute: string(provider),
		model.ProofBackupIDAttribute: result.Backup.ID,
	}
	if provider == model.ProviderWALG {
		catalogAttributes["scope"] = "selected_backup"
		catalogAttributes["check"] = "integrity"
		catalogAttributes["wal_verify_status"] = "OK"
	}
	result.Checks = append(result.Checks,
		model.Check{
			Name:        "tool." + string(provider),
			Status:      model.CheckStatusPassed,
			EvidenceIDs: []string{"proof:provider-version"},
			Attributes: map[string]string{
				"tool":                       string(providerTool),
				"version":                    "test 1.0.0",
				model.ProofSchemaAttribute:   model.CurrentAssuranceProofSchema,
				model.ProofRoleAttribute:     model.ProofRoleProviderVersion,
				model.ProofProviderAttribute: string(provider),
			},
		},
		model.Check{
			Name:        "catalog-validation",
			Status:      model.CheckStatusPassed,
			EvidenceIDs: []string{"proof:catalog-validation"},
			Attributes:  catalogAttributes,
		},
	)
	if provider == model.ProviderWALG {
		attrs := result.Checks[len(result.Checks)-2].Attributes
		attrs["version"] = "wal-g version v3.0.8"
		attrs["binary"] = "/usr/local/bin/wal-g"
		attrs["resolved_path"] = attrs["binary"]
		attrs["version_profile"] = "wal_verify.selected_backup"
		attrs["version_constraint"] = ">=3.0.8,<4.0.0"
		attrs["normalized_version"] = "3.0.8"
	}
}

func testRecoveryProof(
	t *testing.T,
	result model.DrillResult,
	collectedAt time.Time,
) (model.Check, model.EvidenceRecord) {
	t.Helper()
	target := result.RecoveryTarget.Normalized()
	action := "pause"
	observation := recoveryproof.Observation{
		SchemaVersion:           recoveryproof.ObservationSchema,
		ReplayPauseState:        "not paused",
		RecoveryTargetTimeline:  "latest",
		RecoveryTargetInclusive: "on",
		RecoveryTargetAction:    action,
	}
	args := []string{"-X", "-A", "-t"}
	if result.Provider == model.ProviderWALG {
		observation.SystemIdentifier = result.Backup.SystemIdentifier
		observation.DataDirectory = filepath.Join(result.Target.WorkDir, "data")
		observation.Port = "15432"
		args = recoveryproof.SystemObservationArgs("[REDACTED]")
	}
	switch target.Type {
	case model.RecoveryTargetLatest:
	case model.RecoveryTargetImmediate:
		observation.InRecovery = true
		observation.ReplayPaused = true
		observation.ReplayPauseState = "paused"
		observation.RecoveryTarget = "immediate"
	case model.RecoveryTargetTimestamp:
		observation.InRecovery = true
		observation.ReplayPaused = true
		observation.ReplayPauseState = "paused"
		observation.RecoveryTargetTime = target.Value
	case model.RecoveryTargetLSN:
		observation.InRecovery = true
		observation.ReplayPaused = true
		observation.ReplayPauseState = "paused"
		observation.RecoveryTargetLSN = target.Value
	case model.RecoveryTargetXID:
		observation.InRecovery = true
		observation.ReplayPaused = true
		observation.ReplayPauseState = "paused"
		observation.RecoveryTargetXID = target.Value
	case model.RecoveryTargetRestorePoint:
		observation.InRecovery = true
		observation.ReplayPaused = true
		observation.ReplayPauseState = "paused"
		observation.RecoveryTargetName = target.Value
	default:
		t.Fatalf("unsupported test recovery target %q", target.Type)
	}
	if target.Timeline != "" {
		observation.RecoveryTargetTimeline = target.Timeline
	}
	stdout, err := json.Marshal(observation)
	if err != nil {
		t.Fatalf("marshal recovery observation: %v", err)
	}
	state, err := recoveryproof.Evaluate(target, observation)
	if err != nil {
		t.Fatalf("evaluate test recovery observation: %v", err)
	}
	const evidenceID = "recovery-target:observe:test"
	inclusive := "default"
	if target.Inclusive != nil {
		inclusive = "false"
		if *target.Inclusive {
			inclusive = "true"
		}
	}
	return model.Check{
			Name:        recoveryproof.CheckName,
			Status:      model.CheckStatusPassed,
			Message:     "PostgreSQL runtime settings and recovery state prove target attainment",
			EvidenceIDs: []string{evidenceID},
			Attributes: map[string]string{
				recoveryproof.ProofProtocolAttribute:    recoveryproof.ObservationSchema,
				recoveryproof.RecoveryStateAttribute:    state,
				recoveryproof.TargetTypeAttribute:       string(target.Type),
				recoveryproof.TargetValueAttribute:      target.Value,
				recoveryproof.TargetTimelineAttribute:   target.Timeline,
				recoveryproof.TargetInclusiveAttribute:  inclusive,
				recoveryproof.ConfiguredActionAttribute: action,
			},
		}, model.EvidenceRecord{
			ID:          evidenceID,
			Kind:        model.EvidenceCommand,
			Source:      recoveryproof.EvidenceSource,
			CollectedAt: collectedAt,
			Command: &model.CommandEvidence{
				Path:           "psql",
				Args:           args,
				StartedAt:      collectedAt.Add(-time.Millisecond),
				FinishedAt:     collectedAt,
				DurationMillis: 1,
				ExitStatus: model.ExitStatus{
					Started: true,
					Exited:  true,
					Success: true,
				},
				Stdout:      string(stdout),
				StdoutBytes: int64(len(stdout)),
			},
			Attributes: map[string]string{"operation": "observe-recovery-target"},
		}
}

func mustTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parse time %s: %v", value, err)
	}
	return parsed
}

func hasCheck(checks []model.Check, probe model.ProbeType, status model.CheckStatus) bool {
	for _, check := range checks {
		if check.Probe == probe && check.Status == status {
			return true
		}
	}
	return false
}

func hasCheckNamed(checks []model.Check, name string, status model.CheckStatus) bool {
	for _, check := range checks {
		if check.Name == name && check.Status == status {
			return true
		}
	}
	return false
}

func hasEvidenceKind(records []model.EvidenceRecord, kind model.EvidenceKind) bool {
	for _, record := range records {
		if record.Kind == kind {
			return true
		}
	}
	return false
}

func hasEvidenceOperation(records []model.EvidenceRecord, operation string) bool {
	for _, record := range records {
		if record.Attributes["operation"] == operation {
			return true
		}
	}
	return false
}

func hasCommandEvidencePath(records []model.EvidenceRecord, path string) bool {
	for _, record := range records {
		if record.Command != nil && record.Command.Path == path {
			return true
		}
	}
	return false
}

func TestConfigPathHasOneSource(t *testing.T) {
	for _, command := range []string{"run", "attempt recover", "catalog list", "target manifest", "target verify", "doctor"} {
		for _, flags := range [][]string{
			{"-f", "one", "-config", "two"}, {"-config", "one", "-f", "two"},
			{"-f", "one", "-f", "two"}, {"-config", "one", "-config", "two"},
			{"-config", " "}, {"-f="},
		} {
			args := append(strings.Fields(command), flags...)
			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr); code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "configuration") {
				t.Errorf("%q: code %d, stdout %q, stderr %q", args, code, stdout.String(), stderr.String())
			}
		}
	}
}
