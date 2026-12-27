// Package claimackdelivery delivers one durable executor claim-outcome
// acknowledgement and records its exact controller receipt.
package claimackdelivery

import (
	"context"
	"errors"
	"fmt"

	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
)

// ErrPendingAcknowledgementNotFound reports delivery without a request already
// committed in the executor journal.
var ErrPendingAcknowledgementNotFound = errors.New("pending claim outcome acknowledgement not found")

// Journal retains acceptance, retirement, and restore disagreement separately.
type Journal interface {
	PendingClaimOutcomeAcknowledgement(
		context.Context,
		string,
	) (executor.ClaimOutcomeAcknowledgement, bool, error)
	AcknowledgeClaimOutcome(
		context.Context,
		controllerstore.ClaimOutcomeAcknowledgementReceipt,
	) (executor.AcknowledgeClaimOutcomeResult, error)
	RetireClaimOutcomeAcknowledgement(
		context.Context,
		controllerstore.RetiredClaimAcknowledgementReceipt,
	) (executor.AcknowledgeClaimOutcomeResult, error)
	MarkClaimOutcomeUnavailable(
		context.Context,
		controllerstore.UnavailableClaimAcknowledgementReceipt,
	) (executor.AcknowledgeClaimOutcomeResult, error)
}

// ControllerClient sends one acknowledgement over a controller-authenticated
// channel. The transport must establish the executor principal independently
// of request fields.
type ControllerClient interface {
	AcceptClaimOutcomeAcknowledgement(
		context.Context,
		controllerstore.ClaimOutcomeAcknowledgement,
	) (controllerstore.ClaimOutcomeAcknowledgementResult, error)
}

// Result records local/controller commits and any unresolved restore disagreement.
// A completed delivery with ReconciliationRequired is not outcome acceptance.
type Result struct {
	Acknowledgement        executor.ClaimOutcomeAcknowledgement
	ControllerCreated      bool
	ReceiptCreated         bool
	ReconciliationRequired bool
}

// Service composes one durable outbox with one controller client. It does not
// prepare requests, retry, schedule delivery, or authenticate the client.
type Service struct {
	journal    Journal
	controller ControllerClient
}

// New returns a one-step claim-outcome acknowledgement delivery service.
func New(journal Journal, controller ControllerClient) (*Service, error) {
	if journal == nil {
		return nil, fmt.Errorf("executor claim acknowledgement journal is required")
	}
	if controller == nil {
		return nil, fmt.Errorf("controller claim acknowledgement client is required")
	}
	return &Service{journal: journal, controller: controller}, nil
}

// DeliverPending sends only the exact request retained for claimID. Any error
// before the local receipt commit leaves that request pending for an exact
// retry.
func (s *Service) DeliverPending(ctx context.Context, claimID string) (Result, error) {
	if s == nil || s.journal == nil || s.controller == nil {
		return Result{}, fmt.Errorf("claim acknowledgement delivery service is not initialized")
	}
	if ctx == nil {
		return Result{}, fmt.Errorf("claim acknowledgement delivery context is required")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	pending, found, err := s.journal.PendingClaimOutcomeAcknowledgement(ctx, claimID)
	if err != nil {
		return Result{}, fmt.Errorf("read pending claim outcome acknowledgement: %w", err)
	}
	if !found {
		return Result{}, fmt.Errorf("%w for claim_id %q", ErrPendingAcknowledgementNotFound, claimID)
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	accepted, err := s.controller.AcceptClaimOutcomeAcknowledgement(ctx, pending.Request)
	if err != nil {
		return Result{}, fmt.Errorf("deliver claim outcome acknowledgement: %w", err)
	}
	if err := accepted.Validate(); err != nil {
		return Result{}, err
	}
	var committed executor.AcknowledgeClaimOutcomeResult
	if accepted.Unavailable != nil {
		if accepted.Unavailable.Acknowledgement != pending.Request {
			return Result{}, fmt.Errorf("controller marked another claim acknowledgement unavailable")
		}
		committed, err = s.journal.MarkClaimOutcomeUnavailable(ctx, *accepted.Unavailable)
	} else if accepted.Retired != nil {
		if accepted.Retired.Acknowledgement != pending.Request {
			return Result{}, fmt.Errorf("controller retired another claim acknowledgement")
		}
		committed, err = s.journal.RetireClaimOutcomeAcknowledgement(ctx, *accepted.Retired)
	} else {
		if accepted.Receipt.Acknowledgement != pending.Request {
			return Result{}, fmt.Errorf("controller accepted another claim acknowledgement")
		}
		committed, err = s.journal.AcknowledgeClaimOutcome(ctx, accepted.Receipt)
	}
	if err != nil {
		return Result{}, fmt.Errorf("record claim outcome acknowledgement receipt: %w", err)
	}
	return Result{
		Acknowledgement:        committed.Acknowledgement,
		ControllerCreated:      accepted.Created,
		ReceiptCreated:         committed.Created,
		ReconciliationRequired: committed.Acknowledgement.Unavailable != nil,
	}, nil
}
