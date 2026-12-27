package controllerstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

const maxExecutionAuthorities = 10_000

// ExecutionAuthorityReference is one controller-side authority that may still
// permit an executor to mutate a recovery target.
type ExecutionAuthorityReference struct {
	CreatedSequence   int64        `json:"created_sequence"`
	LastEventSequence int64        `json:"last_event_sequence"`
	AttemptID         string       `json:"attempt_id"`
	RunID             string       `json:"run_id"`
	State             AttemptState `json:"state"`
	MutationScope     string       `json:"mutation_scope"`
	ClaimID           string       `json:"claim_id"`
	LeaseID           string       `json:"lease_id"`
	LeaseGeneration   int64        `json:"lease_generation"`
	FencingToken      int64        `json:"fencing_token"`
	HolderID          string       `json:"holder_id"`
	IssuedAt          time.Time    `json:"issued_at"`
	ExpiresAt         time.Time    `json:"expires_at"`
}

// ExecutionStateSnapshot is a bounded deterministic view of every authority
// retained by the restored controller snapshot. It cannot enumerate work that
// was issued after that snapshot was created; the external observer must prove
// complete controller-database coverage separately.
type ExecutionStateSnapshot struct {
	Authorities []ExecutionAuthorityReference
	Digest      string
}

// ExecutionStateSnapshot returns all retained leased, running, and
// reconciliation-required authorities in attempt-creation order.
func (s *Store) ExecutionStateSnapshot(ctx context.Context) (ExecutionStateSnapshot, error) {
	if ctx == nil {
		return ExecutionStateSnapshot{}, fmt.Errorf("controller execution state snapshot context is required")
	}
	if err := ctx.Err(); err != nil {
		return ExecutionStateSnapshot{}, err
	}
	var result ExecutionStateSnapshot
	err := s.withDatabase(func(database *sql.DB) error {
		tx, err := database.BeginTx(ctx, &sql.TxOptions{
			Isolation: sql.LevelSerializable,
			ReadOnly:  true,
		})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		metadata, err := validateSchemaMetadata(ctx, tx, currentSchema)
		if err != nil {
			return err
		}
		result, err = executionStateSnapshot(ctx, tx, metadata.databaseID)
		if err != nil {
			return err
		}
		return tx.Commit()
	})
	if err != nil {
		return ExecutionStateSnapshot{}, fmt.Errorf("read controller execution state snapshot: %w", err)
	}
	return result, nil
}

func executionStateSnapshot(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
) (ExecutionStateSnapshot, error) {
	rows, err := queryer.QueryContext(ctx, `
SELECT attempts.attempt_id, queued.sequence
FROM controller_attempts AS attempts
JOIN controller_attempt_events AS queued
  ON queued.attempt_id = attempts.attempt_id AND queued.kind = 'queued'
JOIN controller_attempt_events AS current
  ON current.attempt_id = attempts.attempt_id
 AND current.sequence = (
    SELECT max(latest.sequence)
    FROM controller_attempt_events AS latest
    WHERE latest.attempt_id = attempts.attempt_id
 )
WHERE current.state_after IN ('leased', 'running', 'reconciliation_required')
ORDER BY queued.sequence
LIMIT ?
`, maxExecutionAuthorities+1)
	if err != nil {
		return ExecutionStateSnapshot{}, err
	}
	var ids []string
	var sequences []int64
	for rows.Next() {
		var id string
		var sequence int64
		if err := rows.Scan(&id, &sequence); err != nil {
			rows.Close()
			return ExecutionStateSnapshot{}, err
		}
		ids = append(ids, id)
		sequences = append(sequences, sequence)
	}
	if err := rows.Close(); err != nil {
		return ExecutionStateSnapshot{}, err
	}
	if err := rows.Err(); err != nil {
		return ExecutionStateSnapshot{}, err
	}
	if len(ids) > maxExecutionAuthorities {
		return ExecutionStateSnapshot{}, fmt.Errorf(
			"execution authority count exceeds maximum %d",
			maxExecutionAuthorities,
		)
	}

	result := ExecutionStateSnapshot{Authorities: []ExecutionAuthorityReference{}}
	for index, id := range ids {
		attempt, found, err := loadAttempt(ctx, queryer, databaseID, id)
		if err != nil {
			return ExecutionStateSnapshot{}, err
		}
		if !found || attempt.CreatedSequence != sequences[index] || attempt.Lease == nil ||
			(attempt.State != AttemptStateLeased && attempt.State != AttemptStateRunning &&
				attempt.State != AttemptStateReconciliationRequired) {
			return ExecutionStateSnapshot{}, fmt.Errorf(
				"%w: invalid execution authority reference",
				ErrAttemptCorrupt,
			)
		}
		result.Authorities = append(result.Authorities, ExecutionAuthorityReference{
			CreatedSequence:   attempt.CreatedSequence,
			LastEventSequence: attempt.LastEventSequence,
			AttemptID:         attempt.AttemptID,
			RunID:             attempt.RunID,
			State:             attempt.State,
			MutationScope:     attempt.MutationScope,
			ClaimID:           attempt.Lease.ClaimID,
			LeaseID:           attempt.Lease.LeaseID,
			LeaseGeneration:   attempt.Lease.Generation,
			FencingToken:      attempt.Lease.FencingToken,
			HolderID:          attempt.Lease.HolderID,
			IssuedAt:          attempt.Lease.IssuedAt,
			ExpiresAt:         attempt.Lease.ExpiresAt,
		})
	}
	payload, err := json.Marshal(struct {
		Schema      string                        `json:"schema"`
		DatabaseID  string                        `json:"database_id"`
		Authorities []ExecutionAuthorityReference `json:"authorities"`
	}{
		Schema:      "pgdrill.controller-execution-state-subject/v1",
		DatabaseID:  databaseID,
		Authorities: result.Authorities,
	})
	if err != nil {
		return ExecutionStateSnapshot{}, err
	}
	digest := sha256.Sum256(payload)
	result.Digest = "sha256:" + hex.EncodeToString(digest[:])
	return result, nil
}
