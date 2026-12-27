package executionreconcile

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
	"github.com/r314tive/pgdrill/internal/planner"
)

type observerFunc func(context.Context, ObservationRequest) (ObservationSnapshot, error)

func (function observerFunc) ObserveExecutionState(
	ctx context.Context,
	request ObservationRequest,
) (ObservationSnapshot, error) {
	return function(ctx, request)
}

func TestServiceRequiresControllerTransitionBeforeCompletingSafeObservation(t *testing.T) {
	store, proof := restoredExecutionStore(t, true)
	calls := 0
	observer := observerFunc(func(_ context.Context, request ObservationRequest) (ObservationSnapshot, error) {
		calls++
		snapshot := safeObservation(request, DispositionStopped)
		snapshot.Observations = append(snapshot.Observations, Observation{
			AttemptID:       "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
			ClaimID:         "claim-bbbbbbbbbbbbbbbbbbbbbbbb",
			LeaseID:         strings.Repeat("b", 64),
			LeaseGeneration: 2,
			FencingToken:    2,
			HolderID:        "executor-2",
			MutationScope:   "target:post-snapshot",
			Disposition:     DispositionRevoked,
			EvidenceDigest:  digest("b"),
		})
		return snapshot, nil
	})
	service, err := New(store, observer)
	if err != nil {
		t.Fatal(err)
	}
	blocked, err := service.Reconcile(context.Background(), "operator-1", "executor fleet reconciled")
	if !errors.Is(err, ErrExecutionUnsafe) || !hasFinding(blocked.Findings, FindingControllerStateActive) || calls != 1 {
		t.Fatalf("Reconcile() before release = %+v, calls=%d, err=%v", blocked, calls, err)
	}
	if _, err := store.ReleaseAttemptLease(
		context.Background(),
		proof,
		"operator-1",
		"executor stopped after controller restore",
	); err != nil {
		t.Fatal(err)
	}
	result, err := service.Reconcile(context.Background(), "operator-1", "executor fleet reconciled")
	if err != nil {
		t.Fatal(err)
	}
	if !result.Completed || !result.Created || result.Known != 0 || result.Observed != 1 ||
		len(result.Findings) != 0 || !strings.HasPrefix(result.EvidenceDigest, "sha256:") {
		t.Fatalf("Reconcile() = %+v", result)
	}
	if result.Gate.CompletedAt != nil || pending(result.Gate, controllerstore.ReconciliationExecutionState) {
		t.Fatalf("gate after execution reconciliation = %+v", result.Gate)
	}
	retry, err := service.Reconcile(context.Background(), "operator-1", "executor fleet reconciled")
	if err != nil || !retry.Completed || retry.Created || retry.EvidenceDigest != result.EvidenceDigest || calls != 2 {
		t.Fatalf("Reconcile() retry = %+v, calls=%d, err=%v", retry, calls, err)
	}
	if _, err := service.Reconcile(context.Background(), "operator-2", "executor fleet reconciled"); !errors.Is(err, controllerstore.ErrReconciliationConflict) || calls != 2 {
		t.Fatalf("Reconcile() conflicting retry error = %v, calls=%d", err, calls)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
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
			wantErr: ErrExecutionUnsafe,
			code:    FindingCoverageIncomplete,
		},
		{
			name: "missing restored authority",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations = nil
			},
			wantErr: ErrExecutionUnsafe,
			code:    FindingMissing,
		},
		{
			name: "active restored authority",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations[0].Disposition = DispositionActive
			},
			wantErr: ErrExecutionUnsafe,
			code:    FindingActive,
		},
		{
			name: "unknown post-snapshot authority",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations = append(snapshot.Observations, Observation{
					AttemptID:       "attempt-bbbbbbbbbbbbbbbbbbbbbbbb",
					ClaimID:         "claim-bbbbbbbbbbbbbbbbbbbbbbbb",
					LeaseID:         strings.Repeat("b", 64),
					LeaseGeneration: 1,
					FencingToken:    2,
					HolderID:        "executor-2",
					MutationScope:   "target:post-snapshot",
					Disposition:     DispositionUnknown,
					EvidenceDigest:  digest("b"),
				})
			},
			wantErr: ErrExecutionUnsafe,
			code:    FindingUnknown,
		},
		{
			name: "restored lease mismatch",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations[0].HolderID = "executor-other"
			},
			wantErr: ErrExecutionUnsafe,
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
			name: "duplicate lease",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations = append(snapshot.Observations, snapshot.Observations[0])
			},
			wantErr: ErrObservationInvalid,
		},
		{
			name: "duplicate claim",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				duplicate := snapshot.Observations[0]
				duplicate.LeaseID = strings.Repeat("b", 64)
				duplicate.FencingToken = 2
				snapshot.Observations = append(snapshot.Observations, duplicate)
			},
			wantErr: ErrObservationInvalid,
		},
		{
			name: "duplicate fencing token",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				duplicate := snapshot.Observations[0]
				duplicate.ClaimID = "claim-bbbbbbbbbbbbbbbbbbbbbbbb"
				duplicate.LeaseID = strings.Repeat("b", 64)
				snapshot.Observations = append(snapshot.Observations, duplicate)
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
			name: "malformed authority",
			mutate: func(_ ObservationRequest, snapshot *ObservationSnapshot) {
				snapshot.Observations[0].EvidenceDigest = "invalid"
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
			store, _ := restoredExecutionStore(t, true)
			service, err := New(store, observerFunc(func(
				_ context.Context,
				request ObservationRequest,
			) (ObservationSnapshot, error) {
				snapshot := safeObservation(request, DispositionStopped)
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
			result, err := service.Reconcile(context.Background(), "operator-1", "executor fleet reconciled")
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("Reconcile() error = %v, want %v", err, test.wantErr)
			}
			if test.code != "" && !hasFinding(result.Findings, test.code) {
				t.Fatalf("Reconcile() findings = %+v, want %s", result.Findings, test.code)
			}
			gate, found, gateErr := store.CurrentReconciliationGate(context.Background())
			if gateErr != nil || !found || !pending(gate, controllerstore.ReconciliationExecutionState) {
				t.Fatalf("gate after rejected observation = %+v, found=%v, err=%v", gate, found, gateErr)
			}
		})
	}
}

func TestServiceFailsClosedForAuthorityChangeDuringObservation(t *testing.T) {
	store, proof := restoredExecutionStore(t, true)
	service, err := New(store, observerFunc(func(
		ctx context.Context,
		request ObservationRequest,
	) (ObservationSnapshot, error) {
		if _, err := store.ReleaseAttemptLease(ctx, proof, "operator-1", "executor stopped"); err != nil {
			return ObservationSnapshot{}, err
		}
		return safeObservation(request, DispositionStopped), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.Reconcile(context.Background(), "operator-1", "executor fleet reconciled")
	if !errors.Is(err, ErrExecutionUnsafe) || !hasFinding(result.Findings, FindingControllerStateActive) {
		t.Fatalf("Reconcile() = %+v, error = %v, want controller-state finding", result, err)
	}
	gate, found, gateErr := store.CurrentReconciliationGate(context.Background())
	if gateErr != nil || !found || !pending(gate, controllerstore.ReconciliationExecutionState) {
		t.Fatalf("gate after subject race = %+v, found=%v, err=%v", gate, found, gateErr)
	}
}

func TestServiceRejectsObserverFailureAndInvalidUse(t *testing.T) {
	store, _ := restoredExecutionStore(t, false)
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
	if _, err := service.Reconcile(context.Background(), "operator-1", "executor fleet reconciled"); !errors.Is(err, observerErr) {
		t.Fatalf("Reconcile() error = %v, want observer error", err)
	}
	var nilContext context.Context
	if _, err := service.Reconcile(nilContext, "operator-1", "executor fleet reconciled"); err == nil {
		t.Fatal("Reconcile(nil) succeeded")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.Reconcile(ctx, "operator-1", "executor fleet reconciled"); !errors.Is(err, context.Canceled) {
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
	if _, err := executionRequirement(controllerstore.ReconciliationGate{}); !errors.Is(
		err,
		controllerstore.ErrReconciliationCorrupt,
	) {
		t.Fatalf("executionRequirement(empty) error = %v", err)
	}
}

func safeObservation(request ObservationRequest, disposition Disposition) ObservationSnapshot {
	result := ObservationSnapshot{
		DatabaseID:       request.Gate.DatabaseID,
		GateGeneration:   request.Gate.Generation,
		RestoreID:        request.Gate.RestoreID,
		SubjectDigest:    request.SubjectDigest,
		ObserverID:       "executor-registry-1",
		ObservedAt:       request.GateCreatedAt.Add(time.Second),
		CoverageComplete: true,
		CoverageDigest:   digest("c"),
		Observations:     []Observation{},
	}
	for _, authority := range request.KnownAuthorities {
		result.Observations = append(result.Observations, Observation{
			AttemptID:       authority.AttemptID,
			ClaimID:         authority.ClaimID,
			LeaseID:         authority.LeaseID,
			LeaseGeneration: authority.LeaseGeneration,
			FencingToken:    authority.FencingToken,
			HolderID:        authority.HolderID,
			MutationScope:   authority.MutationScope,
			Disposition:     disposition,
			EvidenceDigest:  digest("e"),
		})
	}
	return result
}

func restoredExecutionStore(
	t *testing.T,
	withAuthority bool,
) (*controllerstore.Store, controllerstore.LeaseProof) {
	t.Helper()
	parent := t.TempDir()
	root := filepath.Join(parent, "state")
	store, err := controllerstore.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	var proof controllerstore.LeaseProof
	if withAuthority {
		proof = prepareLeasedAttempt(t, store)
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
	return restored, proof
}

func prepareLeasedAttempt(t *testing.T, store *controllerstore.Store) controllerstore.LeaseProof {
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
	return claimed.Assignment.Proof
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
