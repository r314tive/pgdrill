package preflight

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/toolversion"
)

func TestCheckerCollectsAllToolVersionsAndFailures(t *testing.T) {
	finishedAt := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	runner := &stubRunner{responses: []stubResponse{
		{result: commandResult("wal-g", "/opt/bin/wal-g", "WAL-G v3.0.7\n", "", model.ExitStatus{Started: true, Exited: true, Success: true, ExitCode: 0}, finishedAt)},
		{result: commandResult("postgres", "/opt/bin/postgres", "", "postgres: bad executable\n", model.ExitStatus{Started: true, Exited: true, ExitCode: 2}, finishedAt)},
	}}
	checker := NewChecker(runner, 3*time.Second)
	checker.now = func() time.Time { return finishedAt }

	result, err := checker.Run(context.Background(), []Requirement{
		{Tool: model.ToolWALG, Components: []string{"provider.wal-g"}, Binary: "wal-g", Args: []string{"--version"}},
		{Tool: model.ToolPostgres, Components: []string{"target.local"}, Binary: "postgres", Args: []string{"--version"}},
	})

	if err != nil {
		t.Fatalf("run checker: %v", err)
	}
	if result.SchemaVersion != CurrentSchemaVersion || result.Status != model.DrillStatusFailed {
		t.Fatalf("unexpected result %#v", result)
	}
	if len(result.Checks) != 2 || len(result.Evidence) != 2 || FailedCount(result) != 1 {
		t.Fatalf("unexpected checks/evidence %#v", result)
	}
	if result.Checks[0].Status != model.CheckStatusPassed || result.Checks[0].Attributes["version"] != "WAL-G v3.0.7" {
		t.Fatalf("unexpected WAL-G check %#v", result.Checks[0])
	}
	if result.Checks[1].Status != model.CheckStatusFailed || !strings.Contains(result.Checks[1].Message, "exit code 2") {
		t.Fatalf("unexpected postgres check %#v", result.Checks[1])
	}
	if got := result.Checks[0].Attributes["resolved_path"]; got != "/opt/bin/wal-g" {
		t.Fatalf("unexpected resolved path %q", got)
	}
	for _, call := range runner.calls {
		if call.Timeout != 3*time.Second {
			t.Fatalf("unexpected timeout %s", call.Timeout)
		}
	}
}

func TestCheckerReportsStartErrorsAndContinues(t *testing.T) {
	finishedAt := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	runner := &stubRunner{responses: []stubResponse{
		{
			result: commandResult("missing", "missing", "", "", model.ExitStatus{ExitCode: -1, Error: "executable file not found"}, finishedAt),
			err:    errors.New("executable file not found"),
		},
		{result: commandResult("psql", "/opt/bin/psql", "psql (PostgreSQL) 17.5\n", "", model.ExitStatus{Started: true, Exited: true, Success: true, ExitCode: 0}, finishedAt)},
	}}

	result, err := NewChecker(runner, 0).Run(context.Background(), []Requirement{
		{Tool: model.ToolWALG, Binary: "missing"},
		{Tool: model.ToolPSQL, Binary: "psql"},
	})

	if err != nil {
		t.Fatalf("run checker: %v", err)
	}
	if result.Status != model.DrillStatusFailed || len(result.Checks) != 2 {
		t.Fatalf("unexpected result %#v", result)
	}
	if result.Checks[0].Status != model.CheckStatusFailed || result.Checks[1].Status != model.CheckStatusPassed {
		t.Fatalf("checker did not collect all outcomes %#v", result.Checks)
	}
	if runner.calls[0].Timeout != DefaultTimeout {
		t.Fatalf("unexpected default timeout %s", runner.calls[0].Timeout)
	}
}

func TestCheckerReturnsPartialAbortedResult(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runner := &stubRunner{}

	result, err := NewChecker(runner, 0).Run(ctx, []Requirement{{Tool: model.ToolWALG, Binary: "wal-g"}})

	if !errors.Is(err, context.Canceled) || result.Status != model.DrillStatusAborted {
		t.Fatalf("expected aborted result, got result=%#v err=%v", result, err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("canceled checker must not start tools: %#v", runner.calls)
	}
}

func TestCheckerRejectsExcessiveRequirementsBeforeAllocationOrExecution(t *testing.T) {
	requirements := make([]Requirement, model.MaxChecksPerReport+1)
	runner := &stubRunner{}

	result, err := NewChecker(runner, 0).Run(context.Background(), requirements)

	if err == nil || !strings.Contains(err.Error(), "requirements exceed maximum count") {
		t.Fatalf("Run() error = %v", err)
	}
	if result.Status != model.DrillStatusFailed ||
		len(result.Checks) != 0 ||
		len(result.Evidence) != 0 {
		t.Fatalf("unexpected bounded failure result %#v", result)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("oversized preflight executed commands: %#v", runner.calls)
	}
}

func TestVersionTextParsesKubectlClientJSON(t *testing.T) {
	got := toolversion.Text(model.ToolKubectl, `{"clientVersion":{"gitVersion":"v1.34.1"}}`, "")
	if got != "v1.34.1" {
		t.Fatalf("unexpected kubectl version %q", got)
	}
}

func TestVersionCheckEnforcesProviderProfile(t *testing.T) {
	now := time.Date(2026, 8, 11, 10, 0, 0, 0, time.UTC)
	constraint := &VersionConstraint{Profile: "modern_json", Minimum: "3.12.0", MaximumExclusive: "4.0.0"}
	tests := []struct {
		name       string
		output     string
		wantStatus model.CheckStatus
		want       string
	}{
		{name: "minimum", output: "3.12.0 Barman", wantStatus: model.CheckStatusPassed},
		{name: "current", output: "3.19.1 Barman", wantStatus: model.CheckStatusPassed},
		{name: "too old", output: "3.11.1 Barman", wantStatus: model.CheckStatusFailed, want: "does not satisfy"},
		{name: "future major", output: "4.0.0 Barman", wantStatus: model.CheckStatusFailed, want: "does not satisfy"},
		{name: "unparseable", output: "Barman unknown", wantStatus: model.CheckStatusFailed, want: "major.minor"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			evidence := commandResult(
				"barman",
				"/usr/bin/barman",
				test.output+"\n",
				"",
				model.ExitStatus{Started: true, Exited: true, Success: true, ExitCode: 0},
				now,
			).Evidence
			check := versionCheck(Requirement{
				Tool:    model.ToolBarman,
				Binary:  "barman",
				Version: constraint,
			}, evidence, "evidence-1", nil)
			if check.Status != test.wantStatus || !strings.Contains(check.Message, test.want) {
				t.Fatalf("versionCheck() = %#v", check)
			}
			if check.Attributes["version_profile"] != "modern_json" ||
				check.Attributes["version_constraint"] != ">=3.12.0,<4.0.0" {
				t.Fatalf("versionCheck() attributes = %#v", check.Attributes)
			}
			if test.name != "unparseable" && check.Attributes["normalized_version"] == "" {
				t.Fatalf("versionCheck() missing normalized version: %#v", check.Attributes)
			}
			wantReason := ""
			if test.wantStatus == model.CheckStatusFailed {
				wantReason = ReasonVersionRejected
			}
			if check.Attributes["reason_code"] != wantReason {
				t.Fatalf("reason=%q, want %q", check.Attributes["reason_code"], wantReason)
			}
		})
	}
}

func TestVersionCheckClassifiesCommandFailureWithoutParsingErrorText(t *testing.T) {
	for _, test := range []struct {
		name   string
		status model.ExitStatus
		err    error
		want   string
	}{
		{"not started", model.ExitStatus{ExitCode: -1}, errors.New("not found"), ReasonCommandNotStarted},
		{"permission failure", model.ExitStatus{ExitCode: -1}, errors.New("permission denied"), ReasonCommandNotStarted},
		{"timeout before start", model.ExitStatus{TimedOut: true}, nil, ReasonCommandTimedOut},
		{"timeout", model.ExitStatus{Started: true, TimedOut: true}, nil, ReasonCommandTimedOut},
		{"canceled before start", model.ExitStatus{Canceled: true}, nil, ReasonCommandCanceled},
		{"canceled", model.ExitStatus{Started: true, Canceled: true}, nil, ReasonCommandCanceled},
		{"nonzero exit", model.ExitStatus{Started: true, Exited: true, ExitCode: 2}, nil, ReasonCommandFailed},
		{"version-like error", model.ExitStatus{Started: true, Exited: true, ExitCode: 1}, errors.New("version rejected: command not found"), ReasonCommandFailed},
		{"capture failure after exit zero", model.ExitStatus{Started: true, Exited: true, Success: true}, errors.New("capture failed"), ReasonCommandFailed},
		{"output limit after exit zero", model.ExitStatus{Started: true, Exited: true, Success: true}, &command.OutputLimitError{LimitBytes: 64}, ReasonCommandOutputLimit},
		{"pass", model.ExitStatus{Started: true, Exited: true, Success: true}, nil, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			check := versionCheck(Requirement{
				Tool: model.ToolBarman, Binary: "barman",
				BinaryConfigFields: []string{"provider.binary"},
				Version:            &VersionConstraint{Profile: "modern_json", Minimum: "3.12.0"},
			}, model.CommandEvidence{Path: "barman", ExitStatus: test.status, Stdout: "3.12.0 Barman"}, "evidence-1", test.err)
			if check.Attributes["reason_code"] != test.want || check.Attributes["binary_config_fields"] != "provider.binary" {
				t.Fatalf("unexpected attributes: %v", check.Attributes)
			}
			if (check.Status == model.CheckStatusPassed) != (test.want == "") {
				t.Fatalf("reason changed outcome: %#v", check)
			}
			if len(check.EvidenceIDs) != 1 || check.EvidenceIDs[0] != "evidence-1" {
				t.Fatal("lost command evidence identity")
			}
		})
	}
}

func TestVersionCheckPrefersCaptureErrorOverSuccessfulExit(t *testing.T) {
	evidence := model.CommandEvidence{
		Path:       "wal-g",
		ExitStatus: model.ExitStatus{Started: true, Exited: true, Success: true, ExitCode: 0},
		Stdout:     "large version output",
	}
	check := versionCheck(Requirement{Tool: model.ToolWALG}, evidence, "evidence-1", errors.New("command output exceeded limit"))
	if check.Status != model.CheckStatusFailed || !strings.Contains(check.Message, "command output exceeded limit") {
		t.Fatalf("unexpected capture failure check %#v", check)
	}
}

func TestVersionCheckDistinguishesRemoteBinaryFromTransport(t *testing.T) {
	evidence := model.CommandEvidence{
		Path:         "kubectl",
		ResolvedPath: "/usr/local/bin/kubectl",
		ExitStatus:   model.ExitStatus{Started: true, Exited: true, Success: true, ExitCode: 0},
		Stdout:       "psql (PostgreSQL) 15.13\n",
	}

	check := versionCheck(Requirement{Tool: model.ToolPSQL, Binary: "psql"}, evidence, "evidence-1", nil)

	if check.Attributes["binary"] != "psql" || check.Attributes["transport"] != "kubectl" {
		t.Fatalf("unexpected remote binary attributes %#v", check.Attributes)
	}
	if check.Attributes["transport_resolved_path"] != "/usr/local/bin/kubectl" || check.Attributes["resolved_path"] != "" {
		t.Fatalf("unexpected remote transport attributes %#v", check.Attributes)
	}
}

func TestSuiteExposesCanonicalCheckReport(t *testing.T) {
	finishedAt := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	runner := &stubRunner{responses: []stubResponse{{
		result: commandResult("wal-g", "/opt/bin/wal-g", "WAL-G v3.0.7\n", "", model.ExitStatus{Started: true, Exited: true, Success: true, ExitCode: 0}, finishedAt),
	}}}

	report, err := NewSuite([]Requirement{{Tool: model.ToolWALG, Binary: "wal-g", Args: []string{"--version"}}}, runner, time.Second).Check(context.Background())

	if err != nil {
		t.Fatalf("run suite: %v", err)
	}
	if len(report.Checks) != 1 || report.Checks[0].Status != model.CheckStatusPassed || len(report.Evidence) != 1 {
		t.Fatalf("unexpected check report %#v", report)
	}
}

func TestMergeRequirementsKeepsDistinctBinaries(t *testing.T) {
	merged := MergeRequirements([]Requirement{
		{Tool: model.ToolPSQL, Components: []string{"probe.one"}, Binary: "/v16/psql", Args: []string{"--version"}},
		{Tool: model.ToolPSQL, Components: []string{"probe.two"}, Binary: "/v17/psql", Args: []string{"--version"}},
		{Tool: model.ToolPSQL, Components: []string{"probe.three"}, Binary: "/v16/psql", Args: []string{"--version"}},
	})
	if len(merged) != 2 {
		t.Fatalf("unexpected merged requirements %#v", merged)
	}
	if want := []string{"probe.one", "probe.three"}; !reflect.DeepEqual(merged[0].Components, want) {
		t.Fatalf("unexpected merged components: got %#v want %#v", merged[0].Components, want)
	}
}

func TestMergeRequirementsKeepsDistinctExecutionEnvironments(t *testing.T) {
	merged := MergeRequirements([]Requirement{
		{
			Tool:         model.ToolPSQL,
			Components:   []string{"probe.one"},
			Binary:       "psql",
			Args:         []string{"--version"},
			Env:          map[string]string{"PGAPPNAME": "pgdrill", "PGPORT": "5432"},
			WorkDir:      "/work/one",
			RedactValues: []string{"first"},
		},
		{
			Tool:         model.ToolPSQL,
			Components:   []string{"probe.two"},
			Binary:       "psql",
			Args:         []string{"--version"},
			Env:          map[string]string{"PGPORT": "5432", "PGAPPNAME": "pgdrill"},
			WorkDir:      "/work/one",
			RedactValues: []string{"second"},
		},
		{
			Tool:       model.ToolPSQL,
			Components: []string{"probe.three"},
			Binary:     "psql",
			Args:       []string{"--version"},
			Env:        map[string]string{"PGAPPNAME": "different", "PGPORT": "5432"},
			WorkDir:    "/work/one",
		},
		{
			Tool:       model.ToolPSQL,
			Components: []string{"probe.four"},
			Binary:     "psql",
			Args:       []string{"--version"},
			Env:        map[string]string{"PGAPPNAME": "pgdrill", "PGPORT": "5432"},
			WorkDir:    "/work/two",
		},
	})

	if len(merged) != 3 {
		t.Fatalf("unexpected merged requirements %#v", merged)
	}
	if want := []string{"probe.one", "probe.two"}; !reflect.DeepEqual(merged[0].Components, want) {
		t.Fatalf("unexpected merged components: got %#v want %#v", merged[0].Components, want)
	}
	if want := []string{"first", "second"}; !reflect.DeepEqual(merged[0].RedactValues, want) {
		t.Fatalf("unexpected merged redactions: got %#v want %#v", merged[0].RedactValues, want)
	}
}

func TestRequirementExecutionKeySeparatesFieldBoundaries(t *testing.T) {
	first := Requirement{
		Tool:    model.ToolPSQL,
		Binary:  "psql",
		Args:    []string{"x"},
		WorkDir: "y",
		Env:     map[string]string{"z": "w"},
	}
	second := Requirement{
		Tool:    model.ToolPSQL,
		Binary:  "psql",
		Args:    []string{"x", "y", "z"},
		WorkDir: "w",
	}

	if requirementExecutionKey(first) == requirementExecutionKey(second) {
		t.Fatal("distinct execution fields produced the same requirement key")
	}
}

type stubResponse struct {
	result command.Result
	err    error
}

type stubRunner struct {
	responses []stubResponse
	calls     []command.Invocation
}

func (r *stubRunner) Run(_ context.Context, invocation command.Invocation) (command.Result, error) {
	r.calls = append(r.calls, invocation)
	if len(r.responses) == 0 {
		return command.Result{}, errors.New("unexpected invocation")
	}
	response := r.responses[0]
	r.responses = r.responses[1:]
	return response.result, response.err
}

func commandResult(path, resolvedPath, stdout, stderr string, status model.ExitStatus, finishedAt time.Time) command.Result {
	return command.Result{Evidence: model.CommandEvidence{
		Path:         path,
		ResolvedPath: resolvedPath,
		FinishedAt:   finishedAt,
		ExitStatus:   status,
		Stdout:       stdout,
		Stderr:       stderr,
	}}
}
