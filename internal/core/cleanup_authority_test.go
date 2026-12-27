package core

import (
	"context"
	"errors"

	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/checkpoint"
	"github.com/r314tive/pgdrill/internal/model"
)

type cleanupFaultJournal struct {
	Journal
	fault        string
	cancel       context.CancelFunc
	cleanupTries int
}

func (s *cleanupFaultJournal) TryBegin(ctx context.Context, cp model.OperationCheckpoint) (model.OperationState, error) {
	if cp.Operation.Kind == model.OperationTargetCleanup {
		s.cleanupTries++
		switch s.fault {
		case "cleanup-io":
			return "", errors.New("simulated cleanup IO")
		case "duplicate":
			return model.OperationStateIntent, nil
		}
	}
	prior, err := s.Journal.TryBegin(ctx, cp)
	if s.fault == "cancel-admission" && (cp.Operation.Kind == model.OperationManagedStart || cp.Operation.Kind == model.OperationTargetPrepare) {
		s.cancel()
	}
	return prior, err
}

func (s *cleanupFaultJournal) Save(ctx context.Context, cp model.OperationCheckpoint) error {
	if s.fault == "start-save" && cp.Operation.Kind == model.OperationManagedStart && cp.State == model.OperationStateSucceeded {
		return errors.New("simulated Save failure")
	}
	return s.Journal.Save(ctx, cp)
}

type reconciledManagedTarget struct {
	*fakeManagedTarget
	completed bool
}

func (m *reconciledManagedTarget) Reconcile(ctx context.Context, cp model.OperationCheckpoint) (model.OperationReconciliation, error) {
	if !m.completed {
		return m.fakeManagedTarget.Reconcile(ctx, cp)
	}
	m.calls = append(m.calls, "reconciled-ready")
	return model.OperationReconciliation{
		Disposition:     model.ReconciliationCompleted,
		CleanupStartKey: cp.Operation.Key,
		Postgres:        &model.RunningPostgres{ConnString: "host=/controller/run"},
		Report:          model.CheckReport{Checks: []model.Check{{Name: "managed-ready", Status: model.CheckStatusPassed}}},
	}, nil
}

func TestCleanupAuthority(t *testing.T) {
	for _, mode := range []string{"direct", "reconciled", "unresolved", "native"} {
		for _, fault := range []string{"none", "cancel-admission", "cleanup-io", "duplicate", "start-save"} {
			if mode == "native" && fault == "start-save" || mode == "unresolved" && fault != "none" {
				continue
			}
			t.Run(mode+"/"+fault, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				j := &cleanupFaultJournal{Journal: checkpoint.NewMemoryStore(), fault: fault, cancel: cancel}
				var r model.DrillResult
				var err error
				var calls []string
				if mode == "native" {
					target := &fakeTarget{prepareErr: errors.New("partial Prepare")}
					e, req, _ := nativeAssuranceFixture(target)
					e.Checkpoints = j
					r, err = e.Run(ctx, req)
					calls = target.calls
				} else {
					target := &reconciledManagedTarget{fakeManagedTarget: &fakeManagedTarget{}, completed: mode == "reconciled"}
					if mode != "direct" {
						target.startErr = errors.New("ambiguous Start")
					}
					resolver := &fakeManagedResolver{resolution: managedResolution(target, &fakePostRestoreChecker{})}
					e := managedEngineForTest(ManagedEngine{Checkpoints: j, Resolver: resolver})
					r, err = e.Run(ctx, managedRequest("authority"))
					calls = target.calls
				}
				t.Logf("calls=%v attempts=%d status=%s error=%v", calls, j.cleanupTries, r.Status, err)
				want := fault != "cancel-admission" && fault != "duplicate" && mode != "unresolved"
				count := 0
				for _, call := range calls {
					if call == "destroy" {
						count++
					}
				}
				if count > 1 || (count == 1) != want {
					t.Errorf("expected destroy=%v", want)
				}
				if fault == "cancel-admission" && len(calls) != 0 {
					t.Error("mutation after cancellation")
				}
				if (r.Status == model.DrillStatusPassed) != (mode == "direct" && fault == "none") {
					t.Error("unexpected status")
				}
			})
		}
	}
}

func TestReconciliationManifestReferences(t *testing.T) {
	ref := managedArtifactRef(t)
	observation := func(id string) operationOutput {
		return operationOutput{report: model.CheckReport{
			Evidence:  []model.EvidenceRecord{{ID: id, Kind: model.EvidenceRuntime, Source: "target", CollectedAt: time.Now().UTC(), ArtifactIDs: []string{ref.ID}}},
			Artifacts: []model.ArtifactRef{ref},
		}}
	}
	for _, mode := range []string{"same", "conflict", "duplicate-start", "duplicate-reconcile"} {
		t.Run(mode, func(t *testing.T) {
			a, b := observation("start"), observation("reconcile")
			switch mode {
			case "conflict":
				b.report.Artifacts[0].SizeBytes++
			case "duplicate-start":
				a.report.Artifacts = append(a.report.Artifacts, ref)
			case "duplicate-reconcile":
				b.report.Artifacts = append(b.report.Artifacts, ref)
			}
			report := a.merge(b).report
			if err := validateCheckReport(report, false); (err == nil) != (mode == "same") {
				t.Fatalf("validation error = %v", err)
			}
			if mode == "same" && (len(report.Artifacts) != 1 || len(report.Evidence) != 2) {
				t.Fatal("lost manifest observations")
			}
		})
	}
}

func TestManagedCleanupRequiresLiveHandoff(t *testing.T) {
	for _, mode := range []string{"wrong-key", "no-endpoint", "unknown", "conflict", "reconcile-error", "invalid-report"} {
		t.Run(mode, func(t *testing.T) {
			result := operationResult(t)
			id := operationForResult(t, result).Identity
			start, err := model.NewOperation(id, model.DrillStageTargetStart, model.OperationManagedStart, "start-managed-target", 0)
			if err != nil {
				t.Fatal(err)
			}
			executor, err := newOperationExecutor(checkpoint.NewMemoryStore(), &result, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			target := &operationTargetStub{reconciliation: model.OperationReconciliation{
				Disposition: model.ReconciliationCompleted, CleanupStartKey: start.Key,
				Postgres: &model.RunningPostgres{ConnString: "host=/controller/run"},
			}}
			switch mode {
			case "wrong-key":
				target.reconciliation.CleanupStartKey = operationForResult(t, result).Key
			case "no-endpoint":
				target.reconciliation.Postgres.ConnString = ""
			case "unknown":
				target.reconciliation.Disposition = model.ReconciliationUnknown
			case "conflict":
				target.reconciliation.Disposition = model.ReconciliationConflict
			case "reconcile-error":
				target.reconcileErr = errors.New("lost observation")
			case "invalid-report":
				target.reconciliation.Report.Checks = []model.Check{{}}
			}
			_, err = executor.Execute(t.Context(), target, start, false, func() (operationOutput, error) { return operationOutput{}, errors.New("start interrupted") })
			if err == nil {
				t.Fatal("unexpected success")
			}
			if (executor.cleanupOwner == id) != (mode == "invalid-report") {
				t.Fatalf("unexpected cleanup owner %+v", executor.cleanupOwner)
			}
		})
	}
}
