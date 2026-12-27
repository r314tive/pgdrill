package controllerstore

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

func verifyAttemptHeartbeats(
	ctx context.Context,
	queryer schemaQueryer,
	schemaVersion int,
) error {
	if schemaVersion < 6 || schemaVersion > currentSchema {
		return fmt.Errorf(
			"%w: attempt heartbeats are unavailable in schema version %d",
			ErrUnsupportedSchema,
			schemaVersion,
		)
	}
	metadata, err := validateSchemaMetadata(ctx, queryer, schemaVersion)
	if err != nil {
		return err
	}
	head, err := loadAttemptState(ctx, queryer)
	if err != nil {
		return err
	}
	var requiredAfter int64
	var requiredAfterEventID sql.NullString
	if err := queryer.QueryRowContext(ctx, `
SELECT required_after_event_sequence, required_after_event_id
FROM controller_attempt_heartbeat_state
WHERE singleton = 1
`).Scan(&requiredAfter, &requiredAfterEventID); err != nil {
		return fmt.Errorf("%w: read heartbeat state: %v", ErrAttemptCorrupt, err)
	}
	if requiredAfter < 0 || requiredAfter > head.lastSequence {
		return fmt.Errorf("%w: invalid heartbeat event boundary", ErrAttemptCorrupt)
	}
	if requiredAfter == 0 {
		if requiredAfterEventID.Valid {
			return fmt.Errorf("%w: invalid heartbeat event boundary identity", ErrAttemptCorrupt)
		}
	} else {
		if !requiredAfterEventID.Valid || !validRawSHA256(requiredAfterEventID.String) {
			return fmt.Errorf("%w: invalid heartbeat event boundary identity", ErrAttemptCorrupt)
		}
		var eventID string
		if err := queryer.QueryRowContext(ctx, `
SELECT event_id
FROM controller_attempt_events
WHERE sequence = ?
`, requiredAfter).Scan(&eventID); err != nil {
			return fmt.Errorf("%w: read heartbeat event boundary: %v", ErrAttemptCorrupt, err)
		}
		if eventID != requiredAfterEventID.String {
			return fmt.Errorf("%w: heartbeat event boundary identity mismatch", ErrAttemptCorrupt)
		}
	}

	heartbeatRows, err := queryer.QueryContext(ctx, `
SELECT heartbeat_id
FROM controller_attempt_heartbeats
ORDER BY event_sequence
`)
	if err != nil {
		return err
	}
	var heartbeatIDs []string
	for heartbeatRows.Next() {
		var heartbeatID string
		if err := heartbeatRows.Scan(&heartbeatID); err != nil {
			heartbeatRows.Close()
			return err
		}
		heartbeatIDs = append(heartbeatIDs, heartbeatID)
	}
	if err := heartbeatRows.Close(); err != nil {
		return err
	}
	if err := heartbeatRows.Err(); err != nil {
		return err
	}

	receiptsByEvent := make(map[int64]attemptHeartbeatRecord, len(heartbeatIDs))
	lastHeartbeatByClaim := make(map[string]int64)
	for _, heartbeatID := range heartbeatIDs {
		record, found, err := loadAttemptHeartbeatByIDForSchema(
			ctx, queryer, metadata.databaseID, heartbeatID, schemaVersion,
		)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: heartbeat disappeared while verifying", ErrAttemptCorrupt)
		}
		if record.EventSequence <= requiredAfter {
			return fmt.Errorf("%w: heartbeat predates the receipt boundary", ErrAttemptCorrupt)
		}
		if _, exists := receiptsByEvent[record.EventSequence]; exists {
			return fmt.Errorf("%w: multiple heartbeats reference one event", ErrAttemptCorrupt)
		}
		expectedSequence := lastHeartbeatByClaim[record.ClaimID] + 1
		if record.Sequence != expectedSequence {
			return fmt.Errorf("%w: heartbeat sequences are not contiguous", ErrAttemptCorrupt)
		}
		lastHeartbeatByClaim[record.ClaimID] = record.Sequence
		receiptsByEvent[record.EventSequence] = record
	}

	renewalRows, err := queryer.QueryContext(ctx, `
SELECT sequence, claim_id
FROM controller_attempt_events
WHERE kind = 'lease_renewed'
ORDER BY sequence
`)
	if err != nil {
		return err
	}
	type renewalReference struct {
		sequence int64
		claimID  string
	}
	var renewals []renewalReference
	for renewalRows.Next() {
		var reference renewalReference
		if err := renewalRows.Scan(&reference.sequence, &reference.claimID); err != nil {
			renewalRows.Close()
			return err
		}
		renewals = append(renewals, reference)
	}
	if err := renewalRows.Close(); err != nil {
		return err
	}
	if err := renewalRows.Err(); err != nil {
		return err
	}

	currentExpiry := make(map[string]time.Time)
	matchedReceipts := 0
	for _, reference := range renewals {
		lease, found, err := loadLeaseByClaimForSchema(
			ctx, queryer, metadata.databaseID, reference.claimID, schemaVersion,
		)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: renewal references a missing lease", ErrAttemptCorrupt)
		}
		previous, initialized := currentExpiry[reference.claimID]
		if !initialized {
			previous = lease.InitialExpiresAt
		}
		event, found, err := loadAttemptEventBySequence(
			ctx, queryer, metadata.databaseID, reference.sequence, lease,
		)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: renewal disappeared while verifying", ErrAttemptCorrupt)
		}
		receipt, hasReceipt := receiptsByEvent[reference.sequence]
		if reference.sequence > requiredAfter && !hasReceipt {
			return fmt.Errorf("%w: lease renewal has no heartbeat receipt", ErrAttemptCorrupt)
		}
		if hasReceipt {
			if !receipt.PreviousExpiresAt.Equal(previous) {
				return fmt.Errorf("%w: heartbeat expiry chain is discontinuous", ErrAttemptCorrupt)
			}
			matchedReceipts++
		}
		currentExpiry[reference.claimID] = event.ExpiresAt
	}
	if matchedReceipts != len(receiptsByEvent) {
		return fmt.Errorf("%w: heartbeat receipt has no renewal event", ErrAttemptCorrupt)
	}
	return nil
}
