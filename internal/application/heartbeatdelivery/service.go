// Package heartbeatdelivery delivers one already durable executor heartbeat
// to a controller and records its exact receipt in the executor journal.
package heartbeatdelivery

import (
	"context"
	"errors"
	"fmt"

	"github.com/r314tive/pgdrill/internal/application/heartbeatintake"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
)

var (
	// ErrPendingHeartbeatNotFound reports that delivery was requested without
	// a heartbeat previously committed by the executor journal.
	ErrPendingHeartbeatNotFound = errors.New("pending executor heartbeat not found")
)

// Journal is the executor-local durable outbox boundary. Implementations must
// return the exact retained request and accept only its exact controller
// receipt.
type Journal interface {
	PendingHeartbeat(context.Context, string) (executor.Heartbeat, bool, error)
	AcknowledgeHeartbeat(
		context.Context,
		controllerstore.AttemptHeartbeatReceipt,
	) (executor.AcknowledgeHeartbeatResult, error)
}

// ControllerClient sends one heartbeat over a controller-authenticated
// channel. A transport implementation must establish the executor principal
// independently of request fields.
type ControllerClient interface {
	AcceptHeartbeat(
		context.Context,
		heartbeatintake.Request,
	) (controllerstore.AttemptHeartbeatResult, error)
}

// Result records whether the controller acceptance and local acknowledgement
// were first commits or exact retries.
type Result struct {
	Heartbeat              executor.Heartbeat
	ControllerCreated      bool
	AcknowledgementCreated bool
}

// Service composes the durable executor outbox with one controller client. It
// does not prepare heartbeats, schedule delivery, retry, or infer liveness.
type Service struct {
	journal    Journal
	controller ControllerClient
}

// New returns a one-step pending-heartbeat delivery service.
func New(journal Journal, controller ControllerClient) (*Service, error) {
	if journal == nil {
		return nil, fmt.Errorf("executor heartbeat journal is required")
	}
	if controller == nil {
		return nil, fmt.Errorf("controller heartbeat client is required")
	}
	return &Service{journal: journal, controller: controller}, nil
}

// DeliverPending sends only the heartbeat already retained for claimID. A
// controller error leaves the request pending. If controller acceptance
// committed but its response was lost, the next call sends the same identity
// and sequence; idempotent controller intake returns the original receipt.
func (s *Service) DeliverPending(ctx context.Context, claimID string) (Result, error) {
	if s == nil || s.journal == nil || s.controller == nil {
		return Result{}, fmt.Errorf("executor heartbeat delivery service is not initialized")
	}
	if ctx == nil {
		return Result{}, fmt.Errorf("executor heartbeat delivery context is required")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	heartbeat, found, err := s.journal.PendingHeartbeat(ctx, claimID)
	if err != nil {
		return Result{}, fmt.Errorf("read pending executor heartbeat: %w", err)
	}
	if !found {
		return Result{}, fmt.Errorf("%w for claim_id %q", ErrPendingHeartbeatNotFound, claimID)
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	accepted, err := s.controller.AcceptHeartbeat(ctx, heartbeatintake.Request{
		HeartbeatID: heartbeat.HeartbeatID,
		Sequence:    heartbeat.Sequence,
		Proof:       heartbeat.Proof,
	})
	if err != nil {
		return Result{}, fmt.Errorf("deliver pending executor heartbeat: %w", err)
	}
	acknowledged, err := s.journal.AcknowledgeHeartbeat(ctx, accepted.Receipt)
	if err != nil {
		return Result{}, fmt.Errorf("record controller heartbeat receipt: %w", err)
	}
	return Result{
		Heartbeat:              acknowledged.Heartbeat,
		ControllerCreated:      accepted.Created,
		AcknowledgementCreated: acknowledged.Created,
	}, nil
}
