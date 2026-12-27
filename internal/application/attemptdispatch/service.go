// Package attemptdispatch creates controller attempts and issues fenced,
// secret-free assignments for planner-proven admitted runs.
package attemptdispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/application/runadmission"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/planner"
)

// Service owns controller attempt queue and lease use cases. It does not
// resolve secrets, invoke the engine, or decide commercial entitlement.
type Service struct {
	store      *controllerstore.Store
	admissions *runadmission.Service
}

// CreateRequest creates one execution try for an already admitted run.
type CreateRequest struct {
	RunID     string
	AttemptID string
	ActorID   string
	Reason    string
}

// CreateResult distinguishes a new attempt from an exact idempotent retry.
type CreateResult struct {
	Attempt controllerstore.Attempt
	Created bool
}

// ClaimRequest identifies one idempotent executor claim.
type ClaimRequest struct {
	ClaimID         string
	StreamID        string
	Sequence        int64
	ExecutorID      string
	AssignmentEpoch string
	LeaseDuration   time.Duration
}

// Assignment contains only immutable, secret-free execution intent and the
// lease proof that must be checked before each controller-authorized mutation.
type Assignment struct {
	Controller controllerstore.AssignmentEpochIdentity
	Attempt    controllerstore.Attempt
	Admission  runadmission.Admission
	Proof      controllerstore.LeaseProof
}

// ClaimResult distinguishes a newly committed assignment from a response-loss
// retry that returns the exact current assignment.
type ClaimResult struct {
	Assignment Assignment
	Created    bool
}

// ClaimReconcileResult returns either the current immutable assignment or an
// authoritative controller receipt that closes the exact claim identity in
// the current controller state.
type ClaimReconcileResult struct {
	Assignment        *Assignment
	Resolution        *controllerstore.AttemptClaimResolution
	Retired           *controllerstore.RetiredClaimReceipt
	ResolutionCreated bool
}

// ExpirySweepRequest identifies one bounded controller lease-expiry pass.
// ActorID and Reason are retained on every resulting lifecycle event.
type ExpirySweepRequest struct {
	ActorID string
	Reason  string
	Limit   int
}

// New returns an attempt-dispatch service over one exclusively owned store.
func New(store *controllerstore.Store) (*Service, error) {
	if store == nil {
		return nil, fmt.Errorf("controller attempt store is required")
	}
	admissions, err := runadmission.New(store)
	if err != nil {
		return nil, err
	}
	return &Service{store: store, admissions: admissions}, nil
}

// Create loads and validates the durable admission before deriving the
// exclusive mutation scope from stable target identities.
func (s *Service) Create(ctx context.Context, request CreateRequest) (CreateResult, error) {
	if s == nil || s.store == nil || s.admissions == nil {
		return CreateResult{}, fmt.Errorf("controller attempt service is not initialized")
	}
	admission, found, err := s.admissions.Get(ctx, request.RunID)
	if err != nil {
		return CreateResult{}, err
	}
	if !found {
		return CreateResult{}, fmt.Errorf("%w: admitted run %q", controllerstore.ErrAttemptNotFound, request.RunID)
	}
	scope, err := mutationScope(admission.Run)
	if err != nil {
		return CreateResult{}, err
	}
	created, err := s.store.CreateAttempt(ctx, request.ActorID, request.Reason, controllerstore.AttemptInput{
		AttemptID: request.AttemptID, RunID: request.RunID, MutationScope: scope,
	})
	if err != nil {
		return CreateResult{}, err
	}
	if created.Attempt.SpecDigest != admission.Run.SpecDigest {
		return CreateResult{}, fmt.Errorf("controller attempt spec does not match admitted run")
	}
	return CreateResult{Attempt: created.Attempt, Created: created.Created}, nil
}

// ClaimNext atomically claims the oldest unblocked attempt and reconstructs its
// immutable planner run. No provider configuration or secret value is present.
func (s *Service) ClaimNext(ctx context.Context, request ClaimRequest) (ClaimResult, error) {
	if s == nil || s.store == nil || s.admissions == nil {
		return ClaimResult{}, fmt.Errorf("controller attempt service is not initialized")
	}
	claimed, err := s.store.ClaimNextAttempt(ctx, controllerstore.ClaimRequest{
		ClaimID: request.ClaimID, StreamID: request.StreamID, Sequence: request.Sequence,
		HolderID:        request.ExecutorID,
		AssignmentEpoch: request.AssignmentEpoch, LeaseDuration: request.LeaseDuration,
	})
	if err != nil {
		return ClaimResult{}, err
	}
	assignment, err := s.assignmentForAttempt(ctx, claimed.Attempt)
	if err != nil {
		return ClaimResult{}, err
	}
	return ClaimResult{
		Created:    claimed.Created,
		Assignment: assignment,
	}, nil
}

// ReconcileClaim returns an assignment already committed for the exact claim,
// or atomically closes that identity and returns its immutable resolution
// receipt. It never acquires different work.
func (s *Service) ReconcileClaim(
	ctx context.Context,
	request ClaimRequest,
) (ClaimReconcileResult, error) {
	if s == nil || s.store == nil || s.admissions == nil {
		return ClaimReconcileResult{}, fmt.Errorf("controller attempt service is not initialized")
	}
	result, err := s.store.ReconcileAttemptClaim(ctx, controllerstore.ClaimRequest{
		ClaimID: request.ClaimID, StreamID: request.StreamID, Sequence: request.Sequence,
		HolderID:        request.ExecutorID,
		AssignmentEpoch: request.AssignmentEpoch, LeaseDuration: request.LeaseDuration,
	})
	if err != nil {
		return ClaimReconcileResult{}, err
	}
	if countClaimReconcileOutcomes(result.Assignment, result.Resolution, result.Retired) != 1 {
		return ClaimReconcileResult{}, fmt.Errorf("controller claim reconciliation returned an invalid outcome")
	}
	if result.Retired != nil {
		if err := result.Retired.Validate(); err != nil ||
			result.Retired.ClaimID != request.ClaimID ||
			result.Retired.HolderID != request.ExecutorID ||
			result.Retired.ClaimEpoch != request.AssignmentEpoch ||
			result.Retired.StreamID != request.StreamID ||
			result.Retired.ClaimSequence != request.Sequence ||
			result.Retired.LeaseDuration != request.LeaseDuration {
			return ClaimReconcileResult{}, fmt.Errorf("controller retired claim receipt does not match its request")
		}
		retired := *result.Retired
		return ClaimReconcileResult{Retired: &retired}, nil
	}
	if result.Resolution != nil {
		if err := result.Resolution.Validate(); err != nil ||
			result.Resolution.ClaimID != request.ClaimID ||
			result.Resolution.HolderID != request.ExecutorID ||
			result.Resolution.ClaimEpoch != request.AssignmentEpoch ||
			result.Resolution.StreamID != request.StreamID ||
			result.Resolution.ClaimSequence != request.Sequence ||
			result.Resolution.LeaseDuration != request.LeaseDuration {
			return ClaimReconcileResult{}, fmt.Errorf("controller claim resolution does not match its request")
		}
		resolution := *result.Resolution
		return ClaimReconcileResult{
			Resolution: &resolution, ResolutionCreated: result.ResolutionCreated,
		}, nil
	}
	assignment, err := s.assignmentForAttempt(ctx, *result.Assignment)
	if err != nil {
		return ClaimReconcileResult{}, err
	}
	if assignment.Proof.ClaimID != request.ClaimID ||
		assignment.Proof.HolderID != request.ExecutorID ||
		assignment.Controller.EpochID != request.AssignmentEpoch ||
		!claimRequestMatchesLease(request, assignment.Attempt.Lease) ||
		assignment.Attempt.Lease.ExpiresAt.Sub(assignment.Attempt.Lease.IssuedAt) != request.LeaseDuration {
		return ClaimReconcileResult{}, fmt.Errorf("reconciled assignment does not match its request")
	}
	return ClaimReconcileResult{Assignment: &assignment}, nil
}

func countClaimReconcileOutcomes(
	assignment *controllerstore.Attempt,
	resolution *controllerstore.AttemptClaimResolution,
	retired *controllerstore.RetiredClaimReceipt,
) int {
	count := 0
	if assignment != nil {
		count++
	}
	if resolution != nil {
		count++
	}
	if retired != nil {
		count++
	}
	return count
}

func claimRequestMatchesLease(
	request ClaimRequest,
	lease *controllerstore.AttemptLease,
) bool {
	if lease == nil {
		return false
	}
	if request.StreamID == "" && request.Sequence == 0 {
		return lease.StreamID == "" && lease.ClaimSequence == 0 && lease.AssignmentEpoch == ""
	}
	if request.StreamID == "" || request.Sequence < 1 {
		return false
	}
	return lease.StreamID == request.StreamID &&
		lease.ClaimSequence == request.Sequence &&
		lease.AssignmentEpoch == request.AssignmentEpoch
}

func (s *Service) assignmentForAttempt(
	ctx context.Context,
	attempt controllerstore.Attempt,
) (Assignment, error) {
	admission, found, err := s.admissions.Get(ctx, attempt.RunID)
	if err != nil {
		return Assignment{}, err
	}
	if !found || admission.Run.SpecDigest != attempt.SpecDigest {
		return Assignment{}, fmt.Errorf("claimed attempt does not match a durable admission")
	}
	if attempt.Lease == nil {
		return Assignment{}, fmt.Errorf("claimed attempt has no active lease")
	}
	epoch, err := s.store.CurrentAssignmentEpoch(ctx)
	if err != nil {
		return Assignment{}, err
	}
	return Assignment{
		Controller: epoch.Identity(), Attempt: attempt,
		Admission: admission, Proof: proofOf(attempt),
	}, nil
}

// Start binds the separately supplied executor principal to the lease holder
// and commits the boundary that must precede the first engine mutation.
func (s *Service) Start(
	ctx context.Context,
	executorPrincipal string,
	proof controllerstore.LeaseProof,
) (controllerstore.Attempt, error) {
	if s == nil || s.store == nil {
		return controllerstore.Attempt{}, fmt.Errorf("controller attempt service is not initialized")
	}
	if ctx == nil {
		return controllerstore.Attempt{}, fmt.Errorf("controller attempt start context is required")
	}
	if err := ctx.Err(); err != nil {
		return controllerstore.Attempt{}, err
	}
	if err := executorprincipal.RequireLeaseHolder(executorPrincipal, proof); err != nil {
		return controllerstore.Attempt{}, err
	}
	return s.store.StartAttempt(ctx, proof)
}

// Release returns an assignment to the queue only before Start succeeds.
func (s *Service) Release(
	ctx context.Context,
	proof controllerstore.LeaseProof,
	actorID string,
	reason string,
) (controllerstore.Attempt, error) {
	if s == nil || s.store == nil {
		return controllerstore.Attempt{}, fmt.Errorf("controller attempt service is not initialized")
	}
	return s.store.ReleaseAttemptLease(ctx, proof, actorID, reason)
}

// Expire records heartbeat expiry. Running attempts become reconciliation
// required rather than being retried blindly.
func (s *Service) Expire(
	ctx context.Context,
	proof controllerstore.LeaseProof,
	actorID string,
	reason string,
) (controllerstore.Attempt, error) {
	if s == nil || s.store == nil {
		return controllerstore.Attempt{}, fmt.Errorf("controller attempt service is not initialized")
	}
	return s.store.ExpireAttemptLease(ctx, proof, actorID, reason)
}

// SweepExpired records a bounded transactional batch of leases whose
// controller deadlines have elapsed. It does not infer that an executor
// stopped and never requeues running work.
func (s *Service) SweepExpired(
	ctx context.Context,
	request ExpirySweepRequest,
) (controllerstore.LeaseExpiryBatch, error) {
	if s == nil || s.store == nil {
		return controllerstore.LeaseExpiryBatch{}, fmt.Errorf("controller attempt service is not initialized")
	}
	return s.store.ExpireDueAttemptLeases(ctx, request.ActorID, request.Reason, request.Limit)
}

// RequeueReconciled requires content-addressed reconciliation evidence before
// an expired running attempt may re-enter the queue.
func (s *Service) RequeueReconciled(
	ctx context.Context,
	proof controllerstore.LeaseProof,
	actorID string,
	reason string,
	evidenceDigest string,
) (controllerstore.Attempt, error) {
	if s == nil || s.store == nil {
		return controllerstore.Attempt{}, fmt.Errorf("controller attempt service is not initialized")
	}
	return s.store.RequeueReconciledAttempt(ctx, proof, actorID, reason, evidenceDigest)
}

// Get returns one reconstructed attempt.
func (s *Service) Get(ctx context.Context, attemptID string) (controllerstore.Attempt, bool, error) {
	if s == nil || s.store == nil {
		return controllerstore.Attempt{}, false, fmt.Errorf("controller attempt service is not initialized")
	}
	return s.store.Attempt(ctx, attemptID)
}

// List returns attempts in queue-creation order.
func (s *Service) List(ctx context.Context, afterSequence int64, limit int) ([]controllerstore.Attempt, error) {
	if s == nil || s.store == nil {
		return nil, fmt.Errorf("controller attempt service is not initialized")
	}
	return s.store.Attempts(ctx, afterSequence, limit)
}

func mutationScope(run planner.PlannedRun) (string, error) {
	payload, err := json.Marshal(struct {
		TargetPoolID string `json:"target_pool_id"`
		TargetID     string `json:"target_id"`
	}{
		TargetPoolID: run.TargetPoolRef.ID,
		TargetID:     run.TargetRef.ID,
	})
	if err != nil {
		return "", fmt.Errorf("encode attempt mutation scope: %w", err)
	}
	if run.TargetPoolRef.ID == "" || run.TargetRef.ID == "" {
		return "", fmt.Errorf("admitted run target identity is incomplete")
	}
	digest := sha256.Sum256(payload)
	return "target:sha256:" + hex.EncodeToString(digest[:]), nil
}

func proofOf(attempt controllerstore.Attempt) controllerstore.LeaseProof {
	return controllerstore.LeaseProof{
		AttemptID:    attempt.AttemptID,
		ClaimID:      attempt.Lease.ClaimID,
		LeaseID:      attempt.Lease.LeaseID,
		HolderID:     attempt.Lease.HolderID,
		FencingToken: attempt.Lease.FencingToken,
	}
}
