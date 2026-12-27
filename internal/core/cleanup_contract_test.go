package core

import (
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/checkpoint"
	"github.com/r314tive/pgdrill/internal/evidence/cleanupproof"
	"github.com/r314tive/pgdrill/internal/model"
)

func TestCleanupRefusalRequiresIndependentCompletion(t *testing.T) {
	for _, tc := range []struct {
		name        string
		disposition model.ReconciliationDisposition
		observed    bool
		want        model.OperationState
	}{
		{"not applied", model.ReconciliationNotApplied, false, model.OperationStateFailed},
		{"bare completion", model.ReconciliationCompleted, false, model.OperationStateUnknown},
		{"confirmed completion", model.ReconciliationCompleted, true, model.OperationStateSucceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC)
			r := operationResult(t)
			store := checkpoint.NewMemoryStore()
			executor, err := newOperationExecutor(store, &r, advancingClock(now), 0)
			if err != nil {
				t.Fatal(err)
			}
			op := recoveryOperation(t, operationForResult(t, r).Identity, model.DrillStageTargetCleanup, model.OperationTargetCleanup, "cleanup-target", 2)
			target := &operationTargetStub{reconciliation: model.OperationReconciliation{Disposition: tc.disposition}}
			if tc.observed {
				target.reconciliation.Evidence = []model.EvidenceRecord{{ID: "observation", Kind: model.EvidenceRuntime, Source: "local", CollectedAt: now, Attributes: map[string]string{"operation": "operation-reconcile", "operation_key": op.Key, "disposition": string(tc.disposition)}}}
			}
			output, err := executor.Execute(t.Context(), target, op, true, func() (operationOutput, error) {
				return operationOutput{evidence: []model.EvidenceRecord{{ID: "refusal", Kind: model.EvidenceRuntime, Source: "local", CollectedAt: now, Attributes: map[string]string{"operation": "destroy", "cleanup": "refused"}}}}, nil
			})
			if (err == nil) != (tc.want == model.OperationStateSucceeded) {
				t.Fatalf("Execute: %v", err)
			}
			cp, found, err := store.Load(t.Context(), op)
			if err != nil || !found || cp.State != tc.want {
				t.Fatalf("checkpoint %v, %v, %v", cp, found, err)
			}
			r.Evidence = output.evidence
			if len(r.Evidence) == 0 || r.Evidence[0].ID != "refusal" {
				t.Fatal("lost refusal evidence")
			}
			if err := cleanupproof.Validate(r); err != nil {
				t.Fatalf("live and retained evidence disagree: %v", err)
			}
		})
	}
}

func TestRecoveryCleanupRefusalAfterCompletion(t *testing.T) {
	ctx := t.Context()
	attempt := recoveryAttempt(t.TempDir())
	store := checkpoint.NewMemoryStore()
	prepare := recoveryOperation(t, attempt.Identity, model.DrillStageTargetPreparation, model.OperationTargetPrepare, "prepare-target", 0)
	saveRecoveryCheckpoint(t, store, prepare, model.OperationStateSucceeded)
	req := recoveryRequest(attempt)
	plan, err := PlanAttemptRecovery(ctx, store, req)
	if err != nil {
		t.Fatal(err)
	}
	r, err := RecoverAttempt(ctx, store, recoveryTargetStub{}, req, recoveryConfirmation(plan.Digest), nil)
	if err != nil || !r.AlreadyClean {
		t.Fatalf("expected clean target: %v", err)
	}
	r.Evidence = append(r.Evidence, model.EvidenceRecord{ID: "refused", Kind: model.EvidenceRuntime, Source: "local", CollectedAt: time.Now().UTC(), Attributes: map[string]string{"operation": "destroy", "cleanup": "refused"}})
	if err := r.Validate(); err == nil {
		t.Fatal("contradictory recovery cleanup was accepted")
	}
}
