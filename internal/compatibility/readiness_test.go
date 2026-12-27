package compatibility

import (
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestAuditCandidateReportsExactCoverageAndGaps(t *testing.T) {
	commit := strings.Repeat("a", 40)
	entries := make([]Entry, 0)
	for _, provider := range []string{"wal-g", "barman", "pgbackrest", "pg_probackup"} {
		for _, postgresVersion := range []string{"17.10", "18.4"} {
			for _, target := range []model.RecoveryTargetType{model.RecoveryTargetLatest, model.RecoveryTargetTimestamp} {
				capabilities := []string{"end_to_end_restore"}
				if provider == "wal-g" {
					capabilities = append(capabilities, "s3_compatible_object_storage")
				}
				entries = append(entries, candidateAuditEntry(provider, postgresVersion, target, commit, capabilities))
			}
		}
	}
	entries = append(entries, Entry{
		ID:             "target.cnpg.field.candidate",
		Component:      ComponentTarget,
		Implementation: "cnpg",
		EvidenceLevel:  EvidenceLevelField,
		Capabilities: []string{
			"barman_cloud_plugin_recovery",
			"owned_cleanup",
			"post_backup_wal_replay",
			"post_restore_probes",
		},
		RecoveryTargets:        []model.RecoveryTargetType{model.RecoveryTargetLatest},
		ImplementationVersions: []string{"1.29.2"},
		PGDrillVersions:        []string{"v1.0.0-rc.1"},
		PGDrillCommits:         []string{commit},
		PostgreSQLVersions:     []string{"17.10"},
		Platforms:              []string{"linux/amd64"},
		ObservedAt:             "2026-08-12",
		Evidence: []EvidenceRef{
			{Kind: EvidenceKindDrillReport, Ref: "cnpg-report.json"},
			{Kind: EvidenceKindFieldNote, Ref: "README.md#scope"},
		},
		Limitations: []string{"One exact point."},
	})
	sortEntries(entries)
	matrix := Matrix{SchemaVersion: CurrentSchemaVersion, UpdatedAt: "2026-08-12", Entries: entries}
	audit, err := matrix.AuditCandidate(commit, "v1.0.0-rc.1")
	if err != nil {
		t.Fatalf("AuditCandidate() error = %v", err)
	}
	if audit.FieldPoints != 17 || len(audit.Providers) != 4 || len(audit.Targets) != 1 || len(audit.AutomatedGaps) != 0 {
		t.Fatalf("AuditCandidate() = %#v", audit)
	}
	text := RenderCandidateAuditText(audit)
	for _, fragment := range []string{"Candidate  v1.0.0-rc.1", "Provider   wal-g", "Gaps       0 automated", "Manual gates"} {
		if !strings.Contains(text, fragment) {
			t.Errorf("candidate audit text lacks %q:\n%s", fragment, text)
		}
	}

	wrongVersion, err := matrix.AuditCandidate(commit, "v1.0.0-rc.2")
	if err != nil {
		t.Fatalf("AuditCandidate(wrong version) error = %v", err)
	}
	if wrongVersion.FieldPoints != 0 || len(wrongVersion.AutomatedGaps) < 6 {
		t.Fatalf("wrong-version audit = %#v", wrongVersion)
	}
}

func TestAuditCandidateRequiresExactIdentity(t *testing.T) {
	matrix := summaryFixtureMatrix()
	if _, err := matrix.AuditCandidate("short", "v1.0.0"); err == nil {
		t.Fatal("AuditCandidate() accepted a short commit")
	}
	if _, err := matrix.AuditCandidate(strings.Repeat("a", 40), " "); err == nil {
		t.Fatal("AuditCandidate() accepted an empty version")
	}
}

func TestAuditCandidateReportsPartialCNPGEvidencePrecisely(t *testing.T) {
	commit := strings.Repeat("a", 40)
	entry := Entry{
		ID:                     "target.cnpg.field.partial",
		Component:              ComponentTarget,
		Implementation:         "cnpg",
		EvidenceLevel:          EvidenceLevelField,
		Capabilities:           []string{"barman_cloud_plugin_recovery"},
		RecoveryTargets:        []model.RecoveryTargetType{model.RecoveryTargetLatest},
		ImplementationVersions: []string{"1.29.2"},
		PGDrillVersions:        []string{"v1.0.0-rc.1"},
		PGDrillCommits:         []string{commit},
		PostgreSQLVersions:     []string{"17.10"},
		Platforms:              []string{"linux/amd64"},
		ObservedAt:             "2026-08-12",
		Evidence: []EvidenceRef{
			{Kind: EvidenceKindDrillReport, Ref: "cnpg-report.json"},
			{Kind: EvidenceKindFieldNote, Ref: "README.md#scope"},
		},
		Limitations: []string{"One exact point."},
	}
	matrix := Matrix{SchemaVersion: CurrentSchemaVersion, UpdatedAt: "2026-08-12", Entries: []Entry{entry}}
	audit, err := matrix.AuditCandidate(commit, "v1.0.0-rc.1")
	if err != nil {
		t.Fatalf("AuditCandidate() error = %v", err)
	}
	want := map[string]bool{
		"target.cnpg.owned_cleanup_missing":   false,
		"target.cnpg.post_backup_wal_missing": false,
		"target.cnpg.probes_missing":          false,
	}
	for _, gap := range audit.AutomatedGaps {
		if _, exists := want[gap.Code]; exists {
			want[gap.Code] = true
		}
	}
	for code, found := range want {
		if !found {
			t.Errorf("candidate audit does not report %s: %#v", code, audit.AutomatedGaps)
		}
	}
}

func candidateAuditEntry(
	provider string,
	postgresVersion string,
	target model.RecoveryTargetType,
	commit string,
	capabilities []string,
) Entry {
	idProvider := strings.ReplaceAll(provider, "_", "-")
	entry := Entry{
		ID:                     "provider." + idProvider + ".field." + versionID(postgresVersion) + "-" + string(target),
		Component:              ComponentProvider,
		Implementation:         provider,
		EvidenceLevel:          EvidenceLevelField,
		Capabilities:           append([]string(nil), capabilities...),
		RecoveryTargets:        []model.RecoveryTargetType{target},
		ImplementationVersions: []string{"1.0.0"},
		PGDrillVersions:        []string{"v1.0.0-rc.1"},
		PGDrillCommits:         []string{commit},
		PostgreSQLVersions:     []string{postgresVersion},
		Platforms:              []string{"linux/amd64"},
		ObservedAt:             "2026-08-12",
		Evidence: []EvidenceRef{
			{Kind: EvidenceKindDrillReport, Ref: idProvider + "-report.json"},
			{Kind: EvidenceKindFieldNote, Ref: "README.md#scope"},
		},
		Limitations: []string{"One exact point."},
	}
	if provider == "wal-g" {
		entry.Evidence = append(entry.Evidence, EvidenceRef{
			Kind: EvidenceKindRuntimeInventory,
			Ref:  idProvider + "-runtime.txt",
		})
	}
	if target == model.RecoveryTargetTimestamp {
		entry.Capabilities = append(entry.Capabilities, "timestamp_pitr")
	}
	return entry
}

func sortEntries(entries []Entry) {
	for left := 0; left < len(entries); left++ {
		for right := left + 1; right < len(entries); right++ {
			if entries[right].ID < entries[left].ID {
				entries[left], entries[right] = entries[right], entries[left]
			}
		}
	}
}
