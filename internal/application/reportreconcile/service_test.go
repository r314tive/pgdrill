package reportreconcile

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/inventory"
	"github.com/r314tive/pgdrill/internal/application/runadmission"
	"github.com/r314tive/pgdrill/internal/application/terminalintake"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/history"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/planner"
	"github.com/r314tive/pgdrill/internal/policy"
	"github.com/r314tive/pgdrill/internal/report"
	"github.com/r314tive/pgdrill/internal/runspec"
)

const (
	reconcileAttemptID = "attempt-cccccccccccccccccccccccc"
	reconcileClaimID   = "claim-cccccccccccccccccccccccc"
)

func TestReconcileVerifiesRealHistoryAndCompletesOnlyReportRequirement(t *testing.T) {
	root, store, run, proof := runningController(t)
	historyStore := history.DirectoryStore{Path: filepath.Join(t.TempDir(), "history")}
	result := reconciliationReport(t, run)
	intake, err := terminalintake.New(store, historyStore)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := intake.Complete(
		context.Background(), proof.HolderID,
		terminalintake.CompleteRequest{Proof: proof, Report: result},
	)
	if err != nil || !accepted.Created {
		t.Fatalf("terminal intake = %+v, err=%v", accepted, err)
	}
	restored := backupAndRestoreController(t, root, store)
	service, err := New(restored, historyStore)
	if err != nil {
		t.Fatal(err)
	}

	early, err := service.Reconcile(context.Background(), "operator-1", "terminal reports verified")
	if !errors.Is(err, controllerstore.ErrReconciliationPrerequisite) || early.Completed || early.Scanned != 0 {
		t.Fatalf("early Reconcile() = %+v, err=%v", early, err)
	}
	restoredEpoch, err := restored.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restored.ClaimNextAttempt(context.Background(), controllerstore.ClaimRequest{
		ClaimID:  "claim-dddddddddddddddddddddddd",
		StreamID: "dddddddddddddddddddddddddddddddd", Sequence: 1, HolderID: "executor-2",
		AssignmentEpoch: restoredEpoch.EpochID, LeaseDuration: time.Minute,
	}); !errors.Is(err, controllerstore.ErrAssignmentBlocked) {
		t.Fatalf("ClaimNextAttempt() error = %v, want remaining reconciliation gate", err)
	}
	completeExternalReconciliation(t, restored)

	first, err := service.Reconcile(context.Background(), "operator-1", "terminal reports verified")
	if err != nil {
		t.Fatal(err)
	}
	if !first.Completed || !first.Created || first.Scanned != 1 || first.Verified != 1 ||
		len(first.Findings) != 0 || first.SubjectDigest == "" || first.EvidenceDigest == "" {
		t.Fatalf("Reconcile() = %+v", first)
	}
	if first.Gate.CompletedAt == nil || pendingGateRequirementCount(first.Gate) != 0 {
		t.Fatalf("gate after report reconciliation = %+v", first.Gate)
	}
	const postRestoreStreamID = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	if _, err := restored.EnrollClaimStream(
		context.Background(), "operator-1", "post-restore executor enrollment",
		controllerstore.ClaimStreamIdentity{
			StreamID: postRestoreStreamID, ExecutorID: "executor-2", AssignmentEpoch: restoredEpoch.EpochID,
		},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := restored.ClaimNextAttempt(context.Background(), controllerstore.ClaimRequest{
		ClaimID:  "claim-eeeeeeeeeeeeeeeeeeeeeeee",
		StreamID: postRestoreStreamID, Sequence: 1, HolderID: "executor-2",
		AssignmentEpoch: restoredEpoch.EpochID, LeaseDuration: time.Minute,
	}); errors.Is(err, controllerstore.ErrAssignmentBlocked) {
		t.Fatalf("ClaimNextAttempt() remained blocked after complete gate: %v", err)
	}

	retry, err := service.Reconcile(context.Background(), "operator-1", "terminal reports verified")
	if err != nil || !retry.Completed || retry.Created || retry.EvidenceDigest != first.EvidenceDigest {
		t.Fatalf("Reconcile() retry = %+v, err=%v", retry, err)
	}
	verified, err := historyStore.Verify(context.Background())
	if err != nil || verified.TerminalReports != 1 {
		t.Fatalf("history verification = %+v, err=%v", verified, err)
	}
}

func TestReconcileVerifiesExistingV3DecisionWithoutAdmittingNewV3(t *testing.T) {
	ctx := t.Context()
	root, store, run, proof := runningController(t)
	h := history.DirectoryStore{Path: filepath.Join(t.TempDir(), "history")}
	r := reconciliationReport(t, run)
	r.SchemaVersion = model.ReportSchemaV3
	intake, err := terminalintake.New(store, h)
	if err != nil {
		t.Fatal(err)
	}
	_, err = intake.Complete(ctx, proof.HolderID, terminalintake.CompleteRequest{Proof: proof, Report: r})
	if err == nil || !strings.Contains(err.Error(), model.CurrentReportSchemaVersion) {
		t.Fatalf("new terminal intake accepted v3 or failed for another reason: %v", err)
	}

	// Recreate the immutable references left behind by a v3 writer.
	identity, err := report.IdentifyDecided(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.SaveReport(ctx, r); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteAttempt(ctx, proof, string(r.Status), identity.Digest); err != nil {
		t.Fatal(err)
	}
	restored := backupAndRestoreController(t, root, store)
	completeExternalReconciliation(t, restored)
	service, err := New(restored, h)
	if err != nil {
		t.Fatal(err)
	}
	audit, err := service.Reconcile(ctx, "operator-1", "verify previous terminal report")
	if err != nil || !audit.Completed || audit.Verified != 1 || len(audit.Findings) != 0 {
		t.Fatalf("reconcile v3 = %+v, err=%v", audit, err)
	}
}

func TestReconcileLeavesGatePendingWhenReportIsMissing(t *testing.T) {
	root, store, run, proof := runningController(t)
	result := reconciliationReport(t, run)
	identity, err := report.IdentifyProduced(result)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteAttempt(
		context.Background(), proof, string(result.Status), identity.Digest,
	); err != nil {
		t.Fatal(err)
	}
	restored := backupAndRestoreController(t, root, store)
	completeExternalReconciliation(t, restored)
	service, err := New(restored, history.DirectoryStore{Path: filepath.Join(t.TempDir(), "missing-history")})
	if err != nil {
		t.Fatal(err)
	}

	audit, err := service.Reconcile(context.Background(), "operator-1", "terminal reports verified")
	if !errors.Is(err, ErrReportsUnavailable) || audit.Completed || audit.Scanned != 1 ||
		audit.Verified != 0 || len(audit.Findings) != 1 || audit.Findings[0].Code != FindingMissing {
		t.Fatalf("Reconcile() = %+v, err=%v", audit, err)
	}
	gate, found, err := restored.CurrentReconciliationGate(context.Background())
	if err != nil || !found || reconciliationCompleted(gate, controllerstore.ReconciliationTerminalReports) {
		t.Fatalf("gate after missing report = %+v, found=%v, err=%v", gate, found, err)
	}
}

func TestReconcileClassifiesUnreadableAndDivergentReports(t *testing.T) {
	for _, test := range []struct {
		name             string
		controllerStatus string
		reader           func(model.DrillResult) ReportReader
		want             FindingCode
	}{
		{
			name: "unreadable",
			reader: func(model.DrillResult) ReportReader {
				return &fakeReportReader{err: errors.New("report store read failed")}
			},
			want: FindingUnreadable,
		},
		{
			name: "invalid report",
			reader: func(value model.DrillResult) ReportReader {
				value.SchemaVersion = "unknown"
				return &fakeReportReader{report: value, found: true}
			},
			want: FindingUnreadable,
		},
		{
			name: "identity",
			reader: func(value model.DrillResult) ReportReader {
				value.AttemptID = "attempt-dddddddddddddddddddddddd"
				return &fakeReportReader{report: value, found: true}
			},
			want: FindingIdentityMismatch,
		},
		{
			name:             "status",
			controllerStatus: "aborted",
			reader: func(value model.DrillResult) ReportReader {
				return &fakeReportReader{report: value, found: true}
			},
			want: FindingStatusMismatch,
		},
		{
			name: "digest",
			reader: func(value model.DrillResult) ReportReader {
				value.PGDrillVersion = "v0.3.0-different"
				return &fakeReportReader{report: value, found: true}
			},
			want: FindingDigestMismatch,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, store, run, proof := runningController(t)
			value := reconciliationReport(t, run)
			identity, err := report.IdentifyProduced(value)
			if err != nil {
				t.Fatal(err)
			}
			controllerStatus := test.controllerStatus
			if controllerStatus == "" {
				controllerStatus = string(value.Status)
			}
			if _, err := store.CompleteAttempt(
				context.Background(), proof, controllerStatus, identity.Digest,
			); err != nil {
				t.Fatal(err)
			}
			restored := backupAndRestoreController(t, root, store)
			completeExternalReconciliation(t, restored)
			service, err := New(restored, test.reader(value))
			if err != nil {
				t.Fatal(err)
			}
			audit, err := service.Reconcile(context.Background(), "operator-1", "terminal reports verified")
			if !errors.Is(err, ErrReportsUnavailable) || len(audit.Findings) != 1 ||
				audit.Findings[0].Code != test.want {
				t.Fatalf("Reconcile() = %+v, err=%v, want %q", audit, err, test.want)
			}
		})
	}
}

func TestServiceValidation(t *testing.T) {
	if _, err := New(nil, &fakeReportReader{}); err == nil {
		t.Fatal("New(nil controller) succeeded")
	}
	root, store, _, _ := runningController(t)
	if _, err := New(store, nil); !errors.Is(err, ErrReportReaderRequired) {
		t.Fatalf("New(nil reader) error = %v", err)
	}
	service, err := New(store, &fakeReportReader{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Reconcile(context.Background(), "operator-1", "audit"); !errors.Is(err, controllerstore.ErrReconciliationNotFound) {
		t.Fatalf("Reconcile() without gate error = %v", err)
	}
	var nilService *Service
	if _, err := nilService.Reconcile(context.Background(), "operator-1", "audit"); err == nil {
		t.Fatal("nil Service.Reconcile() succeeded")
	}
	var nilContext context.Context
	if _, err := service.Reconcile(nilContext, "operator-1", "audit"); err == nil {
		t.Fatal("Reconcile(nil context) succeeded")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.Reconcile(canceled, "operator-1", "audit"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Reconcile(canceled) error = %v", err)
	}
	_ = root
}

func TestFindingDetailIsBoundedAndValid(t *testing.T) {
	value := strings.Repeat("x", maxFindingDetailBytes) + "\n\xe2\x82"
	detail := boundedFindingDetail(value)
	if len(detail) > maxFindingDetailBytes || !utf8.ValidString(detail) ||
		!strings.HasSuffix(detail, "...[truncated]") || strings.Contains(detail, "\n") {
		t.Fatalf("bounded detail length = %d, value = %q", len(detail), detail)
	}
}

type fakeReportReader struct {
	report model.DrillResult
	found  bool
	err    error
}

func (r *fakeReportReader) LoadReport(
	context.Context,
	string,
	string,
) (model.DrillResult, bool, error) {
	return r.report, r.found, r.err
}

func runningController(
	t *testing.T,
) (string, *controllerstore.Store, planner.PlannedRun, controllerstore.LeaseProof) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	store, err := controllerstore.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	inventoryService, err := inventory.New(store)
	if err != nil {
		t.Fatal(err)
	}
	fleet, err := planner.LoadFile(filepath.Join("..", "..", "planner", "testdata", "fleet.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	clearReconcileFleetRevisions(&fleet)
	snapshot, err := inventoryService.Replace(context.Background(), inventory.ReplaceRequest{
		ExpectedGeneration: 0, ActorID: "operator-1", Reason: "initial fleet", Fleet: fleet,
	})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planner.Build(snapshot.Fleet)
	if err != nil {
		t.Fatal(err)
	}
	admissions, err := runadmission.New(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admissions.Admit(context.Background(), runadmission.AdmitRequest{
		ExpectedInventoryGeneration: snapshot.Generation,
		ExpectedPlanDigest:          plan.Digest,
		RunID:                       plan.Runs[0].RunID,
		ActorID:                     "operator-1",
		Reason:                      "manual evaluation",
	}); err != nil {
		t.Fatal(err)
	}
	dispatch, err := attemptdispatch.New(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dispatch.Create(context.Background(), attemptdispatch.CreateRequest{
		RunID: plan.Runs[0].RunID, AttemptID: reconcileAttemptID,
		ActorID: "operator-1", Reason: "manual evaluation",
	}); err != nil {
		t.Fatal(err)
	}
	epoch, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	const streamID = "cccccccccccccccccccccccccccccccc"
	if _, err := store.EnrollClaimStream(
		context.Background(), "test-operator", "test executor enrollment",
		controllerstore.ClaimStreamIdentity{
			StreamID: streamID, ExecutorID: "executor-1", AssignmentEpoch: epoch.EpochID,
		},
	); err != nil {
		t.Fatal(err)
	}
	claimed, err := dispatch.ClaimNext(context.Background(), attemptdispatch.ClaimRequest{
		ClaimID: reconcileClaimID, StreamID: streamID, Sequence: 1, ExecutorID: "executor-1",
		AssignmentEpoch: epoch.EpochID, LeaseDuration: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dispatch.Start(
		context.Background(), claimed.Assignment.Proof.HolderID, claimed.Assignment.Proof,
	); err != nil {
		t.Fatal(err)
	}
	return root, store, plan.Runs[0], claimed.Assignment.Proof
}

func backupAndRestoreController(
	t *testing.T,
	root string,
	store *controllerstore.Store,
) *controllerstore.Store {
	t.Helper()
	parent := filepath.Dir(root)
	backup, err := store.Backup(context.Background(), filepath.Join(parent, "backup"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := controllerstore.Restore(
		context.Background(), root, backup.ManifestPath, filepath.Join(parent, "rollback"),
	); err != nil {
		t.Fatal(err)
	}
	restored, err := controllerstore.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restored.Close() })
	return restored
}

func completeExternalReconciliation(t *testing.T, store *controllerstore.Store) {
	t.Helper()
	gate, found, err := store.CurrentReconciliationGate(context.Background())
	if err != nil || !found {
		t.Fatalf("CurrentReconciliationGate() = %+v, found=%v, err=%v", gate, found, err)
	}
	for _, requirement := range []controllerstore.ReconciliationRequirement{
		controllerstore.ReconciliationExecutionState,
		controllerstore.ReconciliationOwnedResources,
	} {
		subjectDigest := gate.SourceSHA256
		if requirement == controllerstore.ReconciliationExecutionState {
			snapshot, err := store.ExecutionStateSnapshot(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			subjectDigest = snapshot.Digest
		}
		if requirement == controllerstore.ReconciliationOwnedResources {
			snapshot, err := store.OwnedResourceSnapshot(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			subjectDigest = snapshot.Digest
		}
		completed, err := store.CompleteReconciliationRequirement(
			context.Background(), gate.Identity(), requirement,
			subjectDigest, gate.SourceSHA256, "operator-1", "external state verified",
		)
		if err != nil {
			t.Fatal(err)
		}
		gate = completed.Gate
	}
}

func reconciliationReport(t *testing.T, run planner.PlannedRun) model.DrillResult {
	t.Helper()
	spec, err := runspec.New(run.Spec)
	if err != nil {
		t.Fatal(err)
	}
	canonical := spec.Document()
	startedAt := time.Date(2026, 8, 27, 9, 0, 0, 0, time.UTC)
	finishedAt := startedAt.Add(time.Minute)
	evaluation, err := policy.Evaluate(canonical.Policy, canonical.RecoveryTarget, policy.Facts{
		StartedAt: startedAt, EvaluatedAt: finishedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	result := model.DrillResult{
		SchemaVersion:  model.CurrentReportSchemaVersion,
		PGDrillVersion: "v0.3.0-test",
		ID:             run.RunID, AttemptID: reconcileAttemptID, SpecDigest: run.SpecDigest,
		Spec: &canonical, Cluster: canonical.Cluster, Provider: canonical.Source.Provider,
		Target: canonical.Target.Spec, RecoveryTarget: canonical.RecoveryTarget,
		StartedAt: startedAt, FinishedAt: finishedAt, Status: model.DrillStatusFailed,
		Failure:  model.NewDrillFailure(model.DrillStagePreflight, errors.New("preflight failed"), nil),
		Evidence: []model.EvidenceRecord{}, Artifacts: []model.ArtifactRef{},
		PolicyEvaluation: &evaluation,
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("reconciliationReport() error = %v", err)
	}
	return result
}

func clearReconcileFleetRevisions(fleet *planner.Fleet) {
	for index := range fleet.Sources {
		fleet.Sources[index].Revision = ""
	}
	for poolIndex := range fleet.TargetPools {
		fleet.TargetPools[poolIndex].Revision = ""
		for targetIndex := range fleet.TargetPools[poolIndex].Targets {
			fleet.TargetPools[poolIndex].Targets[targetIndex].Revision = ""
		}
	}
	for index := range fleet.ProbeProfiles {
		fleet.ProbeProfiles[index].Revision = ""
	}
	for index := range fleet.RecoveryPolicies {
		fleet.RecoveryPolicies[index].Revision = ""
	}
	for index := range fleet.DrillSets {
		fleet.DrillSets[index].Revision = ""
	}
}

func pendingGateRequirementCount(gate controllerstore.ReconciliationGate) int {
	count := 0
	for _, requirement := range gate.Requirements {
		if requirement.CompletedAt == nil {
			count++
		}
	}
	return count
}

func reconciliationCompleted(
	gate controllerstore.ReconciliationGate,
	requirement controllerstore.ReconciliationRequirement,
) bool {
	for _, state := range gate.Requirements {
		if state.Requirement == requirement {
			return state.CompletedAt != nil
		}
	}
	return false
}
