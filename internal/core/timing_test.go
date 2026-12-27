package core

import (
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

func TestRTOUsesElapsedTimeWhenWallClockRegresses(t *testing.T) {
	target := &fakeTarget{}
	engine, req, _ := nativeAssuranceFixture(target)
	req = nativeRequestWithPolicy(t, req, model.RecoveryPolicy{MaximumRTO: "1ms"})
	base := mustTime(t, "2025-01-04T00:00:00Z")
	wall := base
	target.executeHook = func() error {
		time.Sleep(5 * time.Millisecond)
		wall = base.Add(-time.Hour)
		return nil
	}
	engine.Clock = func() time.Time { current := wall; wall = base; return current }
	engine = nativeEngineForTest(engine)
	r, err := engine.Run(t.Context(), req)
	if err == nil || r.Status != model.DrillStatusFailed || r.PolicyEvaluation == nil {
		t.Fatalf("status=%s err=%v", r.Status, err)
	}
	e := r.PolicyEvaluation
	if e.SchemaVersion != model.ElapsedPolicyEvaluationSchemaVersion || e.RecoveryProvenAt == nil || len(e.Verdicts) == 0 {
		t.Fatalf("incomplete elapsed evaluation: %+v", e)
	}
	v := e.Verdicts[0]
	if v.Assertion != model.PolicyAssertionRTO || v.Basis != model.PolicyBasisMonotonicRTO || v.Status != model.PolicyVerdictFailed || e.RecoveryElapsedNanos == nil || *e.RecoveryElapsedNanos < int64(5*time.Millisecond) || !e.RecoveryProvenAt.Equal(r.StartedAt) {
		t.Fatalf("RTO=%+v evaluation=%+v err=%v", v, e, err)
	}
	if err := report.ValidateProduced(r); err != nil {
		t.Fatal(err)
	}
	*e.RecoveryElapsedNanos = 0
	if err := report.ValidateProduced(r); err == nil {
		t.Fatal("accepted inconsistent elapsed duration")
	}
	e.RecoveryElapsedNanos = nil
	if err := report.ValidateProduced(r); err == nil {
		t.Fatal("accepted missing monotonic reading")
	}
}
