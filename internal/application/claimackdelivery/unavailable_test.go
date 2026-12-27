package claimackdelivery

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/r314tive/pgdrill/internal/application/claimackintake"
	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
)

func TestDeliveryRetainsDisagreementAfterControllerRestore(t *testing.T) {
	f, restoreController := deliveryRestoreFixture(t)
	lost := errors.New("response lost")
	client := &localControllerClient{service: f.intake, principal: "executor-1", failAfterAccept: lost}
	service, err := New(f.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.DeliverPending(context.Background(), f.claimID); !errors.Is(err, lost) {
		t.Fatalf("first delivery error=%v", err)
	}
	restoreController()
	if err := f.journal.Close(); err != nil {
		t.Fatal(err)
	}
	f.journal, err = executor.Open(context.Background(), f.journalRoot, executor.Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.journal.Close() })
	client.service = f.intake
	client.principal = "executor-2"
	service, err = New(f.journal, client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.DeliverPending(context.Background(), f.claimID); !errors.Is(err, executorprincipal.ErrHolderMismatch) {
		t.Fatalf("principal rejection=%v", err)
	}
	if _, pending, err := f.journal.PendingClaimOutcomeAcknowledgement(context.Background(), f.claimID); err != nil || !pending {
		t.Fatalf("pending after principal rejection=%v, err=%v", pending, err)
	}
	client.principal = "executor-1"
	result, err := service.DeliverPending(context.Background(), f.claimID)
	if err != nil || !result.ReconciliationRequired || !result.ReceiptCreated || result.ControllerCreated ||
		result.Acknowledgement.Unavailable == nil || result.Acknowledgement.Receipt != nil ||
		result.Acknowledgement.Retirement != nil || result.Acknowledgement.Request != f.request {
		t.Fatalf("restore disagreement=%+v, err=%v", result, err)
	}
	if client.calls != 3 || client.requests[0] != client.requests[1] || client.requests[0] != client.requests[2] {
		t.Fatal("retry changed the durable request")
	}
	if _, err := service.DeliverPending(context.Background(), f.claimID); !errors.Is(err, ErrPendingAcknowledgementNotFound) {
		t.Fatalf("completed delivery error=%v", err)
	}
	if client.calls != 3 {
		t.Fatal("completed disagreement retried delivery")
	}
	diagnostics, err := f.journal.Diagnostics(context.Background())
	if err != nil || diagnostics.UnavailableClaimAcknowledgements != 1 || diagnostics.PendingClaimAcknowledgements != 0 || diagnostics.ResolvedAssignmentClaimCount != 1 {
		t.Fatalf("diagnostics=%+v, err=%v", diagnostics, err)
	}
	if err := f.journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := f.controller.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestDeliveryRejectsMixedOrMismatchedUnavailableReplies(t *testing.T) {
	for _, variant := range []string{"acceptance", "retirement", "created", "wrong request"} {
		t.Run(variant, func(t *testing.T) {
			f, restoreController := deliveryRestoreFixture(t)
			accepted, err := f.controller.AcknowledgeClaimOutcome(context.Background(), f.request)
			if err != nil {
				t.Fatal(err)
			}
			retireDeliveryFixture(t, f)
			retired, err := f.controller.AcknowledgeClaimOutcome(context.Background(), f.request)
			if err != nil || retired.Retired == nil {
				t.Fatalf("retirement=%+v, err=%v", retired, err)
			}
			restoreController()
			request := f.request
			if variant == "wrong request" {
				request, err = controllerstore.NewClaimOutcomeAcknowledgement(request.DatabaseID, request.AssignmentEpoch,
					request.StreamID, request.ClaimSequence, "claim-aaaaaaaaaaaaaaaaaaaaaaaa", request.HolderID,
					request.OutcomeKind, request.OutcomeDigest)
				if err != nil {
					t.Fatal(err)
				}
			}
			response, err := f.controller.AcknowledgeClaimOutcome(context.Background(), request)
			if err != nil || response.Unavailable == nil {
				t.Fatalf("unavailable=%+v, err=%v", response, err)
			}
			switch variant {
			case "acceptance":
				response.Receipt = accepted.Receipt
			case "retirement":
				response.Retired = retired.Retired
			case "created":
				response.Created = true
			}
			service, err := New(f.journal, controllerClientFunc(func(context.Context, controllerstore.ClaimOutcomeAcknowledgement) (controllerstore.ClaimOutcomeAcknowledgementResult, error) {
				return response, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := service.DeliverPending(context.Background(), f.claimID); err == nil {
				t.Fatal("accepted mixed or mismatched unavailable receipt")
			}
			if pending, found, err := f.journal.PendingClaimOutcomeAcknowledgement(context.Background(), f.claimID); err != nil || !found || pending.Request != f.request {
				t.Fatalf("pending=%+v, found=%v, err=%v", pending, found, err)
			}
		})
	}
}

func deliveryRestoreFixture(t *testing.T) (*deliveryFixture, func()) {
	t.Helper()
	parent := t.TempDir()
	var source string
	f := newDeliveryFixtureBeforeClaim(t, func(controller *controllerstore.Store) {
		backup, err := controller.Backup(context.Background(), filepath.Join(parent, "source"))
		if err != nil {
			t.Fatal(err)
		}
		source = backup.ManifestPath
	})
	return f, func() {
		if err := f.controller.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := controllerstore.Restore(context.Background(), f.controllerRoot, source, filepath.Join(parent, "rollback")); err != nil {
			t.Fatal(err)
		}
		var err error
		f.controller, err = controllerstore.Open(context.Background(), f.controllerRoot)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.controller.Close() })
		f.intake, err = claimackintake.New(f.controller)
		if err != nil {
			t.Fatal(err)
		}
	}
}
