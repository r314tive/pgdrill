package report

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/evidence/catalog"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/recoveryproof"
	"github.com/r314tive/pgdrill/internal/runspec"
)

func TestWALGReportBindsCatalogAndRestoredServer(t *testing.T) {
	const otherSystem = "7667423550434684972"
	for _, tc := range []struct {
		name, role, want string
		change           func(*model.EvidenceRecord)
	}{
		{"truncated catalog", model.ProofRoleBackupDiscovery, "backup-list", func(e *model.EvidenceRecord) {
			e.Command.StdoutTruncated = true
		}},
		{"different list command", model.ProofRoleBackupDiscovery, "backup-list", func(e *model.EvidenceRecord) {
			e.Command.Args = []string{"backup-list", "--json"}
		}},
		{"missing selection", model.ProofRoleBackupDiscovery, "backup-list", func(e *model.EvidenceRecord) {
			e.Command.Stdout = "[]"
		}},
		{"duplicate backup", model.ProofRoleBackupDiscovery, "duplicate", func(e *model.EvidenceRecord) {
			row := strings.Trim(e.Command.Stdout, "[]")
			e.Command.Stdout = "[" + row + "," + row + "]"
		}},
		{"same name different system", model.ProofRoleBackupDiscovery, "backup-list", func(e *model.EvidenceRecord) {
			e.Command.Stdout = strings.Replace(e.Command.Stdout, testSystemIdentifier, otherSystem, 1)
		}},
		{"same system different metadata", model.ProofRoleBackupDiscovery, "backup-list", func(e *model.EvidenceRecord) {
			e.Command.Stdout = strings.Replace(e.Command.Stdout, "{", `{"hostname":"other",`, 1)
		}},
		{"discovery outside spec", model.ProofRoleBackupDiscovery, "repository", func(e *model.EvidenceRecord) {
			e.Command.Env["WALG_FILE_PREFIX"] = "/archives/source-b"
		}},
		{"verification elsewhere", model.ProofRoleCatalogValidation, "repository", func(e *model.EvidenceRecord) {
			e.Command.Env["WALG_FILE_PREFIX"] = "/archives/source-b"
		}},
		{"fetch elsewhere", model.ProofRoleRestoreExecution, "repository", func(e *model.EvidenceRecord) {
			e.Command.Env["WALG_FILE_PREFIX"] = "/archives/source-b"
		}},
		{"fetch command context", model.ProofRoleRestoreExecution, "context", func(e *model.EvidenceRecord) {
			e.Command.WorkDir = "/other"
		}},
		{"fetch missing", model.ProofRoleRestoreExecution, "backup-fetch", func(e *model.EvidenceRecord) {
			e.Command.Args = nil
		}},
		{"fetch destination", model.ProofRoleRestoreExecution, "backup-fetch", func(e *model.EvidenceRecord) {
			e.Command.Args[1] = "/other/data"
		}},
		{"launch archive missing", model.ProofRolePostgresStart, "archive", func(e *model.EvidenceRecord) {
			delete(e.Attributes, "archive_digest")
		}},
		{"launch port", model.ProofRolePostgresStart, "port", func(e *model.EvidenceRecord) {
			e.Attributes["port"] = "15433"
		}},
		{"different SQL", recoveryproof.EvidenceSource, "query", func(e *model.EvidenceRecord) {
			e.Command.Args[len(e.Command.Args)-1] = "SELECT 1"
		}},
		{"different restored system", recoveryproof.EvidenceSource, "system_identifier", func(e *model.EvidenceRecord) {
			e.Command.Stdout = strings.Replace(e.Command.Stdout, testSystemIdentifier, otherSystem, 1)
		}},
		{"missing system", recoveryproof.EvidenceSource, "system_identifier", func(e *model.EvidenceRecord) {
			e.Command.Stdout = strings.Replace(e.Command.Stdout, `"system_identifier":"`+testSystemIdentifier+`",`, "", 1)
		}},
		{"different server data directory", recoveryproof.EvidenceSource, "directory", func(e *model.EvidenceRecord) {
			e.Command.Stdout = strings.Replace(e.Command.Stdout, "/var/lib/pgdrill/restore/data", "/other/data", 1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := validTestResult()
			e := bindingEvidence(t, r, tc.role)
			tc.change(e)
			if e.Command != nil {
				e.Command.StdoutBytes = int64(len(e.Command.Stdout))
			}
			rejectWALGReport(t, r, tc.want)
			for _, schema := range []string{model.ReportSchemaV4, model.ReportSchemaV5} {
				r.SchemaVersion = schema
				if err := ValidateReaderContract(r); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("%s reader error = %v, want %q", schema, err, tc.want)
				}
			}
		})
	}
}

func TestWALGReaderReplaysSelectionFromRetainedCatalog(t *testing.T) {
	r := validTestResult()
	list := bindingEvidence(t, r, model.ProofRoleBackupDiscovery).Command
	list.Stdout = strings.TrimSuffix(list.Stdout, "]") +
		`,{"backup_name":"base_2","system_identifier":7667423550434684971,"finish_time":"2026-07-19T00:00:00Z"}]`
	list.StdoutBytes = int64(len(list.Stdout))
	var buf bytes.Buffer
	if err := WriteJSON(&buf, r); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadJSON(&buf); err != nil {
		t.Fatalf("explicit selection of older backup: %v", err)
	}

	// All IDs still agree. Only re-running latest_available detects the
	// presence of a newer backup in the exact same discovery output.
	doc := *r.Spec
	doc.BackupSelection = model.BackupSelection{Type: model.BackupSelectionLatestAvailable}
	spec, err := runspec.New(doc)
	if err != nil {
		t.Fatal(err)
	}
	canonical := spec.Document()
	r.Spec, r.SpecDigest = &canonical, spec.Digest()
	r.Operations = successfulNativeTestOperations(r)
	rejectWALGReport(t, r, "backup-list")
}

func TestHistoricalWALGPassCannotBeRelabeledV4(t *testing.T) {
	r, err := ReadJSONFile("../../examples/pitr-report.json")
	if err != nil {
		t.Fatal(err)
	}
	r.SchemaVersion = model.ReportSchemaV4
	if err := ValidateReaderContract(r); err == nil || !strings.Contains(err.Error(), "WAL-G") {
		t.Fatalf("v4 reader failed to enforce WAL-G binding: %v", err)
	}
}

func bindingEvidence(t *testing.T, r model.DrillResult, role string) *model.EvidenceRecord {
	t.Helper()
	for i := range r.Evidence {
		e := &r.Evidence[i]
		if e.Attributes[model.ProofRoleAttribute] == role || role == recoveryproof.EvidenceSource && e.Source == role {
			return e
		}
	}
	t.Fatalf("missing fixture evidence %s", role)
	return nil
}

func rejectWALGReport(t *testing.T, r model.DrillResult, want string) {
	t.Helper()
	// Bypass the producer so a writer rejection cannot mask a reader bug.
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := ReadJSON(bytes.NewReader(raw))
	_, decisionErr := IdentifyDecided(r)
	for path, err := range map[string]error{"writer": ValidateProduced(r), "reader": readErr, "decision": decisionErr} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s error = %v, want %q", path, err, want)
		}
	}
}

func TestAzureArchiveBindingByGeneration(t *testing.T) {
	r := validTestResult()
	const prefix = "az://backups/main"
	for _, e := range r.Evidence {
		if e.Command != nil && e.Command.Env["WALG_FILE_PREFIX"] != "" {
			e.Command.Env = map[string]string{"WALG_AZ_PREFIX": prefix, "AZURE_STORAGE_ACCOUNT": "storagea"}
		}
	}
	bind := func(selectors map[string]string) {
		t.Helper()
		doc := *r.Spec
		doc.Source.ArchiveDigest = catalog.RepositoryDigest(selectors)
		spec, err := runspec.New(doc)
		if err != nil {
			t.Fatal(err)
		}
		canonical := spec.Document()
		r.Spec, r.SpecDigest = &canonical, spec.Digest()
		r.Operations = successfulNativeTestOperations(r)
		bindingEvidence(t, r, model.ProofRolePostgresStart).Attributes["archive_digest"] = doc.Source.ArchiveDigest
	}

	// Older decisions retained explicit account settings but hashed only
	// the prefix. Replay their original contract without granting a new proof.
	bind(map[string]string{"WALG_AZ_PREFIX": prefix})
	for _, schema := range []string{model.ReportSchemaV4, model.ReportSchemaV5} {
		r.SchemaVersion = schema
		if _, err := IdentifyDecided(r); err != nil {
			t.Fatalf("replay %s: %v", schema, err)
		}
	}
	r.SchemaVersion = model.CurrentReportSchemaVersion
	rejectWALGReport(t, r, "repository")
	bind(map[string]string{"WALG_AZ_PREFIX": prefix, "AZURE_STORAGE_ACCOUNT": "storagea"})
	if _, err := IdentifyProduced(r); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{model.ProofRoleBackupDiscovery, model.ProofRoleCatalogValidation, model.ProofRoleRestoreExecution} {
		env := bindingEvidence(t, r, role).Command.Env
		env["AZURE_STORAGE_ACCOUNT"] = "storageb"
		rejectWALGReport(t, r, "repository")
		env["AZURE_STORAGE_ACCOUNT"] = "storagea"
	}
}

func TestArchiveContentEvidence(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	r := validTestResult()
	doc := *r.Spec
	doc.Source.ArchiveContentDigest = digest
	spec, err := runspec.New(doc)
	if err != nil {
		t.Fatal(err)
	}
	canonical := spec.Document()
	r.Spec, r.SpecDigest = &canonical, spec.Digest()
	for _, e := range r.Evidence {
		if e.Command != nil && e.Command.Env["WALG_FILE_PREFIX"] != "" {
			e.Command.Env["WALG_DOWNLOAD_CONCURRENCY"] = "1"
		}
	}
	r.Operations = successfulNativeTestOperations(r)
	discovery := bindingEvidence(t, r, model.ProofRoleBackupDiscovery)
	launch := bindingEvidence(t, r, model.ProofRolePostgresStart)
	rejectWALGReport(t, r, "archive content")
	discovery.Attributes[catalog.ContentDigestAttribute] = digest
	rejectWALGReport(t, r, "archive content")
	launch.Attributes[catalog.ContentDigestAttribute] = digest
	if _, err := IdentifyProduced(r); err != nil {
		t.Fatal(err)
	}
	for _, e := range []*model.EvidenceRecord{discovery, launch} {
		e.Attributes[catalog.ContentDigestAttribute] = "sha256:" + strings.Repeat("b", 64)
		rejectWALGReport(t, r, "archive content")
		e.Attributes[catalog.ContentDigestAttribute] = digest
	}
	for _, role := range []string{model.ProofRoleBackupDiscovery, model.ProofRoleCatalogValidation, model.ProofRoleRestoreExecution} {
		env := bindingEvidence(t, r, role).Command.Env
		env["WALG_PREFETCH_DIR"] = "/other"
		want := "archive"
		if role == model.ProofRoleCatalogValidation {
			want = "repository"
		}
		rejectWALGReport(t, r, want)
		delete(env, "WALG_PREFETCH_DIR")
	}
	r.SchemaVersion = model.ReportSchemaV5
	if _, err := IdentifyDecided(r); err == nil {
		t.Fatal("historical claim accepted")
	}
}
