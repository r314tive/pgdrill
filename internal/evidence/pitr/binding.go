package pitr

import (
	"fmt"

	"github.com/r314tive/pgdrill/internal/evidence/sqlproof"
	"github.com/r314tive/pgdrill/internal/model"
)

// ValidateBinding connects the SQL observation to the exact start checkpoint.
// Old reports have no stop markers. A partial set must never select legacy mode.
func ValidateBinding(result model.DrillResult, observationID string) error {
	var launch, observation string
	for _, record := range result.Evidence {
		a := record.Attributes
		_, hasFormat := a[FormatKey]
		_, hasKey := a[StartKey]
		_, hasEvents := a[EventKey]
		if !hasFormat && !hasKey && !hasEvents {
			continue
		}
		if a[FormatKey] != Format || !operationKey.MatchString(a[StartKey]) || result.Target.Type != model.RestoreTargetLocal || result.RecoveryTarget.Type != model.RecoveryTargetTimestamp {
			return fmt.Errorf("invalid local timestamp proof binding on %q", record.ID)
		}
		switch {
		case record.ID == observationID && hasEvents && observation == "":
			observation = a[StartKey]
		case a[model.ProofRoleAttribute] == model.ProofRolePostgresStart && !hasEvents && launch == "":
			launch = a[StartKey]
		default:
			return fmt.Errorf("misplaced local timestamp proof on %q", record.ID)
		}
	}
	// A marked launch has never supported untyped boolean assertions.
	// Check the probe too, even when all command attributes are missing.
	if launch != "" {
		for _, check := range result.Checks {
			if check.Probe == model.ProbeSQL && check.Status == model.CheckStatusPassed && check.Attributes[sqlproof.AssertionAttribute] != "" && check.Attributes[sqlproof.FormatAttribute] != sqlproof.BoolV1 {
				return fmt.Errorf("timestamp SQL assertion %q lacks its format", check.Name)
			}
		}
	}
	for _, record := range result.Evidence {
		key, guarded := record.Attributes[sqlproof.TimestampStartKey]
		typedSQL := record.Source == string(model.ProbeSQL) && record.Attributes[sqlproof.FormatAttribute] == sqlproof.BoolV1
		// Timestamp stop markers postdate typed assertions. A suppressed
		// assertion result in such a report cannot select the legacy contract.
		assertion := record.Source == string(model.ProbeSQL) && record.Attributes[sqlproof.StdoutPolicyAttribute] == sqlproof.AssertionValueNotRetained
		if !guarded && ((!typedSQL && !assertion) || launch == "") {
			continue
		}
		if !typedSQL || key == "" || key != launch {
			return fmt.Errorf("SQL assertion %q does not match the timestamp start operation", record.ID)
		}
	}
	if launch == "" && observation == "" {
		return nil
	}
	if launch != observation {
		return fmt.Errorf("timestamp stop does not match PostgreSQL launch")
	}
	for _, op := range result.Operations {
		if op.Operation.Kind == model.OperationPostgresStart && op.Operation.Key == launch && op.State == model.OperationStateSucceeded {
			return nil
		}
	}
	return fmt.Errorf("timestamp stop has no matching successful start checkpoint")
}
