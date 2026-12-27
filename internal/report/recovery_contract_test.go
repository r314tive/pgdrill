package report

import (
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/policy"
)

func TestCompletedRTOCannotFallBackToCalendarTime(t *testing.T) {
	r := testResultWithPolicy(t, model.RecoveryPolicy{MaximumRTO: "1m"}, validTestResult().StartedAt.Add(30*time.Second))
	facts := policy.Facts{StartedAt: r.StartedAt, EvaluatedAt: r.FinishedAt, RecoveryProvenAt: *r.PolicyEvaluation.RecoveryProvenAt, Backup: r.Backup, Operations: r.Operations}
	if _, err := policy.Evaluate(r.Spec.Policy, r.RecoveryTarget, facts); err == nil || !strings.Contains(err.Error(), "recovery_elapsed_nanos") {
		t.Fatalf("current evaluator accepted missing timer: %v", err)
	}
	elapsed := int64(61 * time.Second)
	facts.RecoveryElapsedNanos = &elapsed
	current, err := policy.Evaluate(r.Spec.Policy, r.RecoveryTarget, facts)
	if err != nil || current.Verdicts[0].Status != model.PolicyVerdictFailed {
		t.Fatalf("overrun: %v %v", current, err)
	}
	facts.RecoveryElapsedNanos = nil
	historical, err := policy.EvaluateHistorical(r.Spec.Policy, r.RecoveryTarget, facts)
	if err != nil || historical.Verdicts[0].Status != model.PolicyVerdictPassed {
		t.Fatalf("historical: %v %v", historical, err)
	}
	r.PolicyEvaluation = &historical
	rejectWALGReport(t, r, "recovery_elapsed_nanos")
	r.SchemaVersion = model.ReportSchemaV5
	if _, err := IdentifyDecided(r); err == nil || !strings.Contains(err.Error(), "recovery_elapsed_nanos") {
		t.Fatalf("v5 accepted missing timer: %v", err)
	}
	for _, schema := range []string{model.ReportSchemaV3, model.ReportSchemaV4} {
		r.SchemaVersion = schema
		if _, err := IdentifyDecided(r); err != nil {
			t.Fatalf("cannot deliver historical %s: %v", schema, err)
		}
	}
}

func TestRecoveryClaimSurvivesOnlyWithEvidence(t *testing.T) {
	for _, status := range []model.DrillStatus{model.DrillStatusFailed, model.DrillStatusAborted} {
		t.Run(string(status), func(t *testing.T) {
			r := testResultWithPolicy(t, model.RecoveryPolicy{MaximumRTO: "1m", RequireRecoveryTarget: true}, validTestResult().StartedAt.Add(30*time.Second))
			r.Status = status
			r.Failure = &model.DrillFailure{Stage: model.DrillStageTargetCleanup, Message: "cleanup did not complete"}
			cleanup := &r.Operations[len(r.Operations)-1]
			cleanup.State = model.OperationStateFailed
			cleanup.Reconciled = true
			if err := ValidateProduced(r); err != nil {
				t.Fatalf("valid recovery followed by cleanup error: %v", err)
			}
			r.Operations = r.Operations[:len(r.Operations)-1]
			if err := ValidateProduced(r); err != nil {
				t.Fatalf("no cleanup checkpoint: %v", err)
			}
			broken := r
			broken.Checks = nil
			broken.Evidence = nil
			rejectWALGReport(t, broken, "required probe")
			broken = r
			broken.Operations = r.Operations[:len(r.Operations)-1]
			rejectWALGReport(t, broken, "native report")
			for i, c := range r.Checks {
				if c.Probe == model.ProbeSQL {
					r.Checks[i].Status = model.CheckStatusFailed
					rejectWALGReport(t, r, "failed probe")
					return
				}
			}
			t.Fatal("missing SQL probe fixture")
		})
	}
}
