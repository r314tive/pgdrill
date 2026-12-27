// Package assignmentacquire performs one bounded, response-loss-safe
// controller assignment acquisition against an executor journal.
package assignmentacquire

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
)

// Journal is the executor-local durable request and admission boundary.
type Journal interface {
	PrepareAssignmentClaim(
		context.Context,
		controllerstore.AssignmentEpochIdentity,
		time.Duration,
	) (executor.PrepareAssignmentClaimResult, error)
	AdmitClaimedAssignment(
		context.Context,
		attemptdispatch.AssignmentSnapshot,
	) (executor.AdmissionResult, error)
	ResolveAssignmentClaim(
		context.Context,
		controllerstore.AttemptClaimResolution,
	) (executor.ResolveAssignmentClaimResult, error)
	RetireAssignmentClaim(
		context.Context,
		controllerstore.RetiredClaimReceipt,
	) (executor.RetireAssignmentClaimResult, error)
}

// ControllerClient claims one attempt through a channel that must independently
// authenticate the executor principal represented by request.ExecutorID.
type ControllerClient interface {
	ClaimNext(context.Context, attemptdispatch.ClaimRequest) (attemptdispatch.ClaimResult, error)
	ReconcileClaim(
		context.Context,
		attemptdispatch.ClaimRequest,
	) (attemptdispatch.ClaimReconcileResult, error)
}

// Result distinguishes a durably admitted assignment from a closed claim and
// preserves first-commit versus exact-retry information. QueueEmpty records a
// directly observed initial ClaimNext result, not a general queue snapshot.
type Result struct {
	Claim                       executor.AssignmentClaim
	Assignment                  executor.AssignmentRecord
	Resolution                  *controllerstore.AttemptClaimResolution
	Retirement                  *controllerstore.RetiredClaimReceipt
	QueueEmpty                  bool
	ClaimCreated                bool
	ControllerCreated           bool
	AdmissionCreated            bool
	Reconciled                  bool
	ControllerResolutionCreated bool
	LocalResolutionCreated      bool
	LocalRetirementCreated      bool
}

// Config binds controller evidence to the expected durable controller database
// and current assignment epoch. This is an identity check, not transport
// authentication.
type Config struct {
	ControllerID    string
	AssignmentEpoch string
}

// Service composes the durable claim outbox with one controller client. It
// does not poll, retry, start execution, reconcile retained work, or establish
// transport identity.
type Service struct {
	config     Config
	journal    Journal
	controller ControllerClient
}

// New validates the local and controller protocol boundaries.
func New(config Config, journal Journal, controller ControllerClient) (*Service, error) {
	if err := config.assignmentIdentity().Validate(); err != nil {
		return nil, err
	}
	if journal == nil {
		return nil, fmt.Errorf("executor assignment journal is required")
	}
	if controller == nil {
		return nil, fmt.Errorf("controller assignment client is required")
	}
	return &Service{config: config, journal: journal, controller: controller}, nil
}

// AcquireOne sends only a claim first committed by the executor journal. A
// controller or local commit error leaves that exact request pending. A later
// call reconciles existing pending input instead of issuing ClaimNext again.
// A still-newly-leased original assignment is admitted, a claim without active
// work is resolved, and authority that already advanced fails closed for a
// separate execution-reconciliation path.
func (s *Service) AcquireOne(
	ctx context.Context,
	leaseDuration time.Duration,
) (Result, error) {
	if s == nil || s.journal == nil || s.controller == nil ||
		s.config.assignmentIdentity().Validate() != nil {
		return Result{}, fmt.Errorf("executor assignment acquisition service is not initialized")
	}
	if ctx == nil {
		return Result{}, fmt.Errorf("executor assignment acquisition context is required")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	prepared, err := s.journal.PrepareAssignmentClaim(ctx, s.config.assignmentIdentity(), leaseDuration)
	if err != nil {
		return Result{}, fmt.Errorf("prepare executor assignment claim: %w", err)
	}
	if err := prepared.Claim.Validate(); err != nil {
		return Result{}, fmt.Errorf("validate prepared executor assignment claim: %w", err)
	}
	if prepared.Claim.ControllerID != s.config.ControllerID ||
		(prepared.Created && prepared.Claim.AssignmentEpoch != s.config.AssignmentEpoch) {
		return Result{}, fmt.Errorf("prepared executor assignment claim does not match the configured controller")
	}
	result := Result{Claim: prepared.Claim, ClaimCreated: prepared.Created}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	request := attemptdispatch.ClaimRequest{
		ClaimID:         prepared.Claim.ClaimID,
		StreamID:        prepared.Claim.StreamID,
		Sequence:        prepared.Claim.Sequence,
		ExecutorID:      prepared.Claim.HolderID,
		AssignmentEpoch: prepared.Claim.AssignmentEpoch,
		LeaseDuration:   prepared.Claim.LeaseDuration,
	}
	if !prepared.Created {
		return s.reconcilePending(ctx, result, request)
	}
	claimed, err := s.controller.ClaimNext(ctx, request)
	if errors.Is(err, controllerstore.ErrAttemptQueueEmpty) {
		result.QueueEmpty = true
		return s.reconcilePending(ctx, result, request)
	}
	if errors.Is(err, controllerstore.ErrAttemptEpochMismatch) {
		return s.reconcilePending(ctx, result, request)
	}
	if errors.Is(err, controllerstore.ErrAttemptClaimRetired) {
		return s.reconcilePending(ctx, result, request)
	}
	if err != nil {
		return Result{}, fmt.Errorf("claim controller assignment: %w", err)
	}
	return s.admit(ctx, result, claimed.Assignment, claimed.Created)
}

func (c Config) assignmentIdentity() controllerstore.AssignmentEpochIdentity {
	return controllerstore.AssignmentEpochIdentity{
		DatabaseID: c.ControllerID,
		EpochID:    c.AssignmentEpoch,
	}
}

func (s *Service) reconcilePending(
	ctx context.Context,
	result Result,
	request attemptdispatch.ClaimRequest,
) (Result, error) {
	reconciled, err := s.controller.ReconcileClaim(ctx, request)
	if err != nil {
		return Result{}, fmt.Errorf("reconcile controller assignment claim: %w", err)
	}
	result.Reconciled = true
	if countReconcileOutcomes(reconciled) != 1 {
		return Result{}, fmt.Errorf("controller assignment reconciliation returned an invalid outcome")
	}
	if reconciled.Assignment != nil {
		result.QueueEmpty = false
		return s.admit(ctx, result, *reconciled.Assignment, false)
	}
	if reconciled.Retired != nil {
		retirement := *reconciled.Retired
		if err := retirement.Validate(); err != nil ||
			retirement.DatabaseID != s.config.ControllerID ||
			retirement.ControllerEpoch != s.config.AssignmentEpoch ||
			retirement.ClaimID != request.ClaimID ||
			retirement.HolderID != request.ExecutorID ||
			retirement.ClaimEpoch != request.AssignmentEpoch ||
			retirement.StreamID != request.StreamID ||
			retirement.ClaimSequence != request.Sequence ||
			retirement.LeaseDuration != request.LeaseDuration {
			return Result{}, fmt.Errorf("controller retired claim receipt does not match the expected controller and request")
		}
		retired, err := s.journal.RetireAssignmentClaim(ctx, retirement)
		if err != nil {
			return Result{}, fmt.Errorf("commit executor assignment claim retirement: %w", err)
		}
		retirementCopy := retired.Record.Retirement
		result.Retirement = &retirementCopy
		result.LocalRetirementCreated = retired.Created
		return result, nil
	}
	resolution := *reconciled.Resolution
	if err := resolution.Validate(); err != nil ||
		resolution.DatabaseID != s.config.ControllerID ||
		resolution.ControllerEpoch != s.config.AssignmentEpoch ||
		resolution.ClaimID != request.ClaimID ||
		resolution.HolderID != request.ExecutorID ||
		resolution.ClaimEpoch != request.AssignmentEpoch ||
		resolution.StreamID != request.StreamID ||
		resolution.ClaimSequence != request.Sequence ||
		resolution.LeaseDuration != request.LeaseDuration {
		return Result{}, fmt.Errorf("controller assignment claim resolution does not match the expected controller and request")
	}
	resolved, err := s.journal.ResolveAssignmentClaim(ctx, resolution)
	if err != nil {
		return Result{}, fmt.Errorf("commit executor assignment claim resolution: %w", err)
	}
	resolutionCopy := resolved.Record.Resolution
	result.Resolution = &resolutionCopy
	result.ControllerResolutionCreated = reconciled.ResolutionCreated
	result.LocalResolutionCreated = resolved.Created
	return result, nil
}

func countReconcileOutcomes(result attemptdispatch.ClaimReconcileResult) int {
	count := 0
	if result.Assignment != nil {
		count++
	}
	if result.Resolution != nil {
		count++
	}
	if result.Retired != nil {
		count++
	}
	return count
}

func (s *Service) admit(
	ctx context.Context,
	result Result,
	assignment attemptdispatch.Assignment,
	controllerCreated bool,
) (Result, error) {
	if assignment.Controller.DatabaseID != s.config.ControllerID ||
		assignment.Controller.EpochID != s.config.AssignmentEpoch ||
		assignment.Controller.EpochID != result.Claim.AssignmentEpoch ||
		assignment.Attempt.Lease == nil ||
		assignment.Attempt.Lease.StreamID != result.Claim.StreamID ||
		assignment.Attempt.Lease.ClaimSequence != result.Claim.Sequence ||
		assignment.Attempt.Lease.AssignmentEpoch != result.Claim.AssignmentEpoch {
		return Result{}, fmt.Errorf("claimed controller assignment does not match the expected controller epoch")
	}
	snapshot, err := attemptdispatch.SnapshotAssignment(assignment)
	if err != nil {
		return Result{}, fmt.Errorf("validate claimed controller assignment: %w", err)
	}
	admitted, err := s.journal.AdmitClaimedAssignment(ctx, snapshot)
	if err != nil {
		return Result{}, fmt.Errorf("commit claimed executor assignment: %w", err)
	}
	result.Assignment = admitted.Assignment
	result.ControllerCreated = controllerCreated
	result.AdmissionCreated = admitted.Created
	return result, nil
}
