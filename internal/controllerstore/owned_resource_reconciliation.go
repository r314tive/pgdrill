package controllerstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

const maxOwnedResourceSubjects = 10_000

// OwnedResourceReference is one controller attempt that crossed the mutation
// boundary and may therefore have created attempt-owned external state.
type OwnedResourceReference struct {
	CreatedSequence          int64        `json:"created_sequence"`
	ExecutionStartedSequence int64        `json:"execution_started_sequence"`
	LastEventSequence        int64        `json:"last_event_sequence"`
	AttemptID                string       `json:"attempt_id"`
	RunID                    string       `json:"run_id"`
	SpecDigest               string       `json:"spec_digest"`
	MutationScope            string       `json:"mutation_scope"`
	State                    AttemptState `json:"state"`
	RunPayloadDigest         string       `json:"run_payload_digest"`
}

// OwnedResourceSnapshot is a bounded deterministic view of every restored
// attempt that may have reached an external target. It cannot enumerate work
// created after the controller backup; the external observer must do that.
type OwnedResourceSnapshot struct {
	References []OwnedResourceReference
	Digest     string
}

// OwnedResourceSnapshot returns every attempt that has a committed
// execution_started event, in attempt-creation order.
func (s *Store) OwnedResourceSnapshot(ctx context.Context) (OwnedResourceSnapshot, error) {
	if ctx == nil {
		return OwnedResourceSnapshot{}, fmt.Errorf("controller owned resource snapshot context is required")
	}
	if err := ctx.Err(); err != nil {
		return OwnedResourceSnapshot{}, err
	}
	var result OwnedResourceSnapshot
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
		result, err = ownedResourceSnapshot(ctx, tx, metadata.databaseID)
		if err != nil {
			return err
		}
		return tx.Commit()
	})
	if err != nil {
		return OwnedResourceSnapshot{}, fmt.Errorf("read controller owned resource snapshot: %w", err)
	}
	return result, nil
}

func ownedResourceSnapshot(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
) (OwnedResourceSnapshot, error) {
	rows, err := queryer.QueryContext(ctx, `
SELECT attempts.attempt_id, queued.sequence, started.sequence, runs.payload_sha256
FROM controller_attempts AS attempts
JOIN controller_admitted_runs AS runs ON runs.run_id = attempts.run_id
JOIN controller_attempt_events AS queued
  ON queued.attempt_id = attempts.attempt_id AND queued.kind = 'queued'
JOIN controller_attempt_events AS started
  ON started.attempt_id = attempts.attempt_id
 AND started.kind = 'execution_started'
 AND started.sequence = (
    SELECT max(latest_started.sequence)
    FROM controller_attempt_events AS latest_started
    WHERE latest_started.attempt_id = attempts.attempt_id
      AND latest_started.kind = 'execution_started'
 )
ORDER BY queued.sequence
LIMIT ?
`, maxOwnedResourceSubjects+1)
	if err != nil {
		return OwnedResourceSnapshot{}, err
	}
	type candidate struct {
		attemptID       string
		createdSequence int64
		startedSequence int64
		payloadDigest   string
	}
	var candidates []candidate
	for rows.Next() {
		var value candidate
		if err := rows.Scan(
			&value.attemptID,
			&value.createdSequence,
			&value.startedSequence,
			&value.payloadDigest,
		); err != nil {
			rows.Close()
			return OwnedResourceSnapshot{}, err
		}
		candidates = append(candidates, value)
	}
	if err := rows.Close(); err != nil {
		return OwnedResourceSnapshot{}, err
	}
	if err := rows.Err(); err != nil {
		return OwnedResourceSnapshot{}, err
	}
	if len(candidates) > maxOwnedResourceSubjects {
		return OwnedResourceSnapshot{}, fmt.Errorf(
			"owned resource subject count exceeds maximum %d",
			maxOwnedResourceSubjects,
		)
	}

	result := OwnedResourceSnapshot{References: []OwnedResourceReference{}}
	for _, candidate := range candidates {
		attempt, found, err := loadAttempt(ctx, queryer, databaseID, candidate.attemptID)
		if err != nil {
			return OwnedResourceSnapshot{}, err
		}
		payloadDigest := "sha256:" + candidate.payloadDigest
		if !found || attempt.CreatedSequence != candidate.createdSequence ||
			candidate.startedSequence <= candidate.createdSequence ||
			candidate.startedSequence > attempt.LastEventSequence ||
			!validRunDigest(payloadDigest) {
			return OwnedResourceSnapshot{}, fmt.Errorf(
				"%w: invalid owned resource reference",
				ErrAttemptCorrupt,
			)
		}
		result.References = append(result.References, OwnedResourceReference{
			CreatedSequence:          attempt.CreatedSequence,
			ExecutionStartedSequence: candidate.startedSequence,
			LastEventSequence:        attempt.LastEventSequence,
			AttemptID:                attempt.AttemptID,
			RunID:                    attempt.RunID,
			SpecDigest:               attempt.SpecDigest,
			MutationScope:            attempt.MutationScope,
			State:                    attempt.State,
			RunPayloadDigest:         payloadDigest,
		})
	}
	payload, err := json.Marshal(struct {
		Schema     string                   `json:"schema"`
		DatabaseID string                   `json:"database_id"`
		References []OwnedResourceReference `json:"references"`
	}{
		Schema:     "pgdrill.controller-owned-resource-subject/v1",
		DatabaseID: databaseID,
		References: result.References,
	})
	if err != nil {
		return OwnedResourceSnapshot{}, err
	}
	digest := sha256.Sum256(payload)
	result.Digest = "sha256:" + hex.EncodeToString(digest[:])
	return result, nil
}
