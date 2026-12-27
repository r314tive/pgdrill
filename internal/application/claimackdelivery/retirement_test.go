package claimackdelivery

import (
	"context"
	"errors"
	"testing"

	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
)

func TestDeliveryClosesAfterLostAcceptanceAndRetirement(t *testing.T) {
	f := newDeliveryFixture(t)
	lost := errors.New("response lost")
	client := &localControllerClient{service: f.intake, principal: "executor-1", failAfterAccept: lost}
	service, err := New(f.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.DeliverPending(context.Background(), f.claimID); !errors.Is(err, lost) {
		t.Fatalf("first delivery error = %v", err)
	}
	retireDeliveryFixture(t, f)
	if err := f.journal.Close(); err != nil {
		t.Fatal(err)
	}
	f.journal, err = executor.Open(context.Background(), f.journalRoot, executor.Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.journal.Close() })
	service, err = New(f.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.DeliverPending(context.Background(), f.claimID)
	if err != nil || result.ControllerCreated || !result.ReceiptCreated ||
		result.Acknowledgement.Retirement == nil || result.Acknowledgement.Receipt != nil ||
		!result.Acknowledgement.AcknowledgedAt.IsZero() || result.Acknowledgement.RetiredAt.IsZero() ||
		result.Acknowledgement.Request != f.request {
		t.Fatalf("retired delivery = %+v, err=%v", result, err)
	}
	if client.calls != 2 || client.requests[0] != client.requests[1] {
		t.Fatal("retry changed request")
	}
	if _, found, err := f.journal.PendingClaimOutcomeAcknowledgement(context.Background(), f.claimID); err != nil || found {
		t.Fatalf("pending after retirement = %v, err=%v", found, err)
	}
	if _, err := service.DeliverPending(context.Background(), f.claimID); !errors.Is(err, ErrPendingAcknowledgementNotFound) {
		t.Fatalf("completed delivery error = %v", err)
	}
	if err := f.journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := f.controller.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestDeliveryRejectsMixedRetirementReplies(t *testing.T) {
	for _, variant := range []string{"acceptance", "created", "wrong request"} {
		t.Run(variant, func(t *testing.T) {
			f := newDeliveryFixture(t)
			accepted, err := f.controller.AcknowledgeClaimOutcome(context.Background(), f.request)
			if err != nil {
				t.Fatal(err)
			}
			retireDeliveryFixture(t, f)
			request := f.request
			if variant == "wrong request" {
				request, err = controllerstore.NewClaimOutcomeAcknowledgement(request.DatabaseID, request.AssignmentEpoch,
					request.StreamID, request.ClaimSequence, "claim-aaaaaaaaaaaaaaaaaaaaaaaa", request.HolderID,
					request.OutcomeKind, request.OutcomeDigest)
				if err != nil {
					t.Fatal(err)
				}
			}
			retired, err := f.controller.AcknowledgeClaimOutcome(context.Background(), request)
			if err != nil || retired.Retired == nil {
				t.Fatalf("retired reply = %+v, err=%v", retired, err)
			}
			switch variant {
			case "acceptance":
				retired.Receipt = accepted.Receipt
			case "created":
				retired.Created = true
			}
			service, err := New(f.journal, controllerClientFunc(func(context.Context, controllerstore.ClaimOutcomeAcknowledgement) (controllerstore.ClaimOutcomeAcknowledgementResult, error) {
				return retired, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := service.DeliverPending(context.Background(), f.claimID); err == nil {
				t.Fatal("accepted malformed retirement reply")
			}
			if _, found, err := f.journal.PendingClaimOutcomeAcknowledgement(context.Background(), f.claimID); err != nil || !found {
				t.Fatalf("pending = %v, err=%v", found, err)
			}
		})
	}
}

func retireDeliveryFixture(t *testing.T, f *deliveryFixture) {
	t.Helper()
	request := controllerstore.ClaimRetirementRequest{StreamID: f.request.StreamID, AssignmentEpoch: f.request.AssignmentEpoch, ThroughSequence: f.request.ClaimSequence}
	plan, err := f.controller.PlanClaimRetirement(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.controller.ApplyClaimRetirement(context.Background(), "operator-1", "retire acknowledged delivery", request, plan.PlanDigest); err != nil {
		t.Fatal(err)
	}
}
