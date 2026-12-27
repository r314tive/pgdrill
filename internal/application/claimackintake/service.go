// Package claimackintake accepts durable executor claim-outcome
// acknowledgements under an independently established principal.
package claimackintake

import (
	"context"
	"fmt"

	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/controllerstore"
)

// Store accepts one exact retained outcome or returns distinct negative evidence.
type Store interface {
	AcknowledgeClaimOutcome(
		context.Context,
		controllerstore.ClaimOutcomeAcknowledgement,
	) (controllerstore.ClaimOutcomeAcknowledgementResult, error)
}

// Service binds the separately supplied principal before controller evaluation.
// It does not authenticate a transport or retire claim state.
type Service struct {
	store Store
}

// New returns a claim-outcome acknowledgement intake service.
func New(store Store) (*Service, error) {
	if store == nil {
		return nil, fmt.Errorf("controller claim acknowledgement store is required")
	}
	return &Service{store: store}, nil
}

// Accept binds executorPrincipal to the acknowledgement holder and delegates
// the exact request. Retained acceptance, retirement, and unavailable outcomes
// after restore have distinct receipts; negative completion grants no authority.
func (s *Service) Accept(
	ctx context.Context,
	executorPrincipal string,
	request controllerstore.ClaimOutcomeAcknowledgement,
) (controllerstore.ClaimOutcomeAcknowledgementResult, error) {
	if s == nil || s.store == nil {
		return controllerstore.ClaimOutcomeAcknowledgementResult{}, fmt.Errorf(
			"controller claim acknowledgement service is not initialized",
		)
	}
	if ctx == nil {
		return controllerstore.ClaimOutcomeAcknowledgementResult{}, fmt.Errorf(
			"controller claim acknowledgement context is required",
		)
	}
	if err := ctx.Err(); err != nil {
		return controllerstore.ClaimOutcomeAcknowledgementResult{}, err
	}
	if err := executorprincipal.RequireHolder(executorPrincipal, request.HolderID); err != nil {
		return controllerstore.ClaimOutcomeAcknowledgementResult{}, err
	}
	return s.store.AcknowledgeClaimOutcome(ctx, request)
}
