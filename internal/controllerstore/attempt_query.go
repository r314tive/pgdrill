package controllerstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

func (s *Store) Attempt(ctx context.Context, attemptID string) (Attempt, bool, error) {
	if ctx == nil {
		return Attempt{}, false, fmt.Errorf("controller attempt context is required")
	}
	if !attemptIDPattern.MatchString(attemptID) {
		return Attempt{}, false, fmt.Errorf("invalid controller attempt id %q", attemptID)
	}
	var result Attempt
	var found bool
	err := s.withDatabase(func(database *sql.DB) error {
		metadata, err := validateSchemaMetadata(ctx, database, currentSchema)
		if err != nil {
			return err
		}
		result, found, err = loadAttempt(ctx, database, metadata.databaseID, attemptID)
		return err
	})
	if err != nil {
		return Attempt{}, false, fmt.Errorf("read controller attempt: %w", err)
	}
	return result, found, nil
}

// Attempts lists attempts after a global creation-event sequence.
func (s *Store) Attempts(ctx context.Context, afterSequence int64, limit int) ([]Attempt, error) {
	if ctx == nil {
		return nil, fmt.Errorf("controller attempt context is required")
	}
	if afterSequence < 0 {
		return nil, fmt.Errorf("controller attempt sequence must not be negative")
	}
	if limit < 1 || limit > maxAttemptListLimit {
		return nil, fmt.Errorf("controller attempt limit must be between 1 and %d", maxAttemptListLimit)
	}
	var result []Attempt
	err := s.withDatabase(func(database *sql.DB) error {
		metadata, err := validateSchemaMetadata(ctx, database, currentSchema)
		if err != nil {
			return err
		}
		all, err := loadAttempts(ctx, database, metadata.databaseID)
		if err != nil {
			return err
		}
		for _, attempt := range all {
			if attempt.CreatedSequence <= afterSequence {
				continue
			}
			result = append(result, attempt)
			if len(result) == limit {
				break
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list controller attempts: %w", err)
	}
	return result, nil
}

func validateAttemptOperation(ctx context.Context, actorID, reason string, now func() time.Time) error {
	if ctx == nil {
		return fmt.Errorf("controller attempt context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if now == nil {
		return fmt.Errorf("controller attempt clock is required")
	}
	if err := validateInventoryID("actor_id", actorID); err != nil {
		return err
	}
	if reason == "" || strings.TrimSpace(reason) != reason {
		return fmt.Errorf("controller attempt reason is required without surrounding whitespace")
	}
	return validateInventoryText("reason", reason, maxInventoryReasonBytes)
}

func validateMutationScope(value string) error {
	if value == "" || strings.TrimSpace(value) != value {
		return fmt.Errorf("mutation scope is required without surrounding whitespace")
	}
	return validateInventoryText("mutation scope", value, 512)
}

func validateLeaseDuration(value time.Duration) error {
	if value < minLeaseDuration || value > maxLeaseDuration {
		return fmt.Errorf("lease duration must be between %s and %s", minLeaseDuration, maxLeaseDuration)
	}
	return nil
}

func validateLeaseProof(proof LeaseProof) error {
	if !attemptIDPattern.MatchString(proof.AttemptID) || !claimIDPattern.MatchString(proof.ClaimID) ||
		!validRawSHA256(proof.LeaseID) || proof.FencingToken < 1 {
		return fmt.Errorf("controller lease proof is invalid")
	}
	if err := validateInventoryID("holder_id", proof.HolderID); err != nil {
		return err
	}
	return nil
}

func validTerminalStatus(value string) bool {
	return value == "passed" || value == "failed" || value == "aborted"
}

func matchesLeaseProof(lease *AttemptLease, proof LeaseProof) bool {
	return lease != nil && lease.ClaimID == proof.ClaimID && lease.LeaseID == proof.LeaseID &&
		lease.HolderID == proof.HolderID && lease.FencingToken == proof.FencingToken
}

func matchesLeaseRecordProof(lease attemptLeaseRecord, proof LeaseProof) bool {
	return lease.AttemptID == proof.AttemptID && lease.ClaimID == proof.ClaimID &&
		lease.LeaseID == proof.LeaseID && lease.HolderID == proof.HolderID &&
		lease.FencingToken == proof.FencingToken
}

func nextAttemptEventTime(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
	now func() time.Time,
) (time.Time, attemptStateHead, error) {
	value, head, err := attemptObservationTime(ctx, queryer, metadata, now)
	if err != nil {
		return time.Time{}, attemptStateHead{}, err
	}
	if head.lastSequence == math.MaxInt64 {
		return time.Time{}, attemptStateHead{}, fmt.Errorf("controller attempt event sequence is exhausted")
	}
	return value, head, nil
}

func attemptObservationTime(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
	now func() time.Time,
) (time.Time, attemptStateHead, error) {
	head, err := loadAttemptState(ctx, queryer)
	if err != nil {
		return time.Time{}, attemptStateHead{}, err
	}
	value := now().UTC()
	if value.IsZero() || value.Before(metadata.createdAt) ||
		(head.lastSequence > 0 && value.Before(head.lastEventAt)) {
		return time.Time{}, attemptStateHead{}, fmt.Errorf("controller attempt time precedes durable state")
	}
	return value, head, nil
}

func loadAttemptState(ctx context.Context, queryer schemaQueryer) (attemptStateHead, error) {
	var result attemptStateHead
	var eventAt sql.NullString
	if err := queryer.QueryRowContext(ctx, `
SELECT last_event_sequence, last_event_at, last_fencing_token
FROM controller_attempt_state
WHERE singleton = 1
`).Scan(&result.lastSequence, &eventAt, &result.lastFencingToken); err != nil {
		return attemptStateHead{}, fmt.Errorf("%w: read attempt state: %v", ErrAttemptCorrupt, err)
	}
	if result.lastSequence < 0 || result.lastFencingToken < 0 ||
		(result.lastSequence == 0 && eventAt.Valid) || (result.lastSequence > 0 && !eventAt.Valid) {
		return attemptStateHead{}, fmt.Errorf("%w: invalid attempt state head", ErrAttemptCorrupt)
	}
	if eventAt.Valid {
		parsed, err := parseCanonicalTime(eventAt.String)
		if err != nil {
			return attemptStateHead{}, fmt.Errorf("%w: invalid attempt state time", ErrAttemptCorrupt)
		}
		result.lastEventAt = parsed
	}
	return result, nil
}

func insertAttemptEvent(
	ctx context.Context,
	tx *sql.Tx,
	databaseID string,
	event attemptEvent,
	expectedFencingToken int64,
	nextFencingToken int64,
) error {
	eventID, err := attemptEventIdentity(databaseID, event)
	if err != nil {
		return err
	}
	event.EventID = eventID
	var expiresAt any
	if !event.ExpiresAt.IsZero() {
		expiresAt = event.ExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	values := []any{event.Sequence, event.EventID, event.AttemptID, string(event.Kind), string(event.StateAfter),
		event.ActorID, event.Reason, event.OccurredAt.UTC().Format(time.RFC3339Nano), nullable(event.ClaimID),
		expiresAt, nullable(event.ReconciliationDigest), nullable(event.TerminalStatus), nullable(event.ReportDigest)}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO controller_attempt_events (
    sequence, event_id, attempt_id, kind, state_after, actor_id, reason,
    occurred_at, claim_id, expires_at, reconciliation_digest,
    terminal_status, report_digest
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, values...); err != nil {
		return err
	}
	updated, err := tx.ExecContext(ctx, `
UPDATE controller_attempt_state
SET last_event_sequence = ?, last_event_at = ?, last_fencing_token = ?
WHERE singleton = 1 AND last_event_sequence = ? AND last_fencing_token = ?
`, event.Sequence, event.OccurredAt.UTC().Format(time.RFC3339Nano), nextFencingToken,
		event.Sequence-1, expectedFencingToken)
	if err != nil {
		return err
	}
	rows, err := updated.RowsAffected()
	if err != nil {
		return err
	}
	if rows != 1 {
		return fmt.Errorf("%w: attempt state changed during commit", ErrAttemptConflict)
	}
	return nil
}

func attemptEventIdentity(databaseID string, event attemptEvent) (string, error) {
	payload, err := json.Marshal(eventEnvelope(databaseID, event))
	if err != nil {
		return "", err
	}
	return sha256Hex(payload), nil
}

func eventEnvelope(databaseID string, event attemptEvent) attemptEventEnvelope {
	result := attemptEventEnvelope{
		DatabaseID: databaseID, Sequence: event.Sequence, AttemptID: event.AttemptID,
		Kind: string(event.Kind), StateAfter: string(event.StateAfter), ActorID: event.ActorID,
		Reason: event.Reason, OccurredAt: event.OccurredAt.UTC().Format(time.RFC3339Nano),
		ClaimID: event.ClaimID, ReconciliationDigest: event.ReconciliationDigest,
		TerminalStatus: event.TerminalStatus, ReportDigest: event.ReportDigest,
	}
	if !event.ExpiresAt.IsZero() {
		result.ExpiresAt = event.ExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	return result
}

func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func nullableInt64(value int64) any {
	if value == 0 {
		return nil
	}
	return value
}

func nextLeaseGeneration(ctx context.Context, queryer schemaQueryer, attemptID string) (int64, error) {
	var current int64
	if err := queryer.QueryRowContext(ctx, `
SELECT coalesce(max(lease_generation), 0)
FROM controller_attempt_leases
WHERE attempt_id = ?
`, attemptID).Scan(&current); err != nil {
		return 0, err
	}
	if current == math.MaxInt64 {
		return 0, fmt.Errorf("controller lease generation is exhausted")
	}
	return current + 1, nil
}

func leaseIdentity(databaseID string, lease attemptLeaseRecord) (string, error) {
	payload, err := json.Marshal(leaseEnvelope{
		DatabaseID: databaseID, ClaimID: lease.ClaimID, AttemptID: lease.AttemptID,
		ClaimStreamID: lease.StreamID, ClaimSequence: lease.ClaimSequence,
		ClaimEpoch:      lease.AssignmentEpoch,
		LeaseGeneration: lease.Generation, FencingToken: lease.FencingToken,
		HolderID: lease.HolderID, IssuedAt: lease.IssuedAt.UTC().Format(time.RFC3339Nano),
		InitialExpiresAt: lease.InitialExpiresAt.UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		return "", err
	}
	return sha256Hex(payload), nil
}

func insertLease(ctx context.Context, tx *sql.Tx, lease attemptLeaseRecord) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO controller_attempt_leases (
    claim_id, lease_id, attempt_id, lease_generation, fencing_token,
    holder_id, issued_at, initial_expires_at,
    claim_stream_id, claim_epoch, claim_sequence
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, lease.ClaimID, lease.LeaseID, lease.AttemptID, lease.Generation, lease.FencingToken,
		lease.HolderID, lease.IssuedAt.UTC().Format(time.RFC3339Nano),
		lease.InitialExpiresAt.UTC().Format(time.RFC3339Nano),
		nullable(lease.StreamID), nullable(lease.AssignmentEpoch), nullableInt64(lease.ClaimSequence))
	return err
}

func loadLeaseByClaim(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	claimID string,
) (attemptLeaseRecord, bool, error) {
	return loadLeaseByClaimForSchema(ctx, queryer, databaseID, claimID, currentSchema)
}

func loadLeaseByClaimForSchema(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	claimID string,
	schemaVersion int,
) (attemptLeaseRecord, bool, error) {
	var row *sql.Row
	if schemaVersion >= 10 {
		row = queryer.QueryRowContext(ctx, `
SELECT claim_id, lease_id, attempt_id, lease_generation, fencing_token,
       holder_id, issued_at, initial_expires_at,
       claim_stream_id, claim_epoch, claim_sequence
FROM controller_attempt_leases
WHERE claim_id = ?
`, claimID)
	} else {
		row = queryer.QueryRowContext(ctx, `
SELECT claim_id, lease_id, attempt_id, lease_generation, fencing_token,
       holder_id, issued_at, initial_expires_at
FROM controller_attempt_leases
WHERE claim_id = ?
`, claimID)
	}
	lease, err := scanLeaseForSchema(row, schemaVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return attemptLeaseRecord{}, false, nil
	}
	if err != nil {
		return attemptLeaseRecord{}, false, err
	}
	if err := validateLease(databaseID, lease); err != nil {
		return attemptLeaseRecord{}, false, err
	}
	return lease, true, nil
}

func scanLeaseForSchema(
	scanner interface{ Scan(...any) error },
	schemaVersion int,
) (attemptLeaseRecord, error) {
	var result attemptLeaseRecord
	var issuedAt, expiresAt string
	var streamID, assignmentEpoch sql.NullString
	var claimSequence sql.NullInt64
	var err error
	if schemaVersion >= 10 {
		err = scanner.Scan(&result.ClaimID, &result.LeaseID, &result.AttemptID,
			&result.Generation, &result.FencingToken, &result.HolderID, &issuedAt, &expiresAt,
			&streamID, &assignmentEpoch, &claimSequence)
	} else {
		err = scanner.Scan(&result.ClaimID, &result.LeaseID, &result.AttemptID,
			&result.Generation, &result.FencingToken, &result.HolderID, &issuedAt, &expiresAt)
	}
	if err != nil {
		return attemptLeaseRecord{}, err
	}
	if streamID.Valid != assignmentEpoch.Valid || streamID.Valid != claimSequence.Valid {
		return attemptLeaseRecord{}, fmt.Errorf("%w: incomplete lease claim stream position", ErrAttemptCorrupt)
	}
	if streamID.Valid {
		result.StreamID = streamID.String
		result.AssignmentEpoch = assignmentEpoch.String
		result.ClaimSequence = claimSequence.Int64
	}
	result.IssuedAt, err = parseCanonicalTime(issuedAt)
	if err != nil {
		return attemptLeaseRecord{}, fmt.Errorf("%w: invalid lease issue time", ErrAttemptCorrupt)
	}
	result.InitialExpiresAt, err = parseCanonicalTime(expiresAt)
	if err != nil {
		return attemptLeaseRecord{}, fmt.Errorf("%w: invalid lease expiry", ErrAttemptCorrupt)
	}
	result.ExpiresAt = result.InitialExpiresAt
	return result, nil
}

func validateLease(databaseID string, lease attemptLeaseRecord) error {
	if !claimIDPattern.MatchString(lease.ClaimID) || !attemptIDPattern.MatchString(lease.AttemptID) ||
		!validRawSHA256(lease.LeaseID) || lease.Generation < 1 || lease.FencingToken < 1 {
		return fmt.Errorf("%w: invalid lease identity", ErrAttemptCorrupt)
	}
	if err := validateInventoryID("holder_id", lease.HolderID); err != nil {
		return fmt.Errorf("%w: invalid lease holder", ErrAttemptCorrupt)
	}
	hasStream := lease.StreamID != "" || lease.ClaimSequence != 0 || lease.AssignmentEpoch != ""
	if hasStream && (!validLowerHex(lease.StreamID, databaseIdentityLen) ||
		lease.ClaimSequence < 1 || !validRawSHA256(lease.AssignmentEpoch)) {
		return fmt.Errorf("%w: invalid lease claim stream position", ErrAttemptCorrupt)
	}
	if !lease.InitialExpiresAt.After(lease.IssuedAt) ||
		lease.InitialExpiresAt.Sub(lease.IssuedAt) < minLeaseDuration ||
		lease.InitialExpiresAt.Sub(lease.IssuedAt) > maxLeaseDuration {
		return fmt.Errorf("%w: invalid lease duration", ErrAttemptCorrupt)
	}
	expected, err := leaseIdentity(databaseID, lease)
	if err != nil || expected != lease.LeaseID {
		return fmt.Errorf("%w: lease identity mismatch", ErrAttemptCorrupt)
	}
	return nil
}
