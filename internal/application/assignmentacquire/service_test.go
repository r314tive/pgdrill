package assignmentacquire

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/heartbeatintake"
	"github.com/r314tive/pgdrill/internal/application/inventory"
	"github.com/r314tive/pgdrill/internal/application/runadmission"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
	"github.com/r314tive/pgdrill/internal/planner"
)

var errResponseLost = errors.New("controller response lost")

func TestAcquireOneAdmitsNewAssignment(t *testing.T) {
	fixture := newAcquisitionFixture(t, true)
	client := &recordingControllerClient{service: fixture.dispatch}
	service, err := New(fixture.serviceConfig(), fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.AcquireOne(context.Background(), 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if result.QueueEmpty || !result.ClaimCreated || !result.ControllerCreated ||
		!result.AdmissionCreated || result.Assignment.ClaimID != result.Claim.ClaimID {
		t.Fatalf("AcquireOne() = %+v", result)
	}
	retained, found, err := fixture.journal.Assignment(context.Background(), result.Claim.ClaimID)
	if err != nil || !found || retained.AssignmentDigest != result.Assignment.AssignmentDigest {
		t.Fatalf("Assignment() = %+v, found=%v, err=%v", retained, found, err)
	}
}

func TestAcquireOneRetriesExactClaimAfterResponseLossAndRestart(t *testing.T) {
	fixture := newAcquisitionFixture(t, true)
	lossy := &recordingControllerClient{
		service: fixture.dispatch, failAfterClaim: true,
	}
	service, err := New(fixture.serviceConfig(), fixture.journal, lossy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.AcquireOne(context.Background(), 5*time.Minute); !errors.Is(err, errResponseLost) {
		t.Fatalf("AcquireOne() response-loss error = %v", err)
	}
	pending, found, err := fixture.journal.PendingAssignmentClaim(context.Background())
	if err != nil || !found || len(lossy.requests) != 1 ||
		lossy.requests[0].ClaimID != pending.ClaimID {
		t.Fatalf("pending after response loss = %+v, found=%v, requests=%+v, err=%v", pending, found, lossy.requests, err)
	}
	if err := fixture.journal.Close(); err != nil {
		t.Fatal(err)
	}
	fixture.journal, err = executor.Open(
		context.Background(),
		fixture.journalRoot,
		executor.Config{ExecutorID: "executor-1"},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fixture.journal.Close() })
	retryClient := &recordingControllerClient{service: fixture.dispatch}
	service, err = New(fixture.serviceConfig(), fixture.journal, retryClient)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.AcquireOne(context.Background(), 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if result.QueueEmpty || result.ClaimCreated || result.ControllerCreated ||
		!result.AdmissionCreated || !result.Reconciled || result.Claim != pending ||
		result.Assignment.ClaimID != pending.ClaimID {
		t.Fatalf("AcquireOne() retry = %+v", result)
	}
	if len(retryClient.requests) != 0 || len(retryClient.reconcileRequests) != 1 ||
		retryClient.reconcileRequests[0] != lossy.requests[0] {
		t.Fatalf(
			"retry claim/reconcile requests = %+v/%+v, want []/%+v",
			retryClient.requests,
			retryClient.reconcileRequests,
			lossy.requests,
		)
	}
	if _, found, err := fixture.journal.PendingAssignmentClaim(context.Background()); err != nil || found {
		t.Fatalf("pending after admission found=%v, err=%v", found, err)
	}
	if err := fixture.journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAcquireOneClosesEmptyQueueClaimAndAllowsNextCycle(t *testing.T) {
	fixture := newAcquisitionFixture(t, false)
	client := &recordingControllerClient{service: fixture.dispatch}
	service, err := New(fixture.serviceConfig(), fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	first, err := service.AcquireOne(context.Background(), 5*time.Minute)
	if err != nil || !first.QueueEmpty || !first.ClaimCreated || !first.Reconciled ||
		first.Resolution == nil || !first.ControllerResolutionCreated ||
		!first.LocalResolutionCreated {
		t.Fatalf("first AcquireOne() = %+v, err=%v", first, err)
	}
	second, err := service.AcquireOne(context.Background(), 10*time.Minute)
	if err != nil || !second.QueueEmpty || !second.ClaimCreated || !second.Reconciled ||
		second.Resolution == nil || second.Claim.ClaimID == first.Claim.ClaimID ||
		second.Claim.LeaseDuration != 10*time.Minute {
		t.Fatalf("second AcquireOne() = %+v, err=%v", second, err)
	}
	if len(client.requests) != 2 || len(client.reconcileRequests) != 2 ||
		client.requests[0] != client.reconcileRequests[0] ||
		client.requests[1] != client.reconcileRequests[1] {
		t.Fatalf("empty queue claim/reconcile requests = %+v/%+v", client.requests, client.reconcileRequests)
	}
	if _, found, err := fixture.journal.PendingAssignmentClaim(context.Background()); err != nil || found {
		t.Fatalf("PendingAssignmentClaim() found=%v, err=%v", found, err)
	}
}

func TestAcquireOneClosesRequestBelowRetiredControllerBoundary(t *testing.T) {
	fixture := newAcquisitionFixture(t, false)
	retiredRequest := attemptdispatch.ClaimRequest{
		ClaimID:         "claim-aaaaaaaaaaaaaaaaaaaaaaaa",
		StreamID:        fixture.claimStreamID,
		Sequence:        1,
		ExecutorID:      "executor-1",
		AssignmentEpoch: fixture.assignmentEpoch,
		LeaseDuration:   5 * time.Minute,
	}
	closed, err := fixture.dispatch.ReconcileClaim(context.Background(), retiredRequest)
	if err != nil || closed.Resolution == nil {
		t.Fatalf("ReconcileClaim(seed) = %+v, err=%v", closed, err)
	}
	retireClaimResolutionForAcquisitionTest(t, fixture.controller, *closed.Resolution)

	client := &recordingControllerClient{service: fixture.dispatch}
	service, err := New(fixture.serviceConfig(), fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.AcquireOne(context.Background(), 5*time.Minute)
	if err != nil || !result.ClaimCreated || !result.Reconciled ||
		result.Retirement == nil || !result.LocalRetirementCreated ||
		result.Resolution != nil || result.Assignment.ClaimID != "" || result.QueueEmpty ||
		result.Retirement.ClaimID != result.Claim.ClaimID ||
		result.Retirement.ClaimID == retiredRequest.ClaimID ||
		result.Retirement.ClaimSequence != 1 {
		t.Fatalf("AcquireOne(retired boundary) = %+v, err=%v", result, err)
	}
	if len(client.requests) != 1 || len(client.reconcileRequests) != 1 ||
		client.requests[0] != client.reconcileRequests[0] {
		t.Fatalf("retired claim/reconcile requests = %+v/%+v", client.requests, client.reconcileRequests)
	}
	if _, found, err := fixture.journal.PendingAssignmentClaim(context.Background()); err != nil || found {
		t.Fatalf("PendingAssignmentClaim() found=%v, err=%v", found, err)
	}
	if err := fixture.journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}

	next, err := service.AcquireOne(context.Background(), 6*time.Minute)
	if err != nil || !next.ClaimCreated || !next.QueueEmpty || next.Resolution == nil ||
		next.Claim.Sequence != 2 {
		t.Fatalf("AcquireOne(next sequence) = %+v, err=%v", next, err)
	}
}

func TestAcquireOneRejectsMismatchedControllerResult(t *testing.T) {
	fixture := newAcquisitionFixture(t, true)
	wrong, err := fixture.dispatch.ClaimNext(context.Background(), attemptdispatch.ClaimRequest{
		ClaimID:         "claim-bbbbbbbbbbbbbbbbbbbbbbbb",
		StreamID:        fixture.claimStreamID,
		Sequence:        1,
		ExecutorID:      "executor-1",
		AssignmentEpoch: fixture.assignmentEpoch,
		LeaseDuration:   5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	client := &staticControllerClient{result: wrong}
	service, err := New(fixture.serviceConfig(), fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.AcquireOne(context.Background(), 5*time.Minute); !errors.Is(err, executor.ErrAssignmentClaimConflict) {
		t.Fatalf("AcquireOne() mismatch error = %v", err)
	}
	if _, found, err := fixture.journal.PendingAssignmentClaim(context.Background()); err != nil || !found {
		t.Fatalf("pending mismatch claim found=%v, err=%v", found, err)
	}
}

func TestAcquireOneValidationAndDependencyFailures(t *testing.T) {
	fixture := newAcquisitionFixture(t, false)
	client := &recordingControllerClient{service: fixture.dispatch}
	if _, err := New(fixture.serviceConfig(), nil, client); err == nil {
		t.Fatal("New(nil journal) error = nil")
	}
	if _, err := New(fixture.serviceConfig(), fixture.journal, nil); err == nil {
		t.Fatal("New(nil controller) error = nil")
	}
	if _, err := New(Config{}, fixture.journal, client); err == nil {
		t.Fatal("New(empty controller identity) error = nil")
	}
	if _, err := New(Config{ControllerID: "ABC"}, fixture.journal, client); err == nil {
		t.Fatal("New(invalid controller identity) error = nil")
	}
	if _, err := New(Config{ControllerID: fixture.controllerID}, fixture.journal, client); err == nil {
		t.Fatal("New(empty assignment epoch) error = nil")
	}
	service, err := New(fixture.serviceConfig(), fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	//lint:ignore SA1012 exercising the explicit nil-context contract
	if _, err := service.AcquireOne(nil, 5*time.Minute); err == nil {
		t.Fatal("AcquireOne(nil) error = nil")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.AcquireOne(canceled, 5*time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("AcquireOne(canceled) error = %v", err)
	}
	if _, err := service.AcquireOne(context.Background(), time.Millisecond); err == nil {
		t.Fatal("AcquireOne(short lease) error = nil")
	}
	var nilService *Service
	if _, err := nilService.AcquireOne(context.Background(), 5*time.Minute); err == nil {
		t.Fatal("nil Service.AcquireOne() error = nil")
	}
}

func TestAcquireOneLeavesClaimPendingOnControllerFailure(t *testing.T) {
	fixture := newAcquisitionFixture(t, false)
	want := errors.New("controller unavailable")
	service, err := New(
		fixture.serviceConfig(),
		fixture.journal,
		&failingControllerClient{err: want},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.AcquireOne(context.Background(), 5*time.Minute); !errors.Is(err, want) {
		t.Fatalf("AcquireOne() controller error = %v", err)
	}
	if _, found, err := fixture.journal.PendingAssignmentClaim(context.Background()); err != nil || !found {
		t.Fatalf("pending failed claim found=%v, err=%v", found, err)
	}
}

func TestAcquireOneRetriesControllerResolutionAfterResponseLossAndRestart(t *testing.T) {
	fixture := newAcquisitionFixture(t, false)
	lossy := &recordingControllerClient{
		service: fixture.dispatch, failAfterReconcile: true,
	}
	service, err := New(fixture.serviceConfig(), fixture.journal, lossy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.AcquireOne(context.Background(), 5*time.Minute); !errors.Is(err, errResponseLost) {
		t.Fatalf("AcquireOne() response-loss error = %v", err)
	}
	pending, found, err := fixture.journal.PendingAssignmentClaim(context.Background())
	if err != nil || !found {
		t.Fatalf("PendingAssignmentClaim() = %+v, found=%v, err=%v", pending, found, err)
	}
	if err := fixture.journal.Close(); err != nil {
		t.Fatal(err)
	}
	fixture.journal, err = executor.Open(
		context.Background(), fixture.journalRoot, executor.Config{ExecutorID: "executor-1"},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fixture.journal.Close() })
	retryClient := &recordingControllerClient{service: fixture.dispatch}
	service, err = New(fixture.serviceConfig(), fixture.journal, retryClient)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.AcquireOne(context.Background(), 10*time.Minute)
	if err != nil || result.ClaimCreated || !result.Reconciled || result.Resolution == nil ||
		result.ControllerResolutionCreated || !result.LocalResolutionCreated || result.Claim != pending {
		t.Fatalf("AcquireOne() retry = %+v, err=%v", result, err)
	}
	if len(retryClient.requests) != 0 || len(retryClient.reconcileRequests) != 1 {
		t.Fatalf("retry claim/reconcile requests = %+v/%+v", retryClient.requests, retryClient.reconcileRequests)
	}
	if _, found, err := fixture.journal.PendingAssignmentClaim(context.Background()); err != nil || found {
		t.Fatalf("pending after resolution found=%v, err=%v", found, err)
	}
}

func TestAcquireOneRetriesAfterLocalResolutionFailure(t *testing.T) {
	fixture := newAcquisitionFixture(t, false)
	want := errors.New("journal unavailable")
	client := &recordingControllerClient{service: fixture.dispatch}
	service, err := New(
		fixture.serviceConfig(),
		&resolutionFailingJournal{Journal: fixture.journal, err: want},
		client,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.AcquireOne(context.Background(), 5*time.Minute); !errors.Is(err, want) {
		t.Fatalf("AcquireOne() local resolution error = %v", err)
	}
	pending, found, err := fixture.journal.PendingAssignmentClaim(context.Background())
	if err != nil || !found {
		t.Fatalf("PendingAssignmentClaim() = %+v, found=%v, err=%v", pending, found, err)
	}

	service, err = New(fixture.serviceConfig(), fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.AcquireOne(context.Background(), 10*time.Minute)
	if err != nil || result.ClaimCreated || !result.Reconciled || result.Resolution == nil ||
		result.ControllerResolutionCreated || !result.LocalResolutionCreated || result.Claim != pending {
		t.Fatalf("AcquireOne() retry = %+v, err=%v", result, err)
	}
	if _, found, err := fixture.journal.PendingAssignmentClaim(context.Background()); err != nil || found {
		t.Fatalf("pending after retry found=%v, err=%v", found, err)
	}
}

func TestAcquireOneRejectsResolutionFromUnexpectedController(t *testing.T) {
	fixture := newAcquisitionFixture(t, false)
	prepared, err := fixture.journal.PrepareAssignmentClaim(
		context.Background(), fixture.controllerIdentity(), 5*time.Minute,
	)
	if err != nil {
		t.Fatal(err)
	}
	other := newAcquisitionFixture(t, false)
	wrong, err := other.dispatch.ReconcileClaim(context.Background(), attemptdispatch.ClaimRequest{
		ClaimID:         prepared.Claim.ClaimID,
		ExecutorID:      prepared.Claim.HolderID,
		AssignmentEpoch: other.assignmentEpoch,
		LeaseDuration:   prepared.Claim.LeaseDuration,
	})
	if err != nil {
		t.Fatal(err)
	}
	service, err := New(
		fixture.serviceConfig(),
		fixture.journal,
		&staticControllerClient{reconcileResult: wrong},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.AcquireOne(context.Background(), 10*time.Minute); err == nil {
		t.Fatal("AcquireOne() accepted a resolution from another controller")
	}
	pending, found, err := fixture.journal.PendingAssignmentClaim(context.Background())
	if err != nil || !found || pending != prepared.Claim {
		t.Fatalf("pending after wrong controller = %+v, found=%v, err=%v", pending, found, err)
	}
}

func TestAcquireOneRejectsPendingClaimFromUnexpectedControllerBeforeNetwork(t *testing.T) {
	fixture := newAcquisitionFixture(t, false)
	if _, err := fixture.journal.PrepareAssignmentClaim(
		context.Background(), fixture.controllerIdentity(), 5*time.Minute,
	); err != nil {
		t.Fatal(err)
	}
	want := errors.New("controller must not be called")
	service, err := New(Config{
		ControllerID:    strings.Repeat("f", 32),
		AssignmentEpoch: fixture.assignmentEpoch,
	}, fixture.journal, &failingControllerClient{err: want})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.AcquireOne(context.Background(), 5*time.Minute); err == nil ||
		errors.Is(err, want) || !strings.Contains(err.Error(), "configured controller") {
		t.Fatalf("AcquireOne() error = %v", err)
	}
	if _, found, err := fixture.journal.PendingAssignmentClaim(context.Background()); err != nil || !found {
		t.Fatalf("pending claim found=%v, err=%v", found, err)
	}
}

func TestAcquireOneRejectsStaleConfiguredEpochThenConvergesAfterRefresh(t *testing.T) {
	fixture := newAcquisitionFixture(t, false)
	if _, err := fixture.journal.PrepareAssignmentClaim(
		context.Background(), fixture.controllerIdentity(), 5*time.Minute,
	); err != nil {
		t.Fatal(err)
	}
	stale := differentEpoch(fixture.assignmentEpoch)
	client := &recordingControllerClient{service: fixture.dispatch}
	service, err := New(Config{
		ControllerID: fixture.controllerID, AssignmentEpoch: stale,
	}, fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.AcquireOne(context.Background(), 5*time.Minute); err == nil ||
		!strings.Contains(err.Error(), "expected controller and request") {
		t.Fatalf("AcquireOne(stale config) error = %v", err)
	}
	if _, found, err := fixture.journal.PendingAssignmentClaim(context.Background()); err != nil || !found {
		t.Fatalf("pending claim after stale config found=%v, err=%v", found, err)
	}

	service, err = New(fixture.serviceConfig(), fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.AcquireOne(context.Background(), 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Reconciled || result.Resolution == nil || result.LocalResolutionCreated != true ||
		result.Resolution.ControllerEpoch != fixture.assignmentEpoch {
		t.Fatalf("AcquireOne(refreshed config) = %+v", result)
	}
}

func TestAcquireOneClosesOldEpochClaimUnderCurrentControllerEpoch(t *testing.T) {
	fixture := newAcquisitionFixture(t, false)
	oldEpoch := differentEpoch(fixture.assignmentEpoch)
	prepared, err := fixture.journal.PrepareAssignmentClaim(context.Background(),
		controllerstore.AssignmentEpochIdentity{
			DatabaseID: fixture.controllerID,
			EpochID:    oldEpoch,
		}, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	service, err := New(fixture.serviceConfig(), fixture.journal,
		&recordingControllerClient{service: fixture.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.AcquireOne(context.Background(), 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if result.ClaimCreated || !result.Reconciled || result.Resolution == nil ||
		result.Resolution.ClaimEpoch != oldEpoch ||
		result.Resolution.ControllerEpoch != fixture.assignmentEpoch ||
		result.Resolution.ClaimID != prepared.Claim.ClaimID {
		t.Fatalf("AcquireOne() = %+v", result)
	}
	if _, found, err := fixture.journal.PendingAssignmentClaim(context.Background()); err != nil || found {
		t.Fatalf("pending claim after reconciliation found=%v, err=%v", found, err)
	}
}

func TestAcquireOneRejectsInvalidReconciliationOutcome(t *testing.T) {
	fixture := newAcquisitionFixture(t, false)
	if _, err := fixture.journal.PrepareAssignmentClaim(
		context.Background(), fixture.controllerIdentity(), 5*time.Minute,
	); err != nil {
		t.Fatal(err)
	}
	invalid := []struct {
		name   string
		result attemptdispatch.ClaimReconcileResult
	}{
		{name: "empty"},
		{
			name: "assignment and resolution",
			result: attemptdispatch.ClaimReconcileResult{
				Assignment: &attemptdispatch.Assignment{},
				Resolution: &controllerstore.AttemptClaimResolution{},
			},
		},
		{
			name: "resolution and retirement",
			result: attemptdispatch.ClaimReconcileResult{
				Resolution: &controllerstore.AttemptClaimResolution{},
				Retired:    &controllerstore.RetiredClaimReceipt{},
			},
		},
		{
			name: "assignment and retirement",
			result: attemptdispatch.ClaimReconcileResult{
				Assignment: &attemptdispatch.Assignment{},
				Retired:    &controllerstore.RetiredClaimReceipt{},
			},
		},
	}
	for _, test := range invalid {
		t.Run(test.name, func(t *testing.T) {
			service, err := New(
				fixture.serviceConfig(),
				fixture.journal,
				&staticControllerClient{reconcileResult: test.result},
			)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := service.AcquireOne(context.Background(), 10*time.Minute); err == nil {
				t.Fatal("AcquireOne() invalid reconciliation error = nil")
			}
			if _, found, err := fixture.journal.PendingAssignmentClaim(context.Background()); err != nil || !found {
				t.Fatalf("pending after invalid reconciliation found=%v, err=%v", found, err)
			}
		})
	}
}

func retireClaimResolutionForAcquisitionTest(
	t testing.TB,
	store *controllerstore.Store,
	resolution controllerstore.AttemptClaimResolution,
) {
	t.Helper()
	acknowledgement, err := controllerstore.NewClaimOutcomeAcknowledgement(
		resolution.DatabaseID, resolution.ClaimEpoch, resolution.StreamID,
		resolution.ClaimSequence, resolution.ClaimID, resolution.HolderID,
		controllerstore.ClaimOutcomeResolution, "sha256:"+resolution.ResolutionID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcknowledgeClaimOutcome(context.Background(), acknowledgement); err != nil {
		t.Fatal(err)
	}
	request := controllerstore.ClaimRetirementRequest{
		StreamID: resolution.StreamID, AssignmentEpoch: resolution.ClaimEpoch,
		ThroughSequence: resolution.ClaimSequence,
	}
	plan, err := store.PlanClaimRetirement(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyClaimRetirement(
		context.Background(), "test-operator", "test acknowledged claim retirement",
		request, plan.PlanDigest,
	); err != nil {
		t.Fatal(err)
	}
}

func TestAcquireOneRejectsAssignmentThatAlreadyStarted(t *testing.T) {
	fixture := newAcquisitionFixture(t, true)
	prepared, err := fixture.journal.PrepareAssignmentClaim(
		context.Background(), fixture.controllerIdentity(), 5*time.Minute,
	)
	if err != nil {
		t.Fatal(err)
	}
	request := attemptdispatch.ClaimRequest{
		ClaimID:         prepared.Claim.ClaimID,
		StreamID:        prepared.Claim.StreamID,
		Sequence:        prepared.Claim.Sequence,
		ExecutorID:      prepared.Claim.HolderID,
		AssignmentEpoch: prepared.Claim.AssignmentEpoch,
		LeaseDuration:   prepared.Claim.LeaseDuration,
	}
	claimed, err := fixture.dispatch.ClaimNext(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.dispatch.Start(
		context.Background(), request.ExecutorID, claimed.Assignment.Proof,
	); err != nil {
		t.Fatal(err)
	}
	client := &recordingControllerClient{service: fixture.dispatch}
	service, err := New(fixture.serviceConfig(), fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.AcquireOne(context.Background(), 10*time.Minute); err == nil ||
		!strings.Contains(err.Error(), "newly leased") {
		t.Fatalf("AcquireOne() advanced-assignment error = %v", err)
	}
	if len(client.requests) != 0 || len(client.reconcileRequests) != 1 {
		t.Fatalf("claim/reconcile requests = %+v/%+v", client.requests, client.reconcileRequests)
	}
	retained, found, err := fixture.journal.PendingAssignmentClaim(context.Background())
	if err != nil || !found || retained != prepared.Claim {
		t.Fatalf("pending after advanced assignment = %+v, found=%v, err=%v", retained, found, err)
	}
}

func TestAcquireOneRejectsAssignmentThatAlreadyRenewed(t *testing.T) {
	fixture := newAcquisitionFixture(t, true)
	prepared, err := fixture.journal.PrepareAssignmentClaim(
		context.Background(), fixture.controllerIdentity(), 5*time.Minute,
	)
	if err != nil {
		t.Fatal(err)
	}
	request := attemptdispatch.ClaimRequest{
		ClaimID:         prepared.Claim.ClaimID,
		StreamID:        prepared.Claim.StreamID,
		Sequence:        prepared.Claim.Sequence,
		ExecutorID:      prepared.Claim.HolderID,
		AssignmentEpoch: prepared.Claim.AssignmentEpoch,
		LeaseDuration:   prepared.Claim.LeaseDuration,
	}
	claimed, err := fixture.dispatch.ClaimNext(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	heartbeats, err := heartbeatintake.New(fixture.controller)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := heartbeats.Accept(
		context.Background(),
		request.ExecutorID,
		heartbeatintake.Request{
			HeartbeatID: "heartbeat-aaaaaaaaaaaaaaaaaaaaaaaa",
			Sequence:    1,
			Proof:       claimed.Assignment.Proof,
		},
	); err != nil {
		t.Fatal(err)
	}
	client := &recordingControllerClient{service: fixture.dispatch}
	service, err := New(fixture.serviceConfig(), fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.AcquireOne(context.Background(), 10*time.Minute); err == nil {
		t.Fatal("AcquireOne() admitted an assignment after lease renewal")
	}
	if len(client.requests) != 0 || len(client.reconcileRequests) != 1 {
		t.Fatalf("claim/reconcile requests = %+v/%+v", client.requests, client.reconcileRequests)
	}
	retained, found, err := fixture.journal.PendingAssignmentClaim(context.Background())
	if err != nil || !found || retained != prepared.Claim {
		t.Fatalf("pending after renewed assignment = %+v, found=%v, err=%v", retained, found, err)
	}
}

func TestAcquireOneStopsWhenContextEndsAfterPreparation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	journal := &cancelingJournal{cancel: cancel}
	service, err := New(
		Config{
			ControllerID:    "00000000000000000000000000000000",
			AssignmentEpoch: "0000000000000000000000000000000000000000000000000000000000000000",
		},
		journal,
		&failingControllerClient{err: errors.New("must not be called")},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.AcquireOne(ctx, 5*time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("AcquireOne() cancellation error = %v", err)
	}
}

func TestAcquireOneRejectsInvalidControllerAssignment(t *testing.T) {
	fixture := newAcquisitionFixture(t, false)
	service, err := New(
		fixture.serviceConfig(), fixture.journal, &staticControllerClient{},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.AcquireOne(context.Background(), 5*time.Minute); err == nil {
		t.Fatal("AcquireOne() invalid assignment error = nil")
	}
	if _, found, err := fixture.journal.PendingAssignmentClaim(context.Background()); err != nil || !found {
		t.Fatalf("pending invalid-result claim found=%v, err=%v", found, err)
	}
}

func TestAcquireOneConcurrentResponseLossUsesOneIdentity(t *testing.T) {
	fixture := newAcquisitionFixture(t, true)
	client := &recordingControllerClient{
		service: fixture.dispatch, failAfterClaim: true,
	}
	service, err := New(fixture.serviceConfig(), fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	const workers = 16
	var group sync.WaitGroup
	errorsFound := make(chan error, workers)
	for range workers {
		group.Add(1)
		go func() {
			defer group.Done()
			_, err := service.AcquireOne(context.Background(), 5*time.Minute)
			errorsFound <- err
		}()
	}
	group.Wait()
	close(errorsFound)
	var responseLosses, converged int
	for err := range errorsFound {
		switch {
		case errors.Is(err, errResponseLost):
			responseLosses++
		case err == nil:
			converged++
		case errors.Is(err, executor.ErrAssignmentClaimBlocked):
			// Another worker already admitted the reconciled assignment.
		default:
			t.Fatalf("concurrent AcquireOne() error = %v", err)
		}
	}
	if responseLosses == 0 || converged == 0 {
		t.Fatalf("response losses/converged calls = %d/%d", responseLosses, converged)
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.requests) != 1 {
		t.Fatalf("controller claim calls = %d, want 1", len(client.requests))
	}
	for _, request := range client.reconcileRequests {
		if request != client.requests[0] {
			t.Fatalf("concurrent reconciliation request = %+v, want %+v", request, client.requests[0])
		}
	}
	if _, found, err := fixture.journal.PendingAssignmentClaim(context.Background()); err != nil || found {
		t.Fatalf("pending after convergence found=%v, err=%v", found, err)
	}
}

type acquisitionFixture struct {
	controller      *controllerstore.Store
	dispatch        *attemptdispatch.Service
	controllerID    string
	assignmentEpoch string
	claimStreamID   string
	journal         *executor.Journal
	journalRoot     string
}

func (f *acquisitionFixture) controllerIdentity() controllerstore.AssignmentEpochIdentity {
	return controllerstore.AssignmentEpochIdentity{
		DatabaseID: f.controllerID,
		EpochID:    f.assignmentEpoch,
	}
}

func (f *acquisitionFixture) serviceConfig() Config {
	return Config{ControllerID: f.controllerID, AssignmentEpoch: f.assignmentEpoch}
}

func differentEpoch(epoch string) string {
	replacement := byte('0')
	if epoch[0] == replacement {
		replacement = '1'
	}
	return string(replacement) + epoch[1:]
}

func newAcquisitionFixture(t *testing.T, createAttempt bool) *acquisitionFixture {
	t.Helper()
	controller, err := controllerstore.Open(
		context.Background(), filepath.Join(t.TempDir(), "controller"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controller.Close() })
	diagnostics, err := controller.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	dispatch, err := attemptdispatch.New(controller)
	if err != nil {
		t.Fatal(err)
	}
	if createAttempt {
		inventoryService, err := inventory.New(controller)
		if err != nil {
			t.Fatal(err)
		}
		fleet, err := planner.LoadFile(filepath.Join("..", "..", "planner", "testdata", "fleet.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		clearAcquisitionFleetRevisions(&fleet)
		inventorySnapshot, err := inventoryService.Replace(context.Background(), inventory.ReplaceRequest{
			ExpectedGeneration: 0,
			ActorID:            "operator-1",
			Reason:             "initial fleet",
			Fleet:              fleet,
		})
		if err != nil {
			t.Fatal(err)
		}
		plan, err := planner.Build(inventorySnapshot.Fleet)
		if err != nil {
			t.Fatal(err)
		}
		admissions, err := runadmission.New(controller)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := admissions.Admit(context.Background(), runadmission.AdmitRequest{
			ExpectedInventoryGeneration: inventorySnapshot.Generation,
			ExpectedPlanDigest:          plan.Digest,
			RunID:                       plan.Runs[0].RunID,
			ActorID:                     "operator-1",
			Reason:                      "manual evaluation",
		}); err != nil {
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
	}
	journalRoot := filepath.Join(t.TempDir(), "executor")
	journal, err := executor.Open(
		context.Background(), journalRoot, executor.Config{ExecutorID: "executor-1"},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	journalDiagnostics, err := journal.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := controller.EnrollClaimStream(
		context.Background(),
		"test-operator",
		"test executor enrollment",
		controllerstore.ClaimStreamIdentity{
			StreamID:        journalDiagnostics.ClaimStreamID,
			ExecutorID:      "executor-1",
			AssignmentEpoch: diagnostics.AssignmentEpoch,
		},
	); err != nil {
		t.Fatal(err)
	}
	return &acquisitionFixture{
		controller: controller, dispatch: dispatch,
		controllerID: diagnostics.DatabaseID, assignmentEpoch: diagnostics.AssignmentEpoch,
		claimStreamID: journalDiagnostics.ClaimStreamID,
		journal:       journal, journalRoot: journalRoot,
	}
}

func clearAcquisitionFleetRevisions(fleet *planner.Fleet) {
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

type recordingControllerClient struct {
	mu                 sync.Mutex
	service            *attemptdispatch.Service
	failAfterClaim     bool
	failAfterReconcile bool
	requests           []attemptdispatch.ClaimRequest
	reconcileRequests  []attemptdispatch.ClaimRequest
}

func (c *recordingControllerClient) ReconcileClaim(
	ctx context.Context,
	request attemptdispatch.ClaimRequest,
) (attemptdispatch.ClaimReconcileResult, error) {
	c.mu.Lock()
	c.reconcileRequests = append(c.reconcileRequests, request)
	c.mu.Unlock()
	result, err := c.service.ReconcileClaim(ctx, request)
	if err != nil {
		return attemptdispatch.ClaimReconcileResult{}, err
	}
	if c.failAfterReconcile {
		return attemptdispatch.ClaimReconcileResult{}, errResponseLost
	}
	return result, nil
}

func (c *recordingControllerClient) ClaimNext(
	ctx context.Context,
	request attemptdispatch.ClaimRequest,
) (attemptdispatch.ClaimResult, error) {
	c.mu.Lock()
	c.requests = append(c.requests, request)
	c.mu.Unlock()
	result, err := c.service.ClaimNext(ctx, request)
	if err != nil {
		return attemptdispatch.ClaimResult{}, err
	}
	if c.failAfterClaim {
		return attemptdispatch.ClaimResult{}, errResponseLost
	}
	return result, nil
}

type staticControllerClient struct {
	result          attemptdispatch.ClaimResult
	reconcileResult attemptdispatch.ClaimReconcileResult
}

type failingControllerClient struct {
	err error
}

type cancelingJournal struct {
	cancel context.CancelFunc
}

type resolutionFailingJournal struct {
	Journal
	err error
}

func (j *resolutionFailingJournal) ResolveAssignmentClaim(
	context.Context,
	controllerstore.AttemptClaimResolution,
) (executor.ResolveAssignmentClaimResult, error) {
	return executor.ResolveAssignmentClaimResult{}, j.err
}

func (j *cancelingJournal) PrepareAssignmentClaim(
	context.Context,
	controllerstore.AssignmentEpochIdentity,
	time.Duration,
) (executor.PrepareAssignmentClaimResult, error) {
	j.cancel()
	return executor.PrepareAssignmentClaimResult{
		Claim: executor.AssignmentClaim{
			ClaimID:         "claim-aaaaaaaaaaaaaaaaaaaaaaaa",
			HolderID:        "executor-1",
			ControllerID:    "00000000000000000000000000000000",
			AssignmentEpoch: "0000000000000000000000000000000000000000000000000000000000000000",
			StreamID:        "00000000000000000000000000000000",
			Sequence:        1,
			LeaseDuration:   5 * time.Minute,
			PreparedAt:      time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC),
		},
		Created: true,
	}, nil
}

func (*cancelingJournal) AdmitClaimedAssignment(
	context.Context,
	attemptdispatch.AssignmentSnapshot,
) (executor.AdmissionResult, error) {
	return executor.AdmissionResult{}, errors.New("must not be called")
}

func (*cancelingJournal) ResolveAssignmentClaim(
	context.Context,
	controllerstore.AttemptClaimResolution,
) (executor.ResolveAssignmentClaimResult, error) {
	return executor.ResolveAssignmentClaimResult{}, errors.New("must not be called")
}

func (*cancelingJournal) RetireAssignmentClaim(
	context.Context,
	controllerstore.RetiredClaimReceipt,
) (executor.RetireAssignmentClaimResult, error) {
	return executor.RetireAssignmentClaimResult{}, errors.New("must not be called")
}

func (c *failingControllerClient) ClaimNext(
	context.Context,
	attemptdispatch.ClaimRequest,
) (attemptdispatch.ClaimResult, error) {
	return attemptdispatch.ClaimResult{}, c.err
}

func (c *failingControllerClient) ReconcileClaim(
	context.Context,
	attemptdispatch.ClaimRequest,
) (attemptdispatch.ClaimReconcileResult, error) {
	return attemptdispatch.ClaimReconcileResult{}, c.err
}

func (c *staticControllerClient) ClaimNext(
	context.Context,
	attemptdispatch.ClaimRequest,
) (attemptdispatch.ClaimResult, error) {
	return c.result, nil
}

func (c *staticControllerClient) ReconcileClaim(
	context.Context,
	attemptdispatch.ClaimRequest,
) (attemptdispatch.ClaimReconcileResult, error) {
	return c.reconcileResult, nil
}
