package controllerstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"
)

const heartbeatEventReason = "heartbeat accepted"

// AcceptAttemptHeartbeat durably and idempotently extends one current lease.
// HeartbeatID and Sequence are executor input; renewal duration is derived
// from the content-bound initial lease interval. Exact retries return the
// original receipt without extending twice.
func (s *Store) AcceptAttemptHeartbeat(
	ctx context.Context,
	request AttemptHeartbeatRequest,
) (AttemptHeartbeatResult, error) {
	return s.acceptAttemptHeartbeat(ctx, request, attemptOptions{now: time.Now})
}

func (s *Store) acceptAttemptHeartbeat(
	ctx context.Context,
	request AttemptHeartbeatRequest,
	options attemptOptions,
) (AttemptHeartbeatResult, error) {
	if ctx == nil {
		return AttemptHeartbeatResult{}, fmt.Errorf("controller attempt heartbeat context is required")
	}
	if err := ctx.Err(); err != nil {
		return AttemptHeartbeatResult{}, err
	}
	if !heartbeatIDPattern.MatchString(request.HeartbeatID) {
		return AttemptHeartbeatResult{}, fmt.Errorf("invalid controller heartbeat id %q", request.HeartbeatID)
	}
	if request.Sequence < 1 {
		return AttemptHeartbeatResult{}, fmt.Errorf("controller heartbeat sequence must be positive")
	}
	if err := validateLeaseProof(request.Proof); err != nil {
		return AttemptHeartbeatResult{}, err
	}
	if options.now == nil {
		return AttemptHeartbeatResult{}, fmt.Errorf("controller attempt clock is required")
	}

	var result AttemptHeartbeatResult
	err := s.withDatabase(func(database *sql.DB) error {
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck

		metadata, err := validateSchemaMetadata(ctx, tx, currentSchema)
		if err != nil {
			return err
		}
		if err := requireAssignmentAllowed(ctx, tx); err != nil {
			return err
		}
		observedAt, head, err := attemptObservationTime(ctx, tx, metadata, options.now)
		if err != nil {
			return err
		}

		existing, found, err := loadAttemptHeartbeatByID(
			ctx, tx, metadata.databaseID, request.HeartbeatID,
		)
		if err != nil {
			return err
		}
		if found {
			if existing.ClaimID != request.Proof.ClaimID || existing.AttemptID != request.Proof.AttemptID ||
				existing.Sequence != request.Sequence {
				return fmt.Errorf(
					"%w: heartbeat_id %q is already bound to different input",
					ErrAttemptHeartbeatConflict,
					request.HeartbeatID,
				)
			}
			lease, found, err := loadLeaseByClaim(ctx, tx, metadata.databaseID, existing.ClaimID)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("%w: heartbeat references a missing lease", ErrAttemptCorrupt)
			}
			if !matchesLeaseRecordProof(lease, request.Proof) {
				return fmt.Errorf(
					"%w: heartbeat_id %q is bound to a different lease proof",
					ErrAttemptHeartbeatConflict,
					request.HeartbeatID,
				)
			}
			attempt, found, err := loadAttempt(ctx, tx, metadata.databaseID, request.Proof.AttemptID)
			if err != nil {
				return err
			}
			if !found || !matchesLeaseProof(attempt.Lease, request.Proof) ||
				(attempt.State != AttemptStateLeased && attempt.State != AttemptStateRunning) ||
				!observedAt.Before(attempt.Lease.ExpiresAt) {
				return ErrAttemptLeaseLost
			}
			result.Receipt = existing.AttemptHeartbeatReceipt
			return nil
		}

		sequenceOwner, found, err := loadAttemptHeartbeatByClaimSequence(
			ctx, tx, metadata.databaseID, request.Proof.ClaimID, request.Sequence,
		)
		if err != nil {
			return err
		}
		if found {
			return fmt.Errorf(
				"%w: claim_id %q sequence %d is already bound to heartbeat_id %q",
				ErrAttemptHeartbeatConflict,
				request.Proof.ClaimID,
				request.Sequence,
				sequenceOwner.HeartbeatID,
			)
		}

		attempt, found, err := loadAttempt(ctx, tx, metadata.databaseID, request.Proof.AttemptID)
		if err != nil {
			return err
		}
		if !found {
			return ErrAttemptNotFound
		}
		if !matchesLeaseProof(attempt.Lease, request.Proof) ||
			(attempt.State != AttemptStateLeased && attempt.State != AttemptStateRunning) ||
			!observedAt.Before(attempt.Lease.ExpiresAt) {
			return ErrAttemptLeaseLost
		}
		lease, found, err := loadLeaseByClaim(ctx, tx, metadata.databaseID, request.Proof.ClaimID)
		if err != nil {
			return err
		}
		if !found || !matchesLeaseRecordProof(lease, request.Proof) {
			return ErrAttemptLeaseLost
		}
		renewalDuration := lease.InitialExpiresAt.Sub(lease.IssuedAt)
		if err := validateLeaseDuration(renewalDuration); err != nil {
			return fmt.Errorf("%w: invalid lease-bound heartbeat renewal duration", ErrAttemptCorrupt)
		}

		lastSequence, err := lastAttemptHeartbeatSequence(ctx, tx, request.Proof.ClaimID)
		if err != nil {
			return err
		}
		if err := validateNextAttemptHeartbeatSequence(lastSequence, request.Sequence); err != nil {
			return err
		}
		if head.lastSequence == math.MaxInt64 {
			return fmt.Errorf("controller attempt event sequence is exhausted")
		}

		previousExpiresAt := attempt.Lease.ExpiresAt
		renewedExpiresAt := observedAt.Add(renewalDuration)
		if !renewedExpiresAt.After(previousExpiresAt) {
			return fmt.Errorf("heartbeat renewal must extend the current lease")
		}
		event := attemptEvent{
			Sequence:   head.lastSequence + 1,
			AttemptID:  attempt.AttemptID,
			Kind:       eventLeaseRenewed,
			StateAfter: attempt.State,
			ActorID:    request.Proof.HolderID,
			Reason:     heartbeatEventReason,
			OccurredAt: observedAt,
			ClaimID:    request.Proof.ClaimID,
			ExpiresAt:  renewedExpiresAt,
		}
		event.EventID, err = attemptEventIdentity(metadata.databaseID, event)
		if err != nil {
			return err
		}
		if err := insertAttemptEvent(
			ctx, tx, metadata.databaseID, event,
			head.lastFencingToken, head.lastFencingToken,
		); err != nil {
			return err
		}

		record := attemptHeartbeatRecord{
			AttemptHeartbeatReceipt: AttemptHeartbeatReceipt{
				HeartbeatID:       request.HeartbeatID,
				AttemptID:         request.Proof.AttemptID,
				ClaimID:           request.Proof.ClaimID,
				LeaseID:           request.Proof.LeaseID,
				HolderID:          request.Proof.HolderID,
				FencingToken:      request.Proof.FencingToken,
				Sequence:          request.Sequence,
				RenewalDuration:   renewalDuration,
				ObservedAt:        observedAt,
				PreviousExpiresAt: previousExpiresAt,
				RenewedExpiresAt:  renewedExpiresAt,
				EventSequence:     event.Sequence,
			},
			EventID: event.EventID,
		}
		record.ReceiptID, err = attemptHeartbeatIdentity(metadata.databaseID, record, lease)
		if err != nil {
			return err
		}
		if err := insertAttemptHeartbeat(ctx, tx, record); err != nil {
			return err
		}
		if options.fault != nil {
			options.fault("before-commit")
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if options.fault != nil {
			options.fault("after-commit")
		}
		result = AttemptHeartbeatResult{
			Receipt: record.AttemptHeartbeatReceipt,
			Created: true,
		}
		return nil
	})
	if err != nil {
		return AttemptHeartbeatResult{}, fmt.Errorf("accept controller attempt heartbeat: %w", err)
	}
	return result, nil
}

func loadAttemptHeartbeatByID(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	heartbeatID string,
) (attemptHeartbeatRecord, bool, error) {
	return loadAttemptHeartbeatByIDForSchema(
		ctx, queryer, databaseID, heartbeatID, currentSchema,
	)
}

func loadAttemptHeartbeatByIDForSchema(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	heartbeatID string,
	schemaVersion int,
) (attemptHeartbeatRecord, bool, error) {
	return loadAttemptHeartbeat(
		ctx,
		queryer,
		databaseID,
		schemaVersion,
		`WHERE heartbeat_id = ?`,
		heartbeatID,
	)
}

func loadAttemptHeartbeatByClaimSequence(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	claimID string,
	sequence int64,
) (attemptHeartbeatRecord, bool, error) {
	return loadAttemptHeartbeat(
		ctx,
		queryer,
		databaseID,
		currentSchema,
		`WHERE claim_id = ? AND heartbeat_sequence = ?`,
		claimID,
		sequence,
	)
}

func loadAttemptHeartbeat(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	schemaVersion int,
	predicate string,
	arguments ...any,
) (attemptHeartbeatRecord, bool, error) {
	row := queryer.QueryRowContext(ctx, `
SELECT heartbeat_id, receipt_id, claim_id, heartbeat_sequence,
       renewal_duration_ns, observed_at, previous_expires_at,
       renewed_expires_at, event_sequence
FROM controller_attempt_heartbeats
`+predicate, arguments...)
	record, err := scanAttemptHeartbeat(row)
	if errors.Is(err, sql.ErrNoRows) {
		return attemptHeartbeatRecord{}, false, nil
	}
	if err != nil {
		return attemptHeartbeatRecord{}, false, err
	}
	lease, found, err := loadLeaseByClaimForSchema(
		ctx, queryer, databaseID, record.ClaimID, schemaVersion,
	)
	if err != nil {
		return attemptHeartbeatRecord{}, false, err
	}
	if !found {
		return attemptHeartbeatRecord{}, false, fmt.Errorf(
			"%w: heartbeat references a missing lease",
			ErrAttemptCorrupt,
		)
	}
	event, found, err := loadAttemptEventBySequence(
		ctx, queryer, databaseID, record.EventSequence, lease,
	)
	if err != nil {
		return attemptHeartbeatRecord{}, false, err
	}
	if !found {
		return attemptHeartbeatRecord{}, false, fmt.Errorf(
			"%w: heartbeat references a missing event",
			ErrAttemptCorrupt,
		)
	}
	record.AttemptID = lease.AttemptID
	record.LeaseID = lease.LeaseID
	record.HolderID = lease.HolderID
	record.FencingToken = lease.FencingToken
	record.EventID = event.EventID
	if err := validateAttemptHeartbeat(databaseID, record, lease, event); err != nil {
		return attemptHeartbeatRecord{}, false, err
	}
	return record, true, nil
}

func scanAttemptHeartbeat(scanner interface{ Scan(...any) error }) (attemptHeartbeatRecord, error) {
	var result attemptHeartbeatRecord
	var duration int64
	var observedAt, previousExpiresAt, renewedExpiresAt string
	if err := scanner.Scan(
		&result.HeartbeatID,
		&result.ReceiptID,
		&result.ClaimID,
		&result.Sequence,
		&duration,
		&observedAt,
		&previousExpiresAt,
		&renewedExpiresAt,
		&result.EventSequence,
	); err != nil {
		return attemptHeartbeatRecord{}, err
	}
	result.RenewalDuration = time.Duration(duration)
	var err error
	result.ObservedAt, err = parseCanonicalTime(observedAt)
	if err != nil {
		return attemptHeartbeatRecord{}, fmt.Errorf("%w: invalid heartbeat observation time", ErrAttemptCorrupt)
	}
	result.PreviousExpiresAt, err = parseCanonicalTime(previousExpiresAt)
	if err != nil {
		return attemptHeartbeatRecord{}, fmt.Errorf("%w: invalid heartbeat previous expiry", ErrAttemptCorrupt)
	}
	result.RenewedExpiresAt, err = parseCanonicalTime(renewedExpiresAt)
	if err != nil {
		return attemptHeartbeatRecord{}, fmt.Errorf("%w: invalid heartbeat renewed expiry", ErrAttemptCorrupt)
	}
	return result, nil
}

func loadAttemptEventBySequence(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	sequence int64,
	lease attemptLeaseRecord,
) (attemptEvent, bool, error) {
	row := queryer.QueryRowContext(ctx, `
SELECT sequence, event_id, attempt_id, kind, state_after, actor_id, reason,
       occurred_at, claim_id, expires_at, reconciliation_digest,
       terminal_status, report_digest
FROM controller_attempt_events
WHERE sequence = ?
`, sequence)
	event, err := scanAttemptEvent(row)
	if errors.Is(err, sql.ErrNoRows) {
		return attemptEvent{}, false, nil
	}
	if err != nil {
		return attemptEvent{}, false, err
	}
	if err := validateAttemptEvent(
		databaseID,
		event,
		map[string]attemptLeaseRecord{lease.ClaimID: lease},
	); err != nil {
		return attemptEvent{}, false, err
	}
	return event, true, nil
}

func validateAttemptHeartbeat(
	databaseID string,
	record attemptHeartbeatRecord,
	lease attemptLeaseRecord,
	event attemptEvent,
) error {
	if !heartbeatIDPattern.MatchString(record.HeartbeatID) || !validRawSHA256(record.ReceiptID) ||
		record.Sequence < 1 || record.EventSequence < 1 {
		return fmt.Errorf("%w: invalid heartbeat identity", ErrAttemptCorrupt)
	}
	if err := validateLeaseDuration(record.RenewalDuration); err != nil {
		return fmt.Errorf("%w: invalid heartbeat renewal duration", ErrAttemptCorrupt)
	}
	if record.AttemptID != lease.AttemptID || record.ClaimID != lease.ClaimID ||
		record.LeaseID != lease.LeaseID || record.HolderID != lease.HolderID ||
		record.FencingToken != lease.FencingToken ||
		event.Sequence != record.EventSequence || event.EventID != record.EventID ||
		event.AttemptID != lease.AttemptID || event.ClaimID != lease.ClaimID ||
		event.Kind != eventLeaseRenewed || event.ActorID != lease.HolderID ||
		event.Reason != heartbeatEventReason || !event.OccurredAt.Equal(record.ObservedAt) ||
		!event.ExpiresAt.Equal(record.RenewedExpiresAt) {
		return fmt.Errorf("%w: heartbeat does not match its lease renewal event", ErrAttemptCorrupt)
	}
	if !record.ObservedAt.Before(record.PreviousExpiresAt) ||
		!record.RenewedExpiresAt.Equal(record.ObservedAt.Add(record.RenewalDuration)) ||
		!record.RenewedExpiresAt.After(record.PreviousExpiresAt) {
		return fmt.Errorf("%w: invalid heartbeat lease interval", ErrAttemptCorrupt)
	}
	expected, err := attemptHeartbeatIdentity(databaseID, record, lease)
	if err != nil || expected != record.ReceiptID {
		return fmt.Errorf("%w: heartbeat receipt identity mismatch", ErrAttemptCorrupt)
	}
	return nil
}

func attemptHeartbeatIdentity(
	databaseID string,
	record attemptHeartbeatRecord,
	lease attemptLeaseRecord,
) (string, error) {
	payload, err := json.Marshal(attemptHeartbeatEnvelope{
		DatabaseID:        databaseID,
		HeartbeatID:       record.HeartbeatID,
		ClaimID:           record.ClaimID,
		AttemptID:         lease.AttemptID,
		LeaseID:           lease.LeaseID,
		HolderID:          lease.HolderID,
		FencingToken:      lease.FencingToken,
		HeartbeatSequence: record.Sequence,
		RenewalDurationNS: int64(record.RenewalDuration),
		ObservedAt:        record.ObservedAt.UTC().Format(time.RFC3339Nano),
		PreviousExpiresAt: record.PreviousExpiresAt.UTC().Format(time.RFC3339Nano),
		RenewedExpiresAt:  record.RenewedExpiresAt.UTC().Format(time.RFC3339Nano),
		EventSequence:     record.EventSequence,
		EventID:           record.EventID,
	})
	if err != nil {
		return "", err
	}
	return sha256Hex(payload), nil
}

func insertAttemptHeartbeat(
	ctx context.Context,
	tx *sql.Tx,
	record attemptHeartbeatRecord,
) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO controller_attempt_heartbeats (
    heartbeat_id, receipt_id, claim_id, heartbeat_sequence,
    renewal_duration_ns, observed_at, previous_expires_at,
    renewed_expires_at, event_sequence
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
`, record.HeartbeatID, record.ReceiptID, record.ClaimID, record.Sequence,
		int64(record.RenewalDuration), record.ObservedAt.UTC().Format(time.RFC3339Nano),
		record.PreviousExpiresAt.UTC().Format(time.RFC3339Nano),
		record.RenewedExpiresAt.UTC().Format(time.RFC3339Nano), record.EventSequence)
	return err
}

func lastAttemptHeartbeatSequence(
	ctx context.Context,
	queryer schemaQueryer,
	claimID string,
) (int64, error) {
	var result int64
	if err := queryer.QueryRowContext(ctx, `
SELECT coalesce(max(heartbeat_sequence), 0)
FROM controller_attempt_heartbeats
WHERE claim_id = ?
`, claimID).Scan(&result); err != nil {
		return 0, err
	}
	if result < 0 {
		return 0, fmt.Errorf("%w: invalid heartbeat sequence head", ErrAttemptCorrupt)
	}
	return result, nil
}

func validateNextAttemptHeartbeatSequence(lastSequence, requestedSequence int64) error {
	if lastSequence < 0 {
		return fmt.Errorf("%w: invalid heartbeat sequence head", ErrAttemptCorrupt)
	}
	if lastSequence == math.MaxInt64 {
		return fmt.Errorf("controller heartbeat sequence is exhausted")
	}
	if requestedSequence != lastSequence+1 {
		return fmt.Errorf(
			"%w: got %d, want %d",
			ErrAttemptHeartbeatSequence,
			requestedSequence,
			lastSequence+1,
		)
	}
	return nil
}
