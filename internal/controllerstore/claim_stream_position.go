package controllerstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
)

type claimStreamPosition struct {
	streamID        string
	assignmentEpoch string
	baseline        int64
	lastSequence    int64
	lastClaimID     string
	found           bool
}

func claimRequestHasStream(request ClaimRequest) bool {
	return request.StreamID != "" && request.Sequence > 0
}

func requireNextClaimStreamPosition(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
	request ClaimRequest,
) (claimStreamPosition, error) {
	identity := ClaimStreamIdentity{
		StreamID:        request.StreamID,
		ExecutorID:      request.HolderID,
		AssignmentEpoch: request.AssignmentEpoch,
	}
	enrollment, found, err := loadClaimStreamEnrollment(
		ctx,
		queryer,
		metadata.databaseID,
		identity,
	)
	if err != nil {
		return claimStreamPosition{}, err
	}
	if !found {
		return claimStreamPosition{}, fmt.Errorf(
			"%w: stream %s in epoch %s",
			ErrClaimStreamNotEnrolled,
			request.StreamID,
			request.AssignmentEpoch,
		)
	}
	if enrollment.Identity.ExecutorID != request.HolderID {
		return claimStreamPosition{}, fmt.Errorf(
			"%w: stream is bound to executor %q",
			ErrClaimStreamConflict,
			enrollment.Identity.ExecutorID,
		)
	}
	if enrollment.Status == ClaimStreamRevoked {
		return claimStreamPosition{}, fmt.Errorf(
			"%w: stream %s",
			ErrClaimStreamRevoked,
			request.StreamID,
		)
	}
	if enrollment.Status != ClaimStreamActive {
		return claimStreamPosition{}, fmt.Errorf(
			"%w: unsupported enrollment status %q",
			ErrClaimStreamCorrupt,
			enrollment.Status,
		)
	}

	position, err := loadClaimStreamPosition(
		ctx,
		queryer,
		request.StreamID,
		request.AssignmentEpoch,
	)
	if err != nil {
		return claimStreamPosition{}, err
	}
	if !position.found {
		return claimStreamPosition{
			streamID:        request.StreamID,
			assignmentEpoch: request.AssignmentEpoch,
			baseline:        request.Sequence,
		}, nil
	}
	if position.lastSequence == math.MaxInt64 {
		return claimStreamPosition{}, fmt.Errorf("controller claim stream sequence is exhausted")
	}
	if request.Sequence != position.lastSequence+1 {
		return claimStreamPosition{}, fmt.Errorf(
			"%w: stream %s position %d follows %d",
			ErrClaimStreamSequence,
			request.StreamID,
			request.Sequence,
			position.lastSequence,
		)
	}
	return position, nil
}

func loadClaimStreamPosition(
	ctx context.Context,
	queryer schemaQueryer,
	streamID string,
	assignmentEpoch string,
) (claimStreamPosition, error) {
	result := claimStreamPosition{
		streamID:        streamID,
		assignmentEpoch: assignmentEpoch,
	}
	err := queryer.QueryRowContext(ctx, `
SELECT baseline_sequence, last_sequence, last_claim_id
FROM controller_claim_stream_positions
WHERE stream_id = ? AND assignment_epoch = ?
`, streamID, assignmentEpoch).Scan(
		&result.baseline,
		&result.lastSequence,
		&result.lastClaimID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return claimStreamPosition{}, err
	}
	result.found = true
	if result.baseline < 1 || result.lastSequence < result.baseline ||
		!claimIDPattern.MatchString(result.lastClaimID) {
		return claimStreamPosition{}, fmt.Errorf(
			"%w: invalid accepted position for stream %s",
			ErrClaimStreamCorrupt,
			streamID,
		)
	}
	return result, nil
}

func advanceClaimStreamPosition(
	ctx context.Context,
	queryer claimStreamQueryer,
	previous claimStreamPosition,
	request ClaimRequest,
) error {
	if previous.streamID != request.StreamID ||
		previous.assignmentEpoch != request.AssignmentEpoch {
		return fmt.Errorf("%w: claim stream position changed before commit", ErrClaimStreamConflict)
	}
	if !previous.found {
		if previous.baseline != request.Sequence {
			return fmt.Errorf("%w: claim stream baseline changed before commit", ErrClaimStreamConflict)
		}
		if _, err := queryer.ExecContext(ctx, `
INSERT INTO controller_claim_stream_positions (
    stream_id, assignment_epoch, baseline_sequence, last_sequence, last_claim_id
) VALUES (?, ?, ?, ?, ?)
`, request.StreamID, request.AssignmentEpoch, request.Sequence, request.Sequence, request.ClaimID); err != nil {
			return err
		}
		_, err := queryer.ExecContext(ctx, `
INSERT INTO controller_claim_acknowledgement_positions (
    stream_id, assignment_epoch, baseline_sequence,
    acknowledged_through_sequence, last_acknowledgement_id, advanced_at,
    latest_acknowledged_at
) VALUES (?, ?, ?, ?, NULL, NULL, NULL)
`, request.StreamID, request.AssignmentEpoch, request.Sequence, request.Sequence-1)
		if err != nil {
			return err
		}
		_, err = queryer.ExecContext(ctx, `
INSERT INTO controller_claim_retirement_positions (
    stream_id, assignment_epoch, baseline_sequence,
    retired_through_sequence, last_checkpoint_id, advanced_at
) VALUES (?, ?, ?, ?, NULL, NULL)
`, request.StreamID, request.AssignmentEpoch, request.Sequence, request.Sequence-1)
		return err
	}
	updated, err := queryer.ExecContext(ctx, `
UPDATE controller_claim_stream_positions
SET last_sequence = ?, last_claim_id = ?
WHERE stream_id = ? AND assignment_epoch = ? AND last_sequence = ?
`, request.Sequence, request.ClaimID, request.StreamID, request.AssignmentEpoch, previous.lastSequence)
	if err != nil {
		return err
	}
	rows, err := updated.RowsAffected()
	if err != nil {
		return err
	}
	if rows != 1 {
		return fmt.Errorf("%w: claim stream position changed during commit", ErrClaimStreamConflict)
	}
	return nil
}

type acceptedClaimPosition struct {
	sequence int64
	claimID  string
}

type claimStreamPositionKey struct {
	streamID        string
	assignmentEpoch string
}

func verifyClaimStreamPositions(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
) error {
	accepted := make(map[claimStreamPositionKey]map[int64]string)
	type leasePositionRecord struct {
		streamID, assignmentEpoch, claimID, holderID string
		sequence                                     int64
	}
	type resolutionPositionRecord struct {
		streamID, claimEpoch, controllerEpoch string
		claimID, holderID, disposition        string
		sequence                              int64
	}

	leaseRows, err := queryer.QueryContext(ctx, `
SELECT claim_stream_id, claim_epoch, claim_sequence, claim_id, holder_id
FROM controller_attempt_leases
WHERE claim_stream_id IS NOT NULL
ORDER BY claim_stream_id, claim_epoch, claim_sequence
`)
	if err != nil {
		return err
	}
	var leases []leasePositionRecord
	for leaseRows.Next() {
		var record leasePositionRecord
		if err := leaseRows.Scan(
			&record.streamID,
			&record.assignmentEpoch,
			&record.sequence,
			&record.claimID,
			&record.holderID,
		); err != nil {
			leaseRows.Close() //nolint:errcheck
			return err
		}
		leases = append(leases, record)
	}
	if err := leaseRows.Err(); err != nil {
		leaseRows.Close() //nolint:errcheck
		return err
	}
	if err := leaseRows.Close(); err != nil {
		return err
	}
	for _, record := range leases {
		if err := verifyAcceptedClaimEnrollment(
			ctx, queryer, metadata, record.streamID, record.assignmentEpoch, record.holderID,
		); err != nil {
			return err
		}
		if err := addAcceptedClaimPosition(
			accepted, record.streamID, record.assignmentEpoch, record.sequence, record.claimID,
		); err != nil {
			return err
		}
	}

	resolutionRows, err := queryer.QueryContext(ctx, `
SELECT claim_stream_id, claim_epoch, controller_epoch, claim_sequence,
       claim_id, holder_id, disposition
FROM controller_attempt_claim_resolutions
WHERE claim_stream_id IS NOT NULL
ORDER BY claim_stream_id, claim_epoch, claim_sequence
`)
	if err != nil {
		return err
	}
	var resolutions []resolutionPositionRecord
	for resolutionRows.Next() {
		var record resolutionPositionRecord
		if err := resolutionRows.Scan(
			&record.streamID,
			&record.claimEpoch,
			&record.controllerEpoch,
			&record.sequence,
			&record.claimID,
			&record.holderID,
			&record.disposition,
		); err != nil {
			resolutionRows.Close() //nolint:errcheck
			return err
		}
		resolutions = append(resolutions, record)
	}
	if err := resolutionRows.Err(); err != nil {
		resolutionRows.Close() //nolint:errcheck
		return err
	}
	if err := resolutionRows.Close(); err != nil {
		return err
	}
	for _, record := range resolutions {
		if AttemptClaimDisposition(record.disposition) != AttemptClaimUnassigned ||
			record.claimEpoch != record.controllerEpoch {
			continue
		}
		if err := verifyAcceptedClaimEnrollment(
			ctx, queryer, metadata, record.streamID, record.claimEpoch, record.holderID,
		); err != nil {
			return err
		}
		if err := addAcceptedClaimPosition(
			accepted, record.streamID, record.claimEpoch, record.sequence, record.claimID,
		); err != nil {
			return err
		}
	}

	positionRows, err := queryer.QueryContext(ctx, `
SELECT stream_id, assignment_epoch, baseline_sequence, last_sequence, last_claim_id
FROM controller_claim_stream_positions
ORDER BY stream_id, assignment_epoch
`)
	if err != nil {
		return err
	}
	seen := make(map[claimStreamPositionKey]bool)
	for positionRows.Next() {
		var position claimStreamPosition
		if err := positionRows.Scan(
			&position.streamID,
			&position.assignmentEpoch,
			&position.baseline,
			&position.lastSequence,
			&position.lastClaimID,
		); err != nil {
			positionRows.Close() //nolint:errcheck
			return err
		}
		key := claimStreamPositionKey{
			streamID:        position.streamID,
			assignmentEpoch: position.assignmentEpoch,
		}
		positions := accepted[key]
		if seen[key] || len(positions) == 0 ||
			position.baseline < 1 || position.lastSequence < position.baseline ||
			!claimIDPattern.MatchString(position.lastClaimID) {
			positionRows.Close() //nolint:errcheck
			return fmt.Errorf("%w: materialized claim stream position is invalid", ErrClaimStreamCorrupt)
		}
		ordered := make([]acceptedClaimPosition, 0, len(positions))
		for sequence, claimID := range positions {
			ordered = append(ordered, acceptedClaimPosition{sequence: sequence, claimID: claimID})
		}
		sort.Slice(ordered, func(left, right int) bool {
			return ordered[left].sequence < ordered[right].sequence
		})
		if ordered[0].sequence != position.baseline ||
			ordered[len(ordered)-1].sequence != position.lastSequence ||
			ordered[len(ordered)-1].claimID != position.lastClaimID {
			positionRows.Close() //nolint:errcheck
			return fmt.Errorf("%w: materialized claim stream head does not match outcomes", ErrClaimStreamCorrupt)
		}
		for index, outcome := range ordered {
			if outcome.sequence != position.baseline+int64(index) {
				positionRows.Close() //nolint:errcheck
				return fmt.Errorf("%w: accepted claim stream positions contain a gap", ErrClaimStreamCorrupt)
			}
		}
		seen[key] = true
	}
	if err := positionRows.Err(); err != nil {
		positionRows.Close() //nolint:errcheck
		return err
	}
	if err := positionRows.Close(); err != nil {
		return err
	}
	if len(seen) != len(accepted) {
		return fmt.Errorf("%w: accepted claim outcome lacks materialized position", ErrClaimStreamCorrupt)
	}
	return nil
}

func verifyAcceptedClaimEnrollment(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
	streamID string,
	assignmentEpoch string,
	holderID string,
) error {
	identity := ClaimStreamIdentity{
		StreamID: streamID, ExecutorID: holderID, AssignmentEpoch: assignmentEpoch,
	}
	enrollment, found, err := loadClaimStreamEnrollment(
		ctx, queryer, metadata.databaseID, identity,
	)
	if err != nil {
		return err
	}
	if !found || enrollment.Identity.ExecutorID != holderID {
		return fmt.Errorf("%w: accepted claim has no matching enrollment", ErrClaimStreamCorrupt)
	}
	return nil
}

func addAcceptedClaimPosition(
	accepted map[claimStreamPositionKey]map[int64]string,
	streamID string,
	assignmentEpoch string,
	sequence int64,
	claimID string,
) error {
	if !validLowerHex(streamID, databaseIdentityLen) || !validRawSHA256(assignmentEpoch) ||
		sequence < 1 || !claimIDPattern.MatchString(claimID) {
		return fmt.Errorf("%w: accepted claim stream position is invalid", ErrClaimStreamCorrupt)
	}
	key := claimStreamPositionKey{streamID: streamID, assignmentEpoch: assignmentEpoch}
	positions := accepted[key]
	if positions == nil {
		positions = make(map[int64]string)
		accepted[key] = positions
	}
	if existing, found := positions[sequence]; found {
		return fmt.Errorf(
			"%w: stream position is bound to claims %q and %q",
			ErrClaimStreamCorrupt,
			existing,
			claimID,
		)
	}
	positions[sequence] = claimID
	return nil
}
