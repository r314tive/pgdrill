package executorstartup

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
)

var (
	// ErrControllerMismatch reports a controller database or attempt that does
	// not match the configured authority domain and retained assignment.
	ErrControllerMismatch = errors.New("executor startup controller state does not match assignment")
	// ErrControllerAuthorityStale reports active ledger authority whose
	// deadline has already passed at observation time.
	ErrControllerAuthorityStale = errors.New("executor startup controller authority is already expired")
	// ErrControllerReconciliationPending reports a controller restore gate that
	// still blocks assignment and lease renewal.
	ErrControllerReconciliationPending = errors.New("executor startup controller reconciliation is pending")
)

// ControllerReader is the in-process authority surface used by LocalObserver.
type ControllerReader interface {
	Diagnostics(context.Context) (controllerstore.Diagnostics, error)
	Attempt(context.Context, string) (controllerstore.Attempt, bool, error)
}

// LocalObserver maps one controller-store attempt into point-in-time startup
// evidence. Access to the process-locked local store is its trust boundary.
type LocalObserver struct {
	controller ControllerReader
	now        func() time.Time
}

// NewLocalObserver returns an in-process observer over a process-locked local
// controller store.
func NewLocalObserver(controller ControllerReader) (*LocalObserver, error) {
	return newLocalObserver(controller, time.Now)
}

func newLocalObserver(
	controller ControllerReader,
	now func() time.Time,
) (*LocalObserver, error) {
	if controller == nil {
		return nil, fmt.Errorf("executor startup controller reader is required")
	}
	if now == nil {
		return nil, fmt.Errorf("executor startup observer clock is required")
	}
	return &LocalObserver{controller: controller, now: now}, nil
}

// Observe reads the controller database identity and exact attempt state on
// every call. It never changes controller state or treats elapsed time as a
// durable expiry transition.
func (o *LocalObserver) Observe(
	ctx context.Context,
	request ObservationRequest,
) (executor.StartupObservation, error) {
	if o == nil || o.controller == nil || o.now == nil {
		return executor.StartupObservation{}, fmt.Errorf("executor startup local observer is not initialized")
	}
	if ctx == nil {
		return executor.StartupObservation{}, fmt.Errorf("executor startup observation context is required")
	}
	if err := ctx.Err(); err != nil {
		return executor.StartupObservation{}, err
	}
	diagnostics, err := o.controller.Diagnostics(ctx)
	if err != nil {
		return executor.StartupObservation{}, err
	}
	if diagnostics.DatabaseID != request.Session.ControllerID {
		return executor.StartupObservation{}, ErrControllerMismatch
	}
	if diagnostics.AssignmentBlocked || len(diagnostics.PendingReconciliation) != 0 {
		return executor.StartupObservation{}, ErrControllerReconciliationPending
	}
	attempt, found, err := o.controller.Attempt(ctx, request.Assignment.AttemptID)
	if err != nil {
		return executor.StartupObservation{}, err
	}
	observedAt := o.now().UTC()
	if observedAt.IsZero() {
		return executor.StartupObservation{}, fmt.Errorf("executor startup observation time is invalid")
	}
	observation := observationIdentity(request)
	observation.ObservedAt = observedAt
	if observation.ObservedAt.Before(request.Session.StartedAt) {
		observation.ObservedAt = request.Session.StartedAt
	}
	if observation.ObservedAt.Before(request.Assignment.AdmittedAt) {
		observation.ObservedAt = request.Assignment.AdmittedAt
	}
	if !found {
		observation.Disposition = executor.StartupDispositionInactive
		observation.AuthorityState = executor.StartupAuthorityAbsent
		return observation, nil
	}
	if attempt.AttemptID != request.Assignment.AttemptID ||
		attempt.RunID != request.Assignment.RunID ||
		attempt.SpecDigest != request.Assignment.SpecDigest ||
		attempt.MutationScope != request.Assignment.MutationScope {
		return executor.StartupObservation{}, ErrControllerMismatch
	}
	if observation.ObservedAt.Before(attempt.UpdatedAt) {
		observation.ObservedAt = attempt.UpdatedAt.UTC()
	}
	observation.EventSequence = attempt.LastEventSequence

	switch attempt.State {
	case controllerstore.AttemptStateLeased, controllerstore.AttemptStateRunning:
		if attempt.Lease == nil {
			return executor.StartupObservation{}, ErrControllerMismatch
		}
		if exactLease(request.Assignment, *attempt.Lease) {
			if !attempt.Lease.ExpiresAt.After(observation.ObservedAt) {
				return executor.StartupObservation{}, ErrControllerAuthorityStale
			}
			observation.Disposition = executor.StartupDispositionActive
			if attempt.State == controllerstore.AttemptStateLeased {
				observation.AuthorityState = executor.StartupAuthorityLeased
			} else {
				observation.AuthorityState = executor.StartupAuthorityRunning
			}
			observation.ControllerExpiresAt = attempt.Lease.ExpiresAt.UTC()
			return observation, nil
		}
		observation.Disposition = executor.StartupDispositionInactive
		observation.AuthorityState = executor.StartupAuthoritySuperseded
		return observation, nil
	case controllerstore.AttemptStateQueued:
		observation.Disposition = executor.StartupDispositionInactive
		observation.AuthorityState = executor.StartupAuthorityReleased
	case controllerstore.AttemptStateReconciliationRequired:
		observation.Disposition = executor.StartupDispositionInactive
		observation.AuthorityState = executor.StartupAuthorityExpired
	case controllerstore.AttemptStateTerminal:
		observation.Disposition = executor.StartupDispositionInactive
		observation.AuthorityState = executor.StartupAuthorityTerminal
	default:
		return executor.StartupObservation{}, ErrControllerMismatch
	}
	if attempt.Lease != nil {
		return executor.StartupObservation{}, ErrControllerMismatch
	}
	return observation, nil
}

func observationIdentity(request ObservationRequest) executor.StartupObservation {
	assignment := request.Assignment
	return executor.StartupObservation{
		ControllerID: request.Session.ControllerID,
		SessionID:    request.Session.SessionID, Generation: request.Session.Generation,
		ClaimID: assignment.ClaimID, AssignmentDigest: assignment.AssignmentDigest,
		AttemptID: assignment.AttemptID, LeaseID: assignment.LeaseID,
		HolderID: assignment.HolderID, LeaseGeneration: assignment.LeaseGeneration,
		FencingToken: assignment.FencingToken,
	}
}

func exactLease(assignment executor.AssignmentRecord, lease controllerstore.AttemptLease) bool {
	return lease.ClaimID == assignment.ClaimID && lease.LeaseID == assignment.LeaseID &&
		lease.HolderID == assignment.HolderID && lease.Generation == assignment.LeaseGeneration &&
		lease.FencingToken == assignment.FencingToken
}
