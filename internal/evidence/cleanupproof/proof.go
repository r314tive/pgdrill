// Package cleanupproof checks local cleanup claims against the retained
// outcome of Destroy. The operation checkpoint remains authoritative when
// the target supplied no diagnostics.
package cleanupproof

import (
	"fmt"

	"github.com/r314tive/pgdrill/internal/model"
)

// Validate checks successful cleanup even when another stage failed.
func Validate(result model.DrillResult) error {
	for _, cp := range result.Operations {
		if cp.Operation.Kind == model.OperationTargetCleanup && cp.State == model.OperationStateSucceeded {
			if err := ValidateSuccess(result.Target.Type, cp.Operation, cp.Reconciled, result.Evidence); err != nil {
				return err
			}
		}
	}
	return nil
}

// ValidateSuccess checks the evidence before committing a successful
// checkpoint. A failed shutdown or refusal may be superseded by a subsequent
// observation of the final state, but only for the same cleanup operation.
func ValidateSuccess(target model.RestoreTargetType, op model.Operation, reconciled bool, groups ...[]model.EvidenceRecord) error {
	if target != model.RestoreTargetLocal {
		return nil
	}
	var conflict *model.EvidenceRecord
	// Records from different callbacks need not be ordered by observation time.
	remember := func(e *model.EvidenceRecord) {
		if conflict == nil || e.CollectedAt.After(conflict.CollectedAt) {
			conflict = e
		}
	}
	for _, records := range groups {
		for i := range records {
			e := &records[i]
			if e.Source != string(model.RestoreTargetLocal) || e.Kind != model.EvidenceRuntime {
				continue
			}
			a := e.Attributes
			switch a["operation"] {
			case "destroy":
				// skipped is a successful retention policy.
				if a["cleanup"] == "refused" || a["error"] != "" {
					remember(e)
				}
			case "postgres-stop":
				// exit_error may describe the exit status of a stopped process.
				// error describes a failure to establish that it stopped.
				if a["error"] != "" {
					remember(e)
				}
				switch a["postgres_shutdown"] {
				case "context_canceled", "signal_failed", "kill_failed", "ownership_unproven", "inspect_failed":
					remember(e)
				}
			case "operation-reconcile":
				if a["operation_key"] != op.Key {
					continue
				}
				if a["disposition"] != string(model.ReconciliationCompleted) {
					remember(e)
				} else if reconciled && conflict != nil && !e.CollectedAt.Before(conflict.CollectedAt) {
					conflict = nil
				}
			}
		}
	}
	if conflict != nil {
		return fmt.Errorf("local cleanup success contradicts %s evidence %q", conflict.Attributes["operation"], conflict.ID)
	}
	return nil
}
