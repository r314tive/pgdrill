package cleanupproof

import (
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestLocalSuccess(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	local := model.TargetSpec{Type: model.RestoreTargetLocal}
	cp := model.OperationCheckpoint{Operation: model.Operation{Kind: model.OperationTargetCleanup, Key: "cleanup"}, State: model.OperationStateSucceeded}
	record := func(operation, key, value string) model.EvidenceRecord {
		return model.EvidenceRecord{ID: operation, Source: "local", Kind: model.EvidenceRuntime, CollectedAt: now, Attributes: map[string]string{"operation": operation, key: value}}
	}
	refused := record("destroy", "cleanup", "refused")
	killed := record("postgres-stop", "postgres_shutdown", "killed")
	killed.Attributes["exit_error"] = "signal: killed"
	timedOut := record("postgres-stop", "postgres_shutdown", "killed")
	timedOut.Attributes["error"] = "still running"
	observed := func(key string, when time.Time) model.EvidenceRecord {
		e := record("operation-reconcile", "disposition", string(model.ReconciliationCompleted))
		e.Attributes["operation_key"] = key
		e.CollectedAt = when
		return e
	}
	completed := observed(cp.Operation.Key, now)
	later := refused
	later.CollectedAt = now.Add(time.Minute)
	for _, tc := range []struct {
		name       string
		evidence   []model.EvidenceRecord
		reconciled bool
		wantErr    bool
	}{
		{"no diagnostics", nil, false, false},
		{"retained", []model.EvidenceRecord{record("destroy", "cleanup", "skipped")}, false, false},
		{"removed", []model.EvidenceRecord{killed, record("destroy", "cleanup", "removed")}, false, false},
		{"refused", []model.EvidenceRecord{refused}, false, true},
		{"shutdown signal failed", []model.EvidenceRecord{record("postgres-stop", "postgres_shutdown", "signal_failed")}, false, true},
		{"kill timeout", []model.EvidenceRecord{timedOut}, false, true},
		{"unconfirmed", []model.EvidenceRecord{refused, completed}, false, true},
		{"missing observation", []model.EvidenceRecord{refused}, true, true},
		{"other operation", []model.EvidenceRecord{refused, observed("other", now)}, true, true},
		{"stale observation", []model.EvidenceRecord{refused, observed(cp.Operation.Key, now.Add(-time.Millisecond))}, true, true},
		{"refused after observation", []model.EvidenceRecord{completed, refused}, true, true},
		{"out of order conflicts", []model.EvidenceRecord{later, timedOut, completed}, true, true},
		{"reconciled", []model.EvidenceRecord{refused, completed}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cp.Reconciled = tc.reconciled
			r := model.DrillResult{Target: local, Operations: []model.OperationCheckpoint{cp}, Evidence: tc.evidence}
			for _, status := range []model.DrillStatus{model.DrillStatusPassed, model.DrillStatusFailed, model.DrillStatusAborted} {
				r.Status = status
				if err := Validate(r); (err != nil) != tc.wantErr {
					t.Fatalf("%s: %v", status, err)
				}
			}
			for _, state := range []model.OperationState{model.OperationStateFailed, model.OperationStateUnknown} {
				r.Operations[0].State = state
				if err := Validate(r); err != nil {
					t.Fatalf("%s: %v", state, err)
				}
			}
		})
	}
}
