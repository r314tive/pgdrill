package catalog_test

import (
	"testing"

	"github.com/r314tive/pgdrill/internal/evidence/catalog"
	"github.com/r314tive/pgdrill/internal/model"
)

func TestWALVerifyConsistency(t *testing.T) {
	backup := model.Backup{Provider: model.ProviderWALG, ProviderID: "A"}
	for _, tc := range []struct {
		name, attr, stdout string
		truncated, valid   bool
	}{
		{"complete", "OK", `{"integrity":{"status":"OK","details":null}}`, false, true},
		{"native failure", "FAILURE", `{"integrity":{"status":"FAILURE"}}`, false, false},
		{"native warning", "WARNING", `{"integrity":{"status":"WARNING"}}`, false, false},
		{"missing status", "", `{"integrity":{"status":"OK"}}`, false, false},
		{"unrecognized", "SUCCESS", `{"integrity":{"status":"SUCCESS"}}`, false, false},
		{"contradictory status", "OK", `{"integrity":{"status":"FAILURE"}}`, false, false},
		{"contradictory preview", "OK", `{"integrity":{"status":"FAILURE"}}`, true, false},
		{"unknown check", "OK", `{"other":{"status":"OK"}}`, false, false},
		{"unmapped failure", "OK", `{"integrity":{"status":"OK"},"other":{"status":"FAILURE"}}`, false, false},
		{"duplicate status", "OK", `{"integrity":{"status":"FAILURE","status":"OK"}}`, false, false},
		{"missing output", "OK", "", false, false},
		{"bounded preview", "OK", `{"integrity":{"status":"OK","details":[`, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := successfulCommand(model.ProviderWALG, "wal-verify")
			r.ID = "verify"
			r.Command.Args = []string{"wal-verify", "--json", "--backup-name", "A", "integrity"}
			r.Command.Stdout = tc.stdout
			r.Command.StdoutTruncated = tc.truncated
			c := model.Check{Name: "integrity", Status: model.CheckStatusPassed, EvidenceIDs: []string{r.ID}, Attributes: map[string]string{"operation": "wal-verify", "backup_provider_id": "A", "scope": "selected_backup", "check": "integrity", "wal_verify_status": tc.attr}}
			err := catalog.ValidateWALVerify(backup, r, []model.Check{c})
			if (err == nil) != tc.valid {
				t.Fatalf("expected valid=%v, got %v", tc.valid, err)
			}
		})
	}
}

func TestWALGFetchConsistency(t *testing.T) {
	backup := model.Backup{Provider: model.ProviderWALG, ProviderID: "A"}
	step := model.RestoreStep{Name: "wal-g-backup-fetch", Command: &model.CommandSpec{Tool: model.ToolWALG, Args: []string{"backup-fetch", "data", "A"}}}
	if err := catalog.ValidateFetchPlan(backup, step, "data"); err != nil {
		t.Fatal(err)
	}
	r := successfulCommand(model.ProviderWALG, "execute:wal-g-backup-fetch")
	r.Attributes[model.ProofOperationAttribute] = step.Name
	r.Command.Args = step.Command.Args
	for _, subject := range []string{"B", "[REDACTED]"} {
		step.Command.Args[2] = subject
		if err := catalog.ValidateFetchPlan(backup, step, "data"); err == nil {
			t.Fatal("unbound invocation accepted")
		}
		if err := catalog.ValidateFetchEvidence(backup, r); err == nil {
			t.Fatalf("visible subject %q: %v", subject, err)
		}
	}
}

func TestWALBoundary(t *testing.T) {
	if err := catalog.ValidateWALBoundary("2", "1/1A"); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][2]string{{"0", "0/1"}, {"1", ""}, {"1", "--backup-name"}, {"invalid", "0/1"}, {"1", "bad"}} {
		if err := catalog.ValidateWALBoundary(args[0], args[1]); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
}
