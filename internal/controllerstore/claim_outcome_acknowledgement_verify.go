package controllerstore

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

func verifyClaimOutcomeAcknowledgements(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
) error {
	if metadata.schema < 11 || metadata.schema > currentSchema {
		return fmt.Errorf(
			"%w: claim outcome acknowledgements are unavailable in schema version %d",
			ErrUnsupportedSchema,
			metadata.schema,
		)
	}

	type streamKey struct {
		streamID        string
		assignmentEpoch string
	}
	type acceptedPosition struct {
		baseline int64
		last     int64
	}

	accepted := make(map[streamKey]acceptedPosition)
	positionRows, err := queryer.QueryContext(ctx, `
SELECT stream_id, assignment_epoch, baseline_sequence, last_sequence
FROM controller_claim_stream_positions
ORDER BY stream_id, assignment_epoch
`)
	if err != nil {
		return err
	}
	for positionRows.Next() {
		var key streamKey
		var position acceptedPosition
		if err := positionRows.Scan(
			&key.streamID, &key.assignmentEpoch, &position.baseline, &position.last,
		); err != nil {
			positionRows.Close() //nolint:errcheck
			return err
		}
		if position.baseline < 1 || position.last < position.baseline {
			positionRows.Close() //nolint:errcheck
			return fmt.Errorf("%w: invalid accepted claim position", ErrClaimStreamCorrupt)
		}
		accepted[key] = position
	}
	if err := positionRows.Err(); err != nil {
		positionRows.Close() //nolint:errcheck
		return err
	}
	if err := positionRows.Close(); err != nil {
		return err
	}

	acknowledgements := make(map[streamKey]map[int64]ClaimOutcomeAcknowledgementReceipt)
	ackRows, err := queryer.QueryContext(ctx, `
SELECT acknowledgement_id
FROM controller_claim_outcome_acknowledgements
ORDER BY stream_id, assignment_epoch, claim_sequence
`)
	if err != nil {
		return err
	}
	var acknowledgementIDs []string
	for ackRows.Next() {
		var acknowledgementID string
		if err := ackRows.Scan(&acknowledgementID); err != nil {
			ackRows.Close() //nolint:errcheck
			return err
		}
		acknowledgementIDs = append(acknowledgementIDs, acknowledgementID)
	}
	if err := ackRows.Err(); err != nil {
		ackRows.Close() //nolint:errcheck
		return err
	}
	if err := ackRows.Close(); err != nil {
		return err
	}
	for _, acknowledgementID := range acknowledgementIDs {
		receipt, found, err := loadClaimOutcomeAcknowledgementByID(
			ctx, queryer, metadata.databaseID, acknowledgementID,
		)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: claim acknowledgement disappeared", ErrClaimStreamCorrupt)
		}
		outcomeTime, err := validateAcknowledgedClaimOutcome(
			ctx, queryer, metadata, receipt.Acknowledgement,
		)
		if err != nil {
			return fmt.Errorf("%w: invalid acknowledged claim outcome: %v", ErrClaimStreamCorrupt, err)
		}
		if receipt.AcknowledgedAt.Before(metadata.createdAt) ||
			receipt.AcknowledgedAt.Before(outcomeTime) {
			return fmt.Errorf("%w: claim acknowledgement predates durable outcome", ErrClaimStreamCorrupt)
		}
		key := streamKey{
			streamID:        receipt.Acknowledgement.StreamID,
			assignmentEpoch: receipt.Acknowledgement.AssignmentEpoch,
		}
		position, found := accepted[key]
		if !found || receipt.Acknowledgement.ClaimSequence < position.baseline ||
			receipt.Acknowledgement.ClaimSequence > position.last {
			return fmt.Errorf("%w: claim acknowledgement is outside accepted positions", ErrClaimStreamCorrupt)
		}
		bySequence := acknowledgements[key]
		if bySequence == nil {
			bySequence = make(map[int64]ClaimOutcomeAcknowledgementReceipt)
			acknowledgements[key] = bySequence
		}
		if _, duplicate := bySequence[receipt.Acknowledgement.ClaimSequence]; duplicate {
			return fmt.Errorf("%w: duplicate claim acknowledgement stream position", ErrClaimStreamCorrupt)
		}
		bySequence[receipt.Acknowledgement.ClaimSequence] = receipt
	}

	seen := make(map[streamKey]bool)
	watermarkRows, err := queryer.QueryContext(ctx, `
SELECT stream_id, assignment_epoch, baseline_sequence,
       acknowledged_through_sequence, last_acknowledgement_id, advanced_at,
       latest_acknowledged_at
FROM controller_claim_acknowledgement_positions
ORDER BY stream_id, assignment_epoch
`)
	if err != nil {
		return err
	}
	for watermarkRows.Next() {
		var key streamKey
		var baseline, acknowledgedThrough int64
		var lastAcknowledgementID, advancedAtRaw, latestAcknowledgedAtRaw sql.NullString
		if err := watermarkRows.Scan(
			&key.streamID, &key.assignmentEpoch, &baseline,
			&acknowledgedThrough, &lastAcknowledgementID, &advancedAtRaw,
			&latestAcknowledgedAtRaw,
		); err != nil {
			watermarkRows.Close() //nolint:errcheck
			return err
		}
		position, found := accepted[key]
		if !found || seen[key] || baseline != position.baseline ||
			acknowledgedThrough < baseline-1 || acknowledgedThrough > position.last {
			watermarkRows.Close() //nolint:errcheck
			return fmt.Errorf("%w: invalid claim acknowledgement watermark", ErrClaimStreamCorrupt)
		}
		seen[key] = true

		expectedThrough := baseline - 1
		var expectedLastID string
		var latestIncludedAt time.Time
		bySequence := acknowledgements[key]
		var latestAcknowledgedAt time.Time
		for _, receipt := range bySequence {
			if receipt.AcknowledgedAt.After(latestAcknowledgedAt) {
				latestAcknowledgedAt = receipt.AcknowledgedAt
			}
		}
		if latestAcknowledgedAt.IsZero() {
			if latestAcknowledgedAtRaw.Valid {
				watermarkRows.Close() //nolint:errcheck
				return fmt.Errorf("%w: empty acknowledgement stream has latest time", ErrClaimStreamCorrupt)
			}
		} else {
			storedLatest, err := parseCanonicalTime(latestAcknowledgedAtRaw.String)
			if !latestAcknowledgedAtRaw.Valid || err != nil ||
				!storedLatest.Equal(latestAcknowledgedAt) {
				watermarkRows.Close() //nolint:errcheck
				return fmt.Errorf("%w: latest acknowledgement time is invalid", ErrClaimStreamCorrupt)
			}
		}
		for sequence := baseline; ; sequence++ {
			receipt, exists := bySequence[sequence]
			if !exists {
				break
			}
			expectedThrough = sequence
			expectedLastID = receipt.Acknowledgement.AcknowledgementID
			if receipt.AcknowledgedAt.After(latestIncludedAt) {
				latestIncludedAt = receipt.AcknowledgedAt
			}
			if sequence == position.last {
				break
			}
		}
		if acknowledgedThrough != expectedThrough {
			watermarkRows.Close() //nolint:errcheck
			return fmt.Errorf("%w: claim acknowledgement watermark is not contiguous", ErrClaimStreamCorrupt)
		}
		if expectedThrough == baseline-1 {
			if lastAcknowledgementID.Valid || advancedAtRaw.Valid {
				watermarkRows.Close() //nolint:errcheck
				return fmt.Errorf("%w: empty acknowledgement watermark has detail", ErrClaimStreamCorrupt)
			}
			continue
		}
		if !lastAcknowledgementID.Valid || lastAcknowledgementID.String != expectedLastID ||
			!advancedAtRaw.Valid {
			watermarkRows.Close() //nolint:errcheck
			return fmt.Errorf("%w: acknowledgement watermark head is invalid", ErrClaimStreamCorrupt)
		}
		advancedAt, err := parseCanonicalTime(advancedAtRaw.String)
		if err != nil || advancedAt.Before(metadata.createdAt) ||
			advancedAt.Before(latestIncludedAt) || advancedAt.After(latestAcknowledgedAt) {
			watermarkRows.Close() //nolint:errcheck
			return fmt.Errorf("%w: acknowledgement watermark time is invalid", ErrClaimStreamCorrupt)
		}
	}
	if err := watermarkRows.Err(); err != nil {
		watermarkRows.Close() //nolint:errcheck
		return err
	}
	if err := watermarkRows.Close(); err != nil {
		return err
	}
	if len(seen) != len(accepted) {
		return fmt.Errorf("%w: accepted claim stream lacks acknowledgement watermark", ErrClaimStreamCorrupt)
	}
	return nil
}
