package catalog

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/r314tive/pgdrill/internal/jsonutil"
	"github.com/r314tive/pgdrill/internal/model"
)

// WALVerifyResult is the part of one check that determines its verdict.
// Provider-specific details are diagnostic and may be redacted.
type WALVerifyResult struct {
	Status string `json:"status"`
}

func (r WALVerifyResult) Normalized() string {
	return strings.ToUpper(strings.TrimSpace(r.Status))
}

func (r WALVerifyResult) Verdict() model.CheckStatus {
	switch r.Normalized() {
	case "OK":
		return model.CheckStatusPassed
	case "WARNING":
		return model.CheckStatusWarning
	default:
		return model.CheckStatusFailed
	}
}

// ValidateWALBoundary accepts an explicit recovery boundary, which can
// differ from the selected backup's ending WAL position.
func ValidateWALBoundary(timeline, lsn string) error {
	id, err := strconv.ParseUint(timeline, 10, 32)
	pos := model.RecoveryTarget{Type: model.RecoveryTargetLSN, Value: lsn}
	if err != nil || id == 0 || lsn != strings.TrimSpace(lsn) || pos.Validate() != nil {
		return fmt.Errorf("invalid WAL-G verification timeline or LSN")
	}
	return nil
}

// ValidateWALVerify checks one selected-backup command. Retain the full
// native verification JSON so a missing or contradictory status cannot
// hide behind a truncated preview.
func ValidateWALVerify(backup model.Backup, record model.EvidenceRecord, checks []model.Check) error {
	if err := ValidateCommand(model.ProviderWALG, backup, record); err != nil {
		return err
	}
	cmd := record.Command
	if cmd.StdoutTruncated {
		return fmt.Errorf("WAL-G verification requires complete output")
	}
	if len(cmd.Args) < 5 || !slices.Equal(cmd.Args[:4], []string{"wal-verify", "--json", "--backup-name", backup.ProviderID}) {
		return fmt.Errorf("WAL-G verification command does not select the expected backup")
	}
	requested := cmd.Args[4:]
	if len(requested) >= 4 && requested[0] == "--timeline" && requested[2] == "--lsn" {
		if err := ValidateWALBoundary(requested[1], requested[3]); err != nil {
			return err
		}
		requested = requested[4:]
	}
	if len(requested) == 0 {
		return fmt.Errorf("WAL-G verification requests no checks")
	}
	statuses := make(map[string]string)
	for _, c := range checks {
		if c.Attributes["operation"] != "wal-verify" && !slices.Contains(c.EvidenceIDs, record.ID) {
			continue
		}
		name := c.Attributes["check"]
		native := WALVerifyResult{Status: c.Attributes["wal_verify_status"]}
		if !MatchesCheck(model.ProviderWALG, backup, c) || len(c.EvidenceIDs) != 1 || c.EvidenceIDs[0] != record.ID || strings.TrimSpace(name) == "" {
			return fmt.Errorf("WAL-G check %q requires one command, a name and a selected subject", c.Name)
		}
		if c.Attributes[model.ProofRoleAttribute] == model.ProofRoleCatalogValidation && c.Status != model.CheckStatusPassed {
			return fmt.Errorf("catalog validation check %q must pass", c.Name)
		}
		if native.Status != native.Normalized() || native.Verdict() == model.CheckStatusFailed || native.Verdict() != c.Status {
			return fmt.Errorf("WAL-G check %q contradicts its native verification status", c.Name)
		}
		if _, exists := statuses[name]; exists {
			return fmt.Errorf("duplicate WAL-G verification check %q", name)
		}
		statuses[name] = native.Status
	}
	if len(statuses) == 0 {
		return fmt.Errorf("WAL-G verification evidence %q lacks linked checks", record.ID)
	}
	seen := make(map[string]bool, len(requested))
	for _, name := range requested {
		if seen[name] {
			return fmt.Errorf("duplicate WAL-G verification request")
		}
		seen[name] = true
		if statuses[name] == "" || strings.HasPrefix(name, "-") {
			return fmt.Errorf("WAL-G verification lacks a requested check")
		}
	}
	var output map[string]WALVerifyResult
	if err := jsonutil.DecodeOne([]byte(record.Command.Stdout), &output); err != nil {
		return fmt.Errorf("invalid WAL-G verification output for evidence %q", record.ID)
	}
	if len(output) != len(statuses) {
		return fmt.Errorf("WAL-G verification output differs from retained check set")
	}
	for name, status := range statuses {
		if output[name].Normalized() != status {
			return fmt.Errorf("WAL-G check %q disagrees with command output", name)
		}
	}
	return nil
}

// IsFetchStep recognizes the planned operation even under a custom step name.
func IsFetchStep(backup model.Backup, step model.RestoreStep) bool {
	return backup.Provider == model.ProviderWALG && (step.Name == "wal-g-backup-fetch" || step.Command != nil && step.Command.Tool == model.ToolWALG)
}

// ValidateFetchPlan checks the actual invocation while it is still available
// before redaction. Non-WAL-G restore steps have their own contracts.
func ValidateFetchPlan(backup model.Backup, step model.RestoreStep, dataDir string) error {
	if !IsFetchStep(backup, step) {
		return nil
	}
	cmd := step.Command
	if cmd == nil || cmd.Tool != model.ToolWALG || !slices.Equal(cmd.Args, []string{"backup-fetch", dataDir, backup.ProviderID}) {
		return fmt.Errorf("WAL-G backup-fetch must restore the selected backup to the planned data directory")
	}
	return nil
}

// ValidateFetchResult checks the target callback before another step can
// consume its output. File evidence alone cannot prove a command executed.
func ValidateFetchResult(backup model.Backup, dataDir string, records []model.EvidenceRecord) error {
	var found bool
	for _, record := range records {
		if record.Kind != model.EvidenceCommand {
			continue
		}
		if found || record.Command == nil || !record.Command.ExitStatus.Success || !slices.Equal(record.Command.Args, []string{"backup-fetch", dataDir, backup.ProviderID}) {
			return fmt.Errorf("WAL-G backup-fetch result contradicts the plan")
		}
		found = true
	}
	if !found {
		return fmt.Errorf("WAL-G backup-fetch requires a command result")
	}
	return nil
}

// ValidateFetchEvidence rejects conflicting retained arguments. The reader
// does not have the original plan and cannot re-establish the data path.
func ValidateFetchEvidence(backup model.Backup, record model.EvidenceRecord) error {
	if backup.Provider != model.ProviderWALG {
		return nil
	}
	cmd := record.Command
	if record.Attributes[model.ProofOperationAttribute] != "wal-g-backup-fetch" && (cmd == nil || len(cmd.Args) == 0 || cmd.Args[0] != "backup-fetch") {
		return nil
	}
	if cmd == nil || len(cmd.Args) != 3 || cmd.Args[0] != "backup-fetch" || cmd.Args[1] == "" || cmd.Args[2] != backup.ProviderID {
		return fmt.Errorf("WAL-G backup-fetch contradicts selected backup")
	}
	return nil
}
