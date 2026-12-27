package terminalintake

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/application/inventory"
	"github.com/r314tive/pgdrill/internal/application/runadmission"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/history"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/planner"
	"github.com/r314tive/pgdrill/internal/policy"
	"github.com/r314tive/pgdrill/internal/report"
	"github.com/r314tive/pgdrill/internal/runspec"
)

const (
	testAttemptID = "attempt-aaaaaaaaaaaaaaaaaaaaaaaa"
	testClaimID   = "claim-aaaaaaaaaaaaaaaaaaaaaaaa"
)

func TestCompletePersistsReportBeforePublishingTerminalState(t *testing.T) {
	store, run, proof := runningAttempt(t)
	result := terminalResult(t, run, testAttemptID)
	reports := &fakeReportStore{}
	reports.beforeSave = func() {
		attempt, found, err := store.Attempt(context.Background(), testAttemptID)
		if err != nil || !found || attempt.State != controllerstore.AttemptStateRunning {
			t.Fatalf("attempt during report save = %+v, found=%v, err=%v", attempt, found, err)
		}
	}
	service, err := New(store, reports)
	if err != nil {
		t.Fatal(err)
	}

	completed, err := service.Complete(
		context.Background(), proof.HolderID, CompleteRequest{Proof: proof, Report: result},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !completed.Created || completed.Attempt.State != controllerstore.AttemptStateTerminal ||
		completed.Attempt.Terminal == nil ||
		completed.Attempt.Terminal.ReportDigest != completed.ReportIdentity.Digest {
		t.Fatalf("Complete() = %+v", completed)
	}
	if reports.calls != 1 || reports.saved == nil {
		t.Fatalf("report store calls=%d saved=%v", reports.calls, reports.saved != nil)
	}
	reports.beforeSave = nil

	retry, err := service.Complete(
		context.Background(), proof.HolderID, CompleteRequest{Proof: proof, Report: result},
	)
	if err != nil || retry.Created || retry.Attempt.LastEventSequence != completed.Attempt.LastEventSequence {
		t.Fatalf("Complete() retry = %+v, err=%v", retry, err)
	}
	if reports.calls != 2 {
		t.Fatalf("report store calls after retry = %d, want 2", reports.calls)
	}

	conflict := result
	conflict.PGDrillVersion = "v0.3.0-conflict"
	if _, err := service.Complete(
		context.Background(), proof.HolderID, CompleteRequest{Proof: proof, Report: conflict},
	); !errors.Is(err, controllerstore.ErrAttemptConflict) {
		t.Fatalf("Complete() conflicting report error = %v", err)
	}
	if reports.calls != 2 {
		t.Fatalf("conflicting report reached store, calls=%d", reports.calls)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCompleteRejectsIdentityAndStaleLeaseBeforeReportPersistence(t *testing.T) {
	store, run, proof := runningAttempt(t)
	result := terminalResult(t, run, testAttemptID)
	reports := &fakeReportStore{}
	service, err := New(store, reports)
	if err != nil {
		t.Fatal(err)
	}

	wrongRun := result
	wrongRun.ID = "plan-bbbbbbbbbbbbbbbbbbbbbbbb"
	wrongAttempt := result
	wrongAttempt.AttemptID = "attempt-bbbbbbbbbbbbbbbbbbbbbbbb"
	wrongSpec := result
	document := *wrongSpec.Spec
	document.Cluster = "different-cluster"
	spec, err := runspec.New(document)
	if err != nil {
		t.Fatal(err)
	}
	canonical := spec.Document()
	wrongSpec.Spec = &canonical
	wrongSpec.SpecDigest = spec.Digest()
	wrongSpec.Cluster = canonical.Cluster

	for _, test := range []struct {
		name    string
		proof   controllerstore.LeaseProof
		report  model.DrillResult
		wantErr error
	}{
		{name: "run", proof: proof, report: wrongRun, wantErr: ErrReportIdentity},
		{name: "attempt", proof: proof, report: wrongAttempt, wantErr: ErrReportIdentity},
		{name: "spec", proof: proof, report: wrongSpec, wantErr: ErrReportIdentity},
		{name: "stale lease", proof: staleProof(proof), report: result, wantErr: controllerstore.ErrAttemptLeaseLost},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := service.Complete(
				context.Background(), test.proof.HolderID,
				CompleteRequest{Proof: test.proof, Report: test.report},
			); !errors.Is(err, test.wantErr) {
				t.Fatalf("Complete() error = %v, want %v", err, test.wantErr)
			}
		})
	}
	if reports.calls != 0 {
		t.Fatalf("rejected requests reached report store, calls=%d", reports.calls)
	}
}

func TestCompleteRejectsMissingOrDifferentPrincipalBeforeReadsAndWrites(t *testing.T) {
	store, run, proof := runningAttempt(t)
	reports := &fakeReportStore{}
	service, err := New(store, reports)
	if err != nil {
		t.Fatal(err)
	}
	request := CompleteRequest{Proof: proof, Report: terminalResult(t, run, testAttemptID)}

	for _, executorPrincipal := range []string{"", "executor-2"} {
		if _, err := service.Complete(
			context.Background(), executorPrincipal, request,
		); !errors.Is(err, executorprincipal.ErrLeaseHolderMismatch) {
			t.Fatalf("Complete(%q) error = %v", executorPrincipal, err)
		}
	}
	if reports.calls != 0 {
		t.Fatalf("report store calls = %d, want 0", reports.calls)
	}
	attempt, found, err := store.Attempt(context.Background(), proof.AttemptID)
	if err != nil || !found || attempt.State != controllerstore.AttemptStateRunning {
		t.Fatalf("attempt after rejected principal = %+v, found=%v, err=%v", attempt, found, err)
	}
}

func TestCompleteRecoversFromReportStoreFailureWindows(t *testing.T) {
	store, run, proof := runningAttempt(t)
	result := terminalResult(t, run, testAttemptID)
	reports := &fakeReportStore{failBefore: errors.New("report store unavailable")}
	service, err := New(store, reports)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := service.Complete(
		context.Background(), proof.HolderID, CompleteRequest{Proof: proof, Report: result},
	); err == nil || reports.saved != nil {
		t.Fatalf("Complete() pre-commit error = %v, saved=%v", err, reports.saved != nil)
	}
	assertAttemptState(t, store, controllerstore.AttemptStateRunning)

	reports.failBefore = nil
	reports.failAfterCommit = errors.New("report store response lost")
	if _, err := service.Complete(
		context.Background(), proof.HolderID, CompleteRequest{Proof: proof, Report: result},
	); err == nil || reports.saved == nil {
		t.Fatalf("Complete() uncertain commit error = %v, saved=%v", err, reports.saved != nil)
	}
	assertAttemptState(t, store, controllerstore.AttemptStateRunning)

	completed, err := service.Complete(
		context.Background(), proof.HolderID, CompleteRequest{Proof: proof, Report: result},
	)
	if err != nil || !completed.Created || completed.Attempt.State != controllerstore.AttemptStateTerminal {
		t.Fatalf("Complete() recovery = %+v, err=%v", completed, err)
	}
	if reports.calls != 3 {
		t.Fatalf("report store calls = %d, want 3", reports.calls)
	}
}

func TestCompleteRejectsInvalidMissingAndUnavailableAttemptState(t *testing.T) {
	store, run, proof := runningAttempt(t)
	result := terminalResult(t, run, testAttemptID)
	reports := &fakeReportStore{}
	service, err := New(store, reports)
	if err != nil {
		t.Fatal(err)
	}

	invalid := result
	invalid.SchemaVersion = model.LegacyReportSchemaVersion
	if _, err := service.Complete(
		context.Background(), proof.HolderID, CompleteRequest{Proof: proof, Report: invalid},
	); err == nil {
		t.Fatal("Complete() accepted a legacy producer report")
	}

	missing := result
	missing.AttemptID = "attempt-bbbbbbbbbbbbbbbbbbbbbbbb"
	missingProof := proof
	missingProof.AttemptID = missing.AttemptID
	if _, err := service.Complete(
		context.Background(), missingProof.HolderID,
		CompleteRequest{Proof: missingProof, Report: missing},
	); !errors.Is(err, controllerstore.ErrAttemptNotFound) {
		t.Fatalf("Complete() missing attempt error = %v", err)
	}
	if reports.calls != 0 {
		t.Fatalf("rejected requests reached report store, calls=%d", reports.calls)
	}

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Complete(
		context.Background(), proof.HolderID, CompleteRequest{Proof: proof, Report: result},
	); err == nil {
		t.Fatal("Complete() succeeded with closed controller store")
	}
	if reports.calls != 0 {
		t.Fatalf("controller read failure reached report store, calls=%d", reports.calls)
	}
}

func TestCompleteRejectsNonRunningAttemptBeforeReportPersistence(t *testing.T) {
	store, run, proof := attemptFixture(t, false)
	proof.HolderID = "executor-1"
	result := terminalResult(t, run, testAttemptID)
	reports := &fakeReportStore{}
	service, err := New(store, reports)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Complete(
		context.Background(), proof.HolderID, CompleteRequest{Proof: proof, Report: result},
	); !errors.Is(err, controllerstore.ErrAttemptState) {
		t.Fatalf("Complete() queued attempt error = %v", err)
	}
	if reports.calls != 0 {
		t.Fatalf("queued attempt reached report store, calls=%d", reports.calls)
	}
}

func TestCompleteRetainsReportAfterCompetingTerminalTransition(t *testing.T) {
	store, run, proof := runningAttempt(t)
	result := terminalResult(t, run, testAttemptID)
	reports := &fakeReportStore{}
	reports.beforeSave = func() {
		if _, err := store.CompleteAttempt(
			context.Background(),
			proof,
			string(model.DrillStatusFailed),
			"sha256:"+strings.Repeat("f", 64),
		); err != nil {
			t.Fatal(err)
		}
		reports.beforeSave = nil
	}
	service, err := New(store, reports)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := service.Complete(
		context.Background(), proof.HolderID, CompleteRequest{Proof: proof, Report: result},
	); !errors.Is(err, controllerstore.ErrAttemptConflict) {
		t.Fatalf("Complete() competing transition error = %v", err)
	}
	if reports.saved == nil {
		t.Fatal("competing transition did not retain the independently valid report")
	}
	attempt, found, err := store.Attempt(context.Background(), testAttemptID)
	if err != nil || !found || attempt.Terminal == nil ||
		attempt.Terminal.ReportDigest != "sha256:"+strings.Repeat("f", 64) {
		t.Fatalf("competing terminal attempt = %+v, found=%v, err=%v", attempt, found, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCompletePersistsVerifiableHistoryReport(t *testing.T) {
	store, run, proof := runningAttempt(t)
	result := terminalResult(t, run, testAttemptID)
	historyStore := history.DirectoryStore{Path: filepath.Join(t.TempDir(), "history")}
	service, err := New(store, historyStore)
	if err != nil {
		t.Fatal(err)
	}

	first, err := service.Complete(
		context.Background(), proof.HolderID, CompleteRequest{Proof: proof, Report: result},
	)
	if err != nil || !first.Created {
		t.Fatalf("Complete() = %+v, err=%v", first, err)
	}
	retry, err := service.Complete(
		context.Background(), proof.HolderID, CompleteRequest{Proof: proof, Report: result},
	)
	if err != nil || retry.Created || retry.ReportIdentity != first.ReportIdentity {
		t.Fatalf("Complete() retry = %+v, err=%v", retry, err)
	}

	record, err := historyStore.ShowAttempt(context.Background(), run.RunID, testAttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Attempts) != 1 || record.Attempts[0].Report == nil ||
		len(record.Attempts[0].Report.Artifacts) != 1 {
		t.Fatalf("history attempt = %+v", record.Attempts)
	}
	retainedIdentity, err := report.IdentifyProduced(*record.Attempts[0].Report)
	if err != nil || retainedIdentity != first.ReportIdentity {
		t.Fatalf("retained report identity = %+v, err=%v, want %+v", retainedIdentity, err, first.ReportIdentity)
	}
	verified, err := historyStore.Verify(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if verified.Runs != 1 || verified.Attempts != 1 || verified.TerminalReports != 1 ||
		verified.ArtifactReferences != 1 || verified.IncompleteAttempts != 0 {
		t.Fatalf("history verification = %+v", verified)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestServiceValidation(t *testing.T) {
	if _, err := New(nil, &fakeReportStore{}); err == nil {
		t.Fatal("New(nil store) succeeded")
	}
	store, run, proof := runningAttempt(t)
	if _, err := New(store, nil); !errors.Is(err, ErrReportStoreRequired) {
		t.Fatalf("New(nil report store) error = %v", err)
	}
	var service *Service
	if _, err := service.Complete(context.Background(), "executor-1", CompleteRequest{}); err == nil {
		t.Fatal("nil Service.Complete() succeeded")
	}
	service, err := New(store, &fakeReportStore{})
	if err != nil {
		t.Fatal(err)
	}
	request := CompleteRequest{Proof: proof, Report: terminalResult(t, run, testAttemptID)}
	var nilContext context.Context
	if _, err := service.Complete(nilContext, proof.HolderID, request); err == nil {
		t.Fatal("Complete(nil context) succeeded")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.Complete(canceled, proof.HolderID, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("Complete(canceled) error = %v", err)
	}
}

type fakeReportStore struct {
	beforeSave      func()
	failBefore      error
	failAfterCommit error
	saved           *model.DrillResult
	digest          string
	calls           int
}

func (s *fakeReportStore) SaveCandidate(ctx context.Context, candidate report.Candidate) error {
	s.calls++
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.beforeSave != nil {
		s.beforeSave()
	}
	if s.failBefore != nil {
		return s.failBefore
	}
	identity := candidate.Identity()
	result, err := candidate.Result()
	if err != nil {
		return err
	}
	if s.saved != nil && s.digest != identity.Digest {
		return fmt.Errorf("immutable report identity contains different content")
	}
	if s.saved == nil {
		copy := result
		s.saved = &copy
		s.digest = identity.Digest
	}
	if s.failAfterCommit != nil {
		err := s.failAfterCommit
		s.failAfterCommit = nil
		return err
	}
	return nil
}

func runningAttempt(t *testing.T) (*controllerstore.Store, planner.PlannedRun, controllerstore.LeaseProof) {
	return attemptFixture(t, true)
}

func attemptFixture(t *testing.T, start bool) (*controllerstore.Store, planner.PlannedRun, controllerstore.LeaseProof) {
	t.Helper()
	store, err := controllerstore.Open(context.Background(), filepath.Join(t.TempDir(), "state"))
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
	clearFleetRevisions(&fleet)
	snapshot, err := inventoryService.Replace(context.Background(), inventory.ReplaceRequest{
		ExpectedGeneration: 0,
		ActorID:            "operator-1",
		Reason:             "initial fleet",
		Fleet:              fleet,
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
		RunID:     plan.Runs[0].RunID,
		AttemptID: testAttemptID,
		ActorID:   "operator-1",
		Reason:    "manual evaluation",
	}); err != nil {
		t.Fatal(err)
	}
	if !start {
		return store, plan.Runs[0], controllerstore.LeaseProof{AttemptID: testAttemptID}
	}
	epoch, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	const streamID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if _, err := store.EnrollClaimStream(
		context.Background(), "test-operator", "test executor enrollment",
		controllerstore.ClaimStreamIdentity{
			StreamID: streamID, ExecutorID: "executor-1", AssignmentEpoch: epoch.EpochID,
		},
	); err != nil {
		t.Fatal(err)
	}
	claimed, err := dispatch.ClaimNext(context.Background(), attemptdispatch.ClaimRequest{
		ClaimID:         testClaimID,
		StreamID:        streamID,
		Sequence:        1,
		ExecutorID:      "executor-1",
		AssignmentEpoch: epoch.EpochID,
		LeaseDuration:   time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dispatch.Start(
		context.Background(), claimed.Assignment.Proof.HolderID, claimed.Assignment.Proof,
	); err != nil {
		t.Fatal(err)
	}
	return store, plan.Runs[0], claimed.Assignment.Proof
}

func terminalResult(t *testing.T, run planner.PlannedRun, attemptID string) model.DrillResult {
	t.Helper()
	spec, err := runspec.New(run.Spec)
	if err != nil {
		t.Fatal(err)
	}
	canonical := spec.Document()
	startedAt := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	finishedAt := startedAt.Add(time.Minute)
	evaluation, err := policy.Evaluate(canonical.Policy, canonical.RecoveryTarget, policy.Facts{
		StartedAt:   startedAt,
		EvaluatedAt: finishedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := model.NewArtifactMetadata(
		"application/json",
		model.ArtifactRetentionHistory,
		model.ArtifactRedactionRedacted,
	)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := model.NewArtifactRef(
		"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"artifacts/preflight.json",
		128,
		metadata,
	)
	if err != nil {
		t.Fatal(err)
	}
	evidence := []model.EvidenceRecord{{
		ID:          "preflight:environment",
		Kind:        model.EvidenceFile,
		Source:      "preflight",
		CollectedAt: startedAt.Add(10 * time.Second),
		ArtifactIDs: []string{artifact.ID},
	}}
	result := model.DrillResult{
		SchemaVersion:    model.CurrentReportSchemaVersion,
		PGDrillVersion:   "v0.3.0-test",
		ID:               run.RunID,
		AttemptID:        attemptID,
		SpecDigest:       run.SpecDigest,
		Spec:             &canonical,
		Cluster:          canonical.Cluster,
		Provider:         canonical.Source.Provider,
		Target:           canonical.Target.Spec,
		RecoveryTarget:   canonical.RecoveryTarget,
		StartedAt:        startedAt,
		FinishedAt:       finishedAt,
		Status:           model.DrillStatusFailed,
		Failure:          model.NewDrillFailure(model.DrillStagePreflight, errors.New("preflight failed"), evidence),
		Evidence:         evidence,
		Artifacts:        []model.ArtifactRef{artifact},
		PolicyEvaluation: &evaluation,
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("terminalResult() report error = %v", err)
	}
	return result
}

func assertAttemptState(t *testing.T, store *controllerstore.Store, want controllerstore.AttemptState) {
	t.Helper()
	attempt, found, err := store.Attempt(context.Background(), testAttemptID)
	if err != nil || !found || attempt.State != want {
		t.Fatalf("attempt = %+v, found=%v, err=%v, want state %q", attempt, found, err, want)
	}
}

func staleProof(proof controllerstore.LeaseProof) controllerstore.LeaseProof {
	proof.FencingToken++
	return proof
}

func clearFleetRevisions(fleet *planner.Fleet) {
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

func TestCompleteFreezesReportBeforeStoreCallback(t *testing.T) {
	store, run, proof := runningAttempt(t)
	result := terminalResult(t, run, testAttemptID)
	expected, err := report.IdentifyProduced(result)
	if err != nil {
		t.Fatal(err)
	}
	reports := &fakeReportStore{beforeSave: func() { result.Spec.Cluster = "changed after validation" }}
	service, err := New(store, reports)
	if err != nil {
		t.Fatal(err)
	}
	completed, err := service.Complete(t.Context(), proof.HolderID, CompleteRequest{Proof: proof, Report: result})
	if err != nil {
		t.Fatal(err)
	}
	if reports.saved == nil || reports.saved.Spec.Cluster == result.Spec.Cluster || reports.digest != expected.Digest || completed.ReportIdentity != expected {
		t.Fatal("report mutation crossed the terminal intake boundary")
	}
}
