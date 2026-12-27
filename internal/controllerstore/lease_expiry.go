package controllerstore

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"time"
)

const (
	maxActiveLeaseCandidates = 10_000
)

// MaxLeaseExpiryBatchSize bounds one atomic lease-expiry transaction.
const MaxLeaseExpiryBatchSize = 1000

// LeaseExpiryBatch is one bounded controller observation and the attempts
// whose expired leases were recorded in the same transaction.
type LeaseExpiryBatch struct {
	ObservedAt   time.Time
	Expired      []Attempt
	DueRemaining bool
}

// ExpireDueAttemptLeases records a bounded batch of current lease expiries.
// Leased attempts return to the queue. Running attempts remain fenced in
// reconciliation_required until separate external evidence permits requeue.
func (s *Store) ExpireDueAttemptLeases(
	ctx context.Context,
	actorID string,
	reason string,
	limit int,
) (LeaseExpiryBatch, error) {
	return s.expireDueAttemptLeases(ctx, actorID, reason, limit, attemptOptions{now: time.Now})
}

func (s *Store) expireDueAttemptLeases(
	ctx context.Context,
	actorID string,
	reason string,
	limit int,
	options attemptOptions,
) (LeaseExpiryBatch, error) {
	if err := validateAttemptOperation(ctx, actorID, reason, options.now); err != nil {
		return LeaseExpiryBatch{}, err
	}
	if limit < 1 || limit > MaxLeaseExpiryBatchSize {
		return LeaseExpiryBatch{}, fmt.Errorf(
			"lease expiry batch limit must be between 1 and %d",
			MaxLeaseExpiryBatchSize,
		)
	}

	var result LeaseExpiryBatch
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
		observedAt, head, err := attemptObservationTime(ctx, tx, metadata, options.now)
		if err != nil {
			return err
		}
		active, err := loadActiveLeaseAttempts(ctx, tx, metadata.databaseID)
		if err != nil {
			return err
		}
		due, dueRemaining := selectDueLeaseAttempts(active, observedAt, limit)

		result = LeaseExpiryBatch{
			ObservedAt:   observedAt,
			Expired:      []Attempt{},
			DueRemaining: dueRemaining,
		}
		if int64(len(due)) > math.MaxInt64-head.lastSequence {
			return fmt.Errorf("controller attempt event sequence is exhausted")
		}

		for index, attempt := range due {
			stateAfter := AttemptStateQueued
			if attempt.State == AttemptStateRunning {
				stateAfter = AttemptStateReconciliationRequired
			}
			event := attemptEvent{
				Sequence:   head.lastSequence + int64(index) + 1,
				AttemptID:  attempt.AttemptID,
				Kind:       eventLeaseExpired,
				StateAfter: stateAfter,
				ActorID:    actorID,
				Reason:     reason,
				OccurredAt: observedAt,
				ClaimID:    attempt.Lease.ClaimID,
			}
			if err := insertAttemptEvent(
				ctx,
				tx,
				metadata.databaseID,
				event,
				head.lastFencingToken,
				head.lastFencingToken,
			); err != nil {
				return err
			}
		}

		for _, dueAttempt := range due {
			attempt, found, err := loadAttempt(ctx, tx, metadata.databaseID, dueAttempt.AttemptID)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("%w: expired attempt disappeared", ErrAttemptCorrupt)
			}
			result.Expired = append(result.Expired, attempt)
		}
		if len(due) > 0 && options.fault != nil {
			options.fault("before-commit")
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if len(due) > 0 && options.fault != nil {
			options.fault("after-commit")
		}
		return nil
	})
	if err != nil {
		return LeaseExpiryBatch{}, fmt.Errorf("expire due controller attempt leases: %w", err)
	}
	return result, nil
}

func selectDueLeaseAttempts(active []Attempt, observedAt time.Time, limit int) ([]Attempt, bool) {
	due := make([]Attempt, 0, len(active))
	for _, attempt := range active {
		if !observedAt.Before(attempt.Lease.ExpiresAt) {
			due = append(due, attempt)
		}
	}
	sort.Slice(due, func(i, j int) bool {
		left := due[i]
		right := due[j]
		if !left.Lease.ExpiresAt.Equal(right.Lease.ExpiresAt) {
			return left.Lease.ExpiresAt.Before(right.Lease.ExpiresAt)
		}
		if left.CreatedSequence != right.CreatedSequence {
			return left.CreatedSequence < right.CreatedSequence
		}
		return left.AttemptID < right.AttemptID
	})
	remaining := len(due) > limit
	if remaining {
		due = due[:limit]
	}
	return due, remaining
}

func loadActiveLeaseAttempts(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
) ([]Attempt, error) {
	rows, err := queryer.QueryContext(ctx, `
WITH latest AS (
    SELECT attempt_id, max(sequence) AS sequence
    FROM controller_attempt_events
    GROUP BY attempt_id
)
SELECT events.attempt_id
FROM latest
JOIN controller_attempt_events AS events ON events.sequence = latest.sequence
WHERE events.state_after IN ('leased', 'running')
ORDER BY events.sequence
LIMIT ?
`, maxActiveLeaseCandidates+1)
	if err != nil {
		return nil, err
	}
	var attemptIDs []string
	for rows.Next() {
		var attemptID string
		if err := rows.Scan(&attemptID); err != nil {
			rows.Close()
			return nil, err
		}
		attemptIDs = append(attemptIDs, attemptID)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(attemptIDs) > maxActiveLeaseCandidates {
		return nil, fmt.Errorf(
			"active controller lease count exceeds maximum %d",
			maxActiveLeaseCandidates,
		)
	}

	result := make([]Attempt, 0, len(attemptIDs))
	for _, attemptID := range attemptIDs {
		attempt, found, err := loadAttempt(ctx, queryer, databaseID, attemptID)
		if err != nil {
			return nil, err
		}
		if !found ||
			(attempt.State != AttemptStateLeased && attempt.State != AttemptStateRunning) ||
			attempt.Lease == nil {
			return nil, fmt.Errorf("%w: active lease candidate is inconsistent", ErrAttemptCorrupt)
		}
		result = append(result, attempt)
	}
	return result, nil
}

func loadLatestAttemptEvent(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	attemptID string,
) (attemptEvent, error) {
	leases, err := loadAttemptLeases(ctx, queryer, databaseID, attemptID)
	if err != nil {
		return attemptEvent{}, err
	}
	row := queryer.QueryRowContext(ctx, `
SELECT sequence, event_id, attempt_id, kind, state_after, actor_id, reason,
       occurred_at, claim_id, expires_at, reconciliation_digest,
       terminal_status, report_digest
FROM controller_attempt_events
WHERE attempt_id = ?
ORDER BY sequence DESC
LIMIT 1
`, attemptID)
	event, err := scanAttemptEvent(row)
	if err != nil {
		return attemptEvent{}, err
	}
	if err := validateAttemptEvent(databaseID, event, leases); err != nil {
		return attemptEvent{}, err
	}
	return event, nil
}
