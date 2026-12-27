package executor

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	// MaxReconciliationPageLimit bounds assignment payload retained in one
	// startup-reconciliation page. A second byte bound protects against large
	// canonical assignment snapshots.
	MaxReconciliationPageLimit = 128

	reconciliationStateSchema  = "pgdrill.executor-reconciliation-state/v1"
	maxReconciliationPageBytes = 16 << 20
)

type reconciliationStateDocument struct {
	Schema        string                          `json:"schema"`
	JournalID     string                          `json:"journal_id"`
	ExecutorID    string                          `json:"executor_id"`
	SchemaVersion int                             `json:"schema_version"`
	CreatedAt     string                          `json:"created_at"`
	Assignments   []reconciliationAssignmentState `json:"assignments"`
}

type reconciliationAssignmentState struct {
	ClaimID                       string `json:"claim_id"`
	AssignmentDigest              string `json:"assignment_digest"`
	AdmittedAt                    string `json:"admitted_at"`
	KnownExpiresAt                string `json:"known_expires_at"`
	LastHeartbeatSequence         int64  `json:"last_heartbeat_sequence"`
	AcknowledgedHeartbeatSequence int64  `json:"acknowledged_heartbeat_sequence"`
	PendingHeartbeatID            string `json:"pending_heartbeat_id,omitempty"`
	PendingHeartbeatSequence      int64  `json:"pending_heartbeat_sequence,omitempty"`
	PendingHeartbeatCreatedAt     string `json:"pending_heartbeat_created_at,omitempty"`
}

// SnapshotForReconciliation fully verifies the journal and returns a compact
// identity for its current assignment and heartbeat state. The snapshot does
// not decide whether any retained controller authority is still valid.
func (j *Journal) SnapshotForReconciliation(ctx context.Context) (ReconciliationSnapshot, error) {
	if ctx == nil {
		return ReconciliationSnapshot{}, fmt.Errorf("executor reconciliation context is required")
	}
	if err := ctx.Err(); err != nil {
		return ReconciliationSnapshot{}, err
	}
	var result ReconciliationSnapshot
	err := j.withDatabase(func(database *sql.DB) error {
		if _, err := validateDatabaseSettings(ctx, database, false); err != nil {
			return fmt.Errorf("invalid executor journal settings: %w", err)
		}
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		metadata, err := verifyJournalTransaction(ctx, tx, journalMetadata{
			journalID: j.journalID, executorID: j.executorID,
		})
		if err != nil {
			return err
		}
		result, err = loadReconciliationSnapshot(ctx, tx, metadata)
		if err != nil {
			return err
		}
		return tx.Commit()
	})
	if err != nil {
		return ReconciliationSnapshot{}, fmt.Errorf("snapshot executor reconciliation state: %w", err)
	}
	return result, nil
}

// ReconciliationAssignments returns the next bounded page from one unchanged
// snapshot. Assignment admission and heartbeat mutation must remain disabled
// for the complete startup pass.
func (j *Journal) ReconciliationAssignments(
	ctx context.Context,
	snapshot ReconciliationSnapshot,
	cursor ReconciliationCursor,
	limit int,
) (ReconciliationPage, error) {
	if ctx == nil {
		return ReconciliationPage{}, fmt.Errorf("executor reconciliation context is required")
	}
	if err := ctx.Err(); err != nil {
		return ReconciliationPage{}, err
	}
	if err := validateReconciliationSnapshot(snapshot); err != nil {
		return ReconciliationPage{}, err
	}
	if limit < 1 || limit > MaxReconciliationPageLimit {
		return ReconciliationPage{}, fmt.Errorf(
			"executor reconciliation limit must be between 1 and %d",
			MaxReconciliationPageLimit,
		)
	}
	if err := validateReconciliationCursor(cursor, snapshot); err != nil {
		return ReconciliationPage{}, err
	}
	var result ReconciliationPage
	err := j.withDatabase(func(database *sql.DB) error {
		if _, err := validateDatabaseSettings(ctx, database, false); err != nil {
			return fmt.Errorf("invalid executor journal settings: %w", err)
		}
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		metadata, err := validateReconciliationMetadata(ctx, tx, j)
		if err != nil {
			return err
		}
		current, err := loadReconciliationSnapshot(ctx, tx, metadata)
		if err != nil {
			return err
		}
		if err := requireReconciliationSnapshot(snapshot, current); err != nil {
			return err
		}
		if cursor.claimID != "" {
			var exists int
			if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM executor_assignments WHERE claim_id = ?)
`, cursor.claimID).Scan(&exists); err != nil {
				return err
			}
			if exists != 1 {
				return fmt.Errorf("%w: reconciliation cursor assignment is missing", ErrReconciliationChanged)
			}
		}
		claimIDs, err := reconciliationClaimIDs(ctx, tx, cursor.claimID, limit+1)
		if err != nil {
			return err
		}
		candidateCount := len(claimIDs)
		if candidateCount > limit {
			claimIDs = claimIDs[:limit]
		}
		payloadBytes := 0
		for _, claimID := range claimIDs {
			assignment, found, err := loadAssignmentByClaim(ctx, tx, claimID)
			if err != nil {
				return err
			}
			if !found || assignment.HolderID != metadata.executorID {
				return fmt.Errorf("%w: invalid reconciliation assignment %q", ErrCorrupt, claimID)
			}
			if err := verifyAssignmentHeartbeats(ctx, tx, assignment); err != nil {
				return err
			}
			assignmentBytes := len(assignment.Snapshot.CanonicalJSON())
			if len(result.Assignments) > 0 && payloadBytes+assignmentBytes > maxReconciliationPageBytes {
				break
			}
			pending, found, err := loadPendingHeartbeat(ctx, tx, assignment.AssignmentRecord)
			if err != nil {
				return err
			}
			entry := ReconciliationAssignment{Assignment: assignment.AssignmentRecord}
			if found {
				pendingCopy := pending
				entry.PendingHeartbeat = &pendingCopy
			}
			result.Assignments = append(result.Assignments, entry)
			payloadBytes += assignmentBytes
		}
		result.Complete = len(result.Assignments) == candidateCount && candidateCount <= limit
		if !result.Complete {
			if len(result.Assignments) == 0 {
				return fmt.Errorf("executor reconciliation page made no progress")
			}
			result.Next = ReconciliationCursor{
				claimID:     result.Assignments[len(result.Assignments)-1].Assignment.ClaimID,
				stateDigest: snapshot.StateDigest,
			}
		}
		return tx.Commit()
	})
	if err != nil {
		return ReconciliationPage{}, fmt.Errorf("read executor reconciliation assignments: %w", err)
	}
	return result, nil
}

// VerifyReconciliationSnapshot verifies the complete current journal and
// proves that its compact startup state still matches the captured snapshot.
// It records no durable reconciliation result and grants no authority.
func (j *Journal) VerifyReconciliationSnapshot(
	ctx context.Context,
	snapshot ReconciliationSnapshot,
) error {
	if ctx == nil {
		return fmt.Errorf("executor reconciliation context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateReconciliationSnapshot(snapshot); err != nil {
		return err
	}
	err := j.withDatabase(func(database *sql.DB) error {
		if _, err := validateDatabaseSettings(ctx, database, false); err != nil {
			return fmt.Errorf("invalid executor journal settings: %w", err)
		}
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		metadata, err := verifyJournalTransaction(ctx, tx, journalMetadata{
			journalID: j.journalID, executorID: j.executorID,
		})
		if err != nil {
			return err
		}
		current, err := loadReconciliationSnapshot(ctx, tx, metadata)
		if err != nil {
			return err
		}
		if err := requireReconciliationSnapshot(snapshot, current); err != nil {
			return err
		}
		return tx.Commit()
	})
	if err != nil {
		return fmt.Errorf("verify executor reconciliation snapshot: %w", err)
	}
	return nil
}

func validateReconciliationMetadata(
	ctx context.Context,
	tx *sql.Tx,
	journal *Journal,
) (journalMetadata, error) {
	identity, err := readSchemaIdentity(ctx, tx)
	if err != nil {
		return journalMetadata{}, err
	}
	if identity.applicationID != executorApplicationID || identity.version != currentSchema {
		return journalMetadata{}, fmt.Errorf("%w: unexpected schema identity", ErrWrongJournal)
	}
	metadata, err := validateSchemaMetadata(ctx, tx, currentSchema)
	if err != nil {
		return journalMetadata{}, err
	}
	if err := journal.validateMetadata(metadata); err != nil {
		return journalMetadata{}, err
	}
	return metadata, nil
}

func loadReconciliationSnapshot(
	ctx context.Context,
	queryer schemaQueryer,
	metadata journalMetadata,
) (ReconciliationSnapshot, error) {
	document := reconciliationStateDocument{
		Schema: reconciliationStateSchema, JournalID: metadata.journalID,
		ExecutorID: metadata.executorID, SchemaVersion: metadata.schema,
		CreatedAt:   canonicalTime(metadata.createdAt),
		Assignments: make([]reconciliationAssignmentState, 0),
	}
	rows, err := queryer.QueryContext(ctx, `
SELECT
    a.claim_id, a.assignment_digest, a.admitted_at,
    a.initial_expires_at, a.known_expires_at,
    s.last_sequence, s.acknowledged_sequence,
    h.heartbeat_id, h.sequence, h.created_at
FROM executor_assignments AS a
LEFT JOIN executor_heartbeat_state AS s ON s.claim_id = a.claim_id
LEFT JOIN executor_heartbeats AS h
    ON h.claim_id = a.claim_id AND h.acknowledged_at IS NULL
ORDER BY a.claim_id
`)
	if err != nil {
		return ReconciliationSnapshot{}, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(document.Assignments) == maxRetainedAssignments {
			return ReconciliationSnapshot{}, fmt.Errorf(
				"%w: executor journal exceeds %d assignments",
				ErrCorrupt,
				maxRetainedAssignments,
			)
		}
		var state reconciliationAssignmentState
		var initialExpiresAt string
		var lastSequence, acknowledgedSequence sql.NullInt64
		var pendingID, pendingCreatedAt sql.NullString
		var pendingSequence sql.NullInt64
		if err := rows.Scan(
			&state.ClaimID,
			&state.AssignmentDigest,
			&state.AdmittedAt,
			&initialExpiresAt,
			&state.KnownExpiresAt,
			&lastSequence,
			&acknowledgedSequence,
			&pendingID,
			&pendingSequence,
			&pendingCreatedAt,
		); err != nil {
			return ReconciliationSnapshot{}, err
		}
		if !claimIDPattern.MatchString(state.ClaimID) ||
			!validPrefixedDigest(state.AssignmentDigest) ||
			!lastSequence.Valid || !acknowledgedSequence.Valid ||
			lastSequence.Int64 < 0 || acknowledgedSequence.Int64 < 0 ||
			acknowledgedSequence.Int64 > lastSequence.Int64 ||
			lastSequence.Int64-acknowledgedSequence.Int64 > 1 {
			return ReconciliationSnapshot{}, fmt.Errorf(
				"%w: invalid reconciliation state for claim_id %q",
				ErrCorrupt,
				state.ClaimID,
			)
		}
		admittedAt, admittedErr := parseCanonicalTime(state.AdmittedAt)
		initialDeadline, initialErr := parseCanonicalTime(initialExpiresAt)
		knownDeadline, knownErr := parseCanonicalTime(state.KnownExpiresAt)
		if admittedErr != nil || admittedAt.Before(metadata.createdAt) ||
			initialErr != nil || knownErr != nil || knownDeadline.Before(initialDeadline) {
			return ReconciliationSnapshot{}, fmt.Errorf(
				"%w: invalid reconciliation deadline for claim_id %q",
				ErrCorrupt,
				state.ClaimID,
			)
		}
		state.LastHeartbeatSequence = lastSequence.Int64
		state.AcknowledgedHeartbeatSequence = acknowledgedSequence.Int64
		hasPending := pendingID.Valid || pendingSequence.Valid || pendingCreatedAt.Valid
		if hasPending {
			createdAt, createdErr := parseCanonicalTime(pendingCreatedAt.String)
			if !pendingID.Valid || !pendingSequence.Valid || !pendingCreatedAt.Valid ||
				createdErr != nil || createdAt.IsZero() ||
				!heartbeatIDPattern.MatchString(pendingID.String) ||
				pendingSequence.Int64 != lastSequence.Int64 ||
				acknowledgedSequence.Int64 != lastSequence.Int64-1 {
				return ReconciliationSnapshot{}, fmt.Errorf(
					"%w: invalid pending reconciliation heartbeat for claim_id %q",
					ErrCorrupt,
					state.ClaimID,
				)
			}
			state.PendingHeartbeatID = pendingID.String
			state.PendingHeartbeatSequence = pendingSequence.Int64
			state.PendingHeartbeatCreatedAt = pendingCreatedAt.String
		} else if lastSequence.Int64 != acknowledgedSequence.Int64 {
			return ReconciliationSnapshot{}, fmt.Errorf(
				"%w: reconciliation heartbeat state is incomplete for claim_id %q",
				ErrCorrupt,
				state.ClaimID,
			)
		}
		document.Assignments = append(document.Assignments, state)
	}
	if err := rows.Err(); err != nil {
		return ReconciliationSnapshot{}, err
	}
	payload, err := json.Marshal(document)
	if err != nil {
		return ReconciliationSnapshot{}, fmt.Errorf("encode executor reconciliation state: %w", err)
	}
	digest := sha256.Sum256(payload)
	return ReconciliationSnapshot{
		JournalID:       metadata.journalID,
		ExecutorID:      metadata.executorID,
		SchemaVersion:   metadata.schema,
		AssignmentCount: len(document.Assignments),
		StateDigest:     "sha256:" + hex.EncodeToString(digest[:]),
	}, nil
}

func reconciliationClaimIDs(
	ctx context.Context,
	queryer schemaQueryer,
	afterClaimID string,
	limit int,
) ([]string, error) {
	rows, err := queryer.QueryContext(ctx, `
SELECT claim_id
FROM executor_assignments
WHERE claim_id > ?
ORDER BY claim_id
LIMIT ?
`, afterClaimID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]string, 0, limit)
	for rows.Next() {
		var claimID string
		if err := rows.Scan(&claimID); err != nil {
			return nil, err
		}
		if !claimIDPattern.MatchString(claimID) {
			return nil, fmt.Errorf("%w: invalid reconciliation claim identity", ErrCorrupt)
		}
		result = append(result, claimID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func validateReconciliationSnapshot(snapshot ReconciliationSnapshot) error {
	decodedJournalID, err := hex.DecodeString(snapshot.JournalID)
	if err != nil || len(decodedJournalID) != journalIdentityBytes ||
		snapshot.JournalID != strings.ToLower(snapshot.JournalID) ||
		!executorIDPattern.MatchString(snapshot.ExecutorID) ||
		snapshot.SchemaVersion != currentSchema ||
		snapshot.AssignmentCount < 0 || snapshot.AssignmentCount > maxRetainedAssignments ||
		!validPrefixedDigest(snapshot.StateDigest) {
		return fmt.Errorf("executor reconciliation snapshot is invalid")
	}
	return nil
}

func validateReconciliationCursor(
	cursor ReconciliationCursor,
	snapshot ReconciliationSnapshot,
) error {
	if cursor.claimID == "" && cursor.stateDigest == "" {
		return nil
	}
	if !claimIDPattern.MatchString(cursor.claimID) || cursor.stateDigest != snapshot.StateDigest {
		return fmt.Errorf("executor reconciliation cursor is invalid")
	}
	return nil
}

func requireReconciliationSnapshot(
	expected ReconciliationSnapshot,
	current ReconciliationSnapshot,
) error {
	if expected != current {
		return fmt.Errorf("%w: journal state no longer matches the captured snapshot", ErrReconciliationChanged)
	}
	return nil
}

func validPrefixedDigest(value string) bool {
	const prefix = "sha256:"
	return strings.HasPrefix(value, prefix) && rawDigestPattern.MatchString(strings.TrimPrefix(value, prefix))
}
