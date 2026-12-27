// Package executorwork maps reconciled controller authority to the only worker
// lifecycle that may own each retained executor assignment.
package executorwork

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/application/executorrun"
	"github.com/r314tive/pgdrill/internal/application/executorsupervisor"
	"github.com/r314tive/pgdrill/internal/executor"
)

var (
	// ErrStartupAssignment reports an active startup disposition that is not
	// exactly bound to its retained assignment.
	ErrStartupAssignment = errors.New("executor startup assignment is invalid")
	// ErrAuthorityState reports an active authority state for which this process
	// has no safe worker lifecycle.
	ErrAuthorityState = errors.New("executor startup authority state is unsupported")
	// ErrAssignedExecutionIncomplete reports a runner that returned success
	// without a validated durable terminal commit.
	ErrAssignedExecutionIncomplete = errors.New("assigned execution returned without terminal commit")
)

// AssignedExecutor runs one newly leased immutable assignment through the
// engine and controller terminal boundary.
type AssignedExecutor interface {
	Execute(
		context.Context,
		string,
		attemptdispatch.AssignmentSnapshot,
	) (executorrun.Result, error)
}

// RunningRecoveryFactory constructs the fail-closed lifecycle used for an
// assignment the controller already records as running.
type RunningRecoveryFactory interface {
	NewWorker(executor.StartupAssignment) (executorsupervisor.Worker, error)
}

// Factory maps durable startup authority to its single completing lifecycle.
type Factory struct {
	principal string
	runner    AssignedExecutor
	recovery  RunningRecoveryFactory
}

// New validates construction-only dependencies. The principal must be supplied
// independently of every assignment snapshot.
func New(
	principal string,
	runner AssignedExecutor,
	recovery RunningRecoveryFactory,
) (*Factory, error) {
	if runner == nil {
		return nil, fmt.Errorf("assigned executor is required")
	}
	if recovery == nil {
		return nil, fmt.Errorf("running recovery worker factory is required")
	}
	if err := executorprincipal.Validate(principal); err != nil {
		return nil, fmt.Errorf("validate executor principal: %w", err)
	}
	return &Factory{principal: principal, runner: runner, recovery: recovery}, nil
}

// NewWorker chooses exactly one lifecycle without starting work or mutating an
// external target. The supervisor activates durable ownership before Run.
func (f *Factory) NewWorker(
	startup executor.StartupAssignment,
) (executorsupervisor.WorkerPlan, error) {
	if f == nil || f.runner == nil || f.recovery == nil {
		return executorsupervisor.WorkerPlan{}, fmt.Errorf("executor worker factory is not initialized")
	}
	assignment, err := validateActiveStartupAssignment(startup)
	if err != nil {
		return executorsupervisor.WorkerPlan{}, err
	}
	if err := executorprincipal.RequireLeaseHolder(f.principal, assignment.Proof); err != nil {
		return executorsupervisor.WorkerPlan{}, err
	}

	switch startup.Observation.AuthorityState {
	case executor.StartupAuthorityLeased:
		return executorsupervisor.WorkerPlan{
			Worker: &assignedWorker{
				principal: f.principal,
				runner:    f.runner,
				snapshot:  startup.Assignment.Snapshot,
			},
			ExitPolicy: executorsupervisor.ExitPolicyCompleting,
		}, nil
	case executor.StartupAuthorityRunning:
		worker, err := f.recovery.NewWorker(startup)
		if err != nil {
			return executorsupervisor.WorkerPlan{}, fmt.Errorf(
				"construct retained running recovery worker: %w",
				err,
			)
		}
		if worker == nil {
			return executorsupervisor.WorkerPlan{}, fmt.Errorf(
				"construct retained running recovery worker: worker is nil",
			)
		}
		return executorsupervisor.WorkerPlan{
			Worker: worker, ExitPolicy: executorsupervisor.ExitPolicyCompleting,
		}, nil
	default:
		return executorsupervisor.WorkerPlan{}, fmt.Errorf(
			"%w: %q",
			ErrAuthorityState,
			startup.Observation.AuthorityState,
		)
	}
}

type assignedWorker struct {
	principal string
	runner    AssignedExecutor
	snapshot  attemptdispatch.AssignmentSnapshot
}

func (w *assignedWorker) Run(ctx context.Context) error {
	if w == nil || w.runner == nil {
		return fmt.Errorf("assigned execution worker is not initialized")
	}
	result, err := w.runner.Execute(ctx, w.principal, w.snapshot)
	if errors.Is(err, executorrun.ErrHeartbeatShutdownTimeout) {
		return errors.Join(executorsupervisor.ErrWorkerShutdownTimeout, err)
	}
	if result.TerminalCommitted {
		return nil
	}
	if err != nil {
		return err
	}
	return ErrAssignedExecutionIncomplete
}

func validateActiveStartupAssignment(
	startup executor.StartupAssignment,
) (attemptdispatch.Assignment, error) {
	record := startup.Assignment
	observation := startup.Observation
	assignment, err := record.Assignment()
	if err != nil {
		return attemptdispatch.Assignment{}, fmt.Errorf("%w: %v", ErrStartupAssignment, err)
	}
	if startup.Disposition != executor.StartupDispositionActive ||
		observation.Disposition != executor.StartupDispositionActive ||
		observation.ControllerID == "" || observation.SessionID == "" ||
		observation.Generation < 1 ||
		observation.ClaimID != record.ClaimID ||
		observation.AssignmentDigest != record.AssignmentDigest ||
		observation.AttemptID != record.AttemptID ||
		observation.LeaseID != record.LeaseID ||
		observation.HolderID != record.HolderID ||
		observation.LeaseGeneration != record.LeaseGeneration ||
		observation.FencingToken != record.FencingToken ||
		observation.ObservedAt.IsZero() || observation.ObservedAt.Location() != time.UTC ||
		observation.ObservedAt.Before(record.AdmittedAt) ||
		observation.ControllerExpiresAt.IsZero() ||
		observation.ControllerExpiresAt.Location() != time.UTC ||
		!observation.ControllerExpiresAt.After(observation.ObservedAt) ||
		observation.ControllerExpiresAt.Before(record.KnownExpiresAt) ||
		observation.EventSequence < assignment.Attempt.LastEventSequence {
		return attemptdispatch.Assignment{}, ErrStartupAssignment
	}
	return assignment, nil
}
