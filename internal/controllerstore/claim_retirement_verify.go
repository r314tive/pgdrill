package controllerstore

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

type claimRetirementStreamKey struct {
	streamID        string
	assignmentEpoch string
}

type claimRetirementAcceptedPosition struct {
	baseline int64
	last     int64
	executor string
	ack      claimAcknowledgementPosition
}

type claimRetirementVerifiedHead struct {
	through    int64
	checkpoint string
	retiredAt  time.Time
}

func verifyClaimRetirements(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
) error {
	if metadata.schema < 12 || metadata.schema > currentSchema {
		return fmt.Errorf(
			"%w: claim retirements are unavailable in schema version %d",
			ErrUnsupportedSchema,
			metadata.schema,
		)
	}

	accepted, err := loadClaimRetirementAcceptedPositions(ctx, queryer)
	if err != nil {
		return err
	}
	knownEpochs, err := knownAssignmentEpochs(ctx, queryer, metadata)
	if err != nil {
		return err
	}
	state, err := loadClaimRetirementState(ctx, queryer)
	if err != nil {
		return err
	}
	if state.lastSequence < 0 ||
		(state.lastSequence == 0) != state.lastRetiredAt.IsZero() ||
		(!state.lastRetiredAt.IsZero() && state.lastRetiredAt.Before(metadata.createdAt)) {
		return fmt.Errorf("%w: invalid claim retirement state", ErrClaimStreamCorrupt)
	}

	checkpointRows, err := queryer.QueryContext(ctx, `
SELECT checkpoint_id
FROM controller_claim_retirement_checkpoints
ORDER BY sequence
`)
	if err != nil {
		return err
	}
	var checkpointIDs []string
	for checkpointRows.Next() {
		var checkpointID string
		if err := checkpointRows.Scan(&checkpointID); err != nil {
			checkpointRows.Close() //nolint:errcheck
			return err
		}
		checkpointIDs = append(checkpointIDs, checkpointID)
	}
	if err := checkpointRows.Err(); err != nil {
		checkpointRows.Close() //nolint:errcheck
		return err
	}
	if err := checkpointRows.Close(); err != nil {
		return err
	}
	if int64(len(checkpointIDs)) != state.lastSequence {
		return fmt.Errorf("%w: claim retirement sequence is not contiguous", ErrClaimStreamCorrupt)
	}

	heads := make(map[claimRetirementStreamKey]claimRetirementVerifiedHead)
	var previousGlobalTime time.Time
	for index, checkpointID := range checkpointIDs {
		checkpoint, found, err := loadClaimRetirementCheckpointByID(
			ctx, queryer, metadata.databaseID, checkpointID,
		)
		if err != nil {
			return err
		}
		if !found || checkpoint.Sequence != int64(index)+1 ||
			checkpoint.RetiredAt.Before(metadata.createdAt) ||
			(!previousGlobalTime.IsZero() && checkpoint.RetiredAt.Before(previousGlobalTime)) {
			return fmt.Errorf("%w: invalid claim retirement checkpoint sequence", ErrClaimStreamCorrupt)
		}
		previousGlobalTime = checkpoint.RetiredAt

		plan := checkpoint.Plan
		epochActivatedAt, knownEpoch := knownEpochs[plan.ControllerEpoch]
		if !knownEpoch || checkpoint.RetiredAt.Before(epochActivatedAt) {
			return fmt.Errorf("%w: claim retirement references an invalid controller epoch", ErrClaimStreamCorrupt)
		}
		key := claimRetirementStreamKey{
			streamID: plan.StreamID, assignmentEpoch: plan.AssignmentEpoch,
		}
		position, exists := accepted[key]
		if !exists || plan.ExecutorID != position.executor ||
			plan.BaselineSequence != position.baseline ||
			plan.ClaimStreamLastSequence < plan.ThroughSequence ||
			plan.ClaimStreamLastSequence > position.last ||
			plan.AcknowledgedThroughSequence > position.ack.acknowledgedThrough {
			return fmt.Errorf("%w: claim retirement plan does not match stream state", ErrClaimStreamCorrupt)
		}
		previous := heads[key]
		if previous.checkpoint == "" {
			previous.through = position.baseline - 1
		}
		if plan.PreviousRetiredThroughSequence != previous.through ||
			plan.PreviousCheckpointID != previous.checkpoint ||
			plan.ThroughSequence <= previous.through {
			return fmt.Errorf("%w: claim retirement checkpoint chain is not contiguous", ErrClaimStreamCorrupt)
		}

		latestCausalTime, err := verifyRetiredClaimInterval(
			ctx, queryer, metadata, plan,
		)
		if err != nil {
			return err
		}
		if checkpoint.RetiredAt.Before(latestCausalTime) {
			return fmt.Errorf("%w: claim retirement predates its eligible interval", ErrClaimStreamCorrupt)
		}
		heads[key] = claimRetirementVerifiedHead{
			through: plan.ThroughSequence, checkpoint: checkpoint.CheckpointID,
			retiredAt: checkpoint.RetiredAt,
		}
	}
	if state.lastSequence > 0 && !state.lastRetiredAt.Equal(previousGlobalTime) {
		return fmt.Errorf("%w: claim retirement state head is invalid", ErrClaimStreamCorrupt)
	}
	return verifyClaimRetirementPositions(ctx, queryer, accepted, heads)
}

func loadClaimRetirementAcceptedPositions(
	ctx context.Context,
	queryer schemaQueryer,
) (map[claimRetirementStreamKey]claimRetirementAcceptedPosition, error) {
	rows, err := queryer.QueryContext(ctx, `
SELECT positions.stream_id, positions.assignment_epoch,
       positions.baseline_sequence, positions.last_sequence,
       streams.executor_id
FROM controller_claim_stream_positions AS positions
JOIN controller_claim_streams AS streams
  ON streams.stream_id = positions.stream_id AND
     streams.assignment_epoch = positions.assignment_epoch
ORDER BY positions.stream_id, positions.assignment_epoch
`)
	if err != nil {
		return nil, err
	}
	result := make(map[claimRetirementStreamKey]claimRetirementAcceptedPosition)
	for rows.Next() {
		var key claimRetirementStreamKey
		var position claimRetirementAcceptedPosition
		if err := rows.Scan(
			&key.streamID, &key.assignmentEpoch,
			&position.baseline, &position.last, &position.executor,
		); err != nil {
			rows.Close() //nolint:errcheck
			return nil, err
		}
		if position.baseline < 1 || position.last < position.baseline {
			rows.Close() //nolint:errcheck
			return nil, fmt.Errorf("%w: invalid accepted claim retirement position", ErrClaimStreamCorrupt)
		}
		if _, duplicate := result[key]; duplicate {
			rows.Close() //nolint:errcheck
			return nil, fmt.Errorf("%w: duplicate accepted claim retirement position", ErrClaimStreamCorrupt)
		}
		result[key] = position
	}
	if err := rows.Err(); err != nil {
		rows.Close() //nolint:errcheck
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for key, position := range result {
		ack, err := loadClaimAcknowledgementPosition(
			ctx, queryer, key.streamID, key.assignmentEpoch,
		)
		if err != nil {
			return nil, err
		}
		if ack.baseline != position.baseline ||
			ack.acknowledgedThrough < position.baseline-1 ||
			ack.acknowledgedThrough > position.last {
			return nil, fmt.Errorf("%w: invalid acknowledgement position for retirement", ErrClaimStreamCorrupt)
		}
		position.ack = ack
		result[key] = position
	}
	return result, nil
}

func verifyRetiredClaimInterval(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
	plan ClaimRetirementPlan,
) (time.Time, error) {
	var latestCausalTime time.Time
	for sequence := plan.PreviousRetiredThroughSequence + 1; ; sequence++ {
		receipt, found, err := loadClaimOutcomeAcknowledgement(
			ctx, queryer, metadata.databaseID,
			`WHERE stream_id = ? AND assignment_epoch = ? AND claim_sequence = ?`,
			plan.StreamID, plan.AssignmentEpoch, sequence,
		)
		if err != nil {
			return time.Time{}, err
		}
		if !found {
			return time.Time{}, fmt.Errorf("%w: retired claim acknowledgement is absent", ErrClaimStreamCorrupt)
		}
		eligibleAt, err := requireClaimRetirementOutcomeEligible(ctx, queryer, metadata, receipt)
		if err != nil {
			return time.Time{}, fmt.Errorf("%w: retired claim is no longer eligible: %v", ErrClaimStreamCorrupt, err)
		}
		if receipt.AcknowledgedAt.After(latestCausalTime) {
			latestCausalTime = receipt.AcknowledgedAt
		}
		if eligibleAt.After(latestCausalTime) {
			latestCausalTime = eligibleAt
		}
		if sequence == plan.ThroughSequence {
			if receipt.Acknowledgement.AcknowledgementID != plan.BoundaryAcknowledgementID {
				return time.Time{}, fmt.Errorf("%w: retirement boundary acknowledgement changed", ErrClaimStreamCorrupt)
			}
			break
		}
	}
	return latestCausalTime, nil
}

func verifyClaimRetirementPositions(
	ctx context.Context,
	queryer schemaQueryer,
	accepted map[claimRetirementStreamKey]claimRetirementAcceptedPosition,
	heads map[claimRetirementStreamKey]claimRetirementVerifiedHead,
) error {
	rows, err := queryer.QueryContext(ctx, `
SELECT stream_id, assignment_epoch, baseline_sequence,
       retired_through_sequence, last_checkpoint_id, advanced_at
FROM controller_claim_retirement_positions
ORDER BY stream_id, assignment_epoch
`)
	if err != nil {
		return err
	}
	seen := make(map[claimRetirementStreamKey]bool)
	for rows.Next() {
		var key claimRetirementStreamKey
		var baseline, retiredThrough int64
		var checkpointID, advancedAtRaw sql.NullString
		if err := rows.Scan(
			&key.streamID, &key.assignmentEpoch, &baseline, &retiredThrough,
			&checkpointID, &advancedAtRaw,
		); err != nil {
			rows.Close() //nolint:errcheck
			return err
		}
		position, exists := accepted[key]
		if !exists || seen[key] || baseline != position.baseline ||
			retiredThrough < baseline-1 || retiredThrough > position.ack.acknowledgedThrough {
			rows.Close() //nolint:errcheck
			return fmt.Errorf("%w: invalid materialized claim retirement position", ErrClaimStreamCorrupt)
		}
		seen[key] = true
		head := heads[key]
		if head.checkpoint == "" {
			if retiredThrough != baseline-1 || checkpointID.Valid || advancedAtRaw.Valid {
				rows.Close() //nolint:errcheck
				return fmt.Errorf("%w: empty claim retirement position has detail", ErrClaimStreamCorrupt)
			}
			continue
		}
		if retiredThrough != head.through || !checkpointID.Valid ||
			checkpointID.String != head.checkpoint || !advancedAtRaw.Valid {
			rows.Close() //nolint:errcheck
			return fmt.Errorf("%w: claim retirement position head is invalid", ErrClaimStreamCorrupt)
		}
		advancedAt, err := parseCanonicalTime(advancedAtRaw.String)
		if err != nil || !advancedAt.Equal(head.retiredAt) {
			rows.Close() //nolint:errcheck
			return fmt.Errorf("%w: claim retirement position time is invalid", ErrClaimStreamCorrupt)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close() //nolint:errcheck
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(seen) != len(accepted) {
		return fmt.Errorf("%w: accepted claim stream lacks retirement position", ErrClaimStreamCorrupt)
	}
	return nil
}
