// Package probeproof checks probe outcomes against their retained execution
// evidence, both before recording recovery and when reading a current report.
package probeproof

import (
	"fmt"
	"strconv"

	"github.com/r314tive/pgdrill/internal/evidence/sqlproof"
	"github.com/r314tive/pgdrill/internal/model"
)

// ValidatePassed requires structurally validated checks and evidence with
// references already resolved to the executing probe. Only pg_isready can
// retain unsuccessful command attempts as part of a successful run.
func ValidatePassed(target model.RestoreTargetType, check model.Check, records map[string]model.EvidenceRecord) error {
	if check.Status != model.CheckStatusPassed || len(check.EvidenceIDs) == 0 {
		return fmt.Errorf("probe %q requires an evidence-backed pass", check.Name)
	}
	switch check.Probe {
	case model.ProbeSQL:
		for _, id := range check.EvidenceIDs {
			if err := sqlproof.ValidateCurrentPassed(target, check, records[id]); err != nil {
				return err
			}
		}
		return nil
	case model.ProbeAMCheck, model.ProbePGDump:
		if len(check.EvidenceIDs) != 1 {
			return fmt.Errorf("passed %s check %q requires one command", check.Probe, check.Name)
		}
	case model.ProbePGIsReady:
		return validateReadiness(check, records)
	default:
		return fmt.Errorf("unsupported probe type %q", check.Probe)
	}
	_, err := command(check, records[check.EvidenceIDs[0]], true)
	return err
}

func command(check model.Check, record model.EvidenceRecord, final bool) (*model.CommandEvidence, error) {
	if record.Kind != model.EvidenceCommand || record.Command == nil || record.Source != string(check.Probe) || record.Attributes["operation"] != "run" {
		return nil, fmt.Errorf("passed %s check %q requires its own run command", check.Probe, check.Name)
	}
	if final && !record.Command.ExitStatus.Success {
		return nil, fmt.Errorf("passed %s check %q references unsuccessful command %q", check.Probe, check.Name, record.ID)
	}
	return record.Command, nil
}

// ReadinessRetention keeps the first N-1 attempts and the terminal attempt.
const ReadinessRetention = 64

func RetryableReadiness(status model.ExitStatus) bool {
	return status.TimedOut || status.Exited && (status.ExitCode == 1 || status.ExitCode == 2)
}

func validateReadiness(check model.Check, records map[string]model.EvidenceRecord) error {
	total, err := strconv.Atoi(check.Attributes["attempt_count"])
	retained := len(check.EvidenceIDs)
	truncated := ""
	if total > retained {
		truncated = "true"
	}
	if err != nil || total < 1 || strconv.Itoa(total) != check.Attributes["attempt_count"] || retained != min(total, ReadinessRetention) ||
		check.Attributes["retained_attempt_evidence"] != strconv.Itoa(retained) || check.Attributes["attempt_evidence_truncated"] != truncated {
		return fmt.Errorf("pg_isready check %q has inconsistent attempt counts", check.Name)
	}
	var previous *model.CommandEvidence
	for i, id := range check.EvidenceIDs {
		record := records[id]
		final := i == retained-1
		cmd, err := command(check, record, final)
		if err != nil {
			return err
		}
		if previous != nil && cmd.StartedAt.Before(previous.FinishedAt) {
			return fmt.Errorf("pg_isready check %q has overlapping or reversed attempts", check.Name)
		}
		previous = cmd
		attempt := i + 1
		if final {
			attempt = total
		}
		if record.Attributes["attempt"] != strconv.Itoa(attempt) {
			return fmt.Errorf("pg_isready check %q expected attempt %d", check.Name, attempt)
		}
		if !final && !RetryableReadiness(cmd.ExitStatus) {
			return fmt.Errorf("pg_isready check %q retried terminal attempt %d", check.Name, attempt)
		}
	}
	return nil
}
