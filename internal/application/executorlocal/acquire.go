package executorlocal

import (
	"context"
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/application/assignmentacquire"
	"github.com/r314tive/pgdrill/internal/application/executorsupervisor"
	"github.com/r314tive/pgdrill/internal/controllerstore"
)

// AcquireOne acquires one more assignment before Run, or reconciles an exact
// pending request after process/response loss. Each new request requires fresh
// startup reconciliation and available worker capacity. It neither executes
// an engine nor enrolls a stream. The caller chooses when to invoke Run.
func (o *Owner) AcquireOne(ctx context.Context, lease time.Duration) (assignmentacquire.Result, error) {
	if o == nil || o.supervisor == nil {
		return assignmentacquire.Result{}, fmt.Errorf("local executor owner is not initialized")
	}
	if ctx == nil {
		return assignmentacquire.Result{}, fmt.Errorf("local executor acquisition context is required")
	}
	if err := ctx.Err(); err != nil {
		return assignmentacquire.Result{}, err
	}
	o.mu.Lock()
	if o.used || o.closed {
		o.mu.Unlock()
		return assignmentacquire.Result{}, ErrSessionUsed
	}
	if o.running {
		o.mu.Unlock()
		return assignmentacquire.Result{}, ErrSessionRunning
	}
	o.running = true
	o.mu.Unlock()
	defer func() { o.mu.Lock(); o.running = false; o.mu.Unlock() }()
	_, pending, err := o.journal.PendingAssignmentClaim(ctx)
	if err != nil {
		return assignmentacquire.Result{}, err
	}
	if !pending {
		if lease < controllerstore.MinAttemptLeaseDuration || lease > controllerstore.MaxAttemptLeaseDuration {
			return assignmentacquire.Result{}, fmt.Errorf("local executor lease must be between %s and %s", controllerstore.MinAttemptLeaseDuration, controllerstore.MaxAttemptLeaseDuration)
		}
		startup, err := o.reconcileStartup(ctx)
		if err != nil {
			return assignmentacquire.Result{}, err
		}
		if startup.Active >= o.options.MaxWorkers {
			return assignmentacquire.Result{}, executorsupervisor.ErrWorkerCapacity
		}
	}
	epoch, err := o.controller.CurrentAssignmentEpoch(ctx)
	if err != nil {
		return assignmentacquire.Result{}, err
	}
	if epoch.DatabaseID != o.options.ControllerID {
		return assignmentacquire.Result{}, fmt.Errorf("local executor controller identity differs")
	}
	service, err := assignmentacquire.New(assignmentacquire.Config{
		ControllerID: epoch.DatabaseID, AssignmentEpoch: epoch.EpochID,
	}, o.journal, o.dispatch)
	if err != nil {
		return assignmentacquire.Result{}, err
	}
	return service.AcquireOne(ctx, lease)
}
