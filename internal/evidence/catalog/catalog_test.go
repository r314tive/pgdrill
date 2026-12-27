package catalog_test

import (
	"testing"

	"github.com/r314tive/pgdrill/internal/evidence/catalog"
	"github.com/r314tive/pgdrill/internal/model"
)

func TestProviderVocabulary(t *testing.T) {
	for _, tc := range []struct {
		provider                  model.ProviderType
		discovery, command, check string
	}{
		{model.ProviderWALG, "backup-list", "wal-verify", "wal-verify"},
		{model.ProviderBarman, "list-backups", "barman-show-backup", "barman-show-backup"},
		{model.ProviderBarman, "list-backup", "barman-show-backup", "barman-show-backup"},
		{model.ProviderPGBackRest, "info", "verify", "pgbackrest-verify"},
		{model.ProviderPGProbackup, "show", "validate", "validate"},
	} {
		t.Run(string(tc.provider)+"/"+tc.discovery, func(t *testing.T) {
			if !catalog.MatchesDiscovery(tc.provider, tc.discovery) || catalog.MatchesDiscovery(tc.provider, "") || catalog.MatchesDiscovery(tc.provider, tc.command) {
				t.Errorf("wrong discovery operation for %s", catalog.DiscoveryDescription(tc.provider))
			}
			backup := model.Backup{Provider: tc.provider, ProviderID: "A"}
			check := model.Check{Attributes: map[string]string{"backup_provider_id": "A", "operation": tc.check}}
			if tc.provider == model.ProviderWALG {
				check.Attributes["scope"] = "selected_backup"
			}
			if !catalog.MatchesCheck(tc.provider, backup, check) {
				t.Fatal("valid selection rejected")
			}
			check.Attributes["backup_provider_id"] = "B"
			if catalog.MatchesCheck(tc.provider, backup, check) {
				t.Fatal("different selection accepted")
			}
			record := successfulCommand(tc.provider, tc.command)
			if err := catalog.ValidateCommand(tc.provider, backup, record); err != nil {
				t.Fatal(err)
			}
			record.Attributes["operation"] = tc.discovery
			if catalog.ValidateCommand(tc.provider, backup, record) == nil {
				t.Fatal("discovery cannot validate a backup")
			}
		})
	}
	if catalog.MatchesDiscovery("unknown", "") || catalog.DiscoveryDescription("unknown") != "" {
		t.Fatal("unsupported provider admitted")
	}
}

func TestWALGSubject(t *testing.T) {
	backup := model.Backup{Provider: model.ProviderWALG, ProviderID: "A"}
	for _, tc := range []struct {
		name   string
		mutate func(*model.EvidenceRecord)
	}{
		{"wrong ID", func(r *model.EvidenceRecord) { r.Attributes["backup_provider_id"] = "B" }},
		{"missing ID", func(r *model.EvidenceRecord) { delete(r.Attributes, "backup_provider_id") }},
		{"missing scope", func(r *model.EvidenceRecord) { delete(r.Attributes, "scope") }},
		{"current cluster", func(r *model.EvidenceRecord) { r.Attributes["scope"] = "current_cluster" }},
		{"wrong source", func(r *model.EvidenceRecord) { r.Source = "barman" }},
		{"failed command", func(r *model.EvidenceRecord) { r.Command.ExitStatus.Success = false }},
		{"missing command", func(r *model.EvidenceRecord) { r.Command = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := successfulCommand(model.ProviderWALG, "wal-verify")
			record.Attributes["scope"] = "selected_backup"
			record.Attributes["backup_provider_id"] = "A"
			if err := catalog.ValidateCommand(model.ProviderWALG, backup, record); err != nil {
				t.Fatal(err)
			}
			tc.mutate(&record)
			if catalog.ValidateCommand(model.ProviderWALG, backup, record) == nil {
				t.Fatal("invalid command admitted")
			}
		})
	}
}

func successfulCommand(provider model.ProviderType, operation string) model.EvidenceRecord {
	return model.EvidenceRecord{
		Kind: model.EvidenceCommand, Source: string(provider),
		Command:    &model.CommandEvidence{ExitStatus: model.ExitStatus{Started: true, Exited: true, Success: true}},
		Attributes: map[string]string{"operation": operation},
	}
}
