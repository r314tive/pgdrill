package executor

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"time"
)

type claimStreamState struct {
	streamID         string
	lastSequence     int64
	preservedThrough int64
	lastPreparedAt   time.Time
}

func loadClaimStreamState(
	ctx context.Context,
	queryer schemaQueryer,
) (claimStreamState, error) {
	var state claimStreamState
	var lastPreparedAt sql.NullString
	if err := queryer.QueryRowContext(ctx, `
SELECT stream_id, last_sequence, preserved_through_sequence, last_prepared_at
FROM executor_claim_stream_state
WHERE singleton = 1
`).Scan(
		&state.streamID,
		&state.lastSequence,
		&state.preservedThrough,
		&lastPreparedAt,
	); err != nil {
		return claimStreamState{}, fmt.Errorf("%w: read claim stream state: %v", ErrCorrupt, err)
	}
	if !validLowerHex(state.streamID, journalIdentityBytes) || state.lastSequence < 0 ||
		state.preservedThrough < 0 || state.preservedThrough > state.lastSequence ||
		(state.lastSequence == 0 && lastPreparedAt.Valid) ||
		(state.lastSequence > 0 && !lastPreparedAt.Valid) {
		return claimStreamState{}, fmt.Errorf("%w: invalid claim stream state", ErrCorrupt)
	}
	if lastPreparedAt.Valid {
		parsed, err := parseCanonicalTime(lastPreparedAt.String)
		if err != nil {
			return claimStreamState{}, fmt.Errorf("%w: invalid claim stream preparation time", ErrCorrupt)
		}
		state.lastPreparedAt = parsed
	}
	return state, nil
}

func nextClaimStreamSequence(state claimStreamState) (int64, error) {
	if state.lastSequence == math.MaxInt64 {
		return 0, fmt.Errorf("executor assignment claim sequence is exhausted")
	}
	return state.lastSequence + 1, nil
}

func advanceClaimStreamState(
	ctx context.Context,
	queryer interface {
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	},
	previous claimStreamState,
	sequence int64,
	preparedAt time.Time,
) error {
	next := previous
	next.lastSequence = sequence
	next.lastPreparedAt = preparedAt
	return compareAndSwapClaimStreamState(ctx, queryer, previous, next)
}

func compareAndSwapClaimStreamState(
	ctx context.Context,
	queryer interface {
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	},
	previous claimStreamState,
	next claimStreamState,
) error {
	updated, err := queryer.ExecContext(ctx, `
UPDATE executor_claim_stream_state
SET last_sequence = ?, preserved_through_sequence = ?, last_prepared_at = ?
WHERE singleton = 1 AND stream_id = ? AND last_sequence = ? AND
      preserved_through_sequence = ?
`, next.lastSequence, next.preservedThrough, canonicalTime(next.lastPreparedAt),
		previous.streamID, previous.lastSequence, previous.preservedThrough)
	if err != nil {
		return err
	}
	rows, err := updated.RowsAffected()
	if err != nil {
		return err
	}
	if rows != 1 {
		return fmt.Errorf("%w: assignment claim stream changed during commit", ErrAssignmentClaimConflict)
	}
	return nil
}

func verifyClaimStreamState(
	ctx context.Context,
	queryer schemaQueryer,
	metadata journalMetadata,
) error {
	state, err := loadClaimStreamState(ctx, queryer)
	if err != nil {
		return err
	}
	if state.streamID != metadata.journalID ||
		(!state.lastPreparedAt.IsZero() && state.lastPreparedAt.Before(metadata.createdAt)) {
		return fmt.Errorf("%w: claim stream does not match journal metadata", ErrCorrupt)
	}

	rows, err := queryer.QueryContext(ctx, `
SELECT claim_sequence, claim_stream_id, prepared_at
FROM executor_assignment_claims
WHERE claim_protocol = 3
ORDER BY claim_sequence
`)
	if err != nil {
		return err
	}
	defer rows.Close()

	previousSequence := int64(0)
	contiguousSequence := state.preservedThrough
	var previousPreparedAt time.Time
	var headPreparedAt time.Time
	for rows.Next() {
		var sequence int64
		var streamID, preparedAtRaw string
		if err := rows.Scan(&sequence, &streamID, &preparedAtRaw); err != nil {
			return err
		}
		preparedAt, err := parseCanonicalTime(preparedAtRaw)
		if err != nil {
			return fmt.Errorf("%w: invalid sequenced claim preparation time", ErrCorrupt)
		}
		if streamID != state.streamID || sequence <= previousSequence ||
			preparedAt.Before(metadata.createdAt) ||
			(!previousPreparedAt.IsZero() && preparedAt.Before(previousPreparedAt)) ||
			sequence > state.lastSequence || preparedAt.After(state.lastPreparedAt) {
			return fmt.Errorf("%w: assignment claim stream ledger is inconsistent", ErrCorrupt)
		}
		if sequence > state.preservedThrough {
			if sequence != contiguousSequence+1 {
				return fmt.Errorf("%w: assignment claim stream ledger has an unpreserved gap", ErrCorrupt)
			}
			contiguousSequence = sequence
		}
		if sequence == state.lastSequence {
			headPreparedAt = preparedAt
		}
		previousSequence = sequence
		previousPreparedAt = preparedAt
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if state.lastSequence > state.preservedThrough &&
		contiguousSequence != state.lastSequence {
		return fmt.Errorf("%w: assignment claim stream ledger ends before its head", ErrCorrupt)
	}
	if !headPreparedAt.IsZero() && !headPreparedAt.Equal(state.lastPreparedAt) {
		return fmt.Errorf("%w: claim stream head does not match its last claim", ErrCorrupt)
	}
	return nil
}
