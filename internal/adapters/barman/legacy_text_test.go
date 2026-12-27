package barman

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/core"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/testkit"
)

func TestParseLegacyBackupList24(t *testing.T) {
	backups, err := ParseLegacyBackupList(
		readFixture(t, "testdata/list-backup-2.4.txt"),
		"legacy-demo",
		"UTC",
	)
	if err != nil {
		t.Fatalf("ParseLegacyBackupList() error = %v", err)
	}
	if len(backups) != 3 {
		t.Fatalf("ParseLegacyBackupList() count = %d, want 3", len(backups))
	}

	backup := backups[0]
	if backup.ID != "barman:legacy-demo/20260103T040002" ||
		backup.ProviderID != "legacy-demo/20260103T040002" ||
		backup.ClusterName != "legacy-demo" {
		t.Fatalf("unexpected backup identity %#v", backup)
	}
	if backup.Provider != model.ProviderBarman ||
		backup.Kind != model.BackupKindUnknown ||
		backup.Status != model.BackupStatusAvailable {
		t.Fatalf("unexpected backup classification %#v", backup)
	}
	wantFinishedAt := time.Date(2026, 1, 3, 1, 5, 38, 0, time.UTC)
	if backup.FinishedAt == nil || !backup.FinishedAt.Equal(wantFinishedAt) {
		t.Fatalf("finished_at = %#v, want %s", backup.FinishedAt, wantFinishedAt)
	}
	for key, want := range map[string]string{
		"barman_status":           "DONE",
		"size":                    "12.3 GiB",
		"wal_size":                "0 B",
		"tablespaces":             "temp:/srv/postgresql/tablespaces/temp",
		"retention_policy_status": "OBSOLETE",
	} {
		if got := backup.Metadata[key]; got != want {
			t.Errorf("metadata[%q] = %q, want %q", key, got, want)
		}
	}
	failed := backups[2]
	if failed.Status != model.BackupStatusFailed || failed.FinishedAt != nil || failed.Metadata["barman_status"] != "FAILED" {
		t.Fatalf("failed backup = %#v", failed)
	}
}

func TestParseLegacyBackupListRejectsMalformedOrAmbiguousInput(t *testing.T) {
	valid := "legacy-demo 20260805T040002 - Wed Aug  5 01:05:38 2026 - Size: 1 GiB - WAL Size: 0 B"
	longIdentity := strings.Repeat("x", 513)
	tests := []struct {
		name     string
		data     string
		server   string
		timeZone string
		want     string
	}{
		{name: "wrong server", data: strings.Replace(valid, "legacy-demo", "other", 1), server: "legacy-demo", timeZone: "UTC", want: "does not match requested server"},
		{name: "missing fields", data: "legacy-demo 20260805T040002", server: "legacy-demo", timeZone: "UTC", want: "expected identity"},
		{name: "missing backup id", data: strings.Replace(valid, "legacy-demo 20260805T040002", "legacy-demo", 1), server: "legacy-demo", timeZone: "UTC", want: "expected server and backup id"},
		{name: "invalid server identity", data: strings.Replace(valid, "legacy-demo", longIdentity, 1), timeZone: "UTC", want: "barman server exceeds"},
		{name: "invalid backup identity", data: strings.Replace(valid, "20260805T040002", longIdentity, 1), timeZone: "UTC", want: "barman backup id exceeds"},
		{name: "bad completion time", data: strings.Replace(valid, "Wed Aug  5 01:05:38 2026", "not-a-time", 1), server: "legacy-demo", timeZone: "UTC", want: "parse completion time"},
		{name: "bad size label", data: strings.Replace(valid, "Size: 1 GiB", "Bytes: 1 GiB", 1), server: "legacy-demo", timeZone: "UTC", want: "completion time and size fields"},
		{name: "bad size value", data: strings.Replace(valid, "1 GiB", "one GiB", 1), server: "legacy-demo", timeZone: "UTC", want: "invalid backup size value"},
		{name: "bad size unit", data: strings.Replace(valid, "1 GiB", "1 GB", 1), server: "legacy-demo", timeZone: "UTC", want: "invalid backup size unit"},
		{name: "fractional bytes", data: strings.Replace(valid, "1 GiB", "1.5 B", 1), server: "legacy-demo", timeZone: "UTC", want: "for byte unit"},
		{name: "bad wal size label", data: strings.Replace(valid, "WAL Size: 0 B", "WAL Bytes: 0 B", 1), server: "legacy-demo", timeZone: "UTC", want: "missing WAL size field"},
		{name: "bad wal size value", data: strings.Replace(valid, "0 B", "-1 B", 1), server: "legacy-demo", timeZone: "UTC", want: "invalid WAL size value"},
		{name: "bad tablespaces", data: valid + " (tablespaces: temp:/tmp", server: "legacy-demo", timeZone: "UTC", want: "malformed tablespace summary"},
		{name: "empty tablespaces", data: valid + " (tablespaces: )", server: "legacy-demo", timeZone: "UTC", want: "malformed tablespace summary"},
		{name: "unknown retention status", data: valid + " - FUTURE", server: "legacy-demo", timeZone: "UTC", want: "invalid WAL size"},
		{name: "done without details", data: "legacy-demo 20260805T040002 - DONE", server: "legacy-demo", timeZone: "UTC", want: "missing completion time"},
		{name: "unknown backup status", data: "legacy-demo 20260805T040002 - FUTURE", server: "legacy-demo", timeZone: "UTC", want: "expected a Barman 2.4 status"},
		{name: "duplicate", data: valid + "\n" + valid, server: "legacy-demo", timeZone: "UTC", want: "duplicate backup"},
		{name: "invalid time zone", data: valid, server: "legacy-demo", timeZone: "not/a-zone", want: "load barman list time zone"},
		{name: "invalid utf8", data: valid + "\xff", server: "legacy-demo", timeZone: "UTC", want: "not valid UTF-8"},
		{name: "nul", data: valid + "\x00", server: "legacy-demo", timeZone: "UTC", want: "contains NUL"},
		{name: "oversized line", data: strings.Repeat("x", legacyTextLineLimit+1), server: "legacy-demo", timeZone: "UTC", want: "exceeds 65536 bytes"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ParseLegacyBackupList([]byte(test.data), test.server, test.timeZone)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ParseLegacyBackupList() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestParseLegacyBackupListMapsBarman24States(t *testing.T) {
	tests := []struct {
		status string
		want   model.BackupStatus
	}{
		{status: "EMPTY", want: model.BackupStatusUnknown},
		{status: "STARTED", want: model.BackupStatusRunning},
		{status: "FAILED", want: model.BackupStatusFailed},
	}
	for _, test := range tests {
		t.Run(test.status, func(t *testing.T) {
			backups, err := ParseLegacyBackupList(
				[]byte("legacy-demo 20260805T040002 - "+test.status),
				"legacy-demo",
				"UTC",
			)
			if err != nil {
				t.Fatalf("ParseLegacyBackupList() error = %v", err)
			}
			if len(backups) != 1 || backups[0].Status != test.want || backups[0].Metadata["barman_status"] != test.status {
				t.Fatalf("ParseLegacyBackupList() = %#v", backups)
			}
		})
	}
}

func TestParseLegacyBackupListRejectsExcessiveCatalog(t *testing.T) {
	line := "legacy-demo backup - Wed Aug  5 01:05:38 2026 - Size: 1 GiB - WAL Size: 0 B\n"
	_, err := ParseLegacyBackupList(
		[]byte(strings.Repeat(line, model.MaxBackupsPerCatalog+1)),
		"legacy-demo",
		"UTC",
	)
	if err == nil || !strings.Contains(err.Error(), "entries exceed maximum count") {
		t.Fatalf("ParseLegacyBackupList() error = %v", err)
	}
}

func TestParseLegacyBackupListAppliesDeclaredTimeZone(t *testing.T) {
	backups, err := ParseLegacyBackupList([]byte(
		"legacy-demo 20260103T040002 - Sat Jan  3 04:05:38 2026 - Size: 1 GiB - WAL Size: 0 B",
	), "legacy-demo", "Europe/Moscow")
	if err != nil {
		t.Fatalf("ParseLegacyBackupList() error = %v", err)
	}
	want := time.Date(2026, 1, 3, 1, 5, 38, 0, time.UTC)
	if len(backups) != 1 || backups[0].FinishedAt == nil || !backups[0].FinishedAt.Equal(want) {
		t.Fatalf("FinishedAt = %#v, want %s", backups, want)
	}
}

func TestParseLegacyBackupListRejectsAmbiguousOrMissingLocalTime(t *testing.T) {
	tests := []struct {
		name string
		date string
		want string
	}{
		{
			name: "fall-back ambiguity",
			date: "Sun Nov  1 01:30:00 2026",
			want: "local time is ambiguous",
		},
		{
			name: "spring-forward gap",
			date: "Sun Mar  8 02:30:00 2026",
			want: "local time does not exist",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ParseLegacyBackupList(
				[]byte("legacy-demo 20260103T040002 - "+test.date+" - Size: 1 GiB - WAL Size: 0 B"),
				"legacy-demo",
				"America/New_York",
			)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ParseLegacyBackupList() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestLegacyShowBackupAttributes24(t *testing.T) {
	attributes, err := legacyShowBackupAttributes(readFixture(t, "testdata/show-backup-2.4.txt"))
	if err != nil {
		t.Fatalf("legacyShowBackupAttributes() error = %v", err)
	}

	want := map[string]string{
		"backup_id":               "20260102T040002",
		"server":                  "legacy-demo",
		"status":                  "DONE",
		"postgres_version":        "90426",
		"data_directory":          "/srv/postgresql/data",
		"timeline":                "1",
		"begin_wal":               "000000010000000A0000000B",
		"end_wal":                 "000000010000000A0000000B",
		"begin_lsn":               "A/B0000028",
		"end_lsn":                 "A/B0FFFFFF",
		"begin_time":              "2026-01-02 04:00:02+03:00",
		"end_time":                "2026-01-02 01:05:30.801667+00:00",
		"last_available_wal":      "None",
		"retention_policy_status": "VALID",
		"previous_backup":         "20260101T040002",
		"next_backup":             "20260103T040002",
	}
	for key, value := range want {
		if got := attributes[key]; got != value {
			t.Errorf("attribute %q = %q, want %q", key, got, value)
		}
	}
}

func TestParseLegacyRecoveryInfo(t *testing.T) {
	info, err := ParseLegacyRecoveryInfo(readFixture(t, "testdata/barman-recover-2.4.info"))
	if err != nil {
		t.Fatalf("ParseLegacyRecoveryInfo() error = %v", err)
	}
	if info.BeginWAL != "000000010000000A0000000B" {
		t.Fatalf("BeginWAL = %q", info.BeginWAL)
	}
	if info.WALArchivePrefix != "000000010000000A" {
		t.Fatalf("WALArchivePrefix = %q", info.WALArchivePrefix)
	}
	if got, want := info.WALArchiveName(), "000000010000000A.zip"; got != want {
		t.Fatalf("WALArchiveName() = %q, want %q", got, want)
	}
}

func TestParseLegacyRecoveryInfoNormalizesACompatibleTextFile(t *testing.T) {
	info, err := ParseLegacyRecoveryInfo([]byte(
		"# emitted by an operator-owned recovery helper\r\n" +
			"backup_id=20260102T040002\r\n" +
			" begin_wal = 000000010000000a0000000b \r\n",
	))
	if err != nil {
		t.Fatalf("ParseLegacyRecoveryInfo() error = %v", err)
	}
	if got, want := info.BeginWAL, "000000010000000A0000000B"; got != want {
		t.Fatalf("BeginWAL = %q, want %q", got, want)
	}
	if got, want := info.WALArchiveName(), "000000010000000A.zip"; got != want {
		t.Fatalf("WALArchiveName() = %q, want %q", got, want)
	}
}

func TestParseLegacyRecoveryInfoRejectsUnsafeBeginWAL(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{name: "missing", data: "backup_id=20260102T040002\n", want: "missing begin_wal"},
		{name: "empty then valid", data: "begin_wal=\nbegin_wal=000000010000000A0000000B\n", want: "duplicate begin_wal"},
		{name: "duplicate", data: "begin_wal=000000010000000A0000000B\nbegin_wal=000000010000000A0000000C\n", want: "duplicate begin_wal"},
		{name: "invalid segment", data: "begin_wal=not-a-wal\n", want: "invalid barman-recover.info begin_wal"},
		{name: "zero timeline", data: "begin_wal=000000000000000A0000000B\n", want: "timeline must be positive"},
		{name: "invalid utf8", data: "begin_wal=000000010000000A0000000B\xff", want: "not valid UTF-8"},
		{name: "nul", data: "begin_wal=000000010000000A0000000B\x00", want: "contains NUL"},
		{name: "oversized", data: strings.Repeat("x", legacyRecoveryInfoMaxBytes+1), want: "exceeds maximum size"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ParseLegacyRecoveryInfo([]byte(test.data))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ParseLegacyRecoveryInfo() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestReadLegacyRecoveryInfoFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".barman-recover.info")
	if err := os.WriteFile(path, []byte("begin_wal=000000010000000A0000000B\n"), 0o600); err != nil {
		t.Fatalf("write recovery info: %v", err)
	}

	info, err := ReadLegacyRecoveryInfoFile(path)
	if err != nil {
		t.Fatalf("ReadLegacyRecoveryInfoFile() error = %v", err)
	}
	if got, want := info.WALArchiveName(), "000000010000000A.zip"; got != want {
		t.Fatalf("WALArchiveName() = %q, want %q", got, want)
	}
}

func TestReadLegacyRecoveryInfoFileRejectsUnsafeInput(t *testing.T) {
	dir := t.TempDir()
	oversizedPath := filepath.Join(dir, "oversized.info")
	if err := os.WriteFile(oversizedPath, []byte(strings.Repeat("x", legacyRecoveryInfoMaxBytes+1)), 0o600); err != nil {
		t.Fatalf("write oversized recovery info: %v", err)
	}

	tests := []struct {
		name string
		path string
		want string
	}{
		{name: "missing", path: filepath.Join(dir, "missing.info"), want: "lstat barman-recover.info"},
		{name: "directory", path: dir, want: "must be a regular file"},
		{name: "oversized", path: oversizedPath, want: "exceeds maximum size"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ReadLegacyRecoveryInfoFile(test.path)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ReadLegacyRecoveryInfoFile() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestReadLegacyRecoveryInfoFileRejectsSymbolicLink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.info")
	if err := os.WriteFile(target, []byte("begin_wal=000000010000000A0000000B\n"), 0o600); err != nil {
		t.Fatalf("write recovery info target: %v", err)
	}
	link := filepath.Join(dir, "link.info")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("create symbolic link: %v", err)
	}

	_, err := ReadLegacyRecoveryInfoFile(link)
	if err == nil || !strings.Contains(err.Error(), "must be a regular file") {
		t.Fatalf("ReadLegacyRecoveryInfoFile() error = %v, want symbolic-link rejection", err)
	}
}

func TestLegacyShowBackupAttributesRejectsInvalidWALMetadata(t *testing.T) {
	base := "Backup 20260102T040002:\nServer Name: legacy-demo\nStatus: DONE\nBase backup information:\n"
	for _, test := range []struct {
		name string
		data string
		want string
	}{
		{
			name: "invalid begin wal",
			data: base + "Begin WAL: invalid\n",
			want: "invalid barman show-backup WAL metadata",
		},
		{
			name: "mismatched timeline",
			data: base + "Timeline: 1\nBegin WAL: 000000020000000A0000000B\n",
			want: "does not match wal_range.timeline",
		},
		{
			name: "descending LSN",
			data: base + "Begin LSN: A/B0000028\nEnd LSN: A/A0000028\n",
			want: "end_lsn must not be earlier",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := legacyShowBackupAttributes([]byte(test.data))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("legacyShowBackupAttributes() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestLegacyShowBackupAttributesRejectsMissingOrDuplicateIdentity(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{name: "empty output", want: "produced no text output"},
		{name: "invalid utf8", data: "Backup one:\nServer Name: legacy-demo\nStatus: DONE\xff", want: "not valid UTF-8"},
		{name: "missing header", data: "Server Name: legacy-demo\nStatus: DONE", want: "missing the backup header"},
		{name: "invalid backup id", data: "Backup :\nServer Name: legacy-demo\nStatus: DONE", want: "barman backup id is required"},
		{name: "missing server", data: "Backup one:\nStatus: DONE", want: "missing server"},
		{name: "missing status", data: "Backup one:\nServer Name: legacy-demo", want: "missing status"},
		{name: "empty status", data: "Backup one:\nServer Name: legacy-demo\nStatus:", want: `field "Status" is empty`},
		{name: "duplicate status", data: "Backup one:\nServer Name: legacy-demo\nStatus: DONE\nStatus: FAILED", want: "is duplicated"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := legacyShowBackupAttributes([]byte(test.data))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("legacyShowBackupAttributes() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestLegacyShowBackupAttributesIgnoresUnstructuredLines(t *testing.T) {
	attributes, err := legacyShowBackupAttributes([]byte(
		"Backup one:\nServer Name: legacy-demo\nignored text\nStatus: DONE\n",
	))
	if err != nil {
		t.Fatalf("legacyShowBackupAttributes() error = %v", err)
	}
	if attributes["server"] != "legacy-demo" || attributes["status"] != "DONE" {
		t.Fatalf("legacyShowBackupAttributes() = %#v", attributes)
	}
}

func TestLegacyProfileValidation(t *testing.T) {
	tests := []struct {
		name     string
		profile  Profile
		timeZone string
		want     string
	}{
		{name: "default", profile: ""},
		{name: "modern", profile: ProfileModernJSON},
		{name: "legacy", profile: ProfileLegacy24RecoveryOnly, timeZone: "UTC"},
		{name: "legacy missing time zone", profile: ProfileLegacy24RecoveryOnly, want: "time zone is required"},
		{name: "legacy bad time zone", profile: ProfileLegacy24RecoveryOnly, timeZone: "not/a-zone", want: "load barman list time zone"},
		{name: "modern with time zone", profile: ProfileModernJSON, timeZone: "UTC", want: "valid only for profile"},
		{name: "unknown", profile: "future", want: "unsupported barman profile"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.profile.Validate(test.timeZone)
			if test.want == "" && err != nil {
				t.Fatalf("Validate() error = %v", err)
			}
			if test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("Validate() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestLegacyAdapterUsesBarman24CatalogCommands(t *testing.T) {
	runner := &fakeRunner{result: successResult(readFixture(t, "testdata/list-backup-2.4.txt"))}
	adapter := New(Config{
		Binary:       "/usr/bin/barman",
		ConfigPath:   "/etc/barman.conf",
		Server:       "legacy-demo",
		Profile:      ProfileLegacy24RecoveryOnly,
		ListTimeZone: "UTC",
	}, runner)

	catalog, err := adapter.DiscoverBackups(context.Background())
	if err != nil {
		t.Fatalf("DiscoverBackups() error = %v", err)
	}
	if len(catalog.Backups) != 3 {
		t.Fatalf("DiscoverBackups() count = %d, want 3", len(catalog.Backups))
	}
	if err := core.ValidateBackupCatalog(model.ProviderBarman, catalog); err != nil {
		t.Fatalf("ValidateBackupCatalog() error = %v", err)
	}
	wantArgs := []string{"--config", "/etc/barman.conf", "list-backup", "legacy-demo"}
	if !reflect.DeepEqual(runner.invocation.Args, wantArgs) {
		t.Fatalf("DiscoverBackups() args = %#v, want %#v", runner.invocation.Args, wantArgs)
	}
	if len(catalog.Evidence) != 1 || catalog.Evidence[0].Attributes["operation"] != "list-backup" {
		t.Fatalf("DiscoverBackups() evidence = %#v, want list-backup operation", catalog.Evidence)
	}
}

func TestLegacyValidateCatalogUsesSelectedBackupEvidenceOnly(t *testing.T) {
	runner := &fakeRunner{results: []command.Result{
		successResult(readFixture(t, "testdata/show-backup-2.4.txt")),
	}}
	adapter := New(Config{
		Binary:       "/usr/bin/barman",
		Server:       "legacy-demo",
		Profile:      ProfileLegacy24RecoveryOnly,
		ListTimeZone: "UTC",
	}, runner)

	report, err := adapter.ValidateCatalog(
		context.Background(),
		model.BackupCatalog{},
		model.Backup{
			ID:         "barman:legacy-demo/20260102T040002",
			Provider:   model.ProviderBarman,
			ProviderID: "legacy-demo/20260102T040002",
		},
		model.RecoveryTarget{Type: model.RecoveryTargetLatest},
	)
	if err != nil {
		t.Fatalf("ValidateCatalog() error = %v", err)
	}
	if len(report.Checks) != 5 {
		t.Fatalf("ValidateCatalog() checks = %#v, want 5", report.Checks)
	}
	if report.Checks[0].Status != model.CheckStatusSkipped ||
		report.Checks[1].Status != model.CheckStatusSkipped ||
		report.Checks[2].Status != model.CheckStatusPassed ||
		report.Checks[3].Status != model.CheckStatusSkipped ||
		report.Checks[4].Status != model.CheckStatusSkipped {
		t.Fatalf("unexpected legacy validation checks %#v", report.Checks)
	}
	if got := report.Checks[2].Attributes["end_lsn"]; got != "A/B0FFFFFF" {
		t.Fatalf("selected backup end_lsn = %q", got)
	}
	if got := report.Checks[2].Attributes["backup_provider_id"]; got != "legacy-demo/20260102T040002" {
		t.Fatalf("selected backup provider binding = %q", got)
	}
	if len(report.Evidence) != 1 || len(runner.invocations) != 1 {
		t.Fatalf("unexpected evidence or invocations: evidence=%#v invocations=%#v", report.Evidence, runner.invocations)
	}
	wantArgs := []string{"show-backup", "legacy-demo", "20260102T040002"}
	if !reflect.DeepEqual(runner.invocations[0].Args, wantArgs) {
		t.Fatalf("ValidateCatalog() args = %#v, want %#v", runner.invocations[0].Args, wantArgs)
	}
}

func TestLegacyValidateCatalogRejectsContradictorySelectedBackup(t *testing.T) {
	fixture := string(readFixture(t, "testdata/show-backup-2.4.txt"))
	tests := []struct {
		name string
		data string
		want string
	}{
		{
			name: "different server",
			data: strings.Replace(fixture, "Server Name            : legacy-demo", "Server Name            : other", 1),
			want: `does not match requested server "legacy-demo"`,
		},
		{
			name: "different backup id",
			data: strings.Replace(fixture, "Backup 20260102T040002:", "Backup 20260101T040002:", 1),
			want: `does not match requested backup "20260102T040002"`,
		},
		{
			name: "failed status",
			data: strings.Replace(fixture, "Status                 : DONE", "Status                 : FAILED", 1),
			want: `status "FAILED" is not an available terminal status`,
		},
		{
			name: "invalid WAL metadata",
			data: strings.Replace(fixture, "Begin WAL            : 000000010000000A0000000B", "Begin WAL            : invalid", 1),
			want: "invalid barman show-backup WAL metadata",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := &fakeRunner{results: []command.Result{successResult([]byte(test.data))}}
			report, err := New(Config{
				Server:       "legacy-demo",
				Profile:      ProfileLegacy24RecoveryOnly,
				ListTimeZone: "UTC",
			}, runner).ValidateCatalog(
				context.Background(),
				model.BackupCatalog{},
				model.Backup{
					ID:         "barman:legacy-demo/20260102T040002",
					Provider:   model.ProviderBarman,
					ProviderID: "legacy-demo/20260102T040002",
				},
				model.RecoveryTarget{Type: model.RecoveryTargetLatest},
			)
			if err != nil {
				t.Fatalf("ValidateCatalog() error = %v", err)
			}
			if len(report.Checks) != 5 || report.Checks[2].Status != model.CheckStatusFailed {
				t.Fatalf("ValidateCatalog() checks = %#v, want failed show-backup", report.Checks)
			}
			if !strings.Contains(report.Checks[2].Message, test.want) {
				t.Fatalf("show-backup message = %q, want %q", report.Checks[2].Message, test.want)
			}
		})
	}
}

func TestLegacyProfileRejectsNativeRestorePlanning(t *testing.T) {
	_, err := New(Config{
		Server:       "legacy-demo",
		Profile:      ProfileLegacy24RecoveryOnly,
		ListTimeZone: "UTC",
	}, nil).PlanRestore(
		context.Background(),
		model.Backup{Provider: model.ProviderBarman, ProviderID: "legacy-demo/20260102T040002"},
		model.RecoveryTarget{Type: model.RecoveryTargetLatest},
		model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: "/tmp/restore"},
	)
	if err == nil || !strings.Contains(err.Error(), "bounded compatibility target") {
		t.Fatalf("PlanRestore() error = %v", err)
	}
}

func FuzzParseLegacyBackupList(f *testing.F) {
	fixture, err := os.ReadFile("testdata/list-backup-2.4.txt")
	if err != nil {
		f.Fatalf("read fixture: %v", err)
	}
	f.Add(fixture)
	f.Add([]byte(""))
	f.Add([]byte("invalid"))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > testkit.MaxSemanticFuzzInputBytes {
			return
		}
		first, firstErr := ParseLegacyBackupList(data, "legacy-demo", "UTC")
		second, secondErr := ParseLegacyBackupList(data, "legacy-demo", "UTC")
		if (firstErr == nil) != (secondErr == nil) {
			t.Fatalf("acceptance differs: first=%v second=%v", firstErr, secondErr)
		}
		if firstErr == nil && !reflect.DeepEqual(first, second) {
			t.Fatal("ParseLegacyBackupList() is not deterministic")
		}
	})
}

func FuzzLegacyShowBackupAttributes(f *testing.F) {
	fixture, err := os.ReadFile("testdata/show-backup-2.4.txt")
	if err != nil {
		f.Fatalf("read fixture: %v", err)
	}
	f.Add(fixture)
	f.Add([]byte(""))
	f.Add([]byte("invalid"))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > testkit.MaxSemanticFuzzInputBytes {
			return
		}
		first, firstErr := legacyShowBackupAttributes(data)
		second, secondErr := legacyShowBackupAttributes(data)
		if (firstErr == nil) != (secondErr == nil) {
			t.Fatalf("acceptance differs: first=%v second=%v", firstErr, secondErr)
		}
		if firstErr == nil && !reflect.DeepEqual(first, second) {
			t.Fatal("legacyShowBackupAttributes() is not deterministic")
		}
	})
}

func FuzzParseLegacyRecoveryInfo(f *testing.F) {
	fixture, err := os.ReadFile("testdata/barman-recover-2.4.info")
	if err != nil {
		f.Fatalf("read fixture: %v", err)
	}
	f.Add(fixture)
	f.Add([]byte(""))
	f.Add([]byte("begin_wal=000000010000000A0000000B\n"))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > testkit.MaxSemanticFuzzInputBytes {
			return
		}
		first, firstErr := ParseLegacyRecoveryInfo(data)
		second, secondErr := ParseLegacyRecoveryInfo(data)
		if (firstErr == nil) != (secondErr == nil) {
			t.Fatalf("acceptance differs: first=%v second=%v", firstErr, secondErr)
		}
		if firstErr != nil {
			return
		}
		if !reflect.DeepEqual(first, second) {
			t.Fatal("ParseLegacyRecoveryInfo() is not deterministic")
		}
		if got, want := first.WALArchivePrefix, first.BeginWAL[:legacyWALArchivePrefixBytes]; got != want {
			t.Fatalf("WALArchivePrefix = %q, want %q", got, want)
		}
		if got, want := first.WALArchiveName(), first.WALArchivePrefix+".zip"; got != want {
			t.Fatalf("WALArchiveName() = %q, want %q", got, want)
		}
	})
}
