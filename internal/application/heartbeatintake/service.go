// Package heartbeatintake accepts idempotent executor heartbeats under a
// controller-owned lease policy.
package heartbeatintake

import (
	"context"
	"fmt"

	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/controllerstore"
)

// Store commits heartbeat receipts and their lease-renewal events atomically.
type Store interface {
	AcceptAttemptHeartbeat(
		context.Context,
		controllerstore.AttemptHeartbeatRequest,
	) (controllerstore.AttemptHeartbeatResult, error)
}

// Request is the complete untrusted heartbeat payload. The executor principal
// established by the caller's trust boundary is supplied separately to Accept.
type Request struct {
	HeartbeatID string
	Sequence    int64
	Proof       controllerstore.LeaseProof
}

// Service binds the separately supplied principal and delegates durable
// acceptance. It does not authenticate a transport, infer executor liveness,
// accept engine evidence, or create verdicts.
type Service struct {
	store Store
}

// New returns a heartbeat-intake service. Renewal policy is read from the
// immutable lease retained by the controller store.
func New(store Store) (*Service, error) {
	if store == nil {
		return nil, fmt.Errorf("controller heartbeat store is required")
	}
	return &Service{store: store}, nil
}

// Accept binds the separately supplied executor principal to the lease holder
// and durably accepts one heartbeat. Exact retries return the original receipt
// and never extend the lease a second time.
func (s *Service) Accept(
	ctx context.Context,
	executorPrincipal string,
	request Request,
) (controllerstore.AttemptHeartbeatResult, error) {
	if s == nil || s.store == nil {
		return controllerstore.AttemptHeartbeatResult{}, fmt.Errorf(
			"controller heartbeat service is not initialized",
		)
	}
	if ctx == nil {
		return controllerstore.AttemptHeartbeatResult{}, fmt.Errorf(
			"controller heartbeat context is required",
		)
	}
	if err := ctx.Err(); err != nil {
		return controllerstore.AttemptHeartbeatResult{}, err
	}
	if err := executorprincipal.RequireLeaseHolder(executorPrincipal, request.Proof); err != nil {
		return controllerstore.AttemptHeartbeatResult{}, err
	}
	return s.store.AcceptAttemptHeartbeat(ctx, controllerstore.AttemptHeartbeatRequest{
		HeartbeatID: request.HeartbeatID,
		Sequence:    request.Sequence,
		Proof:       request.Proof,
	})
}
