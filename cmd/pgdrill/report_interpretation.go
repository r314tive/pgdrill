package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/r314tive/pgdrill/internal/evidence/pitr"
	"github.com/r314tive/pgdrill/internal/evidence/sqlproof"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/recoveryproof"
)

func writePolicyVerdictsText(w io.Writer, evaluation *model.RecoveryPolicyEvaluation) error {
	if evaluation == nil {
		return nil
	}
	for _, verdict := range evaluation.Verdicts {
		if verdict.Basis == model.PolicyBasisBackupFinishLowerBound || verdict.Basis == model.PolicyBasisBackupStartLowerBound {
			if _, err := fmt.Fprintln(w, "Historical RPO estimate. Backup times cannot prove recovered data freshness."); err != nil {
				return err
			}
		}
	}
	if _, err := fmt.Fprintln(w, "\nPOLICY\tREQUIRED\tSTATUS\tLIMIT\tOBSERVED\tBASIS\tMESSAGE"); err != nil {
		return err
	}
	for _, verdict := range evaluation.Verdicts {
		if _, err := fmt.Fprintf(w, "%s\t%t\t%s\t%s\t%s\t%s\t%s\n",
			verdict.Assertion, verdict.Required, verdict.Status,
			policyDuration(verdict.LimitMillis), policyObservation(verdict),
			verdict.Basis, oneLine(verdict.Message),
		); err != nil {
			return err
		}
	}
	return nil
}

func reportInterpretationRows(result model.DrillResult) [][2]string {
	meaning := "No accepted terminal outcome."
	switch result.Status {
	case model.DrillStatusPassed:
		meaning = "Recorded attempt passed. Review unconfigured policy and skipped checks before accepting the result."
	case model.DrillStatusFailed:
		meaning = "Recorded attempt failed. Passed checks do not make the overall drill successful."
	case model.DrillStatusAborted:
		meaning = "Recorded attempt was interrupted. Review cleanup before another attempt."
	}
	rows := [][2]string{
		{"Meaning", meaning},
		{"Scope", "Only this recorded attempt; not proof for every backup or a guarantee of incident RTO."},
	}
	if result.SchemaVersion != "" && result.SchemaVersion != model.CurrentReportSchemaVersion {
		rows = append(rows, [2]string{"Read mode", "Historical schema; not upgraded to current proof requirements."})
	}
	if result.Status == model.DrillStatusPassed {
		if result.Provider == model.ProviderWALG && result.SchemaVersion == model.CurrentReportSchemaVersion && result.Spec != nil && result.Spec.Mode == model.DrillModeNative {
			detail := "No independent archive digest supplied."
			if d := result.Spec.Source.ArchiveContentDigest; d != "" {
				detail = "Verified FILE snapshot " + d
			}
			if d := result.Spec.Source.ObjectInventoryDigest; d != "" {
				detail = fmt.Sprintf("%d versioned S3 transfers, inventory %s", len(result.ObjectReads), d)
			}
			rows = append(rows, [2]string{"Archive", detail})
		}
		if result.RecoveryTarget.Type == model.RecoveryTargetTimestamp {
			detail := "No startup stop reason retained. A paused replay alone cannot establish why recovery stopped."
			for _, record := range result.Evidence {
				if record.Source == recoveryproof.EvidenceSource && record.Attributes[pitr.FormatKey] == pitr.Format {
					detail = "Timestamp boundary and final pause confirmed by local startup events and SQL."
				}
			}
			if result.RecoveryTarget.ValidatePrecision() != nil {
				detail = "Historical target exceeds PostgreSQL microsecond precision. Exact transaction boundary unproven."
			}
			rows = append(rows, [2]string{"PITR proof", detail})
		}
		for _, c := range result.Checks {
			if c.Probe == model.ProbeSQL && c.Status == model.CheckStatusPassed && c.Attributes[sqlproof.AssertionAttribute] == sqlproof.BooleanTrue && c.Attributes[sqlproof.FormatAttribute] == "" {
				rows = append(rows, [2]string{"SQL proof", "Legacy assertion output. Boolean type and exact result shape were not verified."})
				break
			}
		}
	}
	notSet, cleanup := "not recorded", "not recorded"
	if result.PolicyEvaluation != nil && len(result.PolicyEvaluation.Verdicts) > 0 {
		var assertions []string
		for _, verdict := range result.PolicyEvaluation.Verdicts {
			if verdict.Status == model.PolicyVerdictNotConfigured {
				assertions = append(assertions, string(verdict.Assertion))
			}
			if verdict.Assertion == model.PolicyAssertionCleanup {
				cleanup = string(verdict.Status) + " (" + string(verdict.Basis) + "); configured teardown, not proof all data was deleted"
			}
		}
		notSet = "none recorded"
		if len(assertions) > 0 {
			notSet = strings.Join(assertions, ", ")
		}
	}
	return append(rows, [2]string{"Not set", notSet}, [2]string{"Cleanup", cleanup})
}
