// Package terminalintake validates and durably accepts one engine report
// before publishing its content identity as controller terminal state.
package terminalintake

import (
	"context"
	"errors"
	"fmt"

	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

var (
	// ErrReportStoreRequired reports a missing durable terminal report store.
	ErrReportStoreRequired = errors.New("terminal report store is required")
	// ErrReportIdentity reports a valid engine report bound to another durable
	// run, attempt, or spec.
	ErrReportIdentity = errors.New("terminal report identity does not match controller attempt")
)

// ReportStore durably accepts a current terminal engine report. Implementations
// must make an exact retry idempotent and reject identity reuse with different
// content.
type ReportStore interface {
	SaveCandidate(context.Context, report.Candidate) error
}

// Service coordinates immutable report persistence with controller terminal
// state. It does not construct reports, verdicts, events, or artifact blobs.
type Service struct {
	attempts *controllerstore.Store
	reports  ReportStore
}

// CompleteRequest binds one produced report to its exact active lease.
type CompleteRequest struct {
	Proof  controllerstore.LeaseProof
	Report model.DrillResult
}

// CompleteResult contains the terminal attempt and canonical report identity.
type CompleteResult struct {
	Attempt        controllerstore.Attempt
	ReportIdentity report.ProducedReportIdentity
	Created        bool
}

// New returns a terminal-intake service over one controller and report store.
func New(attempts *controllerstore.Store, reports ReportStore) (*Service, error) {
	if attempts == nil {
		return nil, fmt.Errorf("controller attempt store is required")
	}
	if reports == nil {
		return nil, ErrReportStoreRequired
	}
	return &Service{attempts: attempts, reports: reports}, nil
}

// Complete binds the separately supplied executor principal to the lease
// holder, then validates and saves the exact engine report before publishing its
// status and digest to the controller ledger. Every retry repeats the immutable
// report store write before retrying the idempotent terminal transition.
func (s *Service) Complete(
	ctx context.Context,
	executorPrincipal string,
	request CompleteRequest,
) (CompleteResult, error) {
	if s == nil || s.attempts == nil || s.reports == nil {
		return CompleteResult{}, fmt.Errorf("controller terminal intake service is not initialized")
	}
	if ctx == nil {
		return CompleteResult{}, fmt.Errorf("controller terminal intake context is required")
	}
	if err := ctx.Err(); err != nil {
		return CompleteResult{}, err
	}
	if err := executorprincipal.RequireLeaseHolder(executorPrincipal, request.Proof); err != nil {
		return CompleteResult{}, err
	}
	candidate, err := report.PrepareCandidate(request.Report)
	if err != nil {
		return CompleteResult{}, fmt.Errorf("validate terminal engine report: %w", err)
	}
	identity := candidate.Identity()
	id := candidate.Attempt()
	attempt, found, err := s.attempts.Attempt(ctx, request.Proof.AttemptID)
	if err != nil {
		return CompleteResult{}, err
	}
	if !found {
		return CompleteResult{}, controllerstore.ErrAttemptNotFound
	}
	if id.RunID != attempt.RunID || id.AttemptID != attempt.AttemptID ||
		id.SpecDigest != attempt.SpecDigest {
		return CompleteResult{}, fmt.Errorf(
			"%w: report run=%q attempt=%q spec=%q; controller run=%q attempt=%q spec=%q",
			ErrReportIdentity,
			id.RunID,
			id.AttemptID,
			id.SpecDigest,
			attempt.RunID,
			attempt.AttemptID,
			attempt.SpecDigest,
		)
	}
	status := string(candidate.Status())
	switch attempt.State {
	case controllerstore.AttemptStateRunning:
		if !matchesProof(attempt.Lease, request.Proof) {
			return CompleteResult{}, controllerstore.ErrAttemptLeaseLost
		}
	case controllerstore.AttemptStateTerminal:
		if attempt.Terminal == nil || attempt.Terminal.Status != status ||
			attempt.Terminal.ReportDigest != identity.Digest {
			return CompleteResult{}, fmt.Errorf(
				"%w: terminal attempt is bound to a different report",
				controllerstore.ErrAttemptConflict,
			)
		}
	default:
		return CompleteResult{}, controllerstore.ErrAttemptState
	}

	if err := s.reports.SaveCandidate(ctx, candidate); err != nil {
		return CompleteResult{}, fmt.Errorf("persist terminal engine report: %w", err)
	}
	completed, err := s.attempts.CompleteAttempt(ctx, request.Proof, status, identity.Digest)
	if err != nil {
		return CompleteResult{}, fmt.Errorf("publish controller terminal report reference: %w", err)
	}
	return CompleteResult{
		Attempt:        completed.Attempt,
		ReportIdentity: identity,
		Created:        completed.Created,
	}, nil
}

func matchesProof(lease *controllerstore.AttemptLease, proof controllerstore.LeaseProof) bool {
	return lease != nil && lease.ClaimID == proof.ClaimID && lease.LeaseID == proof.LeaseID &&
		lease.HolderID == proof.HolderID && lease.FencingToken == proof.FencingToken
}
