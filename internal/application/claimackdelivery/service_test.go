package claimackdelivery

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/claimackintake"
	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
)

func TestServiceDeliversPendingAcknowledgementAndRecordsReceipt(t *testing.T) {
	fixture := newDeliveryFixture(t)
	client := &localControllerClient{
		service: fixture.intake, principal: "executor-1",
	}
	service, err := New(fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.DeliverPending(context.Background(), fixture.claimID)
	if err != nil {
		t.Fatal(err)
	}
	if !result.ControllerCreated || !result.ReceiptCreated ||
		result.Acknowledgement.Request != fixture.request ||
		result.Acknowledgement.Receipt == nil || client.calls != 1 {
		t.Fatalf("DeliverPending() = %+v, controller calls=%d", result, client.calls)
	}
	if _, found, err := fixture.journal.PendingClaimOutcomeAcknowledgement(
		context.Background(), fixture.claimID,
	); err != nil || found {
		t.Fatalf("pending acknowledgement found=%v, err=%v", found, err)
	}
	if _, err := service.DeliverPending(
		context.Background(), fixture.claimID,
	); !errors.Is(err, ErrPendingAcknowledgementNotFound) {
		t.Fatalf("second DeliverPending() error = %v", err)
	}
	if client.calls != 1 {
		t.Fatalf("controller calls after no pending request = %d", client.calls)
	}
	if err := fixture.controller.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := fixture.journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestServiceRetriesExactAcknowledgementAfterControllerResponseLoss(t *testing.T) {
	fixture := newDeliveryFixture(t)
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
		t.Fatalf("first DeliverPending() error = %v", err)
	}
	pending, found, err := fixture.journal.PendingClaimOutcomeAcknowledgement(
		context.Background(), fixture.claimID,
	)
	if err != nil || !found || pending.Request != fixture.request {
		t.Fatalf("pending after response loss = %+v, found=%v, err=%v", pending, found, err)
	}
	if err := fixture.journal.Close(); err != nil {
		t.Fatal(err)
	}
	fixture.journal, err = executor.Open(
		context.Background(), fixture.journalRoot,
		executor.Config{ExecutorID: "executor-1"},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fixture.journal.Close() })
	service, err = New(fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.DeliverPending(context.Background(), fixture.claimID)
	if err != nil {
		t.Fatal(err)
	}
	if result.ControllerCreated || !result.ReceiptCreated || client.calls != 2 ||
		len(client.requests) != 2 || client.requests[0] != client.requests[1] ||
		result.Acknowledgement.Receipt == nil {
		t.Fatalf("retry result = %+v, calls=%d, requests=%+v", result, client.calls, client.requests)
	}
}

func TestServiceLeavesRequestPendingAfterPrincipalRejection(t *testing.T) {
	fixture := newDeliveryFixture(t)
	client := &localControllerClient{
		service: fixture.intake, principal: "executor-2",
	}
	service, err := New(fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.DeliverPending(
		context.Background(), fixture.claimID,
	); !errors.Is(err, executorprincipal.ErrHolderMismatch) {
		t.Fatalf("DeliverPending() error = %v", err)
	}
	pending, found, err := fixture.journal.PendingClaimOutcomeAcknowledgement(
		context.Background(), fixture.claimID,
	)
	if err != nil || !found || pending.Request != fixture.request {
		t.Fatalf("pending after rejection = %+v, found=%v, err=%v", pending, found, err)
	}
}

func TestServiceLeavesRequestPendingAfterInvalidReceipt(t *testing.T) {
	fixture := newDeliveryFixture(t)
	client := controllerClientFunc(func(
		context.Context,
		controllerstore.ClaimOutcomeAcknowledgement,
	) (controllerstore.ClaimOutcomeAcknowledgementResult, error) {
		return controllerstore.ClaimOutcomeAcknowledgementResult{Created: true}, nil
	})
	service, err := New(fixture.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.DeliverPending(context.Background(), fixture.claimID); err == nil {
		t.Fatal("DeliverPending() accepted an invalid receipt")
	}
	pending, found, err := fixture.journal.PendingClaimOutcomeAcknowledgement(
		context.Background(), fixture.claimID,
	)
	if err != nil || !found || pending.Request != fixture.request {
		t.Fatalf("pending after invalid receipt = %+v, found=%v, err=%v", pending, found, err)
	}
}

func TestConcurrentDeliveryConvergesOnOneCommitPerStore(t *testing.T) {
	fixture := newDeliveryFixture(t)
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
	receiptCommits := 0
	for range 2 {
		outcome := <-outcomes
		if outcome.err != nil {
			t.Fatal(outcome.err)
		}
		if outcome.result.ControllerCreated {
			controllerCommits++
		}
		if outcome.result.ReceiptCreated {
			receiptCommits++
		}
	}
	if controllerCommits != 1 || receiptCommits != 1 {
		t.Fatalf("commit counts controller=%d receipt=%d", controllerCommits, receiptCommits)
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
		controllerstore.ClaimOutcomeAcknowledgement,
	) (controllerstore.ClaimOutcomeAcknowledgementResult, error) {
		return controllerstore.ClaimOutcomeAcknowledgementResult{}, nil
	})
	journal := &stubJournal{}
	if _, err := New(nil, client); err == nil {
		t.Fatal("New(nil journal) error = nil")
	}
	if _, err := New(journal, nil); err == nil {
		t.Fatal("New(nil controller) error = nil")
	}
	service, err := New(journal, client)
	if err != nil {
		t.Fatal(err)
	}
	var nilContext context.Context
	if _, err := service.DeliverPending(nilContext, "claim"); err == nil {
		t.Fatal("DeliverPending(nil context) error = nil")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.DeliverPending(canceled, "claim"); !errors.Is(err, context.Canceled) {
		t.Fatalf("DeliverPending(canceled) error = %v", err)
	}
	lateCanceled, lateCancel := context.WithCancel(context.Background())
	lateJournal := &stubJournal{
		found: true,
		pending: executor.ClaimOutcomeAcknowledgement{
			Request: controllerstore.ClaimOutcomeAcknowledgement{},
		},
		afterPending: lateCancel,
	}
	controllerCalls := 0
	lateClient := controllerClientFunc(func(
		context.Context,
		controllerstore.ClaimOutcomeAcknowledgement,
	) (controllerstore.ClaimOutcomeAcknowledgementResult, error) {
		controllerCalls++
		return controllerstore.ClaimOutcomeAcknowledgementResult{}, nil
	})
	lateService, err := New(lateJournal, lateClient)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lateService.DeliverPending(
		lateCanceled, "claim",
	); !errors.Is(err, context.Canceled) {
		t.Fatalf("late cancellation error = %v", err)
	}
	if controllerCalls != 0 {
		t.Fatalf("controller calls after cancellation = %d", controllerCalls)
	}
	wantJournal := errors.New("journal failed")
	journal.err = wantJournal
	if _, err := service.DeliverPending(
		context.Background(), "claim",
	); !errors.Is(err, wantJournal) {
		t.Fatalf("journal failure error = %v", err)
	}
	var nilService *Service
	if _, err := nilService.DeliverPending(context.Background(), "claim"); err == nil {
		t.Fatal("nil Service.DeliverPending() error = nil")
	}
}

type deliveryFixture struct {
	controller     *controllerstore.Store
	controllerRoot string
	intake         *claimackintake.Service
	journal        *executor.Journal
	journalRoot    string
	claimID        string
	request        controllerstore.ClaimOutcomeAcknowledgement
}

func newDeliveryFixture(t *testing.T) *deliveryFixture {
	return newDeliveryFixtureBeforeClaim(t, nil)
}

func newDeliveryFixtureBeforeClaim(t *testing.T, beforeClaim func(*controllerstore.Store)) *deliveryFixture {
	t.Helper()
	controllerRoot := filepath.Join(t.TempDir(), "controller")
	controller, err := controllerstore.Open(
		context.Background(), controllerRoot,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controller.Close() })
	if beforeClaim != nil {
		beforeClaim(controller)
	}
	epoch, err := controller.CurrentAssignmentEpoch(context.Background())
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
	diagnostics, err := journal.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := controller.EnrollClaimStream(
		context.Background(), "operator-1", "executor enrollment",
		controllerstore.ClaimStreamIdentity{
			StreamID:        diagnostics.ClaimStreamID,
			ExecutorID:      "executor-1",
			AssignmentEpoch: epoch.EpochID,
		},
	); err != nil {
		t.Fatal(err)
	}
	prepared, err := journal.PrepareAssignmentClaim(
		context.Background(), epoch.Identity(), 5*time.Minute,
	)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := controller.ReconcileAttemptClaim(
		context.Background(), controllerstore.ClaimRequest{
			ClaimID:         prepared.Claim.ClaimID,
			StreamID:        prepared.Claim.StreamID,
			Sequence:        prepared.Claim.Sequence,
			HolderID:        prepared.Claim.HolderID,
			AssignmentEpoch: prepared.Claim.AssignmentEpoch,
			LeaseDuration:   prepared.Claim.LeaseDuration,
		},
	)
	if err != nil || resolved.Resolution == nil {
		t.Fatalf("ReconcileAttemptClaim() = %+v, err=%v", resolved, err)
	}
	if _, err := journal.ResolveAssignmentClaim(
		context.Background(), *resolved.Resolution,
	); err != nil {
		t.Fatal(err)
	}
	acknowledgement, err := journal.PrepareClaimOutcomeAcknowledgement(
		context.Background(), prepared.Claim.ClaimID,
	)
	if err != nil {
		t.Fatal(err)
	}
	intake, err := claimackintake.New(controller)
	if err != nil {
		t.Fatal(err)
	}
	return &deliveryFixture{
		controller: controller, intake: intake, journal: journal,
		controllerRoot: controllerRoot,
		journalRoot:    journalRoot, claimID: prepared.Claim.ClaimID,
		request: acknowledgement.Acknowledgement.Request,
	}
}

type localControllerClient struct {
	service         *claimackintake.Service
	principal       string
	failAfterAccept error
	calls           int
	requests        []controllerstore.ClaimOutcomeAcknowledgement
}

func (c *localControllerClient) AcceptClaimOutcomeAcknowledgement(
	ctx context.Context,
	request controllerstore.ClaimOutcomeAcknowledgement,
) (controllerstore.ClaimOutcomeAcknowledgementResult, error) {
	c.calls++
	c.requests = append(c.requests, request)
	result, err := c.service.Accept(ctx, c.principal, request)
	if err != nil {
		return controllerstore.ClaimOutcomeAcknowledgementResult{}, err
	}
	if c.failAfterAccept != nil {
		err := c.failAfterAccept
		c.failAfterAccept = nil
		return controllerstore.ClaimOutcomeAcknowledgementResult{}, err
	}
	return result, nil
}

type barrierControllerClient struct {
	service   *claimackintake.Service
	principal string
	ready     chan<- struct{}
	release   <-chan struct{}
}

func (c *barrierControllerClient) AcceptClaimOutcomeAcknowledgement(
	ctx context.Context,
	request controllerstore.ClaimOutcomeAcknowledgement,
) (controllerstore.ClaimOutcomeAcknowledgementResult, error) {
	c.ready <- struct{}{}
	select {
	case <-ctx.Done():
		return controllerstore.ClaimOutcomeAcknowledgementResult{}, ctx.Err()
	case <-c.release:
	}
	return c.service.Accept(ctx, c.principal, request)
}

type controllerClientFunc func(
	context.Context,
	controllerstore.ClaimOutcomeAcknowledgement,
) (controllerstore.ClaimOutcomeAcknowledgementResult, error)

func (f controllerClientFunc) AcceptClaimOutcomeAcknowledgement(
	ctx context.Context,
	request controllerstore.ClaimOutcomeAcknowledgement,
) (controllerstore.ClaimOutcomeAcknowledgementResult, error) {
	return f(ctx, request)
}

type stubJournal struct {
	pending      executor.ClaimOutcomeAcknowledgement
	found        bool
	err          error
	afterPending func()
}

func (j *stubJournal) PendingClaimOutcomeAcknowledgement(
	context.Context,
	string,
) (executor.ClaimOutcomeAcknowledgement, bool, error) {
	if j.afterPending != nil {
		j.afterPending()
	}
	return j.pending, j.found, j.err
}

func (j *stubJournal) AcknowledgeClaimOutcome(
	context.Context,
	controllerstore.ClaimOutcomeAcknowledgementReceipt,
) (executor.AcknowledgeClaimOutcomeResult, error) {
	return executor.AcknowledgeClaimOutcomeResult{}, nil
}

func (j *stubJournal) RetireClaimOutcomeAcknowledgement(
	context.Context,
	controllerstore.RetiredClaimAcknowledgementReceipt,
) (executor.AcknowledgeClaimOutcomeResult, error) {
	return executor.AcknowledgeClaimOutcomeResult{}, nil
}

func (j *stubJournal) MarkClaimOutcomeUnavailable(
	context.Context,
	controllerstore.UnavailableClaimAcknowledgementReceipt,
) (executor.AcknowledgeClaimOutcomeResult, error) {
	return executor.AcknowledgeClaimOutcomeResult{}, nil
}
