// Package executorstartup reconciles retained executor assignments against one
// trusted controller authority view before per-claim workers may start.
package executorstartup

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/r314tive/pgdrill/internal/executor"
)

var (
	controllerIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

	// ErrObserverRequired reports a missing trusted authority observer.
	ErrObserverRequired = errors.New("executor startup authority observer is required")
	// ErrObservationMismatch reports a response that does not identify the
	// current session and retained assignment exactly.
	ErrObservationMismatch = errors.New("executor startup observation does not match request")
	// ErrReconciliationPage reports an invalid or non-progressing journal page.
	ErrReconciliationPage = errors.New("executor startup reconciliation page is invalid")
)

// Journal is the durable executor boundary required by the startup service.
type Journal interface {
	BeginStartupReconciliation(context.Context, string) (executor.StartupSession, error)
	ReconciliationAssignments(
		context.Context,
		executor.ReconciliationSnapshot,
		executor.ReconciliationCursor,
		int,
	) (executor.ReconciliationPage, error)
	CommitStartupReconciliation(
		context.Context,
		executor.StartupSession,
		[]executor.StartupObservation,
	) (executor.StartupSession, error)
}

// Observer returns one trusted, independently current authority conclusion.
// The service validates identity; the journal validates freshness and
// continuity. Transport authentication belongs to the observer implementation.
type Observer interface {
	Observe(context.Context, ObservationRequest) (executor.StartupObservation, error)
}

// ObservationRequest binds an observer call to one random startup session and
// one exact retained assignment. PendingHeartbeat is historical local state;
// the observer must query controller authority independently.
type ObservationRequest struct {
	Session          executor.StartupSession
	Assignment       executor.AssignmentRecord
	PendingHeartbeat *executor.Heartbeat
}

// Config binds startup reconciliation to one controller and bounded page size.
type Config struct {
	ControllerID string
	PageLimit    int
}

// Result summarizes one committed complete startup pass.
type Result struct {
	Session  executor.StartupSession
	Observed int
	Active   int
	Inactive int
}

// Service coordinates read-only observation and one final durable commit. It
// performs no retry, transport authentication, assignment polling, or worker
// start.
type Service struct {
	journal  Journal
	observer Observer
	config   Config
}

// New validates dependencies and immutable startup policy.
func New(journal Journal, observer Observer, config Config) (*Service, error) {
	if journal == nil {
		return nil, fmt.Errorf("executor startup journal is required")
	}
	if observer == nil {
		return nil, ErrObserverRequired
	}
	if !controllerIDPattern.MatchString(config.ControllerID) {
		return nil, fmt.Errorf("executor startup controller identity is invalid")
	}
	if config.PageLimit < 1 || config.PageLimit > executor.MaxReconciliationPageLimit {
		return nil, fmt.Errorf(
			"executor startup page limit must be between 1 and %d",
			executor.MaxReconciliationPageLimit,
		)
	}
	return &Service{journal: journal, observer: observer, config: config}, nil
}

// Reconcile invalidates any prior startup session, observes every retained
// assignment in deterministic pages, and commits only the complete unchanged
// result. Any error leaves worker ownership unavailable.
func (s *Service) Reconcile(ctx context.Context) (Result, error) {
	if s == nil || s.journal == nil || s.observer == nil {
		return Result{}, fmt.Errorf("executor startup service is not initialized")
	}
	if ctx == nil {
		return Result{}, fmt.Errorf("executor startup context is required")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	session, err := s.journal.BeginStartupReconciliation(ctx, s.config.ControllerID)
	if err != nil {
		return Result{}, err
	}
	observations := make([]executor.StartupObservation, 0, session.Snapshot.AssignmentCount)
	result := Result{}
	var cursor executor.ReconciliationCursor
	lastClaimID := ""
	for {
		page, err := s.journal.ReconciliationAssignments(
			ctx,
			session.Snapshot,
			cursor,
			s.config.PageLimit,
		)
		if err != nil {
			return Result{}, err
		}
		if len(page.Assignments) > s.config.PageLimit {
			return Result{}, fmt.Errorf(
				"%w: returned %d assignments, limit is %d",
				ErrReconciliationPage,
				len(page.Assignments),
				s.config.PageLimit,
			)
		}
		if !page.Complete && len(page.Assignments) == 0 {
			return Result{}, fmt.Errorf("%w: incomplete page made no progress", ErrReconciliationPage)
		}
		for _, retained := range page.Assignments {
			claimID := retained.Assignment.ClaimID
			if claimID == "" || claimID <= lastClaimID ||
				len(observations) == session.Snapshot.AssignmentCount {
				return Result{}, fmt.Errorf("%w: assignment order or count is invalid", ErrReconciliationPage)
			}
			lastClaimID = claimID
			request := ObservationRequest{
				Session: session, Assignment: retained.Assignment,
			}
			if retained.PendingHeartbeat != nil {
				pending := *retained.PendingHeartbeat
				request.PendingHeartbeat = &pending
			}
			observation, err := s.observer.Observe(ctx, request)
			if err != nil {
				return Result{}, err
			}
			if err := validateObservationIdentity(request, observation); err != nil {
				return Result{}, err
			}
			observations = append(observations, observation)
			result.Observed++
			switch observation.Disposition {
			case executor.StartupDispositionActive:
				result.Active++
			case executor.StartupDispositionInactive:
				result.Inactive++
			default:
				return Result{}, fmt.Errorf("%w: unsupported disposition", ErrObservationMismatch)
			}
		}
		if page.Complete {
			break
		}
		cursor = page.Next
	}
	if result.Observed != session.Snapshot.AssignmentCount {
		return Result{}, fmt.Errorf(
			"%w: observed %d assignments, expected %d",
			ErrObservationMismatch,
			result.Observed,
			session.Snapshot.AssignmentCount,
		)
	}
	committed, err := s.journal.CommitStartupReconciliation(ctx, session, observations)
	if err != nil {
		return Result{}, err
	}
	result.Session = committed
	return result, nil
}

func validateObservationIdentity(
	request ObservationRequest,
	observation executor.StartupObservation,
) error {
	assignment := request.Assignment
	if observation.ControllerID != request.Session.ControllerID ||
		observation.SessionID != request.Session.SessionID ||
		observation.Generation != request.Session.Generation ||
		observation.ClaimID != assignment.ClaimID ||
		observation.AssignmentDigest != assignment.AssignmentDigest ||
		observation.AttemptID != assignment.AttemptID ||
		observation.LeaseID != assignment.LeaseID ||
		observation.HolderID != assignment.HolderID ||
		observation.LeaseGeneration != assignment.LeaseGeneration ||
		observation.FencingToken != assignment.FencingToken {
		return ErrObservationMismatch
	}
	return nil
}
