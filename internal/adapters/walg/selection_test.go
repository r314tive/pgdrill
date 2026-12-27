package walg

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestWALVerifyBackupNamePinsSelection(t *testing.T) {
	for _, tc := range []struct {
		name, selected, pin string
		wantErr             bool
	}{
		{"no pin", "base_a", "", false},
		{"matching pin", "base_a", "base_a", false},
		{"conflicting pin", "base_a", "base_b", true},
		{"missing selection", "", "base_b", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{result: successResult([]byte(`{"integrity":{"status":"OK"}}`))}
			adapter := New(Config{WALVerify: WALVerifyConfig{Enabled: true, BackupName: tc.pin}}, runner)
			backup := model.Backup{Provider: model.ProviderWALG, ProviderID: tc.selected}
			report, err := adapter.ValidateCatalog(context.Background(), model.BackupCatalog{}, backup, model.RecoveryTarget{Type: model.RecoveryTargetLatest})
			if tc.wantErr {
				if err == nil || runner.invocation.Path != "" || len(report.Evidence) != 0 || len(report.Checks) != 0 {
					t.Fatalf("expected refusal before execution, invocation=%q report=%+v err=%v", runner.invocation.Path, report, err)
				}
				if strings.Contains(err.Error(), tc.pin) {
					t.Fatal("error disclosed configured backup name")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"wal-verify", "--json", "--backup-name", tc.selected, "integrity"}
			if !reflect.DeepEqual(runner.invocation.Args, want) {
				t.Fatalf("got %q, want %q", runner.invocation.Args, want)
			}
			if len(report.Evidence) != 1 || len(report.Checks) != 1 || report.Checks[0].Status != model.CheckStatusPassed {
				t.Fatalf("missing proof: %+v", report)
			}
			for _, attr := range []map[string]string{report.Checks[0].Attributes, report.Evidence[0].Attributes} {
				if attr["backup_provider_id"] != tc.selected || attr["scope"] != "selected_backup" {
					t.Fatalf("wrong subject: %+v", attr)
				}
			}
		})
	}
}

func TestWALVerifySubjectRespectsCommandRedaction(t *testing.T) {
	const id = "base_sensitive"
	runner := &fakeRunner{result: successResult([]byte(`{"integrity":{"status":"OK"}}`))}
	adapter := New(Config{WALVerify: WALVerifyConfig{Enabled: true, RedactValues: []string{id}}}, runner)
	report, err := adapter.ValidateCatalog(context.Background(), model.BackupCatalog{}, model.Backup{Provider: model.ProviderWALG, ProviderID: id}, model.RecoveryTarget{Type: model.RecoveryTargetLatest})
	if err != nil {
		t.Fatal(err)
	}
	if report.Evidence[0].Attributes["backup_provider_id"] == id || report.Checks[0].Attributes["backup_provider_id"] == id {
		t.Fatal("command or check retained a redacted backup ID")
	}
}
