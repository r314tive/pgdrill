package executor

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"time"

	"github.com/r314tive/pgdrill/internal/controllerstore"
)

// beginAssignmentAcquisition runs only after full journal verification. A ready
// snapshot remains frozen until the pending request is durably resolved. No
// worker can activate it or mutate its heartbeat/assignment set in that phase.
func beginAssignmentAcquisition(ctx context.Context, tx *sql.Tx, metadata journalMetadata, controller controllerstore.AssignmentEpochIdentity) (time.Time, error) {
	state, err := loadStartupState(ctx, tx)
	if err != nil {
		return time.Time{}, err
	}
	if state.phase != string(StartupPhaseReady) {
		return time.Time{}, requireAssignmentClaimPreparationAllowed(ctx, tx)
	}
	if state.controllerID != controller.DatabaseID || state.generation == math.MaxInt64 {
		return time.Time{}, ErrAssignmentClaimBlocked
	}
	if state.assignmentCount >= maxRetainedAssignments {
		return time.Time{}, fmt.Errorf("executor journal retains the maximum %d assignments", maxRetainedAssignments)
	}
	snapshot, err := loadReconciliationSnapshot(ctx, tx, metadata)
	if err != nil {
		return time.Time{}, err
	}
	if err := requireReconciliationSnapshot(startupSessionFromState(metadata, state).Snapshot, snapshot); err != nil {
		return time.Time{}, err
	}
	updated, err := tx.ExecContext(ctx, `
UPDATE executor_startup_state SET phase = 'acquiring'
WHERE singleton = 1 AND generation = ? AND phase = 'ready'
`, state.generation)
	if err != nil {
		return time.Time{}, err
	}
	if n, err := updated.RowsAffected(); err != nil || n != 1 {
		return time.Time{}, ErrStartupSessionChanged
	}
	return state.committedAt, nil
}

func requirePendingAcquisitionBoundary(ctx context.Context, queryer schemaQueryer, metadata journalMetadata, claim AssignmentClaim) error {
	state, err := loadStartupState(ctx, queryer)
	if err != nil {
		return err
	}
	if metadata.schema >= 11 && state.phase == string(StartupPhaseAcquiring) {
		if claim.ControllerID != state.controllerID || claim.PreparedAt.Before(state.committedAt) {
			return ErrAssignmentClaimBlocked
		}
		return nil
	}
	return requireAssignmentClaimPreparationAllowed(ctx, queryer)
}

// The claim outcome and invalidation of the frozen snapshot share the caller's
// transaction. Reconciliation must observe any new assignment before execution.
func finishAssignmentAcquisition(ctx context.Context, tx *sql.Tx) error {
	state, err := loadStartupState(ctx, tx)
	if err != nil {
		return err
	}
	if state.phase == string(StartupPhaseAcquiring) {
		return resetStartupState(ctx, tx, state)
	}
	return nil
}
