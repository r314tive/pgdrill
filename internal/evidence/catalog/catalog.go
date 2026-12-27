// Package catalog defines the provider-specific vocabulary shared by the
// live drill and the offline report reader. It never runs provider commands.
package catalog

import (
	"fmt"
	"strings"

	"github.com/r314tive/pgdrill/internal/model"
)

// The provider's command and its resulting check can have different names.
// Keep both identifiers together so readers cannot drift from writers.
type operations struct {
	discovery       string
	legacyDiscovery string
	validation      string
	check           string
}

func forProvider(provider model.ProviderType) operations {
	switch provider {
	case model.ProviderWALG:
		return operations{discovery: "backup-list", validation: "wal-verify", check: "wal-verify"}
	case model.ProviderBarman:
		return operations{discovery: "list-backups", legacyDiscovery: "list-backup", validation: "barman-show-backup", check: "barman-show-backup"}
	case model.ProviderPGBackRest:
		return operations{discovery: "info", validation: "verify", check: "pgbackrest-verify"}
	case model.ProviderPGProbackup:
		return operations{discovery: "show", validation: "validate", check: "validate"}
	default:
		return operations{}
	}
}

func DiscoveryDescription(provider model.ProviderType) string {
	ops := forProvider(provider)
	if ops.legacyDiscovery != "" {
		return ops.discovery + " or " + ops.legacyDiscovery
	}
	return ops.discovery
}

func MatchesDiscovery(provider model.ProviderType, operation string) bool {
	ops := forProvider(provider)
	return operation != "" && (operation == ops.discovery || operation == ops.legacyDiscovery)
}

// MatchesCheck tests the provider's original subject before any canonical
// role or backup ID is bound to the check by the engine.
func MatchesCheck(provider model.ProviderType, backup model.Backup, check model.Check) bool {
	ops := forProvider(provider)
	return ops.check != "" && check.Attributes["operation"] == ops.check &&
		backup.Provider == provider && strings.TrimSpace(backup.ProviderID) != "" &&
		check.Attributes["backup_provider_id"] == backup.ProviderID &&
		(provider != model.ProviderWALG || check.Attributes["scope"] == "selected_backup")
}

// ValidateCommand checks the native evidence, independently of any proof
// attributes added later. Never infer identity by parsing a redacted argv.
func ValidateCommand(provider model.ProviderType, backup model.Backup, record model.EvidenceRecord) error {
	if record.Kind != model.EvidenceCommand || record.Command == nil || !record.Command.ExitStatus.Success {
		return fmt.Errorf("catalog validation evidence %q requires a successful command", record.ID)
	}
	if record.Source != string(provider) || backup.Provider != provider {
		return fmt.Errorf("catalog validation evidence %q source does not match provider %q", record.ID, provider)
	}
	want := forProvider(provider).validation
	if want == "" || record.Attributes["operation"] != want {
		return fmt.Errorf("catalog validation evidence %q operation %q does not match provider operation %q", record.ID, record.Attributes["operation"], want)
	}
	if provider == model.ProviderWALG {
		// Earlier reports recorded the subject only on the linked check.
		// If either command field is present, require a complete matching pair.
		id, hasID := record.Attributes["backup_provider_id"]
		scope, hasScope := record.Attributes["scope"]
		if (hasID || hasScope) && (scope != "selected_backup" || id == "" || id != backup.ProviderID) {
			return fmt.Errorf("catalog validation evidence %q does not match the selected WAL-G backup", record.ID)
		}
	}
	return nil
}
