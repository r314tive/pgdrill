package executorlocal

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/assignmentacquire"
	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/executorsupervisor"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
)

func TestOwnerAcquiresSubsequentAttemptWithoutReplacingJournal(t *testing.T) {
	ctx := context.Background()
	fixture := localFixture(t, time.Minute, false)
	first := openFixture(t, fixture.options)
	before, err := first.journal.Diagnostics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.AcquireOne(ctx, time.Minute); !errors.Is(err, executorsupervisor.ErrWorkerCapacity) {
		t.Fatalf("capacity not enforced: %v", err)
	}
	if _, err := first.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := first.AcquireOne(ctx, time.Minute); !errors.Is(err, ErrSessionUsed) {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := controllerstore.OpenExisting(ctx, fixture.options.ControllerDir)
	if err != nil {
		t.Fatal(err)
	}
	dispatch, err := attemptdispatch.New(store)
	if err != nil {
		t.Fatal(err)
	}
	const secondAttempt = "attempt-bbbbbbbbbbbbbbbbbbbbbbbb"
	if _, err := dispatch.Create(ctx, attemptdispatch.CreateRequest{RunID: fixture.assignment.Attempt.RunID, AttemptID: secondAttempt, ActorID: "operator", Reason: "next local batch"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	second := openFixture(t, fixture.options)
	acquired, err := second.AcquireOne(ctx, time.Minute)
	if err != nil || !acquired.AdmissionCreated || acquired.Assignment.AttemptID != secondAttempt || acquired.Claim.Sequence != 2 {
		t.Fatalf("next acquisition: %+v err=%v", acquired, err)
	}
	if _, err := second.Run(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := second.journal.Diagnostics(ctx)
	if err != nil || after.JournalID != before.JournalID || after.ClaimStreamID != before.ClaimStreamID || after.AssignmentCount != 2 || after.LastClaimSequence != 2 {
		t.Fatalf("journal replaced or lost prior work: %+v err=%v", after, err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	third := openFixture(t, fixture.options)
	empty, err := third.AcquireOne(ctx, time.Minute)
	if err != nil || !empty.QueueEmpty || empty.Claim.Sequence != 3 || empty.Resolution == nil {
		t.Fatalf("empty queue: %+v err=%v", empty, err)
	}
	if result, err := third.Run(ctx); err != nil || result.Active != 0 || result.Inactive != 2 {
		t.Fatalf("empty batch repeated execution: %+v err=%v", result, err)
	}
	if err := third.controller.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	if err := third.journal.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerReconcilesFrozenRequestAfterResponseLoss(t *testing.T) {
	ctx := context.Background()
	fixture := localFixture(t, time.Minute, false)
	owner := openFixture(t, fixture.options)
	if _, err := owner.reconcileStartup(ctx); err != nil {
		t.Fatal(err)
	}
	epoch, err := owner.controller.CurrentAssignmentEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := errors.New("response lost")
	client := &lostClaimResponse{dispatch: owner.dispatch, failure: want}
	service, err := assignmentacquire.New(assignmentacquire.Config{ControllerID: epoch.DatabaseID, AssignmentEpoch: epoch.EpochID}, owner.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.AcquireOne(ctx, time.Minute); !errors.Is(err, want) {
		t.Fatal(err)
	}
	pending, found, err := owner.journal.PendingAssignmentClaim(ctx)
	if err != nil || !found {
		t.Fatalf("request not retained: %v", err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openFixture(t, fixture.options)
	result, err := reopened.AcquireOne(ctx, 0)
	if err != nil || !result.Reconciled || result.Claim != pending || result.Resolution == nil {
		t.Fatalf("lost response was not reconciled: %+v err=%v", result, err)
	}
	diagnostics, err := reopened.journal.Diagnostics(ctx)
	if err != nil || diagnostics.LastClaimSequence != pending.Sequence || diagnostics.StartupPhase != "unresolved" {
		t.Fatalf("request replay advanced sequence: %+v err=%v", diagnostics, err)
	}
}

type lostClaimResponse struct {
	dispatch      *attemptdispatch.Service
	failure       error
	controllerErr error
	created       bool
}

func (c *lostClaimResponse) ClaimNext(ctx context.Context, request attemptdispatch.ClaimRequest) (attemptdispatch.ClaimResult, error) {
	result, err := c.dispatch.ClaimNext(ctx, request)
	c.controllerErr, c.created = err, result.Created
	return attemptdispatch.ClaimResult{}, c.failure
}
func (c *lostClaimResponse) ReconcileClaim(ctx context.Context, request attemptdispatch.ClaimRequest) (attemptdispatch.ClaimReconcileResult, error) {
	return c.dispatch.ReconcileClaim(ctx, request)
}

func TestOwnerAcquisitionRejectsClosedAndCanceledCalls(t *testing.T) {
	fixture := localFixture(t, time.Minute, false)
	owner := openFixture(t, fixture.options)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := owner.AcquireOne(ctx, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	//lint:ignore SA1012 Verify explicit rejection of a missing context.
	if _, err := owner.AcquireOne(nil, time.Minute); err == nil {
		t.Fatal("nil context accepted")
	}
	if _, err := owner.AcquireOne(context.Background(), 0); err == nil {
		t.Fatal("zero lease accepted")
	}
	if owner.used || owner.running {
		t.Fatal("invalid acquisition consumed owner")
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.AcquireOne(context.Background(), time.Minute); !errors.Is(err, ErrSessionUsed) {
		t.Fatal(err)
	}
	var absent *Owner
	if _, err := absent.AcquireOne(context.Background(), time.Minute); err == nil {
		t.Fatal("nil owner accepted")
	}
}

func TestOwnerAdmitsAssignmentAfterControllerResponseLoss(t *testing.T) {
	ctx := context.Background()
	fixture := localFixture(t, time.Minute, false)
	owner := openFixture(t, fixture.options)
	if _, err := owner.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	owner = openFixture(t, fixture.options)
	const next = "attempt-bbbbbbbbbbbbbbbbbbbbbbbb"
	if _, err := owner.dispatch.Create(ctx, attemptdispatch.CreateRequest{RunID: fixture.assignment.Attempt.RunID, AttemptID: next, ActorID: "operator", Reason: "response loss test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.reconcileStartup(ctx); err != nil {
		t.Fatal(err)
	}
	epoch, err := owner.controller.CurrentAssignmentEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	client := &lostClaimResponse{dispatch: owner.dispatch, failure: errors.New("response lost")}
	service, err := assignmentacquire.New(assignmentacquire.Config{ControllerID: epoch.DatabaseID, AssignmentEpoch: epoch.EpochID}, owner.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.AcquireOne(ctx, time.Minute); !errors.Is(err, client.failure) || client.controllerErr != nil || !client.created {
		t.Fatalf("controller did not grant the lost assignment: err=%v controller=%v created=%v", err, client.controllerErr, client.created)
	}
	pending, found, err := owner.journal.PendingAssignmentClaim(ctx)
	if err != nil || !found {
		t.Fatalf("request not retained: %v", err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	owner = openFixture(t, fixture.options)
	result, err := owner.AcquireOne(ctx, 0)
	if err != nil || !result.Reconciled || !result.AdmissionCreated || result.ControllerCreated || result.Claim != pending || result.Assignment.AttemptID != next {
		t.Fatalf("response loss changed claim: %+v err=%v", result, err)
	}
	if _, err := owner.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if err := owner.journal.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}

var _ assignmentacquire.Journal = (*executor.Journal)(nil)
