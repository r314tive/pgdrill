package catalog

import (
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestReplaySelection(t *testing.T) {
	const data = `[{"backup_name":"base_a","system_identifier":7723727626518241322,"finish_time":"2026-01-01T00:00:00Z"},{"backup_name":"base_b","system_identifier":"7723727626518241323","finish_time":"2026-01-02T00:00:00Z"}]`
	rows, err := ParseWALGBackupList([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if rows[0].SystemIdentifier != "7723727626518241322" || rows[1].SystemIdentifier != "7723727626518241323" {
		t.Fatal("system identifiers lost precision")
	}
	for _, tc := range []struct {
		name   string
		change func(*model.DrillResult, *model.CommandEvidence)
		valid  bool
	}{
		{"latest", nil, true},
		{"wrong row", func(r *model.DrillResult, _ *model.CommandEvidence) { r.Backup = rows[0] }, false},
		{"explicit", func(r *model.DrillResult, _ *model.CommandEvidence) {
			r.Backup = rows[0]
			r.Spec.BackupSelection = model.BackupSelection{Type: model.BackupSelectionByID, BackupID: r.Backup.ID}
		}, true},
		{"empty", func(_ *model.DrillResult, c *model.CommandEvidence) { c.Stdout = "[]" }, false},
		{"duplicate", func(_ *model.DrillResult, c *model.CommandEvidence) {
			c.Stdout = strings.Replace(data, "base_a", "base_b", 1)
		}, false},
		{"truncated", func(_ *model.DrillResult, c *model.CommandEvidence) { c.StdoutTruncated = true }, false},
		{"missing id", func(r *model.DrillResult, c *model.CommandEvidence) {
			r.Backup.SystemIdentifier = ""
			c.Stdout = strings.Replace(data, `"7723727626518241323"`, "null", 1)
		}, false},
		{"moved", func(_ *model.DrillResult, c *model.CommandEvidence) { c.Env["WALG_FILE_PREFIX"] = "/other" }, false},
		{"secondary storage", func(_ *model.DrillResult, c *model.CommandEvidence) {
			c.Stdout = strings.Replace(data, `"base_b"`, `"base_b","storage_name":"secondary"`, 1)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := map[string]string{"WALG_FILE_PREFIX": "/repo"}
			c := &model.CommandEvidence{Env: repo, Args: []string{"backup-list", "--detail", "--json"}, Stdout: data, ExitStatus: model.ExitStatus{Success: true}}
			r := model.DrillResult{Backup: rows[1], Spec: &model.DrillSpec{Source: model.BackupSourceSpec{ArchiveDigest: RepositoryDigest(repo)}}, RecoveryTarget: model.RecoveryTarget{Type: model.RecoveryTargetLatest}, Evidence: []model.EvidenceRecord{{Command: c, Attributes: map[string]string{model.ProofRoleAttribute: model.ProofRoleBackupDiscovery}}}}
			if tc.change != nil {
				tc.change(&r, c)
			}
			if err := ValidateSelection(r); (err == nil) != tc.valid {
				t.Fatalf("expected valid=%v, got %v", tc.valid, err)
			}
		})
	}
}
