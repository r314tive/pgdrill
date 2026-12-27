package heartbeatdelivery

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/application/heartbeatintake"
	"github.com/r314tive/pgdrill/internal/application/inventory"
	"github.com/r314tive/pgdrill/internal/application/runadmission"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
	"github.com/r314tive/pgdrill/internal/planner"
)

func TestServiceDeliversPendingHeartbeatAndRecordsReceipt(t *testing.T) {
	fixture := newIntegrationFixture(t)
	prepared, err := fixture.journal.PrepareHeartbeat(context.Background(), fixture.claimID)
	if err != nil {
		t.Fatal(err)
	}
	client := &localControllerClient{service: fixture.intake, principal: "executor-1"}
	service, err := New(fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.DeliverPending(context.Background(), fixture.claimID)
	if err != nil {
		t.Fatal(err)
	}
	if !result.ControllerCreated || !result.AcknowledgementCreated ||
		result.Heartbeat.HeartbeatID != prepared.Heartbeat.HeartbeatID ||
		result.Heartbeat.Receipt == nil || client.calls != 1 {
		t.Fatalf("DeliverPending() = %+v, controller calls=%d", result, client.calls)
	}
	if _, found, err := fixture.journal.PendingHeartbeat(
		context.Background(), fixture.claimID,
	); err != nil || found {
		t.Fatalf("PendingHeartbeat() found=%v, err=%v", found, err)
	}
	assignment, found, err := fixture.journal.Assignment(context.Background(), fixture.claimID)
	if err != nil || !found || !assignment.KnownExpiresAt.Equal(result.Heartbeat.Receipt.RenewedExpiresAt) ||
		result.Heartbeat.Receipt.RenewalDuration != assignment.InitialExpiresAt.Sub(assignment.IssuedAt) ||
		result.Heartbeat.Receipt.RenewalDuration != 5*time.Minute {
		t.Fatalf("Assignment() = %+v, found=%v, err=%v", assignment, found, err)
	}
	if err := fixture.journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := fixture.controller.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}

	if _, err := service.DeliverPending(
		context.Background(), fixture.claimID,
	); !errors.Is(err, ErrPendingHeartbeatNotFound) {
		t.Fatalf("second DeliverPending() error = %v", err)
	}
	if client.calls != 1 {
		t.Fatalf("controller calls after no-op retry = %d, want 1", client.calls)
	}
}

func TestServiceRetriesExactHeartbeatAfterControllerResponseLoss(t *testing.T) {
	fixture := newIntegrationFixture(t)
	prepared, err := fixture.journal.PrepareHeartbeat(context.Background(), fixture.claimID)
	if err != nil {
		t.Fatal(err)
	}
	wantLoss := errors.New("controller response lost")
	client := &localControllerClient{
		service: fixture.intake, principal: "executor-1", failAfterAccept: wantLoss,
	}
	service, err := New(fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := service.DeliverPending(
		context.Background(), fixture.claimID,
	); !errors.Is(err, wantLoss) {
		t.Fatalf("first DeliverPending() error = %v, want %v", err, wantLoss)
	}
	pending, found, err := fixture.journal.PendingHeartbeat(context.Background(), fixture.claimID)
	if err != nil || !found || pending.HeartbeatID != prepared.Heartbeat.HeartbeatID ||
		pending.Sequence != prepared.Heartbeat.Sequence {
		t.Fatalf("pending after response loss = %+v, found=%v, err=%v", pending, found, err)
	}
	if err := fixture.journal.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := executor.Open(
		context.Background(), fixture.journalRoot, executor.Config{ExecutorID: "executor-1"},
	)
	if err != nil {
		t.Fatal(err)
	}
	fixture.journal = reopened
	t.Cleanup(func() { _ = reopened.Close() })
	service, err = New(reopened, client)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.DeliverPending(context.Background(), fixture.claimID)
	if err != nil {
		t.Fatal(err)
	}
	if result.ControllerCreated || !result.AcknowledgementCreated || client.calls != 2 ||
		len(client.requests) != 2 || !reflect.DeepEqual(client.requests[0], client.requests[1]) {
		t.Fatalf("retry result = %+v, calls=%d, requests=%+v", result, client.calls, client.requests)
	}
	if result.Heartbeat.HeartbeatID != prepared.Heartbeat.HeartbeatID || result.Heartbeat.Receipt == nil {
		t.Fatalf("acknowledged heartbeat = %+v", result.Heartbeat)
	}
	if err := fixture.journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := fixture.controller.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestServiceDeliversSamePendingHeartbeatAfterExecutorRestart(t *testing.T) {
	fixture := newIntegrationFixture(t)
	prepared, err := fixture.journal.PrepareHeartbeat(context.Background(), fixture.claimID)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.journal.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := executor.Open(
		context.Background(), fixture.journalRoot, executor.Config{ExecutorID: "executor-1"},
	)
	if err != nil {
		t.Fatal(err)
	}
	fixture.journal = reopened
	t.Cleanup(func() { _ = reopened.Close() })
	client := &localControllerClient{service: fixture.intake, principal: "executor-1"}
	service, err := New(reopened, client)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.DeliverPending(context.Background(), fixture.claimID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Heartbeat.HeartbeatID != prepared.Heartbeat.HeartbeatID ||
		result.Heartbeat.Sequence != prepared.Heartbeat.Sequence ||
		!result.ControllerCreated || !result.AcknowledgementCreated {
		t.Fatalf("DeliverPending() after restart = %+v", result)
	}
}

func TestServiceLeavesPendingRequestAfterControllerRejection(t *testing.T) {
	fixture := newIntegrationFixture(t)
	prepared, err := fixture.journal.PrepareHeartbeat(context.Background(), fixture.claimID)
	if err != nil {
		t.Fatal(err)
	}
	client := &localControllerClient{service: fixture.intake, principal: "executor-2"}
	service, err := New(fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := service.DeliverPending(
		context.Background(), fixture.claimID,
	); !errors.Is(err, executorprincipal.ErrLeaseHolderMismatch) {
		t.Fatalf("DeliverPending() error = %v", err)
	}
	pending, found, err := fixture.journal.PendingHeartbeat(context.Background(), fixture.claimID)
	if err != nil || !found || pending.HeartbeatID != prepared.Heartbeat.HeartbeatID {
		t.Fatalf("pending after rejection = %+v, found=%v, err=%v", pending, found, err)
	}
}

func TestServiceLeavesPendingRequestAfterInvalidReceipt(t *testing.T) {
	fixture := newIntegrationFixture(t)
	prepared, err := fixture.journal.PrepareHeartbeat(context.Background(), fixture.claimID)
	if err != nil {
		t.Fatal(err)
	}
	client := controllerClientFunc(func(
		context.Context,
		heartbeatintake.Request,
	) (controllerstore.AttemptHeartbeatResult, error) {
		return controllerstore.AttemptHeartbeatResult{Created: true}, nil
	})
	service, err := New(fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := service.DeliverPending(context.Background(), fixture.claimID); err == nil {
		t.Fatal("DeliverPending() accepted an invalid receipt")
	}
	pending, found, err := fixture.journal.PendingHeartbeat(context.Background(), fixture.claimID)
	if err != nil || !found || pending.HeartbeatID != prepared.Heartbeat.HeartbeatID {
		t.Fatalf("pending after invalid receipt = %+v, found=%v, err=%v", pending, found, err)
	}
}

func TestConcurrentDeliveryConvergesOnOneControllerAndJournalCommit(t *testing.T) {
	fixture := newIntegrationFixture(t)
	prepared, err := fixture.journal.PrepareHeartbeat(context.Background(), fixture.claimID)
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{}, 2)
	release := make(chan struct{})
	client := &barrierControllerClient{
		service: fixture.intake, principal: "executor-1", ready: ready, release: release,
	}
	service, err := New(fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		result Result
		err    error
	}
	outcomes := make(chan outcome, 2)
	for range 2 {
		go func() {
			result, err := service.DeliverPending(context.Background(), fixture.claimID)
			outcomes <- outcome{result: result, err: err}
		}()
	}
	<-ready
	<-ready
	close(release)

	controllerCommits := 0
	journalCommits := 0
	for range 2 {
		outcome := <-outcomes
		if outcome.err != nil {
			t.Fatal(outcome.err)
		}
		if outcome.result.Heartbeat.HeartbeatID != prepared.Heartbeat.HeartbeatID {
			t.Fatalf("concurrent heartbeat = %+v", outcome.result.Heartbeat)
		}
		if outcome.result.ControllerCreated {
			controllerCommits++
		}
		if outcome.result.AcknowledgementCreated {
			journalCommits++
		}
	}
	if controllerCommits != 1 || journalCommits != 1 {
		t.Fatalf(
			"concurrent commits: controller=%d journal=%d, want 1 each",
			controllerCommits,
			journalCommits,
		)
	}
	if err := fixture.controller.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := fixture.journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestServiceValidatesDependenciesContextAndJournalErrors(t *testing.T) {
	client := controllerClientFunc(func(
		context.Context,
		heartbeatintake.Request,
	) (controllerstore.AttemptHeartbeatResult, error) {
		return controllerstore.AttemptHeartbeatResult{}, nil
	})
	journal := &stubJournal{}
	if _, err := New(nil, client); err == nil {
		t.Fatal("New(nil journal) succeeded")
	}
	if _, err := New(journal, nil); err == nil {
		t.Fatal("New(nil controller) succeeded")
	}
	service, err := New(journal, client)
	if err != nil {
		t.Fatal(err)
	}
	var nilContext context.Context
	if _, err := service.DeliverPending(nilContext, "claim"); err == nil {
		t.Fatal("DeliverPending(nil context) succeeded")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.DeliverPending(canceled, "claim"); !errors.Is(err, context.Canceled) {
		t.Fatalf("DeliverPending(canceled) error = %v", err)
	}
	if journal.pendingCalls != 0 {
		t.Fatalf("journal calls after rejected contexts = %d", journal.pendingCalls)
	}
	lateCanceled, lateCancel := context.WithCancel(context.Background())
	lateJournal := &stubJournal{found: true, afterPending: lateCancel}
	controllerCalls := 0
	lateClient := controllerClientFunc(func(
		context.Context,
		heartbeatintake.Request,
	) (controllerstore.AttemptHeartbeatResult, error) {
		controllerCalls++
		return controllerstore.AttemptHeartbeatResult{}, nil
	})
	lateService, err := New(lateJournal, lateClient)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lateService.DeliverPending(
		lateCanceled, "claim",
	); !errors.Is(err, context.Canceled) {
		t.Fatalf("DeliverPending(canceled after read) error = %v", err)
	}
	if controllerCalls != 0 {
		t.Fatalf("controller calls after late cancellation = %d", controllerCalls)
	}

	wantJournal := errors.New("journal failed")
	journal.err = wantJournal
	if _, err := service.DeliverPending(
		context.Background(), "claim",
	); !errors.Is(err, wantJournal) {
		t.Fatalf("DeliverPending(journal failure) error = %v", err)
	}
	var nilService *Service
	if _, err := nilService.DeliverPending(context.Background(), "claim"); err == nil {
		t.Fatal("nil Service.DeliverPending() succeeded")
	}
}

type integrationFixture struct {
	controller  *controllerstore.Store
	intake      *heartbeatintake.Service
	journal     *executor.Journal
	journalRoot string
	claimID     string
}

func newIntegrationFixture(t *testing.T) *integrationFixture {
	t.Helper()
	controller, err := controllerstore.Open(
		context.Background(), filepath.Join(t.TempDir(), "controller"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controller.Close() })
	inventoryService, err := inventory.New(controller)
	if err != nil {
		t.Fatal(err)
	}
	fleet, err := planner.LoadFile(filepath.Join("..", "..", "planner", "testdata", "fleet.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	clearFleetRevisions(&fleet)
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
	dispatch, err := attemptdispatch.New(controller)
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
	epoch, err := controller.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	const claimID = "claim-aaaaaaaaaaaaaaaaaaaaaaaa"
	const streamID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if _, err := controller.EnrollClaimStream(
		context.Background(), "test-operator", "test executor enrollment",
		controllerstore.ClaimStreamIdentity{
			StreamID: streamID, ExecutorID: "executor-1", AssignmentEpoch: epoch.EpochID,
		},
	); err != nil {
		t.Fatal(err)
	}
	claimed, err := dispatch.ClaimNext(context.Background(), attemptdispatch.ClaimRequest{
		ClaimID:         claimID,
		StreamID:        streamID,
		Sequence:        1,
		ExecutorID:      "executor-1",
		AssignmentEpoch: epoch.EpochID,
		LeaseDuration:   5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	assignmentSnapshot, err := attemptdispatch.SnapshotAssignment(claimed.Assignment)
	if err != nil {
		t.Fatal(err)
	}
	journalRoot := filepath.Join(t.TempDir(), "executor")
	journal, err := executor.Open(
		context.Background(), journalRoot, executor.Config{ExecutorID: "executor-1"},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	if _, err := journal.AdmitAssignment(context.Background(), assignmentSnapshot); err != nil {
		t.Fatal(err)
	}
	intake, err := heartbeatintake.New(controller)
	if err != nil {
		t.Fatal(err)
	}
	return &integrationFixture{
		controller: controller, intake: intake, journal: journal,
		journalRoot: journalRoot, claimID: claimID,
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

type localControllerClient struct {
	service         *heartbeatintake.Service
	principal       string
	failAfterAccept error
	calls           int
	requests        []heartbeatintake.Request
}

type barrierControllerClient struct {
	service   *heartbeatintake.Service
	principal string
	ready     chan<- struct{}
	release   <-chan struct{}
}

func (c *barrierControllerClient) AcceptHeartbeat(
	ctx context.Context,
	request heartbeatintake.Request,
) (controllerstore.AttemptHeartbeatResult, error) {
	c.ready <- struct{}{}
	select {
	case <-ctx.Done():
		return controllerstore.AttemptHeartbeatResult{}, ctx.Err()
	case <-c.release:
	}
	return c.service.Accept(ctx, c.principal, request)
}

func (c *localControllerClient) AcceptHeartbeat(
	ctx context.Context,
	request heartbeatintake.Request,
) (controllerstore.AttemptHeartbeatResult, error) {
	c.calls++
	c.requests = append(c.requests, request)
	result, err := c.service.Accept(ctx, c.principal, request)
	if err != nil {
		return controllerstore.AttemptHeartbeatResult{}, err
	}
	if c.failAfterAccept != nil {
		err := c.failAfterAccept
		c.failAfterAccept = nil
		return controllerstore.AttemptHeartbeatResult{}, err
	}
	return result, nil
}

type controllerClientFunc func(
	context.Context,
	heartbeatintake.Request,
) (controllerstore.AttemptHeartbeatResult, error)

func (f controllerClientFunc) AcceptHeartbeat(
	ctx context.Context,
	request heartbeatintake.Request,
) (controllerstore.AttemptHeartbeatResult, error) {
	return f(ctx, request)
}

type stubJournal struct {
	pendingCalls int
	err          error
	found        bool
	afterPending func()
}

func (j *stubJournal) PendingHeartbeat(
	context.Context,
	string,
) (executor.Heartbeat, bool, error) {
	j.pendingCalls++
	if j.afterPending != nil {
		j.afterPending()
	}
	return executor.Heartbeat{}, j.found, j.err
}

func (*stubJournal) AcknowledgeHeartbeat(
	context.Context,
	controllerstore.AttemptHeartbeatReceipt,
) (executor.AcknowledgeHeartbeatResult, error) {
	return executor.AcknowledgeHeartbeatResult{}, nil
}
