package sql

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/evidence/sqlproof"
	"github.com/r314tive/pgdrill/internal/model"
)

func TestRunPassesWhenPSQLSucceeds(t *testing.T) {
	const connString = "postgresql://verify:probe-secret@db.example/postgres"
	runner := &fakeRunner{result: command.Result{
		Evidence: model.CommandEvidence{
			Path:       "psql",
			FinishedAt: time.Date(2026, 7, 6, 1, 2, 3, 0, time.UTC),
			ExitStatus: model.ExitStatus{Started: true, Exited: true, Success: true, ExitCode: 0},
			Stdout:     "?column?\n1\n",
		},
	}}
	probe := New(Config{Name: "select_1", Query: "select 1", Timeout: time.Second, RedactValues: []string{"configured-secret"}}, runner)

	report, err := probe.Run(context.Background(), model.RunningPostgres{ConnString: connString})
	if err != nil {
		t.Fatalf("run probe: %v", err)
	}
	if len(report.Checks) != 1 || report.Checks[0].Status != model.CheckStatusPassed {
		t.Fatalf("expected passed check, got %#v", report.Checks)
	}
	if got, want := runner.invocation.Args, []string{"-X", "-v", "ON_ERROR_STOP=1", "-d", connString, "-c", "select 1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected args: got %#v want %#v", got, want)
	}
	if got, want := runner.invocation.RedactValues, []string{"configured-secret", connString}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected redactions: got %#v want %#v", got, want)
	}
	if len(report.Evidence) != 1 || report.Evidence[0].Kind != model.EvidenceCommand {
		t.Fatalf("expected command evidence, got %#v", report.Evidence)
	}
}

func TestRunEvaluatesBooleanAssertion(t *testing.T) {
	const connString = "postgresql://verify:probe-secret@db.example/postgres"
	tests := []struct {
		name              string
		rawStdout         string
		evidenceStdout    string
		rawTruncated      bool
		evidenceTruncated bool
		wantStatus        model.CheckStatus
		wantMessage       string
	}{
		{name: "true", rawStdout: "16|t\n", evidenceStdout: "16|t\n", wantStatus: model.CheckStatusPassed, wantMessage: "assertion passed"},
		{name: "false", rawStdout: "16|f\n", wantStatus: model.CheckStatusFailed, wantMessage: "did not return exactly one true"},
		{name: "no rows", wantStatus: model.CheckStatusFailed, wantMessage: "did not return exactly one true"},
		{name: "NULL", rawStdout: "16|\n", wantStatus: model.CheckStatusFailed, wantMessage: "did not return exactly one true"},
		{name: "text t", rawStdout: "25|t\n", wantStatus: model.CheckStatusFailed, wantMessage: "did not return exactly one true"},
		{name: "untyped result", rawStdout: "t\n", wantStatus: model.CheckStatusFailed, wantMessage: "did not return exactly one true"},
		{name: "multiple rows", rawStdout: "16|t\n16|t\n", wantStatus: model.CheckStatusFailed, wantMessage: "did not return exactly one true"},
		{name: "trailing NULL row", rawStdout: "16|t\n16|\n", wantStatus: model.CheckStatusFailed, wantMessage: "did not return exactly one true"},
		{name: "leading NULL row", rawStdout: "16|\n16|t\n", wantStatus: model.CheckStatusFailed, wantMessage: "did not return exactly one true"},
		{name: "NULL column", rawStdout: "16|t|\n", wantStatus: model.CheckStatusFailed, wantMessage: "did not return exactly one true"},
		{name: "extra newline", rawStdout: "16|t\n\n", wantStatus: model.CheckStatusFailed, wantMessage: "did not return exactly one true"},
		{name: "incomplete record", rawStdout: "16|t", wantStatus: model.CheckStatusFailed, wantMessage: "did not return exactly one true"},
		{name: "raw truncated", rawStdout: "16|t\n", rawTruncated: true, wantStatus: model.CheckStatusFailed, wantMessage: "output was truncated"},
		{name: "durable evidence truncated", rawStdout: "16|t\n", evidenceTruncated: true, wantStatus: model.CheckStatusFailed, wantMessage: "output was truncated"},
		{name: "durable evidence is not parser input", evidenceStdout: "16|t\n", wantStatus: model.CheckStatusFailed, wantMessage: "did not return exactly one true"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := &fakeRunner{result: command.Result{
				Raw: command.RawEvidence{
					Stdout:          []byte(tt.rawStdout),
					StdoutBytes:     int64(len(tt.rawStdout)),
					StdoutTruncated: tt.rawTruncated,
				},
				Evidence: model.CommandEvidence{
					FinishedAt:      time.Date(2026, 7, 6, 1, 2, 3, 0, time.UTC),
					ExitStatus:      model.ExitStatus{Started: true, Exited: true, Success: true, ExitCode: 0},
					Stdout:          tt.evidenceStdout,
					StdoutBytes:     int64(len(tt.evidenceStdout)),
					StdoutTruncated: tt.evidenceTruncated,
				},
			}}
			probe := New(Config{
				Name:       "row_count_baseline",
				Query:      "select count(*) = 101 from public.items",
				ExpectTrue: true,
				Timeout:    time.Second,
			}, runner)

			report, err := probe.Run(context.Background(), model.RunningPostgres{ConnString: connString})
			if err != nil {
				t.Fatalf("run probe: %v", err)
			}
			if len(report.Checks) != 1 || report.Checks[0].Status != tt.wantStatus {
				t.Fatalf("checks = %#v, want status %q", report.Checks, tt.wantStatus)
			}
			if !strings.Contains(report.Checks[0].Message, tt.wantMessage) {
				t.Fatalf("check message = %q, want %q", report.Checks[0].Message, tt.wantMessage)
			}
			if report.Checks[0].Attributes["assertion"] != "boolean_true" {
				t.Fatalf("check attributes = %#v", report.Checks[0].Attributes)
			}
			if got, want := runner.invocation.Args, []string{
				"-X", "-q", "-A", "-t", "-F", "|", "-v", "ON_ERROR_STOP=1", "-d", connString,
				"-c", "SELECT pg_catalog.pg_typeof(q.value)::pg_catalog.oid, q.* FROM (\nselect count(*) = 101 from public.items\n) AS q(value) LIMIT 2",
			}; !reflect.DeepEqual(got, want) {
				t.Fatalf("args = %#v, want %#v", got, want)
			}
			if runner.invocation.MaxOutputBytes != maxAssertionOutputBytes {
				t.Fatalf("MaxOutputBytes = %d", runner.invocation.MaxOutputBytes)
			}
			if len(report.Evidence) != 1 || report.Evidence[0].Command == nil {
				t.Fatalf("evidence = %#v", report.Evidence)
			}
			wantFormat := ""
			if tt.wantStatus == model.CheckStatusPassed {
				wantFormat = "bool-v1"
				if err := sqlproof.ValidatePassed(report.Checks[0], report.Evidence[0]); err != nil {
					t.Fatalf("generated SQL proof does not validate: %v", err)
				}
			}
			for _, attributes := range []map[string]string{report.Checks[0].Attributes, report.Evidence[0].Attributes} {
				if got := attributes["assertion_format"]; got != wantFormat {
					t.Fatalf("assertion_format = %q, want %q", got, wantFormat)
				}
			}
			if report.Evidence[0].Command.Stdout != "" {
				t.Fatalf("assertion stdout was retained: %q", report.Evidence[0].Command.Stdout)
			}
			if got, want := report.Evidence[0].Command.StdoutBytes, int64(len(tt.evidenceStdout)); got != want {
				t.Fatalf("StdoutBytes = %d, want %d", got, want)
			}
			if got, want := report.Evidence[0].Command.StdoutTruncated, tt.evidenceTruncated; got != want {
				t.Fatalf("StdoutTruncated = %t, want %t", got, want)
			}
			if report.Evidence[0].Attributes["stdout_policy"] != "assertion_value_not_retained" {
				t.Fatalf("evidence attributes = %#v", report.Evidence[0].Attributes)
			}
		})
	}
}

func TestAssertionQueryBoundaries(t *testing.T) {
	const prefix = "SELECT pg_catalog.pg_typeof(q.value)::pg_catalog.oid, q.* FROM (\n"
	const suffix = "\n) AS q(value) LIMIT 2"
	for _, tt := range []struct{ query, body string }{
		{"select true; \n", "select true"},
		{"select ';' = ';';", "select ';' = ';'"},
		{"select true -- inline comment", "select true -- inline comment"},
		{"select false; select true;", "select false; select true"},
	} {
		if got, want := sqlproof.AssertionQuery(tt.query, false), prefix+tt.body+suffix; got != want {
			t.Errorf("assertionQuery(%q) = %q, want %q", tt.query, got, want)
		}
	}
}

func TestRunFailsWhenPSQLExitsNonZero(t *testing.T) {
	runner := &fakeRunner{result: command.Result{
		Evidence: model.CommandEvidence{
			FinishedAt: time.Date(2026, 7, 6, 1, 2, 3, 0, time.UTC),
			ExitStatus: model.ExitStatus{Started: true, Exited: true, ExitCode: 3},
			Stderr:     "ERROR: relation does not exist",
		},
	}}
	probe := New(Config{Name: "invariant", Query: "select count(*) from missing"}, runner)

	report, err := probe.Run(context.Background(), model.RunningPostgres{ConnString: "postgresql://verify"})
	if err != nil {
		t.Fatalf("run probe: %v", err)
	}
	if len(report.Checks) != 1 || report.Checks[0].Status != model.CheckStatusFailed {
		t.Fatalf("expected failed check, got %#v", report.Checks)
	}
	if !strings.Contains(report.Checks[0].Message, "exit code 3") {
		t.Fatalf("expected exit status in message, got %q", report.Checks[0].Message)
	}
	if !strings.Contains(report.Checks[0].Message, "relation does not exist") {
		t.Fatalf("expected stderr in message, got %q", report.Checks[0].Message)
	}
}

func TestRunFailsWithoutQuery(t *testing.T) {
	report, err := New(Config{}, &fakeRunner{}).Run(context.Background(), model.RunningPostgres{ConnString: "postgresql://verify"})
	if err != nil {
		t.Fatalf("run probe: %v", err)
	}
	if len(report.Checks) != 1 || report.Checks[0].Status != model.CheckStatusFailed {
		t.Fatalf("expected failed check, got %#v", report.Checks)
	}
}

func TestRunFailsWithoutConnection(t *testing.T) {
	runner := &fakeRunner{}
	report, err := New(Config{Query: "select true", ExpectTrue: true}, runner).Run(
		context.Background(),
		model.RunningPostgres{},
	)
	if err != nil {
		t.Fatalf("run probe: %v", err)
	}
	if len(report.Checks) != 1 || report.Checks[0].Status != model.CheckStatusFailed ||
		!strings.Contains(report.Checks[0].Message, "conn_string is required") {
		t.Fatalf("checks = %#v", report.Checks)
	}
	if runner.invocation.Path != "" {
		t.Fatalf("runner was invoked: %#v", runner.invocation)
	}
}

func TestRunConvertsRunnerErrorToFailedAssertion(t *testing.T) {
	runner := &fakeRunner{
		result: command.Result{Evidence: model.CommandEvidence{
			FinishedAt: time.Date(2026, 7, 6, 1, 2, 3, 0, time.UTC),
			Stdout:     "unexpected-value",
		}},
		err: errors.New("execution unavailable"),
	}
	report, err := New(Config{Query: "select true", ExpectTrue: true}, runner).Run(
		context.Background(),
		model.RunningPostgres{ConnString: "postgresql://verify"},
	)
	if err != nil {
		t.Fatalf("run probe: %v", err)
	}
	if len(report.Checks) != 1 || report.Checks[0].Status != model.CheckStatusFailed ||
		!strings.Contains(report.Checks[0].Message, "execution unavailable") {
		t.Fatalf("checks = %#v", report.Checks)
	}
	if len(report.Evidence) != 1 || report.Evidence[0].Command == nil ||
		report.Evidence[0].Command.Stdout != "" {
		t.Fatalf("assertion output was retained after runner failure: %#v", report.Evidence)
	}
}

func TestDescriptorAndConfigContract(t *testing.T) {
	probe := New(Config{Name: " select_1 ", Query: "select 1"}, &fakeRunner{})
	if probe.Type() != model.ProbeSQL {
		t.Fatalf("Type() = %q", probe.Type())
	}
	if got, want := probe.Descriptor(), (model.ProbeDescriptor{Type: model.ProbeSQL, Name: "select_1"}); got != want {
		t.Fatalf("Descriptor() = %#v, want %#v", got, want)
	}
	if err := ValidateConfig(Config{Query: "select true", ExpectTrue: true}); err != nil {
		t.Fatalf("ValidateConfig(valid) error = %v", err)
	}
	if err := ValidateConfig(Config{}); err == nil || !strings.Contains(err.Error(), "query is required") {
		t.Fatalf("ValidateConfig(empty) error = %v", err)
	}
	if got := New(Config{}, &fakeRunner{}).Descriptor(); got != (model.ProbeDescriptor{Type: model.ProbeSQL, Name: "sql"}) {
		t.Fatalf("default Descriptor() = %#v", got)
	}
	if got := New(Config{Binary: "/opt/postgres/bin/psql"}, &fakeRunner{}).binary(); got != "/opt/postgres/bin/psql" {
		t.Fatalf("binary() = %q", got)
	}
}

func TestNewConstructsDefaultRunner(t *testing.T) {
	probe := New(Config{Timeout: time.Second}, nil)
	if probe.runner == nil {
		t.Fatal("default runner is nil")
	}
}

func TestAssertionEvidenceSuppressionGuardsAndInitializesAttributes(t *testing.T) {
	suppressAssertionOutput(nil)
	record := model.EvidenceRecord{}
	suppressAssertionOutput(&record)
	if record.Attributes != nil {
		t.Fatalf("record without command was modified: %#v", record)
	}
	record.Command = &model.CommandEvidence{Stdout: "t", StdoutBytes: 1}
	suppressAssertionOutput(&record)
	if record.Command.Stdout != "" || record.Command.StdoutBytes != 1 ||
		record.Attributes["stdout_policy"] != "assertion_value_not_retained" {
		t.Fatalf("suppressed record = %#v", record)
	}
}

func TestCommandEvidenceUsesCollectionTimeWhenCommandDidNotFinish(t *testing.T) {
	record := commandEvidence(model.CommandEvidence{})
	if record.CollectedAt.IsZero() || !strings.HasPrefix(record.ID, "sql:run:") ||
		record.Attributes["operation"] != "run" {
		t.Fatalf("command evidence = %#v", record)
	}
}

type fakeRunner struct {
	invocation command.Invocation
	result     command.Result
	err        error
}

func (r *fakeRunner) Run(_ context.Context, inv command.Invocation) (command.Result, error) {
	r.invocation = inv
	return r.result, r.err
}

func TestTimestampAssertionRequiresPausedReplayInSameStatement(t *testing.T) {
	const key = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	runner := &fakeRunner{result: command.Result{
		Raw:      command.RawEvidence{Stdout: []byte(sqlproof.BoolV1Result)},
		Evidence: model.CommandEvidence{StdoutBytes: int64(len(sqlproof.BoolV1Result)), ExitStatus: model.ExitStatus{Started: true, Exited: true, Success: true}},
	}}
	pg := model.RunningPostgres{ConnString: "postgresql://test", TimestampStartKey: key}
	r, err := New(Config{Query: "select true", ExpectTrue: true}, runner).Run(context.Background(), pg)
	if err != nil {
		t.Fatal(err)
	}
	query := runner.invocation.Args[len(runner.invocation.Args)-1]
	if !strings.Contains(query, "CASE WHEN pg_catalog.pg_is_in_recovery() THEN pg_catalog.pg_get_wal_replay_pause_state() = 'paused' ELSE false END") ||
		r.Evidence[0].Attributes[sqlproof.TimestampStartKey] != key || r.Checks[0].Status != model.CheckStatusPassed {
		t.Fatalf("unbound query %q, check %+v", query, r.Checks[0])
	}
}
