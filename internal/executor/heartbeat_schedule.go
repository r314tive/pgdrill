package executor

import (
	"context"
	"database/sql"
	"fmt"
)

// HeartbeatScheduleState returns one assignment and its optional pending
// heartbeat from the same local transaction. Controller time remains
// authoritative; this snapshot grants no execution or liveness authority.
func (j *Journal) HeartbeatScheduleState(
	ctx context.Context,
	claimID string,
) (HeartbeatScheduleState, error) {
	if ctx == nil {
		return HeartbeatScheduleState{}, fmt.Errorf("executor heartbeat schedule context is required")
	}
	if err := ctx.Err(); err != nil {
		return HeartbeatScheduleState{}, err
	}
	if !claimIDPattern.MatchString(claimID) {
		return HeartbeatScheduleState{}, fmt.Errorf("executor claim id %q is invalid", claimID)
	}

	var result HeartbeatScheduleState
	err := j.withDatabase(func(database *sql.DB) error {
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		metadata, err := validateSchemaMetadata(ctx, tx, currentSchema)
		if err != nil {
			return err
		}
		if err := j.validateMetadata(metadata); err != nil {
			return err
		}
		assignment, found, err := loadAssignmentByClaim(ctx, tx, claimID)
		if err != nil {
			return err
		}
		if !found {
			return ErrAssignmentNotFound
		}
		pending, found, err := loadPendingHeartbeat(ctx, tx, assignment.AssignmentRecord)
		if err != nil {
			return err
		}
		result.Assignment = assignment.AssignmentRecord
		if found {
			pendingCopy := pending
			result.PendingHeartbeat = &pendingCopy
		}
		return tx.Commit()
	})
	if err != nil {
		return HeartbeatScheduleState{}, fmt.Errorf("read executor heartbeat schedule state: %w", err)
	}
	return result, nil
}
