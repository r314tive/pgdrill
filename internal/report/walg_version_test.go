package report

import (
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestReaderRejectsContradictoryWALGVersion(t *testing.T) {
	type change func(map[string]string, *model.EvidenceRecord)
	version := func(number string) change {
		return func(a map[string]string, r *model.EvidenceRecord) {
			text := "wal-g version v" + number
			a["version"], r.Attributes["version"], a["normalized_version"] = text, text, number
			r.Command.Stdout = text + "\n"
			r.Command.StdoutBytes = int64(len(r.Command.Stdout))
		}
	}
	for _, tc := range []struct {
		name   string
		mutate change
	}{
		{"below floor", version("3.0.7")},
		{"next major", version("4.0.0")},
		{"profile", func(a map[string]string, _ *model.EvidenceRecord) {
			a["version_profile"] = "wal_verify.current_cluster"
		}},
		{"range", func(a map[string]string, _ *model.EvidenceRecord) { a["version_constraint"] = ">=3.0.7,<4.0.0" }},
		{"normalized", func(a map[string]string, _ *model.EvidenceRecord) { delete(a, "normalized_version") }},
		{"binary", func(a map[string]string, _ *model.EvidenceRecord) { a["binary"] = "/other" }},
		{"transport", func(a map[string]string, _ *model.EvidenceRecord) { a["transport"] = "kubectl" }},
		{"transport resolved path alone", func(a map[string]string, _ *model.EvidenceRecord) { a["transport_resolved_path"] = "/bin/kubectl" }},
		{"arguments", func(_ map[string]string, r *model.EvidenceRecord) { r.Command.Args = append(r.Command.Args, "--json") }},
		{"resolved", func(a map[string]string, r *model.EvidenceRecord) {
			a["resolved_path"] = "/other"
			r.Command.ResolvedPath = "/other"
		}},
		{"directory", func(_ map[string]string, r *model.EvidenceRecord) { r.Command.WorkDir = "/other" }},
		{"truncated", func(_ map[string]string, r *model.EvidenceRecord) { r.Command.StdoutTruncated = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := validTestResult()
			if err := ValidateReaderContract(r); err != nil {
				t.Fatal(err)
			}
			var attrs map[string]string
			for _, c := range r.Checks {
				if c.Attributes[model.ProofRoleAttribute] == model.ProofRoleProviderVersion {
					attrs = c.Attributes
				}
			}
			for i := range r.Evidence {
				if r.Evidence[i].Attributes[model.ProofRoleAttribute] == model.ProofRoleProviderVersion {
					tc.mutate(attrs, &r.Evidence[i])
				}
			}
			if err := ValidateReaderContract(r); err == nil {
				t.Fatal("reader accepted inconsistent version proof")
			}
		})
	}
}

func TestReaderPinsWALGVersionProfileToReportSchema(t *testing.T) {
	r := validTestResult()
	for i := range r.Checks {
		c := &r.Checks[i]
		if c.Attributes[model.ProofRoleAttribute] == model.ProofRoleProviderVersion {
			delete(c.Attributes, "version_profile")
			delete(c.Attributes, "normalized_version")
			delete(c.Attributes, "version_constraint")
		}
	}
	if err := ValidateReaderContract(r); err == nil {
		t.Fatal("v6 accepted missing version contract")
	}
	r.SchemaVersion = model.ReportSchemaV5
	if err := ValidateReaderContract(r); err != nil {
		t.Fatalf("v5 requires unexpected version contract: %v", err)
	}
}

func TestReaderRejectsOrphanWALGVersionEvidence(t *testing.T) {
	r := validTestResult()
	for _, e := range r.Evidence {
		if e.Attributes[model.ProofRoleAttribute] == model.ProofRoleProviderVersion {
			e.ID = "version:extra"
			r.Evidence = append(r.Evidence, e)
			break
		}
	}
	if err := ValidateReaderContract(r); err == nil {
		t.Fatal("accepted additional unlinked WAL-G version command")
	}
}
