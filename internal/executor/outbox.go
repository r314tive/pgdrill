package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/jsonutil"
)

const (
	maxRetainedAssignments    = 10_000
	maxHeartbeatsPerClaim     = 1_000_000
	heartbeatIdentityBytes    = 12
	heartbeatIdentityAttempts = 8
	heartbeatReceiptSchema    = "pgdrill.executor-heartbeat-receipt/v1"
)

type operationOptions struct {
	fault                  func(string)
	expectedKnownExpiresAt *time.Time
}

type assignmentRow struct {
	AssignmentRecord
	payloadSHA256 string
}

// AdmitAssignment durably binds one exact controller assignment to this
// executor before any later secret resolution or target mutation.
func (j *Journal) AdmitAssignment(
	ctx context.Context,
	snapshot attemptdispatch.AssignmentSnapshot,
) (AdmissionResult, error) {
	return j.admitAssignment(ctx, snapshot, operationOptions{})
}

func (j *Journal) admitAssignment(
	ctx context.Context,
	snapshot attemptdispatch.AssignmentSnapshot,
	options operationOptions,
) (AdmissionResult, error) {
	if ctx == nil {
		return AdmissionResult{}, fmt.Errorf("executor assignment context is required")
	}
	if err := ctx.Err(); err != nil {
		return AdmissionResult{}, err
	}
	payload, assignment, err := validateAssignmentAdmissionInput(j, snapshot)
	if err != nil {
		return AdmissionResult{}, err
	}

	var result AdmissionResult
	err = j.withDatabase(func(database *sql.DB) error {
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
		if err := requireNoPendingAssignmentClaim(ctx, tx); err != nil {
			return err
		}
		claim, claimFound, err := loadAssignmentClaimByID(ctx, tx, assignment.Proof.ClaimID)
		if err != nil {
			return err
		}
		if claimFound && (claim.resolutionKind == assignmentClaimResolutionController ||
			claim.resolutionKind == assignmentClaimResolutionRetirement) {
			return fmt.Errorf(
				"%w: claim_id %q was closed by controller evidence",
				ErrAssignmentClaimConflict,
				assignment.Proof.ClaimID,
			)
		}
		existing, found, err := loadAssignmentByClaim(ctx, tx, assignment.Proof.ClaimID)
		if err != nil {
			return err
		}
		if found {
			if existing.AssignmentDigest != snapshot.Digest() ||
				!bytes.Equal(existing.Snapshot.CanonicalJSON(), payload) {
				return fmt.Errorf(
					"%w: claim_id %q is already bound to different content",
					ErrAssignmentConflict,
					assignment.Proof.ClaimID,
				)
			}
			result.Assignment = existing.AssignmentRecord
			return nil
		}
		result, err = j.insertAssignment(ctx, tx, metadata, snapshot, payload, assignment)
		if err != nil {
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
		return nil
	})
	if err != nil {
		return AdmissionResult{}, fmt.Errorf("admit executor assignment: %w", err)
	}
	return result, nil
}

func validateAssignmentAdmissionInput(
	j *Journal,
	snapshot attemptdispatch.AssignmentSnapshot,
) ([]byte, attemptdispatch.Assignment, error) {
	if err := snapshot.Validate(); err != nil {
		return nil, attemptdispatch.Assignment{}, fmt.Errorf("validate executor assignment: %w", err)
	}
	payload := snapshot.CanonicalJSON()
	if len(payload) == 0 || len(payload) > attemptdispatch.MaxAssignmentSnapshotBytes {
		return nil, attemptdispatch.Assignment{}, fmt.Errorf(
			"executor assignment payload exceeds %d bytes",
			attemptdispatch.MaxAssignmentSnapshotBytes,
		)
	}
	assignment, err := snapshot.Assignment()
	if err != nil {
		return nil, attemptdispatch.Assignment{}, err
	}
	if j == nil {
		return nil, attemptdispatch.Assignment{}, ErrClosed
	}
	if assignment.Proof.HolderID != j.executorID {
		return nil, attemptdispatch.Assignment{}, fmt.Errorf("executor assignment holder does not match this journal")
	}
	return payload, assignment, nil
}

func (j *Journal) insertAssignment(
	ctx context.Context,
	tx *sql.Tx,
	metadata journalMetadata,
	snapshot attemptdispatch.AssignmentSnapshot,
	payload []byte,
	assignment attemptdispatch.Assignment,
	timeFloors ...time.Time,
) (AdmissionResult, error) {
	var digestClaim string
	err := tx.QueryRowContext(ctx, `
SELECT claim_id
FROM executor_assignments
WHERE assignment_digest = ?
`, snapshot.Digest()).Scan(&digestClaim)
	if err == nil {
		return AdmissionResult{}, fmt.Errorf(
			"%w: assignment digest is already bound to claim_id %q",
			ErrAssignmentConflict,
			digestClaim,
		)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return AdmissionResult{}, err
	}
	if err := requireStartupAssignmentSetMutable(ctx, tx); err != nil {
		return AdmissionResult{}, err
	}
	var assignmentCount int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM executor_assignments`).Scan(&assignmentCount); err != nil {
		return AdmissionResult{}, err
	}
	if assignmentCount >= maxRetainedAssignments {
		return AdmissionResult{}, fmt.Errorf("executor journal retains the maximum %d assignments", maxRetainedAssignments)
	}
	admittedAt, err := j.operationTime(metadata, timeFloors...)
	if err != nil {
		return AdmissionResult{}, err
	}
	lease := assignment.Attempt.Lease
	payloadDigest := sha256.Sum256(payload)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO executor_assignments (
    claim_id, assignment_digest, attempt_id, run_id, spec_digest,
    mutation_scope, lease_id, holder_id, lease_generation, fencing_token,
    issued_at, initial_expires_at, known_expires_at, admitted_at,
    payload, payload_sha256
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`,
		lease.ClaimID,
		snapshot.Digest(),
		assignment.Attempt.AttemptID,
		assignment.Attempt.RunID,
		assignment.Attempt.SpecDigest,
		assignment.Attempt.MutationScope,
		lease.LeaseID,
		lease.HolderID,
		lease.Generation,
		lease.FencingToken,
		canonicalTime(lease.IssuedAt),
		canonicalTime(lease.ExpiresAt),
		canonicalTime(lease.ExpiresAt),
		canonicalTime(admittedAt),
		payload,
		hex.EncodeToString(payloadDigest[:]),
	); err != nil {
		return AdmissionResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO executor_heartbeat_state (
    claim_id, last_sequence, acknowledged_sequence
) VALUES (?, 0, 0)
`, lease.ClaimID); err != nil {
		return AdmissionResult{}, err
	}
	return AdmissionResult{
		Created: true,
		Assignment: AssignmentRecord{
			AssignmentDigest: snapshot.Digest(),
			ClaimID:          lease.ClaimID,
			AttemptID:        assignment.Attempt.AttemptID,
			RunID:            assignment.Attempt.RunID,
			SpecDigest:       assignment.Attempt.SpecDigest,
			MutationScope:    assignment.Attempt.MutationScope,
			LeaseID:          lease.LeaseID,
			HolderID:         lease.HolderID,
			LeaseGeneration:  lease.Generation,
			FencingToken:     lease.FencingToken,
			IssuedAt:         lease.IssuedAt,
			InitialExpiresAt: lease.ExpiresAt,
			KnownExpiresAt:   lease.ExpiresAt,
			AdmittedAt:       admittedAt,
			Snapshot:         snapshot,
		},
	}, nil
}

// Assignment returns one locally admitted assignment by claim identity.
func (j *Journal) Assignment(
	ctx context.Context,
	claimID string,
) (AssignmentRecord, bool, error) {
	if ctx == nil {
		return AssignmentRecord{}, false, fmt.Errorf("executor assignment context is required")
	}
	if !claimIDPattern.MatchString(claimID) {
		return AssignmentRecord{}, false, fmt.Errorf("executor claim id %q is invalid", claimID)
	}
	var result AssignmentRecord
	var found bool
	err := j.withDatabase(func(database *sql.DB) error {
		metadata, err := validateSchemaMetadata(ctx, database, currentSchema)
		if err != nil {
			return err
		}
		if err := j.validateMetadata(metadata); err != nil {
			return err
		}
		resultRow, exists, err := loadAssignmentByClaim(ctx, database, claimID)
		if err != nil {
			return err
		}
		result, found = resultRow.AssignmentRecord, exists
		return nil
	})
	if err != nil {
		return AssignmentRecord{}, false, fmt.Errorf("read executor assignment: %w", err)
	}
	return result, found, nil
}

// PrepareHeartbeat creates the next request or returns the existing pending
// request unchanged. A caller must not invent a request outside this method.
func (j *Journal) PrepareHeartbeat(
	ctx context.Context,
	claimID string,
) (PrepareHeartbeatResult, error) {
	return j.prepareHeartbeat(ctx, claimID, operationOptions{})
}

// PrepareHeartbeatForDeadline creates the next request only while the locally
// known controller deadline still equals expectedKnownExpiresAt. An existing
// pending request is always returned unchanged because it must be resolved
// before any later sequence can be created.
func (j *Journal) PrepareHeartbeatForDeadline(
	ctx context.Context,
	claimID string,
	expectedKnownExpiresAt time.Time,
) (PrepareHeartbeatResult, error) {
	if ctx == nil {
		return PrepareHeartbeatResult{}, fmt.Errorf("executor heartbeat context is required")
	}
	if err := ctx.Err(); err != nil {
		return PrepareHeartbeatResult{}, err
	}
	if expectedKnownExpiresAt.IsZero() || expectedKnownExpiresAt.Location() != time.UTC {
		return PrepareHeartbeatResult{}, fmt.Errorf("expected executor heartbeat deadline must be a UTC timestamp")
	}
	return j.prepareHeartbeat(ctx, claimID, operationOptions{
		expectedKnownExpiresAt: &expectedKnownExpiresAt,
	})
}

func (j *Journal) prepareHeartbeat(
	ctx context.Context,
	claimID string,
	options operationOptions,
) (PrepareHeartbeatResult, error) {
	if ctx == nil {
		return PrepareHeartbeatResult{}, fmt.Errorf("executor heartbeat context is required")
	}
	if err := ctx.Err(); err != nil {
		return PrepareHeartbeatResult{}, err
	}
	if !claimIDPattern.MatchString(claimID) {
		return PrepareHeartbeatResult{}, fmt.Errorf("executor claim id %q is invalid", claimID)
	}
	var result PrepareHeartbeatResult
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
		if found {
			result.Heartbeat = pending
			return nil
		}
		if err := requireStartupHeartbeatMutationAllowed(ctx, tx, claimID); err != nil {
			return err
		}
		if options.expectedKnownExpiresAt != nil &&
			!assignment.KnownExpiresAt.Equal(*options.expectedKnownExpiresAt) {
			return fmt.Errorf(
				"%w: claim_id %q deadline advanced from %s to %s",
				ErrHeartbeatStateChanged,
				claimID,
				canonicalTime(*options.expectedKnownExpiresAt),
				canonicalTime(assignment.KnownExpiresAt),
			)
		}
		var lastSequence, acknowledgedSequence int64
		if err := tx.QueryRowContext(ctx, `
SELECT last_sequence, acknowledged_sequence
FROM executor_heartbeat_state
WHERE claim_id = ?
`, claimID).Scan(&lastSequence, &acknowledgedSequence); err != nil {
			return fmt.Errorf("%w: read heartbeat state: %v", ErrCorrupt, err)
		}
		if lastSequence < 0 || acknowledgedSequence != lastSequence || lastSequence == math.MaxInt64 {
			return fmt.Errorf("%w: invalid heartbeat state for claim_id %q", ErrCorrupt, claimID)
		}
		if lastSequence >= maxHeartbeatsPerClaim {
			return fmt.Errorf(
				"executor claim_id %q retains the maximum %d heartbeats",
				claimID,
				maxHeartbeatsPerClaim,
			)
		}
		heartbeatID, err := j.uniqueHeartbeatID(ctx, tx)
		if err != nil {
			return err
		}
		createdAt, err := j.operationTime(metadata, assignment.AdmittedAt)
		if err != nil {
			return err
		}
		sequence := lastSequence + 1
		if _, err := tx.ExecContext(ctx, `
INSERT INTO executor_heartbeats (
    heartbeat_id, claim_id, sequence, created_at,
    acknowledged_at, receipt_id, receipt_payload, receipt_sha256
) VALUES (?, ?, ?, ?, NULL, NULL, NULL, NULL)
`, heartbeatID, claimID, sequence, canonicalTime(createdAt)); err != nil {
			return err
		}
		stateUpdate, err := tx.ExecContext(ctx, `
UPDATE executor_heartbeat_state
SET last_sequence = ?
WHERE claim_id = ? AND last_sequence = ? AND acknowledged_sequence = ?
`, sequence, claimID, lastSequence, acknowledgedSequence)
		if err != nil {
			return err
		}
		rows, err := stateUpdate.RowsAffected()
		if err != nil || rows != 1 {
			return fmt.Errorf("%w: heartbeat preparation sequence raced", ErrHeartbeatConflict)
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
		result = PrepareHeartbeatResult{
			Created: true,
			Heartbeat: Heartbeat{
				HeartbeatID: heartbeatID,
				ClaimID:     claimID,
				Sequence:    sequence,
				Proof:       leaseProof(assignment.AssignmentRecord),
				CreatedAt:   createdAt,
			},
		}
		return nil
	})
	if err != nil {
		return PrepareHeartbeatResult{}, fmt.Errorf("prepare executor heartbeat: %w", err)
	}
	return result, nil
}

// PendingHeartbeat returns the one request that must be retried before a later
// sequence may be prepared.
func (j *Journal) PendingHeartbeat(
	ctx context.Context,
	claimID string,
) (Heartbeat, bool, error) {
	if ctx == nil {
		return Heartbeat{}, false, fmt.Errorf("executor heartbeat context is required")
	}
	if !claimIDPattern.MatchString(claimID) {
		return Heartbeat{}, false, fmt.Errorf("executor claim id %q is invalid", claimID)
	}
	var result Heartbeat
	var found bool
	err := j.withDatabase(func(database *sql.DB) error {
		metadata, err := validateSchemaMetadata(ctx, database, currentSchema)
		if err != nil {
			return err
		}
		if err := j.validateMetadata(metadata); err != nil {
			return err
		}
		assignment, exists, err := loadAssignmentByClaim(ctx, database, claimID)
		if err != nil {
			return err
		}
		if !exists {
			return ErrAssignmentNotFound
		}
		result, found, err = loadPendingHeartbeat(ctx, database, assignment.AssignmentRecord)
		return err
	})
	if err != nil {
		return Heartbeat{}, false, fmt.Errorf("read pending executor heartbeat: %w", err)
	}
	return result, found, nil
}

// AcknowledgeHeartbeat commits only the exact controller receipt for one
// retained outbound request.
func (j *Journal) AcknowledgeHeartbeat(
	ctx context.Context,
	receipt controllerstore.AttemptHeartbeatReceipt,
) (AcknowledgeHeartbeatResult, error) {
	return j.acknowledgeHeartbeat(ctx, receipt, operationOptions{})
}

func (j *Journal) acknowledgeHeartbeat(
	ctx context.Context,
	receipt controllerstore.AttemptHeartbeatReceipt,
	options operationOptions,
) (AcknowledgeHeartbeatResult, error) {
	if ctx == nil {
		return AcknowledgeHeartbeatResult{}, fmt.Errorf("executor heartbeat acknowledgement context is required")
	}
	if err := ctx.Err(); err != nil {
		return AcknowledgeHeartbeatResult{}, err
	}
	payload, payloadDigest, err := canonicalReceipt(receipt)
	if err != nil {
		return AcknowledgeHeartbeatResult{}, fmt.Errorf(
			"%w: invalid controller receipt: %v",
			ErrHeartbeatConflict,
			err,
		)
	}
	var result AcknowledgeHeartbeatResult
	err = j.withDatabase(func(database *sql.DB) error {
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
		heartbeat, found, err := loadHeartbeatByID(ctx, tx, receipt.HeartbeatID)
		if err != nil {
			return err
		}
		if !found {
			return ErrHeartbeatNotFound
		}
		assignment, found, err := loadAssignmentByClaim(ctx, tx, heartbeat.ClaimID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: heartbeat assignment is missing", ErrCorrupt)
		}
		heartbeat.Proof = leaseProof(assignment.AssignmentRecord)
		if heartbeat.Receipt != nil {
			storedPayload, storedDigest, err := canonicalReceipt(*heartbeat.Receipt)
			if err != nil {
				return fmt.Errorf("%w: invalid retained receipt: %v", ErrCorrupt, err)
			}
			if storedDigest != payloadDigest || !bytes.Equal(storedPayload, payload) {
				return fmt.Errorf("%w: heartbeat_id %q has different receipt content", ErrHeartbeatConflict, receipt.HeartbeatID)
			}
			result.Heartbeat = heartbeat
			return nil
		}
		if err := requireStartupHeartbeatMutationAllowed(ctx, tx, heartbeat.ClaimID); err != nil {
			return err
		}
		if err := validateReceiptForHeartbeat(receipt, heartbeat, assignment.AssignmentRecord); err != nil {
			return err
		}
		if err := validateReceiptOrder(ctx, tx, heartbeat, receipt, assignment.AssignmentRecord); err != nil {
			return err
		}
		acknowledgedAt, err := j.operationTime(metadata, heartbeat.CreatedAt)
		if err != nil {
			return err
		}
		update, err := tx.ExecContext(ctx, `
UPDATE executor_heartbeats
SET acknowledged_at = ?, receipt_id = ?, receipt_payload = ?, receipt_sha256 = ?
WHERE heartbeat_id = ? AND acknowledged_at IS NULL
`, canonicalTime(acknowledgedAt), receipt.ReceiptID, payload, payloadDigest, receipt.HeartbeatID)
		if err != nil {
			return err
		}
		rows, err := update.RowsAffected()
		if err != nil || rows != 1 {
			return fmt.Errorf("%w: heartbeat acknowledgement raced", ErrHeartbeatConflict)
		}
		assignmentUpdate, err := tx.ExecContext(ctx, `
UPDATE executor_assignments
SET known_expires_at = ?
WHERE claim_id = ? AND known_expires_at = ?
`, canonicalTime(receipt.RenewedExpiresAt), heartbeat.ClaimID, canonicalTime(receipt.PreviousExpiresAt))
		if err != nil {
			return err
		}
		rows, err = assignmentUpdate.RowsAffected()
		if err != nil || rows != 1 {
			return fmt.Errorf("%w: assignment deadline raced", ErrHeartbeatConflict)
		}
		stateUpdate, err := tx.ExecContext(ctx, `
UPDATE executor_heartbeat_state
SET acknowledged_sequence = ?
WHERE claim_id = ? AND last_sequence = ? AND acknowledged_sequence = ?
`, heartbeat.Sequence, heartbeat.ClaimID, heartbeat.Sequence, heartbeat.Sequence-1)
		if err != nil {
			return err
		}
		rows, err = stateUpdate.RowsAffected()
		if err != nil || rows != 1 {
			return fmt.Errorf("%w: heartbeat acknowledgement sequence raced", ErrHeartbeatConflict)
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
		receiptCopy := receipt
		heartbeat.AcknowledgedAt = acknowledgedAt
		heartbeat.Receipt = &receiptCopy
		result.Heartbeat = heartbeat
		result.Created = true
		return nil
	})
	if err != nil {
		return AcknowledgeHeartbeatResult{}, fmt.Errorf("acknowledge executor heartbeat: %w", err)
	}
	return result, nil
}

func (j *Journal) operationTime(metadata journalMetadata, floors ...time.Time) (time.Time, error) {
	value := j.now()
	if value.IsZero() {
		return time.Time{}, fmt.Errorf("executor journal time is invalid")
	}
	value = value.UTC()
	if value.Before(metadata.createdAt) {
		value = metadata.createdAt
	}
	for _, floor := range floors {
		if value.Before(floor) {
			value = floor
		}
	}
	return value, nil
}

func (j *Journal) validateMetadata(metadata journalMetadata) error {
	if metadata.executorID != j.executorID {
		return fmt.Errorf("%w: executor identity changed", ErrCorrupt)
	}
	if metadata.journalID != j.journalID {
		return fmt.Errorf("%w: journal identity changed", ErrCorrupt)
	}
	return nil
}

func (j *Journal) uniqueHeartbeatID(ctx context.Context, queryer schemaQueryer) (string, error) {
	for range heartbeatIdentityAttempts {
		j.randomMu.Lock()
		buffer := make([]byte, heartbeatIdentityBytes)
		_, err := io.ReadFull(j.random, buffer)
		j.randomMu.Unlock()
		if err != nil {
			return "", fmt.Errorf("generate executor heartbeat identity: %w", err)
		}
		candidate := "heartbeat-" + hex.EncodeToString(buffer)
		var exists int
		err = queryer.QueryRowContext(ctx, `
SELECT EXISTS(
    SELECT 1 FROM executor_heartbeats WHERE heartbeat_id = ?
)
`, candidate).Scan(&exists)
		if err != nil {
			return "", err
		}
		if exists == 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%w: generate unique executor heartbeat identity", ErrHeartbeatConflict)
}

func loadAssignmentByClaim(
	ctx context.Context,
	queryer schemaQueryer,
	claimID string,
) (assignmentRow, bool, error) {
	row := queryer.QueryRowContext(ctx, `
SELECT
    assignment_digest, attempt_id, run_id, spec_digest, mutation_scope,
    lease_id, holder_id, lease_generation, fencing_token, issued_at,
    initial_expires_at, known_expires_at, admitted_at, payload, payload_sha256
FROM executor_assignments
WHERE claim_id = ?
`, claimID)
	var result assignmentRow
	result.ClaimID = claimID
	var issuedAt, initialExpiresAt, knownExpiresAt, admittedAt string
	var payload []byte
	if err := row.Scan(
		&result.AssignmentDigest,
		&result.AttemptID,
		&result.RunID,
		&result.SpecDigest,
		&result.MutationScope,
		&result.LeaseID,
		&result.HolderID,
		&result.LeaseGeneration,
		&result.FencingToken,
		&issuedAt,
		&initialExpiresAt,
		&knownExpiresAt,
		&admittedAt,
		&payload,
		&result.payloadSHA256,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return assignmentRow{}, false, nil
		}
		return assignmentRow{}, false, err
	}
	var err error
	result.IssuedAt, err = parseCanonicalTime(issuedAt)
	if err != nil {
		return assignmentRow{}, false, fmt.Errorf("%w: invalid assignment issue time", ErrCorrupt)
	}
	result.InitialExpiresAt, err = parseCanonicalTime(initialExpiresAt)
	if err != nil {
		return assignmentRow{}, false, fmt.Errorf("%w: invalid assignment initial deadline", ErrCorrupt)
	}
	result.KnownExpiresAt, err = parseCanonicalTime(knownExpiresAt)
	if err != nil {
		return assignmentRow{}, false, fmt.Errorf("%w: invalid assignment known deadline", ErrCorrupt)
	}
	result.AdmittedAt, err = parseCanonicalTime(admittedAt)
	if err != nil {
		return assignmentRow{}, false, fmt.Errorf("%w: invalid assignment admission time", ErrCorrupt)
	}
	result.Snapshot, err = attemptdispatch.ParseAssignmentSnapshot(payload)
	if err != nil {
		return assignmentRow{}, false, fmt.Errorf("%w: invalid assignment payload: %v", ErrCorrupt, err)
	}
	if err := validateAssignmentRow(result, payload); err != nil {
		return assignmentRow{}, false, err
	}
	return result, true, nil
}

func validateAssignmentRow(record assignmentRow, payload []byte) error {
	if err := record.AssignmentRecord.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	payloadDigest := sha256.Sum256(payload)
	if record.payloadSHA256 != hex.EncodeToString(payloadDigest[:]) {
		return fmt.Errorf("%w: assignment payload checksum does not match canonical payload", ErrCorrupt)
	}
	return nil
}

func loadPendingHeartbeat(
	ctx context.Context,
	queryer schemaQueryer,
	assignment AssignmentRecord,
) (Heartbeat, bool, error) {
	lastSequence, acknowledgedSequence, err := loadHeartbeatState(ctx, queryer, assignment.ClaimID)
	if err != nil {
		return Heartbeat{}, false, err
	}
	row := queryer.QueryRowContext(ctx, `
SELECT heartbeat_id, sequence, created_at
FROM executor_heartbeats
WHERE claim_id = ? AND acknowledged_at IS NULL
`, assignment.ClaimID)
	var result Heartbeat
	var createdAt string
	if err := row.Scan(&result.HeartbeatID, &result.Sequence, &createdAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			if lastSequence != acknowledgedSequence {
				return Heartbeat{}, false, fmt.Errorf(
					"%w: heartbeat state requires a missing pending request",
					ErrCorrupt,
				)
			}
			return Heartbeat{}, false, nil
		}
		return Heartbeat{}, false, err
	}
	result.ClaimID = assignment.ClaimID
	result.Proof = leaseProof(assignment)
	result.CreatedAt, err = parseCanonicalTime(createdAt)
	if err != nil {
		return Heartbeat{}, false, fmt.Errorf("%w: invalid heartbeat creation time", ErrCorrupt)
	}
	if !heartbeatIDPattern.MatchString(result.HeartbeatID) || result.Sequence < 1 ||
		result.CreatedAt.Before(assignment.AdmittedAt) {
		return Heartbeat{}, false, fmt.Errorf("%w: invalid pending heartbeat", ErrCorrupt)
	}
	if lastSequence != result.Sequence || acknowledgedSequence != result.Sequence-1 {
		return Heartbeat{}, false, fmt.Errorf("%w: pending heartbeat state head mismatch", ErrCorrupt)
	}
	return result, true, nil
}

func loadHeartbeatState(
	ctx context.Context,
	queryer schemaQueryer,
	claimID string,
) (int64, int64, error) {
	var lastSequence, acknowledgedSequence int64
	if err := queryer.QueryRowContext(ctx, `
SELECT last_sequence, acknowledged_sequence
FROM executor_heartbeat_state
WHERE claim_id = ?
`, claimID).Scan(&lastSequence, &acknowledgedSequence); err != nil {
		return 0, 0, fmt.Errorf("%w: read heartbeat state: %v", ErrCorrupt, err)
	}
	if lastSequence < 0 || acknowledgedSequence < 0 || acknowledgedSequence > lastSequence ||
		lastSequence-acknowledgedSequence > 1 {
		return 0, 0, fmt.Errorf("%w: invalid heartbeat state", ErrCorrupt)
	}
	return lastSequence, acknowledgedSequence, nil
}

func loadHeartbeatByID(
	ctx context.Context,
	queryer schemaQueryer,
	heartbeatID string,
) (Heartbeat, bool, error) {
	row := queryer.QueryRowContext(ctx, `
SELECT
    claim_id, sequence, created_at, acknowledged_at,
    receipt_id, receipt_payload, receipt_sha256
FROM executor_heartbeats
WHERE heartbeat_id = ?
`, heartbeatID)
	var result Heartbeat
	result.HeartbeatID = heartbeatID
	var createdAt string
	var acknowledgedAt, receiptID, receiptSHA256 sql.NullString
	var receiptPayload []byte
	if err := row.Scan(
		&result.ClaimID,
		&result.Sequence,
		&createdAt,
		&acknowledgedAt,
		&receiptID,
		&receiptPayload,
		&receiptSHA256,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Heartbeat{}, false, nil
		}
		return Heartbeat{}, false, err
	}
	var err error
	result.CreatedAt, err = parseCanonicalTime(createdAt)
	if err != nil {
		return Heartbeat{}, false, fmt.Errorf("%w: invalid heartbeat creation time", ErrCorrupt)
	}
	if !heartbeatIDPattern.MatchString(result.HeartbeatID) ||
		!claimIDPattern.MatchString(result.ClaimID) || result.Sequence < 1 {
		return Heartbeat{}, false, fmt.Errorf("%w: invalid heartbeat identity", ErrCorrupt)
	}
	if acknowledgedAt.Valid {
		if !receiptID.Valid || !receiptSHA256.Valid {
			return Heartbeat{}, false, fmt.Errorf("%w: incomplete heartbeat receipt identity", ErrCorrupt)
		}
		result.AcknowledgedAt, err = parseCanonicalTime(acknowledgedAt.String)
		if err != nil || result.AcknowledgedAt.Before(result.CreatedAt) {
			return Heartbeat{}, false, fmt.Errorf("%w: invalid heartbeat acknowledgement time", ErrCorrupt)
		}
		receipt, err := parseCanonicalReceipt(receiptPayload)
		if err != nil {
			return Heartbeat{}, false, fmt.Errorf("%w: invalid heartbeat receipt: %v", ErrCorrupt, err)
		}
		digest := sha256.Sum256(receiptPayload)
		if receipt.HeartbeatID != result.HeartbeatID || receipt.ClaimID != result.ClaimID ||
			receipt.Sequence != result.Sequence || receiptID.String != receipt.ReceiptID ||
			receiptSHA256.String != hex.EncodeToString(digest[:]) {
			return Heartbeat{}, false, fmt.Errorf("%w: heartbeat receipt identity mismatch", ErrCorrupt)
		}
		result.Receipt = &receipt
	} else if receiptID.Valid || len(receiptPayload) != 0 || receiptSHA256.Valid {
		return Heartbeat{}, false, fmt.Errorf("%w: pending heartbeat contains receipt data", ErrCorrupt)
	}
	return result, true, nil
}

func leaseProof(assignment AssignmentRecord) controllerstore.LeaseProof {
	return controllerstore.LeaseProof{
		AttemptID:    assignment.AttemptID,
		ClaimID:      assignment.ClaimID,
		LeaseID:      assignment.LeaseID,
		HolderID:     assignment.HolderID,
		FencingToken: assignment.FencingToken,
	}
}

type receiptDocument struct {
	SchemaVersion      string `json:"schema_version"`
	HeartbeatID        string `json:"heartbeat_id"`
	ReceiptID          string `json:"receipt_id"`
	AttemptID          string `json:"attempt_id"`
	ClaimID            string `json:"claim_id"`
	LeaseID            string `json:"lease_id"`
	HolderID           string `json:"holder_id"`
	FencingToken       int64  `json:"fencing_token"`
	Sequence           int64  `json:"sequence"`
	RenewalNanoseconds int64  `json:"renewal_nanoseconds"`
	ObservedAt         string `json:"observed_at"`
	PreviousExpiresAt  string `json:"previous_expires_at"`
	RenewedExpiresAt   string `json:"renewed_expires_at"`
	EventSequence      int64  `json:"event_sequence"`
}

func canonicalReceipt(receipt controllerstore.AttemptHeartbeatReceipt) ([]byte, string, error) {
	if err := validateReceiptShape(receipt); err != nil {
		return nil, "", err
	}
	document := receiptDocument{
		SchemaVersion:      heartbeatReceiptSchema,
		HeartbeatID:        receipt.HeartbeatID,
		ReceiptID:          receipt.ReceiptID,
		AttemptID:          receipt.AttemptID,
		ClaimID:            receipt.ClaimID,
		LeaseID:            receipt.LeaseID,
		HolderID:           receipt.HolderID,
		FencingToken:       receipt.FencingToken,
		Sequence:           receipt.Sequence,
		RenewalNanoseconds: int64(receipt.RenewalDuration),
		ObservedAt:         canonicalTime(receipt.ObservedAt),
		PreviousExpiresAt:  canonicalTime(receipt.PreviousExpiresAt),
		RenewedExpiresAt:   canonicalTime(receipt.RenewedExpiresAt),
		EventSequence:      receipt.EventSequence,
	}
	payload, err := json.Marshal(document)
	if err != nil {
		return nil, "", err
	}
	digest := sha256.Sum256(payload)
	return payload, hex.EncodeToString(digest[:]), nil
}

func parseCanonicalReceipt(payload []byte) (controllerstore.AttemptHeartbeatReceipt, error) {
	var document receiptDocument
	if err := jsonutil.DecodeOneStrict(payload, &document); err != nil {
		return controllerstore.AttemptHeartbeatReceipt{}, err
	}
	canonical, err := json.Marshal(document)
	if err != nil {
		return controllerstore.AttemptHeartbeatReceipt{}, err
	}
	if !bytes.Equal(canonical, payload) {
		return controllerstore.AttemptHeartbeatReceipt{}, fmt.Errorf("receipt payload is not canonical")
	}
	if document.SchemaVersion != heartbeatReceiptSchema {
		return controllerstore.AttemptHeartbeatReceipt{}, fmt.Errorf(
			"unsupported executor heartbeat receipt schema %q",
			document.SchemaVersion,
		)
	}
	observedAt, err := parseCanonicalTime(document.ObservedAt)
	if err != nil {
		return controllerstore.AttemptHeartbeatReceipt{}, err
	}
	previousExpiresAt, err := parseCanonicalTime(document.PreviousExpiresAt)
	if err != nil {
		return controllerstore.AttemptHeartbeatReceipt{}, err
	}
	renewedExpiresAt, err := parseCanonicalTime(document.RenewedExpiresAt)
	if err != nil {
		return controllerstore.AttemptHeartbeatReceipt{}, err
	}
	receipt := controllerstore.AttemptHeartbeatReceipt{
		HeartbeatID:       document.HeartbeatID,
		ReceiptID:         document.ReceiptID,
		AttemptID:         document.AttemptID,
		ClaimID:           document.ClaimID,
		LeaseID:           document.LeaseID,
		HolderID:          document.HolderID,
		FencingToken:      document.FencingToken,
		Sequence:          document.Sequence,
		RenewalDuration:   time.Duration(document.RenewalNanoseconds),
		ObservedAt:        observedAt,
		PreviousExpiresAt: previousExpiresAt,
		RenewedExpiresAt:  renewedExpiresAt,
		EventSequence:     document.EventSequence,
	}
	if err := validateReceiptShape(receipt); err != nil {
		return controllerstore.AttemptHeartbeatReceipt{}, err
	}
	return receipt, nil
}

func validateReceiptShape(receipt controllerstore.AttemptHeartbeatReceipt) error {
	if !heartbeatIDPattern.MatchString(receipt.HeartbeatID) ||
		!rawDigestPattern.MatchString(receipt.ReceiptID) ||
		!claimIDPattern.MatchString(receipt.ClaimID) ||
		!rawDigestPattern.MatchString(receipt.LeaseID) ||
		!attemptIDPattern.MatchString(receipt.AttemptID) || !executorIDPattern.MatchString(receipt.HolderID) ||
		receipt.FencingToken < 1 || receipt.Sequence < 1 || receipt.EventSequence < 1 {
		return fmt.Errorf("executor heartbeat receipt identity is invalid")
	}
	if receipt.RenewalDuration < controllerstore.MinAttemptLeaseDuration ||
		receipt.RenewalDuration > controllerstore.MaxAttemptLeaseDuration {
		return fmt.Errorf("executor heartbeat receipt duration is invalid")
	}
	if receipt.ObservedAt.IsZero() || receipt.PreviousExpiresAt.IsZero() ||
		receipt.RenewedExpiresAt.IsZero() ||
		receipt.ObservedAt.Location() != time.UTC ||
		receipt.PreviousExpiresAt.Location() != time.UTC ||
		receipt.RenewedExpiresAt.Location() != time.UTC ||
		!receipt.ObservedAt.Before(receipt.PreviousExpiresAt) ||
		!receipt.RenewedExpiresAt.After(receipt.PreviousExpiresAt) ||
		!receipt.ObservedAt.Add(receipt.RenewalDuration).Equal(receipt.RenewedExpiresAt) {
		return fmt.Errorf("executor heartbeat receipt timestamps are inconsistent")
	}
	return nil
}

func validateReceiptForHeartbeat(
	receipt controllerstore.AttemptHeartbeatReceipt,
	heartbeat Heartbeat,
	assignment AssignmentRecord,
) error {
	proof := leaseProof(assignment)
	if receipt.HeartbeatID != heartbeat.HeartbeatID || receipt.Sequence != heartbeat.Sequence ||
		receipt.AttemptID != proof.AttemptID || receipt.ClaimID != proof.ClaimID ||
		receipt.LeaseID != proof.LeaseID || receipt.HolderID != proof.HolderID ||
		receipt.FencingToken != proof.FencingToken {
		return fmt.Errorf("%w: controller receipt does not match the outbound heartbeat", ErrHeartbeatConflict)
	}
	if !receipt.PreviousExpiresAt.Equal(assignment.KnownExpiresAt) {
		return fmt.Errorf("%w: controller receipt does not continue the known deadline", ErrHeartbeatConflict)
	}
	if receipt.ObservedAt.Before(assignment.IssuedAt) {
		return fmt.Errorf("%w: controller receipt predates lease issue", ErrHeartbeatConflict)
	}
	return nil
}

func validateReceiptOrder(
	ctx context.Context,
	queryer schemaQueryer,
	heartbeat Heartbeat,
	receipt controllerstore.AttemptHeartbeatReceipt,
	assignment AssignmentRecord,
) error {
	lastSequence, acknowledgedSequence, err := loadHeartbeatState(ctx, queryer, heartbeat.ClaimID)
	if err != nil {
		return err
	}
	if lastSequence != heartbeat.Sequence || acknowledgedSequence != heartbeat.Sequence-1 {
		return fmt.Errorf("%w: heartbeat acknowledgement is not the pending sequence", ErrCorrupt)
	}
	assignmentValue, err := assignment.Snapshot.Assignment()
	if err != nil {
		return fmt.Errorf("%w: invalid assignment snapshot: %v", ErrCorrupt, err)
	}
	if receipt.EventSequence <= assignmentValue.Attempt.LastEventSequence {
		return fmt.Errorf("%w: controller heartbeat receipt predates assignment", ErrHeartbeatConflict)
	}
	if heartbeat.Sequence == 1 {
		return nil
	}
	var previousHeartbeatID string
	if err := queryer.QueryRowContext(ctx, `
SELECT heartbeat_id
FROM executor_heartbeats
WHERE claim_id = ? AND sequence = ?
`, heartbeat.ClaimID, heartbeat.Sequence-1).Scan(&previousHeartbeatID); err != nil {
		return fmt.Errorf("%w: read previous heartbeat: %v", ErrCorrupt, err)
	}
	previous, found, err := loadHeartbeatByID(ctx, queryer, previousHeartbeatID)
	if err != nil {
		return err
	}
	if !found || previous.Receipt == nil || previous.ClaimID != heartbeat.ClaimID ||
		previous.Sequence != heartbeat.Sequence-1 {
		return fmt.Errorf("%w: previous acknowledged heartbeat is invalid", ErrCorrupt)
	}
	prior := previous.Receipt
	if prior.AttemptID != receipt.AttemptID || prior.ClaimID != receipt.ClaimID ||
		prior.LeaseID != receipt.LeaseID || prior.HolderID != receipt.HolderID ||
		prior.FencingToken != receipt.FencingToken {
		return fmt.Errorf("%w: previous heartbeat lease proof changed", ErrCorrupt)
	}
	if receipt.EventSequence <= prior.EventSequence || receipt.ObservedAt.Before(prior.ObservedAt) {
		return fmt.Errorf("%w: controller heartbeat receipt order regressed", ErrHeartbeatConflict)
	}
	return nil
}

func canonicalTime(value time.Time) string {
	return value.UTC().Format(time.RFC3339Nano)
}
