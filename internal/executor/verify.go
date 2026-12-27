package executor

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"time"
)

// Verify validates SQLite, metadata, canonical assignments, heartbeat ordering,
// receipt content, the reconstructed controller-deadline chain, durable
// assignment-claim outbox, and startup state from one transaction snapshot.
func (j *Journal) Verify(ctx context.Context) error {
	if ctx == nil {
		return fmt.Errorf("executor journal verification context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return j.withDatabase(func(database *sql.DB) error {
		metadata := journalMetadata{journalID: j.journalID, executorID: j.executorID}
		if err := verifyJournal(ctx, database, metadata); err != nil {
			return fmt.Errorf("verify executor journal: %w", err)
		}
		return nil
	})
}

func verifyJournal(
	ctx context.Context,
	database *sql.DB,
	expected journalMetadata,
) error {
	return verifyJournalMode(ctx, database, expected, false)
}

func verifyJournalMode(
	ctx context.Context,
	database *sql.DB,
	expected journalMetadata,
	readOnly bool,
) error {
	if _, err := validateDatabaseSettings(ctx, database, readOnly); err != nil {
		return fmt.Errorf("invalid executor journal settings: %w", err)
	}
	txOptions := &sql.TxOptions{Isolation: sql.LevelSerializable}
	if readOnly {
		// The driver maps serializable transactions to BEGIN IMMEDIATE. A
		// read-only artifact must use a deferred transaction instead.
		txOptions = &sql.TxOptions{ReadOnly: true}
	}
	tx, err := database.BeginTx(ctx, txOptions)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := verifyJournalTransaction(ctx, tx, expected); err != nil {
		return err
	}
	return tx.Commit()
}

func verifyJournalTransaction(
	ctx context.Context,
	tx *sql.Tx,
	expected journalMetadata,
) (journalMetadata, error) {
	expectedSchema := expected.schema
	if expectedSchema == 0 {
		expectedSchema = currentSchema
	}
	identity, err := readSchemaIdentity(ctx, tx)
	if err != nil {
		return journalMetadata{}, err
	}
	if identity.applicationID != executorApplicationID || identity.version != expectedSchema {
		return journalMetadata{}, fmt.Errorf("%w: unexpected schema identity", ErrWrongJournal)
	}
	metadata, err := validateSchemaMetadata(ctx, tx, expectedSchema)
	if err != nil {
		return journalMetadata{}, err
	}
	if expected.executorID != "" && metadata.executorID != expected.executorID {
		return journalMetadata{}, fmt.Errorf("%w: executor identity changed", ErrCorrupt)
	}
	if expected.journalID != "" && metadata.journalID != expected.journalID {
		return journalMetadata{}, fmt.Errorf("%w: journal identity changed", ErrCorrupt)
	}
	if err := verifySQLiteIntegrity(ctx, tx); err != nil {
		return journalMetadata{}, err
	}
	if err := verifyForeignKeys(ctx, tx); err != nil {
		return journalMetadata{}, err
	}
	if err := verifyAssignments(ctx, tx, metadata); err != nil {
		return journalMetadata{}, err
	}
	if expectedSchema >= 2 {
		if err := verifyStartupState(ctx, tx, metadata); err != nil {
			return journalMetadata{}, err
		}
	}
	if expectedSchema >= 3 {
		if err := verifyAssignmentClaim(ctx, tx, metadata); err != nil {
			return journalMetadata{}, err
		}
	}
	if expectedSchema >= 6 {
		if err := verifyClaimStreamState(ctx, tx, metadata); err != nil {
			return journalMetadata{}, err
		}
	}
	if expectedSchema >= 7 {
		if err := verifyClaimOutcomeAcknowledgements(ctx, tx, metadata); err != nil {
			return journalMetadata{}, err
		}
	}
	return metadata, nil
}

func verifySQLiteIntegrity(ctx context.Context, queryer schemaQueryer) error {
	rows, err := queryer.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
		var finding string
		if err := rows.Scan(&finding); err != nil {
			return err
		}
		if finding != "ok" {
			return fmt.Errorf("%w: SQLite integrity finding: %s", ErrCorrupt, finding)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("%w: SQLite integrity result is incomplete", ErrCorrupt)
	}
	return nil
}

func verifyForeignKeys(ctx context.Context, queryer schemaQueryer) error {
	rows, err := queryer.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return fmt.Errorf("%w: SQLite foreign-key violation", ErrCorrupt)
	}
	return rows.Err()
}

func verifyAssignments(
	ctx context.Context,
	queryer schemaQueryer,
	metadata journalMetadata,
) error {
	rows, err := queryer.QueryContext(ctx, `
SELECT claim_id
FROM executor_assignments
ORDER BY claim_id
`)
	if err != nil {
		return err
	}
	var claimIDs []string
	for rows.Next() {
		if len(claimIDs) == maxRetainedAssignments {
			_ = rows.Close()
			return fmt.Errorf("%w: executor journal exceeds %d assignments", ErrCorrupt, maxRetainedAssignments)
		}
		var claimID string
		if err := rows.Scan(&claimID); err != nil {
			_ = rows.Close()
			return err
		}
		claimIDs = append(claimIDs, claimID)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, claimID := range claimIDs {
		assignment, found, err := loadAssignmentByClaim(ctx, queryer, claimID)
		if err != nil {
			return err
		}
		if !found || assignment.HolderID != metadata.executorID ||
			assignment.AdmittedAt.Before(metadata.createdAt) {
			return fmt.Errorf("%w: invalid assignment for claim_id %q", ErrCorrupt, claimID)
		}
		if err := verifyAssignmentHeartbeats(ctx, queryer, assignment); err != nil {
			return err
		}
	}
	var stateCount int
	if err := queryer.QueryRowContext(ctx, `SELECT count(*) FROM executor_heartbeat_state`).Scan(&stateCount); err != nil {
		return err
	}
	if stateCount != len(claimIDs) {
		return fmt.Errorf("%w: assignment and heartbeat-state counts differ", ErrCorrupt)
	}
	return nil
}

func verifyAssignmentHeartbeats(
	ctx context.Context,
	queryer schemaQueryer,
	assignment assignmentRow,
) error {
	var lastSequence, acknowledgedSequence int64
	if err := queryer.QueryRowContext(ctx, `
SELECT last_sequence, acknowledged_sequence
FROM executor_heartbeat_state
WHERE claim_id = ?
`, assignment.ClaimID).Scan(&lastSequence, &acknowledgedSequence); err != nil {
		return fmt.Errorf("%w: read heartbeat state for claim_id %q: %v", ErrCorrupt, assignment.ClaimID, err)
	}
	rows, err := queryer.QueryContext(ctx, `
SELECT
    heartbeat_id, sequence, created_at, acknowledged_at,
    receipt_id, receipt_payload, receipt_sha256
FROM executor_heartbeats
WHERE claim_id = ?
ORDER BY sequence
`, assignment.ClaimID)
	if err != nil {
		return err
	}
	defer rows.Close()
	knownExpiresAt := assignment.InitialExpiresAt
	var count, acknowledged int64
	assignmentValue, err := assignment.Snapshot.Assignment()
	if err != nil {
		return fmt.Errorf("%w: invalid assignment snapshot for claim_id %q", ErrCorrupt, assignment.ClaimID)
	}
	previousEventSequence := assignmentValue.Attempt.LastEventSequence
	var previousObservedAt time.Time
	for rows.Next() {
		count++
		if count > maxHeartbeatsPerClaim {
			return fmt.Errorf(
				"%w: claim_id %q exceeds %d heartbeats",
				ErrCorrupt,
				assignment.ClaimID,
				maxHeartbeatsPerClaim,
			)
		}
		var heartbeatID string
		var sequence int64
		var createdAt string
		var acknowledgedAt, receiptID sql.NullString
		var receiptPayload []byte
		var receiptSHA256 sql.NullString
		if err := rows.Scan(
			&heartbeatID,
			&sequence,
			&createdAt,
			&acknowledgedAt,
			&receiptID,
			&receiptPayload,
			&receiptSHA256,
		); err != nil {
			return err
		}
		created, err := parseCanonicalTime(createdAt)
		if err != nil || created.Before(assignment.AdmittedAt) ||
			!heartbeatIDPattern.MatchString(heartbeatID) || sequence != count {
			return fmt.Errorf("%w: invalid heartbeat sequence %d for claim_id %q", ErrCorrupt, sequence, assignment.ClaimID)
		}
		if !acknowledgedAt.Valid {
			if count != lastSequence || receiptID.Valid || len(receiptPayload) != 0 || receiptSHA256.Valid {
				return fmt.Errorf("%w: invalid pending heartbeat for claim_id %q", ErrCorrupt, assignment.ClaimID)
			}
			continue
		}
		acknowledged++
		acknowledgedTime, err := parseCanonicalTime(acknowledgedAt.String)
		if err != nil || acknowledgedTime.Before(created) || !receiptID.Valid || !receiptSHA256.Valid {
			return fmt.Errorf("%w: invalid heartbeat acknowledgement for claim_id %q", ErrCorrupt, assignment.ClaimID)
		}
		receipt, err := parseCanonicalReceipt(receiptPayload)
		if err != nil {
			return fmt.Errorf("%w: invalid heartbeat receipt for claim_id %q: %v", ErrCorrupt, assignment.ClaimID, err)
		}
		digest := sha256.Sum256(receiptPayload)
		if receiptID.String != receipt.ReceiptID ||
			receiptSHA256.String != hex.EncodeToString(digest[:]) {
			return fmt.Errorf("%w: heartbeat receipt identity mismatch for claim_id %q", ErrCorrupt, assignment.ClaimID)
		}
		heartbeat := Heartbeat{
			HeartbeatID:    heartbeatID,
			ClaimID:        assignment.ClaimID,
			Sequence:       sequence,
			Proof:          leaseProof(assignment.AssignmentRecord),
			CreatedAt:      created,
			AcknowledgedAt: acknowledgedTime,
		}
		chainAssignment := assignment.AssignmentRecord
		chainAssignment.KnownExpiresAt = knownExpiresAt
		if err := validateReceiptForHeartbeat(receipt, heartbeat, chainAssignment); err != nil {
			return fmt.Errorf("%w: %v", ErrCorrupt, err)
		}
		if receipt.EventSequence <= previousEventSequence ||
			(!previousObservedAt.IsZero() && receipt.ObservedAt.Before(previousObservedAt)) {
			return fmt.Errorf("%w: heartbeat receipt order regressed for claim_id %q", ErrCorrupt, assignment.ClaimID)
		}
		knownExpiresAt = receipt.RenewedExpiresAt
		previousEventSequence = receipt.EventSequence
		previousObservedAt = receipt.ObservedAt
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count != lastSequence || acknowledged != acknowledgedSequence ||
		(lastSequence-acknowledgedSequence < 0 || lastSequence-acknowledgedSequence > 1) ||
		!knownExpiresAt.Equal(assignment.KnownExpiresAt) {
		return fmt.Errorf("%w: heartbeat state head mismatch for claim_id %q", ErrCorrupt, assignment.ClaimID)
	}
	return nil
}
