package report

import (
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestProbeCommandContractByReportGeneration(t *testing.T) {
	for _, tc := range []struct {
		name, probe, want string
		edit              func(*model.CommandEvidence)
	}{
		{"unsuccessful readiness", "pg_isready", "unsuccessful command", func(c *model.CommandEvidence) {
			c.ExitStatus = model.ExitStatus{Started: true, Exited: true, ExitCode: 2}
		}},
		{"unwrapped SQL", "expected_row_count", "query wrapper", func(c *model.CommandEvidence) { c.Args[len(c.Args)-1] = "select false" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := ReadJSONFile("../freshness/testdata/archived.json")
			if err != nil {
				t.Fatal(err)
			}
			for _, record := range r.Evidence {
				if record.Attributes[model.ProbeNameAttribute] == tc.probe {
					tc.edit(record.Command)
				}
			}
			if err := ValidateReaderContract(r); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("v5 got %v, want %s", err, tc.want)
			}
			r.SchemaVersion = model.CurrentReportSchemaVersion
			for _, validate := range []func(model.DrillResult) error{ValidateProduced, ValidateReaderContract} {
				if err := validate(r); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("got %v, want %s", err, tc.want)
				}
			}
			for _, version := range []string{model.ReportSchemaV3, model.ReportSchemaV4} {
				r.SchemaVersion = version
				if err := ValidateReaderContract(r); err != nil {
					t.Fatalf("historical contract %s: %v", version, err)
				}
			}
		})
	}
}
