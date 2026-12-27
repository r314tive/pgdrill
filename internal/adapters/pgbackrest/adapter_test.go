package pgbackrest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/restorechecks/pgverifybackup"
	"github.com/r314tive/pgdrill/internal/testkit"
	"github.com/r314tive/pgdrill/internal/testkit/conformance"
)

func TestProviderConformance(t *testing.T) {
	fixture := readFixture(t, "testdata/info-output.json")
	conformance.Provider(t, func(t *testing.T) conformance.ProviderCase {
		return conformance.ProviderCase{
			Provider: New(Config{
				Binary:         "/usr/local/bin/pgbackrest",
				Stanza:         "main",
				Timeout:        time.Minute,
				RestoreTimeout: 30 * time.Minute,
			}, &fakeRunner{result: successResult(fixture)}),
			Type: model.ProviderPGBackRest,
			Target: model.TargetSpec{
				Type:    model.RestoreTargetLocal,
				WorkDir: filepath.Join(t.TempDir(), "restore"),
			},
			RecoveryTarget:   model.RecoveryTarget{Type: model.RecoveryTargetLatest},
			PlanningTargets:  conformance.CanonicalRecoveryTargets(),
			ExpectedBackupID: "pgbackrest:main/20240502-030405F_20240503-030405D",
		}
	})
}

func TestParseInfo(t *testing.T) {
	data := readFixture(t, "testdata/info-output.json")

	backups, err := ParseInfo(data, "fallback")
	if err != nil {
		t.Fatalf("parse pgbackrest info: %v", err)
	}
	if len(backups) != 3 {
		t.Fatalf("expected 3 backups, got %d", len(backups))
	}

	full := backups[0]
	if full.ID != "pgbackrest:main/20240502-030405F" {
		t.Fatalf("unexpected full id %q", full.ID)
	}
	if full.Provider != model.ProviderPGBackRest {
		t.Fatalf("unexpected provider %q", full.Provider)
	}
	if full.ProviderID != "main/20240502-030405F" {
		t.Fatalf("unexpected provider id %q", full.ProviderID)
	}
	if full.ParentID != "" {
		t.Fatalf("unexpected full parent id %q", full.ParentID)
	}
	if full.Kind != model.BackupKindFull {
		t.Fatalf("expected full kind, got %q", full.Kind)
	}
	if full.Status != model.BackupStatusAvailable {
		t.Fatalf("expected available full backup, got %q", full.Status)
	}
	if full.PostgreSQLVersion != "16" {
		t.Fatalf("unexpected postgres version %q", full.PostgreSQLVersion)
	}
	if full.WALRange.StartSegment != "0000000100000000000000A1" || full.WALRange.EndLSN != "0/A2000028" {
		t.Fatalf("unexpected WAL range %#v", full.WALRange)
	}
	if full.StartedAt == nil || !full.StartedAt.Equal(time.Unix(1714619045, 0).UTC()) {
		t.Fatalf("unexpected started_at %#v", full.StartedAt)
	}
	if full.Metadata["system_identifier"] != "73924987654321" {
		t.Fatalf("unexpected metadata %#v", full.Metadata)
	}
	if full.Metadata["repository_size"] != "123456789" || full.Metadata["backup_size"] != "987654321" {
		t.Fatalf("unexpected size metadata %#v", full.Metadata)
	}

	diff := backups[1]
	if diff.Kind != model.BackupKindDifferential {
		t.Fatalf("expected differential kind, got %q", diff.Kind)
	}
	if diff.ParentID != "20240502-030405F" {
		t.Fatalf("unexpected diff parent id %q", diff.ParentID)
	}
	if diff.Metadata["reference_total"] != "1" {
		t.Fatalf("unexpected diff metadata %#v", diff.Metadata)
	}

	incremental := backups[2]
	if incremental.Kind != model.BackupKindIncremental {
		t.Fatalf("expected incremental kind, got %q", incremental.Kind)
	}
	if incremental.Status != model.BackupStatusFailed {
		t.Fatalf("expected failed incremental status, got %q", incremental.Status)
	}
}

func TestParseInfoRejectsMalformedTimestamp(t *testing.T) {
	_, err := ParseInfo([]byte(`[{
		"name": "main",
		"status": {"code": 0},
		"backup": [{
			"label": "20240502-030405F",
			"type": "full",
			"error": false,
			"timestamp": {"start": "not-a-time", "stop": 1714619046}
		}]
	}]`), "main")
	if err == nil || !strings.Contains(err.Error(), "unsupported time format") {
		t.Fatalf("ParseInfo() error = %v", err)
	}
}

func TestParseInfoRejectsConflictingAliases(t *testing.T) {
	_, err := ParseInfo([]byte(`[{
		"name": "main",
		"status": {"code": 0},
		"backup": [{"label": "first", "set": "second", "error": false}]
	}]`), "main")

	if err == nil || !strings.Contains(err.Error(), "backup label aliases") {
		t.Fatalf("ParseInfo() error = %v", err)
	}
}

func TestCollectStanzasRejectsExcessiveCount(t *testing.T) {
	_, err := collectStanzas(make([]any, model.MaxBackupsPerCatalog+1))
	if err == nil || !strings.Contains(err.Error(), "exceed maximum count") {
		t.Fatalf("collectStanzas() error = %v", err)
	}
}

func TestParseTimeValueRejectsFractionalOrNegativeEpoch(t *testing.T) {
	for _, value := range []any{1.5, json.Number("-1"), "-1"} {
		if _, _, err := parseTimeValue(value); err == nil {
			t.Fatalf("parseTimeValue(%#v) succeeded", value)
		}
	}
}

func TestDiscoveryRequiresPositiveAvailabilityProof(t *testing.T) {
	tests := []struct {
		name       string
		stanzaData string
		wantStatus model.BackupStatus
	}{
		{
			name:       "healthy stanza and explicit successful backup",
			stanzaData: `"status":{"code":0,"message":"ok"},"backup":[{"label":"full","error":false}]`,
			wantStatus: model.BackupStatusAvailable,
		},
		{
			name:       "missing backup error",
			stanzaData: `"status":{"code":0,"message":"ok"},"backup":[{"label":"full"}]`,
			wantStatus: model.BackupStatusFailed,
		},
		{
			name:       "missing stanza status",
			stanzaData: `"backup":[{"label":"full","error":false}]`,
			wantStatus: model.BackupStatusFailed,
		},
		{
			name:       "missing stanza status code",
			stanzaData: `"status":{"message":"unknown"},"backup":[{"label":"full","error":false}]`,
			wantStatus: model.BackupStatusFailed,
		},
		{
			name:       "nonzero stanza status",
			stanzaData: `"status":{"code":1,"message":"stanza invalid"},"backup":[{"label":"full","error":false}]`,
			wantStatus: model.BackupStatusFailed,
		},
		{
			name:       "explicit backup error",
			stanzaData: `"status":{"code":0,"message":"ok"},"backup":[{"label":"full","error":true}]`,
			wantStatus: model.BackupStatusFailed,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := []byte(`[{"name":"main",` + test.stanzaData + `}]`)

			backups, err := ParseInfo(input, "main")
			if err != nil {
				t.Fatalf("ParseInfo() error = %v", err)
			}
			if len(backups) != 1 || backups[0].Status != test.wantStatus {
				t.Fatalf("ParseInfo() backups = %#v, want one %q backup", backups, test.wantStatus)
			}

			catalog, err := New(
				Config{Stanza: "main"},
				&fakeRunner{result: successResult(input)},
			).DiscoverBackups(context.Background())
			if err != nil {
				t.Fatalf("DiscoverBackups() error = %v", err)
			}
			if len(catalog.Backups) != 1 || catalog.Backups[0].Status != test.wantStatus {
				t.Fatalf(
					"DiscoverBackups() backups = %#v, want one %q backup",
					catalog.Backups,
					test.wantStatus,
				)
			}
		})
	}
}

func TestParseInfoDoesNotGuessDatabaseMetadataAcrossHistories(t *testing.T) {
	backups, err := ParseInfo([]byte(`[
  {
    "name": "main",
    "db": [
      {"id": 1, "system-id": 111, "version": "15"},
      {"id": 2, "system-id": 222, "version": "16"}
    ],
    "backup": [
      {"label": "20240502-030405F", "type": "full"},
      {"label": "20240503-030405F", "type": "full", "database": {"id": 3}}
    ]
  }
]`), "")
	if err != nil {
		t.Fatalf("parse pgbackrest info: %v", err)
	}
	for _, backup := range backups {
		if backup.PostgreSQLVersion != "" || backup.Metadata["system_identifier"] != "" {
			t.Fatalf("unexpected guessed database metadata in %#v", backup)
		}
	}
}

func TestParseInfoRejectsCoercedIdentityBooleanAndStatusFields(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{
			name:  "numeric stanza name",
			input: `[{"name":1,"backup":[]}]`,
		},
		{
			name:  "numeric backup label",
			input: `[{"name":"main","backup":[{"label":20240502030405,"error":false}]}]`,
		},
		{
			name:  "boolean prior label",
			input: `[{"name":"main","backup":[{"label":"20240502-030405F","prior":true,"error":false}]}]`,
		},
		{
			name:  "string error flag",
			input: `[{"name":"main","backup":[{"label":"20240502-030405F","error":"false"}]}]`,
		},
		{
			name:  "scalar stanza status",
			input: `[{"name":"main","status":"ok","backup":[]}]`,
		},
		{
			name:  "boolean stanza status code",
			input: `[{"name":"main","status":{"code":true},"backup":[]}]`,
		},
		{
			name:  "numeric backup type",
			input: `[{"name":"main","backup":[{"label":"20240502-030405F","type":1,"error":false}]}]`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if backups, err := ParseInfo([]byte(test.input), "main"); err == nil {
				t.Fatalf("ParseInfo() accepted coerced field: %#v", backups)
			}
		})
	}
}

func TestParseInfoRequiresBackupArray(t *testing.T) {
	for _, value := range []string{`{}`, `"none"`, `1`, `true`, `null`} {
		t.Run(value, func(t *testing.T) {
			input := `[{"name":"main","status":{"code":0},"backup":` + value + `}]`
			if backups, err := ParseInfo([]byte(input), "main"); err == nil {
				t.Fatalf("ParseInfo() accepted backup=%s: %#v", value, backups)
			}
		})
	}
	if backups, err := ParseInfo(
		[]byte(`[{"name":"main","status":{"code":0},"backup":[]}]`),
		"main",
	); err != nil || len(backups) != 0 {
		t.Fatalf("ParseInfo(empty backup array) = %#v, %v", backups, err)
	}
}

func TestAdapterDiscoverBackupsRunsPgBackRestInfo(t *testing.T) {
	fixture := readFixture(t, "testdata/info-output.json")
	runner := &fakeRunner{result: successResult(fixture)}
	adapter := New(Config{
		Binary:     "/usr/local/bin/pgbackrest",
		ConfigPath: "/etc/pgbackrest.conf",
		Stanza:     "main",
		Repo:       "1",
		Timeout:    45 * time.Second,
		Env: map[string]string{
			"PGBACKREST_REPO1_PATH": "/repo",
		},
		RedactValues: []string{"secret"},
	}, runner)

	catalog, err := adapter.DiscoverBackups(context.Background())
	if err != nil {
		t.Fatalf("discover backups: %v", err)
	}
	if catalog.Provider != model.ProviderPGBackRest {
		t.Fatalf("unexpected provider %q", catalog.Provider)
	}
	if len(catalog.Backups) != 3 {
		t.Fatalf("expected 3 backups, got %d", len(catalog.Backups))
	}
	if len(catalog.Evidence) != 1 {
		t.Fatalf("expected command evidence, got %#v", catalog.Evidence)
	}
	if got, want := runner.invocation.Path, "/usr/local/bin/pgbackrest"; got != want {
		t.Fatalf("unexpected command path: got %q want %q", got, want)
	}
	wantArgs := []string{"--config=/etc/pgbackrest.conf", "--stanza=main", "--repo=1", "info", "--output=json"}
	if !reflect.DeepEqual(runner.invocation.Args, wantArgs) {
		t.Fatalf("unexpected args:\ngot  %#v\nwant %#v", runner.invocation.Args, wantArgs)
	}
	if runner.invocation.Timeout != 45*time.Second {
		t.Fatalf("unexpected timeout %s", runner.invocation.Timeout)
	}
	if runner.invocation.Env["PGBACKREST_REPO1_PATH"] != "/repo" {
		t.Fatalf("unexpected env %#v", runner.invocation.Env)
	}
	if got, want := runner.invocation.RedactValues, []string{"secret"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected redactions: got %#v want %#v", got, want)
	}
}

func TestDiscoverRedactsMetadataWithoutBreakingPGBackRestRestoreIdentity(t *testing.T) {
	adapter := New(Config{
		Stanza:       "main",
		RedactValues: []string{"73924987654321"},
	}, &fakeRunner{
		result: successResult(readFixture(t, "testdata/info-output.json")),
	})

	catalog, err := adapter.DiscoverBackups(context.Background())
	if err != nil {
		t.Fatalf("discover backups: %v", err)
	}
	backup := catalog.Backups[0]
	if backup.ProviderID == "" || backup.Metadata["system_identifier"] != "[REDACTED]" {
		t.Fatalf("unexpected redacted backup %#v", backup)
	}
	plan, err := adapter.PlanRestore(
		context.Background(),
		backup,
		model.RecoveryTarget{Type: model.RecoveryTargetLatest},
		model.TargetSpec{
			Type:    model.RestoreTargetLocal,
			WorkDir: filepath.Join(t.TempDir(), "restore"),
		},
	)
	if err != nil {
		t.Fatalf("plan discovered backup: %v", err)
	}
	if plan.BackupID != backup.ID {
		t.Fatalf("restore plan identity drift: plan=%q backup=%q", plan.BackupID, backup.ID)
	}
}

func TestDiscoverRejectsRedactionOfCanonicalPGBackRestIdentityWithoutLeak(t *testing.T) {
	const secret = "20240502-030405F"
	adapter := New(Config{
		Stanza:       "main",
		RedactValues: []string{secret},
	}, &fakeRunner{
		result: successResult(readFixture(t, "testdata/info-output.json")),
	})

	_, err := adapter.DiscoverBackups(context.Background())

	if err == nil || !strings.Contains(err.Error(), "canonical field") {
		t.Fatalf("DiscoverBackups() error = %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("DiscoverBackups() leaked canonical identity: %v", err)
	}
}

func TestAdapterDiscoverBackupsReturnsStructuredCommandFailure(t *testing.T) {
	runner := &fakeRunner{result: command.Result{
		Raw: command.RawEvidence{Stderr: []byte("boom")},
		Evidence: model.CommandEvidence{
			ExitStatus: model.ExitStatus{
				Started:  true,
				Exited:   true,
				ExitCode: 42,
			},
			Stderr: "boom",
		},
	}}
	adapter := New(Config{}, runner)

	catalog, err := adapter.DiscoverBackups(context.Background())
	if err == nil {
		t.Fatal("expected command failure")
	}
	if !strings.Contains(err.Error(), "exit code 42") {
		t.Fatalf("expected structured exit summary, got %v", err)
	}
	if len(catalog.Evidence) != 1 {
		t.Fatalf("expected evidence on failure, got %#v", catalog.Evidence)
	}
}

func TestValidateCatalogSkipsPgBackRestChecksUntilEnabled(t *testing.T) {
	report, err := New(Config{}, &fakeRunner{}).ValidateCatalog(context.Background(), model.BackupCatalog{}, model.Backup{}, model.RecoveryTarget{})
	if err != nil {
		t.Fatalf("validate catalog: %v", err)
	}
	if len(report.Checks) != 2 {
		t.Fatalf("expected two skipped checks, got %#v", report.Checks)
	}
	for _, check := range report.Checks {
		if check.Status != model.CheckStatusSkipped {
			t.Fatalf("expected skipped check, got %#v", check)
		}
	}
	if report.Checks[0].Name != "pgbackrest-check" {
		t.Fatalf("unexpected skipped check name %q", report.Checks[0].Name)
	}
	if report.Checks[1].Name != "pgbackrest-verify" {
		t.Fatalf("unexpected skipped verify name %q", report.Checks[1].Name)
	}
}

func TestValidateCatalogRunsPgBackRestCheck(t *testing.T) {
	runner := &fakeRunner{result: successResult([]byte("check ok\n"))}
	report, err := New(Config{
		Binary:       "/usr/local/bin/pgbackrest",
		ConfigPath:   "/etc/pgbackrest.conf",
		Stanza:       "main",
		Repo:         "1",
		Timeout:      time.Minute,
		RedactValues: []string{"secret"},
		Check: CheckConfig{
			Enabled:        true,
			Timeout:        2 * time.Minute,
			ArchiveTimeout: 30 * time.Second,
			RedactValues:   []string{"check-secret"},
		},
	}, runner).ValidateCatalog(context.Background(), model.BackupCatalog{}, model.Backup{}, model.RecoveryTarget{})
	if err != nil {
		t.Fatalf("validate catalog: %v", err)
	}
	if len(report.Checks) != 2 {
		t.Fatalf("expected check and skipped verify, got %#v", report.Checks)
	}
	if report.Checks[0].Name != "pgbackrest-check" || report.Checks[0].Status != model.CheckStatusPassed {
		t.Fatalf("unexpected check %#v", report.Checks[0])
	}
	if report.Checks[1].Name != "pgbackrest-verify" || report.Checks[1].Status != model.CheckStatusSkipped {
		t.Fatalf("unexpected verify check %#v", report.Checks[1])
	}
	if len(report.Evidence) != 1 {
		t.Fatalf("expected command evidence, got %#v", report.Evidence)
	}
	wantArgs := []string{"--config=/etc/pgbackrest.conf", "--stanza=main", "--repo=1", "check", "--archive-timeout=30"}
	if !reflect.DeepEqual(runner.invocation.Args, wantArgs) {
		t.Fatalf("unexpected check args:\ngot  %#v\nwant %#v", runner.invocation.Args, wantArgs)
	}
	if runner.invocation.Timeout != 2*time.Minute {
		t.Fatalf("unexpected check timeout %s", runner.invocation.Timeout)
	}
	if got, want := runner.invocation.RedactValues, []string{"secret", "check-secret"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected check redactions: got %#v want %#v", got, want)
	}
}

func TestCheckArgsMapCompatibleArchiveOptions(t *testing.T) {
	tests := []struct {
		name  string
		check CheckConfig
		want  string
	}{
		{name: "disable archive check", check: CheckConfig{NoArchiveCheck: true}, want: "--no-archive-check"},
		{name: "disable archive mode check", check: CheckConfig{NoArchiveModeCheck: true}, want: "--no-archive-mode-check"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := New(Config{Stanza: "main", Check: tt.check}, &fakeRunner{}).checkArgs()
			count := 0
			for _, arg := range args {
				if arg == tt.want {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("expected %q exactly once in %#v", tt.want, args)
			}
		})
	}
}

func TestValidateCatalogReportsPgBackRestCheckFailure(t *testing.T) {
	runner := &fakeRunner{result: command.Result{
		Raw: command.RawEvidence{Stderr: []byte("archive missing")},
		Evidence: model.CommandEvidence{
			Path:   "pgbackrest",
			Args:   []string{"check"},
			Stderr: "archive missing",
			ExitStatus: model.ExitStatus{
				Started:  true,
				Exited:   true,
				ExitCode: 28,
			},
			FinishedAt: time.Date(2024, 5, 3, 4, 0, 0, 0, time.UTC),
		},
	}}
	report, err := New(Config{Check: CheckConfig{Enabled: true}}, runner).ValidateCatalog(context.Background(), model.BackupCatalog{}, model.Backup{}, model.RecoveryTarget{})
	if err != nil {
		t.Fatalf("validate catalog: %v", err)
	}
	if len(report.Checks) != 2 {
		t.Fatalf("expected failed check and skipped verify, got %#v", report.Checks)
	}
	if report.Checks[0].Status != model.CheckStatusFailed {
		t.Fatalf("expected failed check, got %#v", report.Checks[0])
	}
	if !strings.Contains(report.Checks[0].Message, "exit code 28") {
		t.Fatalf("expected structured exit status, got %#v", report.Checks[0])
	}
	if report.Checks[1].Name != "pgbackrest-verify" || report.Checks[1].Status != model.CheckStatusSkipped {
		t.Fatalf("unexpected verify check %#v", report.Checks[1])
	}
}

func TestValidateCatalogRunsPgBackRestVerify(t *testing.T) {
	runner := &fakeRunner{result: successResult([]byte("verify ok\n"))}
	report, err := New(Config{
		Binary:       "/usr/local/bin/pgbackrest",
		ConfigPath:   "/etc/pgbackrest.conf",
		Stanza:       "main",
		Repo:         "1",
		Timeout:      time.Minute,
		RedactValues: []string{"secret"},
		Verify: VerifyConfig{
			Enabled:      true,
			Timeout:      2 * time.Minute,
			Output:       "text",
			Verbose:      true,
			RedactValues: []string{"verify-secret"},
		},
	}, runner).ValidateCatalog(context.Background(), model.BackupCatalog{}, model.Backup{
		ID:         "pgbackrest:main/20240502-030405F",
		Provider:   model.ProviderPGBackRest,
		ProviderID: "main/20240502-030405F",
	}, model.RecoveryTarget{})
	if err != nil {
		t.Fatalf("validate catalog: %v", err)
	}
	if len(report.Checks) != 2 {
		t.Fatalf("expected skipped check and verify, got %#v", report.Checks)
	}
	if report.Checks[0].Name != "pgbackrest-check" || report.Checks[0].Status != model.CheckStatusSkipped {
		t.Fatalf("unexpected check %#v", report.Checks[0])
	}
	if report.Checks[1].Name != "pgbackrest-verify" || report.Checks[1].Status != model.CheckStatusPassed {
		t.Fatalf("unexpected verify %#v", report.Checks[1])
	}
	if got := report.Checks[1].Attributes["backup_provider_id"]; got != "main/20240502-030405F" {
		t.Fatalf("verify selected backup binding = %q", got)
	}
	if len(report.Evidence) != 1 {
		t.Fatalf("expected verify evidence, got %#v", report.Evidence)
	}
	wantArgs := []string{"--config=/etc/pgbackrest.conf", "--stanza=main", "--repo=1", "verify", "--set=20240502-030405F", "--output=text", "--verbose"}
	if !reflect.DeepEqual(runner.invocation.Args, wantArgs) {
		t.Fatalf("unexpected verify args:\ngot  %#v\nwant %#v", runner.invocation.Args, wantArgs)
	}
	if runner.invocation.Timeout != 2*time.Minute {
		t.Fatalf("unexpected verify timeout %s", runner.invocation.Timeout)
	}
	if got, want := runner.invocation.RedactValues, []string{"secret", "verify-secret"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected verify redactions: got %#v want %#v", got, want)
	}
}

func TestValidateCatalogReportsPgBackRestVerifyFailure(t *testing.T) {
	runner := &fakeRunner{result: command.Result{
		Raw: command.RawEvidence{Stderr: []byte("checksum mismatch")},
		Evidence: model.CommandEvidence{
			Path:   "pgbackrest",
			Args:   []string{"verify"},
			Stderr: "checksum mismatch",
			ExitStatus: model.ExitStatus{
				Started:  true,
				Exited:   true,
				ExitCode: 29,
			},
			FinishedAt: time.Date(2024, 5, 3, 4, 0, 0, 0, time.UTC),
		},
	}}
	report, err := New(Config{
		Stanza: "main",
		Verify: VerifyConfig{
			Enabled: true,
		},
	}, runner).ValidateCatalog(context.Background(), model.BackupCatalog{}, model.Backup{
		ID:         "pgbackrest:main/20240502-030405F",
		Provider:   model.ProviderPGBackRest,
		ProviderID: "main/20240502-030405F",
	}, model.RecoveryTarget{})
	if err != nil {
		t.Fatalf("validate catalog: %v", err)
	}
	if len(report.Checks) != 2 {
		t.Fatalf("expected skipped check and failed verify, got %#v", report.Checks)
	}
	if report.Checks[1].Status != model.CheckStatusFailed {
		t.Fatalf("expected failed verify, got %#v", report.Checks[1])
	}
	if !strings.Contains(report.Checks[1].Message, "exit code 29") {
		t.Fatalf("expected structured exit status, got %#v", report.Checks[1])
	}
}

func TestValidateCatalogVerifyRequiresPgBackRestBackup(t *testing.T) {
	_, err := New(Config{Verify: VerifyConfig{Enabled: true}}, &fakeRunner{}).ValidateCatalog(context.Background(), model.BackupCatalog{}, model.Backup{
		Provider:   model.ProviderWALG,
		ProviderID: "base_00000001000000000000007F",
	}, model.RecoveryTarget{})
	if err == nil || !strings.Contains(err.Error(), "provider") {
		t.Fatalf("expected provider validation error, got %v", err)
	}
}

func TestPlanRestoreBuildsPgBackRestRestoreStep(t *testing.T) {
	inclusive := false
	adapter := New(Config{
		Binary:         "/usr/local/bin/pgbackrest",
		ConfigPath:     "/etc/pgbackrest.conf",
		Stanza:         "main",
		Repo:           "1",
		WorkDir:        "/var/lib/pgbackrest",
		Timeout:        5 * time.Minute,
		RestoreTimeout: 4 * time.Hour,
		Env: map[string]string{
			"PGBACKREST_REPO1_PATH": "/repo",
		},
		RedactValues: []string{"secret"},
	}, nil)

	plan, err := adapter.PlanRestore(context.Background(), model.Backup{
		ID:          "pgbackrest:main/20240502-030405F",
		Provider:    model.ProviderPGBackRest,
		ProviderID:  "main/20240502-030405F",
		ClusterName: "main",
	}, model.RecoveryTarget{
		Type:      model.RecoveryTargetTimestamp,
		Value:     "2026-07-06T01:02:03Z",
		Timeline:  "latest",
		Inclusive: &inclusive,
	}, model.TargetSpec{
		Type:    model.RestoreTargetLocal,
		WorkDir: "/tmp/pgdrill/main",
	})
	if err != nil {
		t.Fatalf("plan restore: %v", err)
	}

	if plan.Provider != model.ProviderPGBackRest {
		t.Fatalf("unexpected provider %q", plan.Provider)
	}
	if plan.BackupID != "pgbackrest:main/20240502-030405F" {
		t.Fatalf("unexpected backup id %q", plan.BackupID)
	}
	if plan.Runtime.DataDirectory != "/tmp/pgdrill/main/data" {
		t.Fatalf("unexpected data directory %q", plan.Runtime.DataDirectory)
	}
	if plan.Runtime.Environment["PGBACKREST_REPO1_PATH"] != "/repo" {
		t.Fatalf("unexpected runtime env %#v", plan.Runtime.Environment)
	}
	if len(plan.Steps) != 1 {
		t.Fatalf("expected one restore step, got %#v", plan.Steps)
	}

	step := plan.Steps[0]
	if step.Name != "pgbackrest-restore" {
		t.Fatalf("unexpected step name %q", step.Name)
	}
	if step.Command == nil {
		t.Fatal("expected command step")
	}
	wantArgs := []string{
		"--config=/etc/pgbackrest.conf",
		"--stanza=main",
		"--repo=1",
		"restore",
		"--set=20240502-030405F",
		"--pg1-path=/tmp/pgdrill/main/data",
		"--reset-pg1-host",
		"--type=time",
		"--target=2026-07-06 01:02:03+00:00",
		"--target-timeline=latest",
		"--target-exclusive",
		"--target-action=pause",
	}
	if !reflect.DeepEqual(step.Command.Args, wantArgs) {
		t.Fatalf("unexpected restore args:\ngot  %#v\nwant %#v", step.Command.Args, wantArgs)
	}
	if step.Command.Path != "/usr/local/bin/pgbackrest" {
		t.Fatalf("unexpected command path %q", step.Command.Path)
	}
	if step.Command.Timeout != "4h0m0s" {
		t.Fatalf("unexpected timeout %q", step.Command.Timeout)
	}
	if step.Command.Env["PGBACKREST_REPO1_PATH"] != "/repo" {
		t.Fatalf("unexpected command env %#v", step.Command.Env)
	}
	if got, want := step.Command.Redactions, []string{"secret"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected redactions: got %#v want %#v", got, want)
	}
	if len(plan.Evidence) != 1 || plan.Evidence[0].Kind != model.EvidencePlan {
		t.Fatalf("expected plan evidence, got %#v", plan.Evidence)
	}
}

func TestPGBackRestRecoveryArgsPauseEveryTargetedRecovery(t *testing.T) {
	targets := []model.RecoveryTarget{
		{Type: model.RecoveryTargetImmediate},
		{Type: model.RecoveryTargetTimestamp, Value: "2026-07-27T12:44:07Z"},
		{Type: model.RecoveryTargetLSN, Value: "0/420000C0"},
		{Type: model.RecoveryTargetXID, Value: "757"},
		{Type: model.RecoveryTargetRestorePoint, Value: "before_upgrade"},
	}

	for _, target := range targets {
		t.Run(string(target.Type), func(t *testing.T) {
			args, err := pgBackRestRecoveryArgs(target)
			if err != nil {
				t.Fatalf("pgBackRestRecoveryArgs() error = %v", err)
			}
			joined := strings.Join(args, " ")
			if !strings.Contains(joined, "--target-action=pause") ||
				strings.Contains(joined, "--target-action=promote") {
				t.Fatalf("targeted recovery action is not fail-closed pause: %#v", args)
			}
		})
	}
}

func TestPlanRestoreUsesBackupStanzaWhenConfigStanzaEmpty(t *testing.T) {
	plan, err := New(Config{Repo: "1"}, nil).PlanRestore(context.Background(), model.Backup{
		ID:         "pgbackrest:main/20240502-030405F",
		Provider:   model.ProviderPGBackRest,
		ProviderID: "main/20240502-030405F",
	}, model.RecoveryTarget{Type: model.RecoveryTargetLatest}, model.TargetSpec{
		Type:    model.RestoreTargetLocal,
		WorkDir: "/tmp/pgdrill/main",
	})
	if err != nil {
		t.Fatalf("plan restore: %v", err)
	}
	wantArgs := []string{
		"--stanza=main",
		"--repo=1",
		"restore",
		"--set=20240502-030405F",
		"--pg1-path=/tmp/pgdrill/main/data",
		"--reset-pg1-host",
	}
	if !reflect.DeepEqual(plan.Steps[0].Command.Args, wantArgs) {
		t.Fatalf("unexpected restore args:\ngot  %#v\nwant %#v", plan.Steps[0].Command.Args, wantArgs)
	}
}

func TestPlanRestoreIncludesPgVerifyBackupWhenEnabled(t *testing.T) {
	adapter := New(Config{
		Stanza: "main",
		VerifyBackup: pgverifybackup.Config{
			Enabled: true,
			Binary:  "/usr/local/bin/pg_verifybackup",
			Timeout: time.Minute,
			Format:  "plain",
		},
	}, nil)

	plan, err := adapter.PlanRestore(context.Background(), model.Backup{
		ID:         "pgbackrest:main/20240502-030405F",
		Provider:   model.ProviderPGBackRest,
		ProviderID: "main/20240502-030405F",
	}, model.RecoveryTarget{Type: model.RecoveryTargetLatest}, model.TargetSpec{
		Type:    model.RestoreTargetLocal,
		WorkDir: "/tmp/pgdrill/main",
	})
	if err != nil {
		t.Fatalf("plan restore: %v", err)
	}
	if len(plan.Steps) != 2 {
		t.Fatalf("expected restore and verify steps, got %#v", plan.Steps)
	}
	verifyStep := plan.Steps[1]
	if verifyStep.Name != "pg-verifybackup" {
		t.Fatalf("unexpected verify step %q", verifyStep.Name)
	}
	if verifyStep.Command == nil {
		t.Fatal("expected verify command step")
	}
	if verifyStep.Command.Path != "/usr/local/bin/pg_verifybackup" {
		t.Fatalf("unexpected verify path %q", verifyStep.Command.Path)
	}
	wantArgs := []string{"--format=plain", "/tmp/pgdrill/main/data"}
	if !reflect.DeepEqual(verifyStep.Command.Args, wantArgs) {
		t.Fatalf("unexpected verify args:\ngot  %#v\nwant %#v", verifyStep.Command.Args, wantArgs)
	}
}

func TestPlanRestoreRequiresMatchingStanza(t *testing.T) {
	_, err := New(Config{Stanza: "main"}, nil).PlanRestore(context.Background(), model.Backup{
		ID:         "pgbackrest:other/20240502-030405F",
		Provider:   model.ProviderPGBackRest,
		ProviderID: "other/20240502-030405F",
	}, model.RecoveryTarget{Type: model.RecoveryTargetLatest}, model.TargetSpec{
		Type:    model.RestoreTargetLocal,
		WorkDir: "/tmp/pgdrill/main",
	})
	if err == nil || !strings.Contains(err.Error(), "configured for") {
		t.Fatalf("expected stanza validation error, got %v", err)
	}
}

func TestBackupLabelRejectsMalformedScopedIdentity(t *testing.T) {
	adapter := New(Config{Stanza: "main"}, nil)

	for _, providerID := range []string{"/backup", "main/", "main//backup", "main/backup/nested"} {
		t.Run(providerID, func(t *testing.T) {
			_, _, err := adapter.backupLabel(model.Backup{ProviderID: providerID})
			if err == nil || !strings.Contains(err.Error(), "invalid pgbackrest backup provider_id") {
				t.Fatalf("backupLabel(%q) error = %v", providerID, err)
			}
		})
	}
}

func TestPlanRestoreRejectsInclusiveWithoutPITRTarget(t *testing.T) {
	inclusive := false
	_, err := New(Config{Stanza: "main"}, nil).PlanRestore(context.Background(), model.Backup{
		ID:         "pgbackrest:main/20240502-030405F",
		Provider:   model.ProviderPGBackRest,
		ProviderID: "main/20240502-030405F",
	}, model.RecoveryTarget{Type: model.RecoveryTargetLatest, Inclusive: &inclusive}, model.TargetSpec{
		Type:    model.RestoreTargetLocal,
		WorkDir: "/tmp/pgdrill/main",
	})
	if err == nil || !strings.Contains(err.Error(), "does not support inclusive") {
		t.Fatalf("expected inclusive validation error, got %v", err)
	}
}

func TestPlanRestoreRequiresRecoveryTargetValue(t *testing.T) {
	_, err := New(Config{Stanza: "main"}, nil).PlanRestore(context.Background(), model.Backup{
		ID:         "pgbackrest:main/20240502-030405F",
		Provider:   model.ProviderPGBackRest,
		ProviderID: "main/20240502-030405F",
	}, model.RecoveryTarget{Type: model.RecoveryTargetLSN}, model.TargetSpec{
		Type:    model.RestoreTargetLocal,
		WorkDir: "/tmp/pgdrill/main",
	})
	if err == nil || !strings.Contains(err.Error(), "lsn recovery target requires value") {
		t.Fatalf("expected recovery target validation error, got %v", err)
	}
}

func TestParseInfoRejectsAmbiguousJSON(t *testing.T) {
	for _, input := range []string{
		`[] []`,
		`[] trailing`,
		`[{"name":"main","name":"other"}]`,
		`null`,
	} {
		if _, err := ParseInfo([]byte(input), "main"); err == nil {
			t.Fatalf("ParseInfo(%s) succeeded, want strict JSON error", input)
		}
	}
}

func FuzzParseInfo(f *testing.F) {
	fixture, err := os.ReadFile("testdata/info-output.json")
	if err != nil {
		f.Fatalf("read fuzz seed: %v", err)
	}
	f.Add(fixture)
	f.Add([]byte(`[]`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`null`))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > testkit.MaxSemanticFuzzInputBytes {
			return
		}
		first, firstErr := ParseInfo(data, "main")
		second, secondErr := ParseInfo(data, "main")
		if (firstErr == nil) != (secondErr == nil) {
			t.Fatalf("ParseInfo() acceptance is not deterministic: first=%v second=%v", firstErr, secondErr)
		}
		if firstErr != nil {
			return
		}
		if !reflect.DeepEqual(first, second) {
			t.Fatal("ParseInfo() result is not deterministic")
		}
		for _, backup := range first {
			if backup.Provider != model.ProviderPGBackRest || backup.ProviderID == "" ||
				backup.ID != model.ProviderScopedID(model.ProviderPGBackRest, backup.ProviderID) {
				t.Fatalf("ParseInfo() returned invalid identity %#v", backup)
			}
		}
	})
}

type fakeRunner struct {
	invocation command.Invocation
	result     command.Result
	err        error
}

func (r *fakeRunner) Run(_ context.Context, inv command.Invocation) (command.Result, error) {
	r.invocation = inv
	return r.result.WithRedactValues(inv.RedactValues...), r.err
}

func successResult(stdout []byte) command.Result {
	now := time.Date(2024, 5, 3, 4, 0, 0, 0, time.UTC)
	return command.Result{
		Raw: command.RawEvidence{Stdout: stdout},
		Evidence: model.CommandEvidence{
			Path:       "pgbackrest",
			Args:       []string{"info", "--output=json"},
			StartedAt:  now.Add(-1 * time.Second),
			FinishedAt: now,
			ExitStatus: model.ExitStatus{
				Started:  true,
				Exited:   true,
				Success:  true,
				ExitCode: 0,
			},
		},
	}
}

func readFixture(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture %s: %v", path, err)
	}
	return data
}
