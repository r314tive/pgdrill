package report

import (
	"fmt"
	"strings"

	"github.com/r314tive/pgdrill/internal/evidence/catalog"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/toolversion"
	buildversion "github.com/r314tive/pgdrill/internal/version"
)

func validatePassedAssuranceProof(result model.DrillResult) error {
	if strings.TrimSpace(result.PGDrillVersion) == "" {
		return fmt.Errorf("passed report pgdrill_version is required")
	}
	if err := validateCanonicalBuildIdentity(result.PGDrillVersion); err != nil {
		return fmt.Errorf("passed report pgdrill_version: %w", err)
	}

	evidenceByID := make(map[string]model.EvidenceRecord, len(result.Evidence))
	buildIdentityProofs := 0
	discoveryProofs := 0
	restoreProofOperations := make(map[string]struct{})
	postgresStartProofOperations := make(map[string]struct{})
	native := result.Spec != nil && result.Spec.Mode == model.DrillModeNative
	if native {
		restoreOperationNames := make(map[string]struct{})
		for _, checkpoint := range result.Operations {
			if checkpoint.Operation.Kind != model.OperationRestoreStep {
				continue
			}
			name := checkpoint.Operation.Name
			if _, exists := restoreOperationNames[name]; exists {
				return fmt.Errorf("passed native report contains duplicate restore operation name %q", name)
			}
			restoreOperationNames[name] = struct{}{}
		}
	}
	for _, record := range result.Evidence {
		evidenceByID[record.ID] = record
		role, tagged, err := assuranceProofRole(record.Attributes, result.Provider)
		if err != nil {
			return fmt.Errorf("evidence %q assurance proof: %w", record.ID, err)
		}
		if native && result.Provider == model.ProviderWALG && record.Attributes["operation"] == "wal-verify" && role != model.ProofRoleCatalogValidation {
			return fmt.Errorf("passed native report requires passed catalog validation command proof for WAL-G verification")
		}
		if !tagged {
			continue
		}
		if role == model.ProofRoleBuildIdentity {
			if record.Kind != model.EvidenceRuntime || record.Source != "pgdrill" ||
				record.Attributes["operation"] != "build-identity" ||
				record.Attributes["version"] != result.PGDrillVersion {
				return fmt.Errorf(
					"build identity evidence %q must be pgdrill runtime evidence bound to pgdrill_version",
					record.ID,
				)
			}
			buildIdentityProofs++
			continue
		}
		if !native {
			return fmt.Errorf("passed managed report contains native assurance proof role %q", role)
		}
		switch role {
		case model.ProofRoleBackupDiscovery:
			if err := requireSuccessfulProofCommand(record, role); err != nil {
				return err
			}
			if record.Source != string(result.Provider) ||
				!backupDiscoveryOperationMatches(result.Provider, record.Attributes["operation"]) {
				return fmt.Errorf(
					"backup discovery evidence %q must identify provider source and operation %q",
					record.ID,
					catalog.DiscoveryDescription(result.Provider),
				)
			}
			discoveryProofs++
		case model.ProofRoleProviderVersion:
			if err := requireSuccessfulProofCommand(record, role); err != nil {
				return err
			}
			if record.Attributes["tool"] != string(expectedProviderTool(result.Provider)) ||
				record.Attributes["operation"] != "version" ||
				strings.TrimSpace(record.Attributes["version"]) == "" {
				return fmt.Errorf("provider version evidence %q has wrong tool or operation binding", record.ID)
			}
		case model.ProofRoleCatalogValidation:
			if err := requireSelectedBackupBinding(result, record, role); err != nil {
				return err
			}
			if err := requireSuccessfulProofCommand(record, role); err != nil {
				return err
			}
			if result.Provider == model.ProviderWALG {
				if len(result.Operations) == 0 || record.CollectedAt.After(result.Operations[0].StartedAt) {
					return fmt.Errorf("WAL-G verification must complete before target preparation")
				}
				if err := catalog.ValidateWALVerify(result.Backup, record, result.Checks); err != nil {
					return err
				}
			} else if err := catalog.ValidateCommand(result.Provider, result.Backup, record); err != nil {
				return err
			}
		case model.ProofRoleRestoreExecution:
			if err := requireSelectedBackupBinding(result, record, role); err != nil {
				return err
			}
			if err := requireOperationEvidence(
				result,
				record,
				model.OperationRestoreStep,
				model.EvidenceCommand,
				model.EvidenceFile,
			); err != nil {
				return fmt.Errorf("restore execution evidence %q: %w", record.ID, err)
			}
			if record.Kind == model.EvidenceCommand && !record.Command.ExitStatus.Success {
				return fmt.Errorf("restore execution evidence %q command did not succeed", record.ID)
			}
			if err := catalog.ValidateFetchEvidence(result.Backup, record); err != nil {
				return err
			}
			restoreProofOperations[record.Attributes[model.ProofOperationAttribute]] = struct{}{}
		case model.ProofRolePostgresStart:
			if err := requireSelectedBackupBinding(result, record, role); err != nil {
				return err
			}
			if err := requireOperationEvidence(
				result,
				record,
				model.OperationPostgresStart,
				model.EvidenceRuntime,
			); err != nil {
				return fmt.Errorf("postgres start evidence %q: %w", record.ID, err)
			}
			if strings.TrimSpace(record.Attributes["error"]) != "" {
				return fmt.Errorf("postgres start evidence %q records an error", record.ID)
			}
			postgresStartProofOperations[record.Attributes[model.ProofOperationAttribute]] = struct{}{}
		}
	}
	if buildIdentityProofs != 1 {
		return fmt.Errorf("passed report requires exactly one build identity proof, got %d", buildIdentityProofs)
	}
	if !native {
		for _, check := range result.Checks {
			role, tagged, err := assuranceProofRole(check.Attributes, result.Provider)
			if err != nil {
				return fmt.Errorf("check %q assurance proof: %w", check.Name, err)
			}
			if tagged {
				return fmt.Errorf("passed managed report contains assurance proof check role %q", role)
			}
		}
		// Managed reports retain the target-specific strict report contract and
		// make no native provider catalog or restore-tool assurance claim.
		return nil
	}
	if discoveryProofs == 0 {
		return fmt.Errorf("passed native report requires backup discovery command proof")
	}
	for _, checkpoint := range result.Operations {
		switch checkpoint.Operation.Kind {
		case model.OperationRestoreStep:
			if _, proven := restoreProofOperations[checkpoint.Operation.Name]; !proven {
				return fmt.Errorf(
					"passed native report requires restore execution proof for operation %q",
					checkpoint.Operation.Name,
				)
			}
		case model.OperationPostgresStart:
			if _, proven := postgresStartProofOperations[checkpoint.Operation.Name]; !proven {
				return fmt.Errorf(
					"passed native report requires postgres start proof for operation %q",
					checkpoint.Operation.Name,
				)
			}
		}
	}

	strictWALGVersion := result.Provider == model.ProviderWALG && result.SchemaVersion == model.ReportSchemaV6
	providerVersionChecks := 0
	catalogValidationChecks := 0
	for _, check := range result.Checks {
		role, tagged, err := assuranceProofRole(check.Attributes, result.Provider)
		if err != nil {
			return fmt.Errorf("check %q assurance proof: %w", check.Name, err)
		}
		if !tagged {
			continue
		}
		switch role {
		case model.ProofRoleProviderVersion:
			providerVersionChecks++
			if check.Status != model.CheckStatusPassed {
				return fmt.Errorf("provider version check %q must pass", check.Name)
			}
			if check.Attributes["tool"] != string(expectedProviderTool(result.Provider)) ||
				strings.TrimSpace(check.Attributes["version"]) == "" {
				return fmt.Errorf("provider version check %q requires expected tool and version attributes", check.Name)
			}
			if err := requireCheckProofEvidence(
				check,
				evidenceByID,
				model.ProofRoleProviderVersion,
				true,
			); err != nil {
				return err
			}
			if !strictWALGVersion {
				if err := requireProviderVersionEvidenceMatch(check, evidenceByID); err != nil {
					return err
				}
			}
		case model.ProofRoleCatalogValidation:
			catalogValidationChecks++
			if check.Status != model.CheckStatusPassed {
				return fmt.Errorf("catalog validation check %q must pass", check.Name)
			}
			if check.Attributes[model.ProofBackupIDAttribute] != result.Backup.ID {
				return fmt.Errorf(
					"catalog validation check %q backup binding %q does not match selected backup %q",
					check.Name,
					check.Attributes[model.ProofBackupIDAttribute],
					result.Backup.ID,
				)
			}
			if !catalog.MatchesCheck(result.Provider, result.Backup, check) {
				return fmt.Errorf("catalog validation check %q is not bound to the selected provider backup", check.Name)
			}
			if err := requireCheckProofEvidence(
				check,
				evidenceByID,
				model.ProofRoleCatalogValidation,
				true,
			); err != nil {
				return err
			}
		default:
			return fmt.Errorf("check %q uses evidence-only assurance proof role %q", check.Name, role)
		}
	}
	if providerVersionChecks != 1 {
		return fmt.Errorf(
			"passed native report requires exactly one provider version check proof, got %d",
			providerVersionChecks,
		)
	}
	if strictWALGVersion {
		if err := catalog.ValidateWALGVersionV6(result); err != nil {
			return err
		}
	}
	if catalogValidationChecks == 0 {
		return fmt.Errorf("passed native report requires passed catalog validation command proof")
	}
	return nil
}

func requireProviderVersionEvidenceMatch(
	check model.Check,
	evidenceByID map[string]model.EvidenceRecord,
) error {
	for _, evidenceID := range check.EvidenceIDs {
		record := evidenceByID[evidenceID]
		if record.Attributes[model.ProofRoleAttribute] != model.ProofRoleProviderVersion {
			continue
		}
		version := ""
		if record.Command != nil {
			version = toolversion.Text(
				expectedProviderToolFromEvidence(record),
				record.Command.Stdout,
				record.Command.Stderr,
			)
		}
		if version == "" || record.Attributes["version"] != version {
			return fmt.Errorf(
				"provider version command evidence %q version %q does not match command output %q",
				evidenceID,
				record.Attributes["version"],
				version,
			)
		}
		if record.Attributes["version"] != check.Attributes["version"] {
			return fmt.Errorf(
				"provider version check %q version %q does not match command evidence %q version %q",
				check.Name,
				check.Attributes["version"],
				evidenceID,
				record.Attributes["version"],
			)
		}
	}
	return nil
}

func expectedProviderToolFromEvidence(record model.EvidenceRecord) model.ToolType {
	return model.ToolType(record.Attributes["tool"])
}

func validateCanonicalBuildIdentity(value string) error {
	return buildversion.ValidateBuildIdentity(value)
}

func expectedProviderTool(provider model.ProviderType) model.ToolType {
	switch provider {
	case model.ProviderWALG:
		return model.ToolWALG
	case model.ProviderBarman:
		return model.ToolBarman
	case model.ProviderPGBackRest:
		return model.ToolPGBackRest
	case model.ProviderPGProbackup:
		return model.ToolPGProbackup
	default:
		return ""
	}
}

func backupDiscoveryOperationMatches(provider model.ProviderType, operation string) bool {
	return catalog.MatchesDiscovery(provider, operation)
}

func assuranceProofRole(attributes map[string]string, provider model.ProviderType) (string, bool, error) {
	schema := attributes[model.ProofSchemaAttribute]
	role := attributes[model.ProofRoleAttribute]
	if schema == "" && role == "" {
		return "", false, nil
	}
	if schema != model.CurrentAssuranceProofSchema {
		return "", true, fmt.Errorf("proof schema must be %q", model.CurrentAssuranceProofSchema)
	}
	switch role {
	case model.ProofRoleBuildIdentity,
		model.ProofRoleProviderVersion,
		model.ProofRoleBackupDiscovery,
		model.ProofRoleCatalogValidation,
		model.ProofRoleRestoreExecution,
		model.ProofRolePostgresStart:
	default:
		return "", true, fmt.Errorf("unsupported proof role %q", role)
	}
	if role == model.ProofRoleBuildIdentity {
		if attributes[model.ProofProviderAttribute] != "" {
			return "", true, fmt.Errorf("build identity proof must not be provider-bound")
		}
		return role, true, nil
	}
	if attributes[model.ProofProviderAttribute] != string(provider) {
		return "", true, fmt.Errorf(
			"provider binding %q does not match report provider %q",
			attributes[model.ProofProviderAttribute],
			provider,
		)
	}
	return role, true, nil
}

func requireSelectedBackupBinding(result model.DrillResult, record model.EvidenceRecord, role string) error {
	if record.Attributes[model.ProofBackupIDAttribute] != result.Backup.ID {
		return fmt.Errorf(
			"%s evidence %q backup binding %q does not match selected backup %q",
			role,
			record.ID,
			record.Attributes[model.ProofBackupIDAttribute],
			result.Backup.ID,
		)
	}
	return nil
}

func requireOperationEvidence(
	result model.DrillResult,
	record model.EvidenceRecord,
	kind model.OperationKind,
	allowedKinds ...model.EvidenceKind,
) error {
	allowed := false
	for _, allowedKind := range allowedKinds {
		if record.Kind == allowedKind {
			allowed = true
			break
		}
	}
	if !allowed {
		return fmt.Errorf("has unsupported evidence kind %q", record.Kind)
	}
	if record.Source != string(result.Target.Type) {
		return fmt.Errorf("source %q does not match target %q", record.Source, result.Target.Type)
	}
	if strings.TrimSpace(record.Attributes["operation"]) == "" {
		return fmt.Errorf("must retain the target operation attribute")
	}
	operationName := record.Attributes[model.ProofOperationAttribute]
	for _, checkpoint := range result.Operations {
		if checkpoint.Operation.Name == operationName &&
			checkpoint.Operation.Kind == kind &&
			checkpoint.State == model.OperationStateSucceeded {
			if record.CollectedAt.Before(checkpoint.StartedAt) || record.CollectedAt.After(checkpoint.UpdatedAt) {
				return fmt.Errorf("collected_at is outside the bound operation checkpoint")
			}
			if record.Command != nil &&
				(record.Command.StartedAt.Before(checkpoint.StartedAt) ||
					record.Command.FinishedAt.After(checkpoint.UpdatedAt)) {
				return fmt.Errorf("command interval is outside the bound operation checkpoint")
			}
			return nil
		}
	}
	return fmt.Errorf("operation binding %q does not identify a successful %s checkpoint", operationName, kind)
}

func requireSuccessfulProofCommand(record model.EvidenceRecord, role string) error {
	if record.Kind != model.EvidenceCommand || record.Command == nil {
		return fmt.Errorf("%s evidence %q must contain command proof", role, record.ID)
	}
	if !record.Command.ExitStatus.Success {
		return fmt.Errorf("%s evidence %q command did not succeed", role, record.ID)
	}
	return nil
}

func requireCheckProofEvidence(
	check model.Check,
	evidenceByID map[string]model.EvidenceRecord,
	role string,
	required bool,
) error {
	matching := 0
	for _, evidenceID := range check.EvidenceIDs {
		record := evidenceByID[evidenceID]
		evidenceRole, tagged, err := assuranceProofRole(
			record.Attributes,
			model.ProviderType(check.Attributes[model.ProofProviderAttribute]),
		)
		if err != nil {
			return fmt.Errorf("%s check %q evidence %q: %w", role, check.Name, evidenceID, err)
		}
		if !tagged {
			continue
		}
		if evidenceRole != role {
			return fmt.Errorf(
				"%s check %q evidence %q is not bound to the same proof role",
				role,
				check.Name,
				evidenceID,
			)
		}
		if err := requireSuccessfulProofCommand(record, role); err != nil {
			return err
		}
		matching++
	}
	if required && matching == 0 {
		return fmt.Errorf("%s check %q requires successful command evidence", role, check.Name)
	}
	return nil
}
