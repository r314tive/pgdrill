package resourcereconcile

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/inventory"
	"github.com/r314tive/pgdrill/internal/application/runadmission"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/planner"
)

type observerFunc func(context.Context, ObservationRequest) (ObservationSnapshot, error)

func (function observerFunc) ObserveOwnedResources(
	ctx context.Context,
	request ObservationRequest,
) (ObservationSnapshot, error) {
	return function(ctx, request)
}

func TestServiceCompletesSafeOwnershipObservation(t *testing.T) {
	store := restoredResourceStore(t, true)
	calls := 0
	observer := observerFunc(func(_ context.Context, request ObservationRequest) (ObservationSnapshot, error) {
		calls++
		snapshot := safeObservation(request, DispositionAbsent)
		postSnapshotIdentity := model.AttemptIdentity{
			RunID:      "plan-bbbbbbbbbbbbbbbbbbbbbbbb",
			AttemptID:  "attempt-bbbbbbbbbbbbbbbbbbbbbbbb",
			SpecDigest: digest("b"),
		}
		ownershipID, err := postSnapshotIdentity.OwnershipID()
		if err != nil {
			return ObservationSnapshot{}, err
		}
		snapshot.Observations = append(snapshot.Observations, Observation{
			AttemptID:       postSnapshotIdentity.AttemptID,
			RunID:           postSnapshotIdentity.RunID,
			SpecDigest:      postSnapshotIdentity.SpecDigest,
			OwnershipID:     ownershipID,
			MutationScope:   "target:sha256:" + strings.Repeat("b", 64),
			TargetID:        "post-snapshot/target",
			TargetType:      model.RestoreTargetLocal,
			Disposition:     DispositionIsolated,
			ResourceCount:   1,
			InventoryDigest: digest("c"),
			EvidenceDigest:  digest("d"),
		})
		return snapshot, nil
	})
	service, err := New(store, observer)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.Reconcile(context.Background(), "operator-1", "target ownership reconciled")
	if err != nil {
		t.Fatal(err)
	}
	if !result.Completed || !result.Created || result.Known != 1 || result.Observed != 2 ||
		len(result.Findings) != 0 || !model.IsSHA256Digest(result.EvidenceDigest) {
		t.Fatalf("Reconcile() = %+v", result)
	}
	if result.Gate.CompletedAt != nil || pending(result.Gate, controllerstore.ReconciliationOwnedResources) {
		t.Fatalf("gate after resource reconciliation = %+v", result.Gate)
	}
	retry, err := service.Reconcile(context.Background(), "operator-1", "target ownership reconciled")
	if err != nil || !retry.Completed || retry.Created || retry.EvidenceDigest != result.EvidenceDigest || calls != 1 {
		t.Fatalf("Reconcile() retry = %+v, calls=%d, err=%v", retry, calls, err)
	}
	if _, err := service.Reconcile(context.Background(), "operator-2", "target ownership reconciled"); !errors.Is(err, controllerstore.ErrReconciliationConflict) || calls != 1 {
		t.Fatalf("Reconcile() conflicting retry error = %v, calls=%d", err, calls)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestServiceRequiresExecutionStateCompletion(t *testing.T) {
	store := restoredResourceStoreWithoutExecutionCompletion(t, true)
	calls := 0
	service, err := New(store, observerFunc(func(
		context.Context,
		ObservationRequest,
	) (ObservationSnapshot, error) {
		calls++
		return ObservationSnapshot{}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Reconcile(context.Background(), "operator-1", "target ownership reconciled"); !errors.Is(err, controllerstore.ErrReconciliationPrerequisite) || calls != 0 {
		t.Fatalf("Reconcile() error = %v, calls=%d", err, calls)
	}
}

func TestServiceFailsClosedForUnsafeOrInvalidObservation(t *testing.T) {
	tests := []struct {
		name      string
		mutate    func(ObservationRequest, *ObservationSnapshot)
		nowOffset time.Duration
		wantErr   error
		code      FindingCode
	}{
		{
			name: "incomplete coverage",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.CoverageComplete = false
			},
			wantErr: ErrResourcesUnsafe,
			code:    FindingCoverageIncomplete,
		},
		{
			name: "missing restored owner",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations = nil
			},
			wantErr: ErrResourcesUnsafe,
			code:    FindingMissing,
		},
		{
			name: "mutable restored owner",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations[0].Disposition = DispositionMutable
				snapshot.Observations[0].ResourceCount = 1
			},
			wantErr: ErrResourcesUnsafe,
			code:    FindingMutable,
		},
		{
			name: "conflicting restored owner",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations[0].Disposition = DispositionConflict
				snapshot.Observations[0].ResourceCount = 1
			},
			wantErr: ErrResourcesUnsafe,
			code:    FindingConflict,
		},
		{
			name: "unknown restored owner",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations[0].Disposition = DispositionUnknown
			},
			wantErr: ErrResourcesUnsafe,
			code:    FindingUnknown,
		},
		{
			name: "restored owner mismatch",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations[0].TargetID = "other/target"
			},
			wantErr: ErrResourcesUnsafe,
			code:    FindingIdentityMismatch,
		},
		{
			name: "pre-gate observation",
			mutate: func(request ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.ObservedAt = request.GateCreatedAt.Add(-time.Nanosecond)
			},
			wantErr: ErrObservationInvalid,
		},
		{
			name:      "expired observation",
			mutate:    func(ObservationRequest, *ObservationSnapshot) {},
			nowOffset: maxObservationAge + 2*time.Minute,
			wantErr:   ErrObservationInvalid,
		},
		{
			name: "future observation",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.ObservedAt = time.Now().UTC().Add(maxObservationFutureSkew + time.Minute)
			},
			wantErr: ErrObservationInvalid,
		},
		{
			name: "replayed subject",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.SubjectDigest = digest("f")
			},
			wantErr: ErrObservationInvalid,
		},
		{
			name: "duplicate owner",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations = append(snapshot.Observations, snapshot.Observations[0])
			},
			wantErr: ErrObservationInvalid,
		},
		{
			name: "unsupported disposition",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations[0].Disposition = "unrecognized"
			},
			wantErr: ErrObservationInvalid,
		},
		{
			name: "malformed evidence",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations[0].EvidenceDigest = "invalid"
			},
			wantErr: ErrObservationInvalid,
		},
		{
			name: "wrong ownership identity",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations[0].OwnershipID = strings.Repeat("f", 32)
			},
			wantErr: ErrObservationInvalid,
		},
		{
			name: "absent owner with retained resources",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations[0].ResourceCount = 1
			},
			wantErr: ErrObservationInvalid,
		},
		{
			name: "isolated owner without resources",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations[0].Disposition = DispositionIsolated
			},
			wantErr: ErrObservationInvalid,
		},
		{
			name: "excessive observations",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations = make([]Observation, maxObservations+1)
			},
			wantErr: ErrObservationInvalid,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := restoredResourceStore(t, true)
			service, err := New(store, observerFunc(func(
				_ context.Context,
				request ObservationRequest,
			) (ObservationSnapshot, error) {
				snapshot := safeObservation(request, DispositionAbsent)
				test.mutate(request, &snapshot)
				return snapshot, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			if test.nowOffset > 0 {
				now := time.Now().UTC().Add(test.nowOffset)
				service.now = func() time.Time { return now }
			}
			result, err := service.Reconcile(context.Background(), "operator-1", "target ownership reconciled")
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("Reconcile() error = %v, want %v", err, test.wantErr)
			}
			if test.code != "" && !hasFinding(result.Findings, test.code) {
				t.Fatalf("Reconcile() findings = %+v, want %s", result.Findings, test.code)
			}
			gate, found, gateErr := store.CurrentReconciliationGate(context.Background())
			if gateErr != nil || !found || !pending(gate, controllerstore.ReconciliationOwnedResources) {
				t.Fatalf("gate after rejected observation = %+v, found=%v, err=%v", gate, found, gateErr)
			}
		})
	}
}

func TestServiceRejectsObserverFailureAndInvalidUse(t *testing.T) {
	store := restoredResourceStore(t, false)
	observerErr := errors.New("observer unavailable")
	service, err := New(store, observerFunc(func(
		context.Context,
		ObservationRequest,
	) (ObservationSnapshot, error) {
		return ObservationSnapshot{}, observerErr
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Reconcile(context.Background(), "operator-1", "target ownership reconciled"); !errors.Is(err, observerErr) {
		t.Fatalf("Reconcile() error = %v, want observer error", err)
	}
	var nilContext context.Context
	if _, err := service.Reconcile(nilContext, "operator-1", "target ownership reconciled"); err == nil {
		t.Fatal("Reconcile(nil) succeeded")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.Reconcile(ctx, "operator-1", "target ownership reconciled"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Reconcile(canceled) error = %v", err)
	}
	if _, err := service.Reconcile(context.Background(), "invalid actor", "reason"); err == nil {
		t.Fatal("Reconcile(invalid actor) succeeded")
	}
	if _, err := New(nil, observerFunc(func(context.Context, ObservationRequest) (ObservationSnapshot, error) {
		return ObservationSnapshot{}, nil
	})); err == nil {
		t.Fatal("New(nil, observer) succeeded")
	}
	if _, err := New(store, nil); !errors.Is(err, ErrObserverRequired) {
		t.Fatalf("New(store, nil) error = %v", err)
	}
	var nilService *Service
	if _, err := nilService.Reconcile(context.Background(), "operator-1", "reason"); err == nil {
		t.Fatal("nil Service.Reconcile() succeeded")
	}

	fresh, err := controllerstore.Open(context.Background(), filepath.Join(t.TempDir(), "fresh"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fresh.Close() })
	freshService, err := New(fresh, observerFunc(func(context.Context, ObservationRequest) (ObservationSnapshot, error) {
		return ObservationSnapshot{}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := freshService.Reconcile(context.Background(), "operator-1", "reason"); !errors.Is(err, controllerstore.ErrReconciliationNotFound) {
		t.Fatalf("fresh Reconcile() error = %v", err)
	}
	if _, err := ownedResourceRequirement(controllerstore.ReconciliationGate{}); !errors.Is(
		err,
		controllerstore.ErrReconciliationCorrupt,
	) {
		t.Fatalf("ownedResourceRequirement(empty) error = %v", err)
	}
	if err := requireExecutionCompletion(controllerstore.ReconciliationGate{}); !errors.Is(
		err,
		controllerstore.ErrReconciliationCorrupt,
	) {
		t.Fatalf("requireExecutionCompletion(empty) error = %v", err)
	}
}

func safeObservation(request ObservationRequest, disposition Disposition) ObservationSnapshot {
	result := ObservationSnapshot{
		DatabaseID:       request.Gate.DatabaseID,
		GateGeneration:   request.Gate.Generation,
		RestoreID:        request.Gate.RestoreID,
		SubjectDigest:    request.SubjectDigest,
		ObserverID:       "target-registry-1",
		ObservedAt:       time.Now().UTC(),
		CoverageComplete: true,
		CoverageDigest:   digest("c"),
		Observations:     []Observation{},
	}
	for _, owner := range request.KnownOwners {
		count := 0
		if disposition == DispositionIsolated {
			count = 1
		}
		result.Observations = append(result.Observations, Observation{
			AttemptID:       owner.AttemptID,
			RunID:           owner.RunID,
			SpecDigest:      owner.SpecDigest,
			OwnershipID:     owner.OwnershipID,
			MutationScope:   owner.MutationScope,
			TargetID:        owner.TargetID,
			TargetType:      owner.TargetType,
			Disposition:     disposition,
			ResourceCount:   count,
			InventoryDigest: digest("d"),
			EvidenceDigest:  digest("e"),
		})
	}
	return result
}

func restoredResourceStore(t *testing.T, withOwner bool) *controllerstore.Store {
	t.Helper()
	store := restoredResourceStoreWithoutExecutionCompletion(t, withOwner)
	gate, found, err := store.CurrentReconciliationGate(context.Background())
	if err != nil || !found {
		t.Fatalf("CurrentReconciliationGate() = %+v, found=%v, err=%v", gate, found, err)
	}
	execution, err := store.ExecutionStateSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteReconciliationRequirement(
		context.Background(),
		gate.Identity(),
		controllerstore.ReconciliationExecutionState,
		execution.Digest,
		digest("f"),
		"operator-1",
		"executor fleet reconciled",
	); err != nil {
		t.Fatal(err)
	}
	return store
}

func restoredResourceStoreWithoutExecutionCompletion(t *testing.T, withOwner bool) *controllerstore.Store {
	t.Helper()
	parent := t.TempDir()
	root := filepath.Join(parent, "state")
	store, err := controllerstore.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if withOwner {
		prepareTerminalAttempt(t, store)
	}
	backup, err := store.Backup(context.Background(), filepath.Join(parent, "source"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := controllerstore.Restore(
		context.Background(),
		root,
		backup.ManifestPath,
		filepath.Join(parent, "rollback"),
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

func prepareTerminalAttempt(t *testing.T, store *controllerstore.Store) {
	t.Helper()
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
		AttemptID: "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		ActorID:   "operator-1",
		Reason:    "manual evaluation",
	}); err != nil {
		t.Fatal(err)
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
		ClaimID:         "claim-aaaaaaaaaaaaaaaaaaaaaaaa",
		StreamID:        streamID,
		Sequence:        1,
		ExecutorID:      "executor-1",
		AssignmentEpoch: epoch.EpochID,
		LeaseDuration:   time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dispatch.Start(
		context.Background(), claimed.Assignment.Proof.HolderID, claimed.Assignment.Proof,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteAttempt(
		context.Background(),
		claimed.Assignment.Proof,
		"passed",
		digest("a"),
	); err != nil {
		t.Fatal(err)
	}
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

func pending(gate controllerstore.ReconciliationGate, requirement controllerstore.ReconciliationRequirement) bool {
	for _, state := range gate.Requirements {
		if state.Requirement == requirement {
			return state.CompletedAt == nil
		}
	}
	return false
}

func hasFinding(findings []Finding, code FindingCode) bool {
	for _, finding := range findings {
		if finding.Code == code {
			return true
		}
	}
	return false
}

func digest(marker string) string {
	if len(marker) != 1 {
		panic(fmt.Sprintf("invalid digest marker %q", marker))
	}
	return "sha256:" + strings.Repeat(marker, 64)
}
