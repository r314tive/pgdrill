package executor

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSelectRestoreClaimStreamTarget(t *testing.T) {
	createdAt := time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC)
	firstAt := createdAt.Add(time.Minute)
	secondAt := createdAt.Add(2 * time.Minute)
	metadata := journalMetadata{
		journalID:  strings.Repeat("a", journalIdentityBytes*2),
		executorID: "executor-1",
		schema:     currentSchema,
		createdAt:  createdAt,
	}
	first := claimStreamState{
		streamID: metadata.journalID, lastSequence: 1, lastPreparedAt: firstAt,
	}
	second := claimStreamState{
		streamID: metadata.journalID, lastSequence: 2, lastPreparedAt: secondAt,
	}
	preservedCurrent := second
	preservedCurrent.preservedThrough = second.lastSequence

	tests := []struct {
		name        string
		currentMeta journalMetadata
		current     claimStreamState
		sourceMeta  journalMetadata
		source      claimStreamState
		want        claimStreamState
		wantInvalid bool
	}{
		{name: "current head", currentMeta: metadata, current: second, sourceMeta: metadata, source: first, want: preservedCurrent},
		{name: "source head", currentMeta: metadata, current: first, sourceMeta: metadata, source: second, want: second},
		{name: "equal head", currentMeta: metadata, current: first, sourceMeta: metadata, source: first, want: first},
		{
			name: "equal sequence different time", currentMeta: metadata, current: first,
			sourceMeta: metadata,
			source: claimStreamState{
				streamID: metadata.journalID, lastSequence: 1, lastPreparedAt: secondAt,
			},
			wantInvalid: true,
		},
		{
			name: "different journal creation", currentMeta: metadata, current: first,
			sourceMeta: func() journalMetadata {
				value := metadata
				value.createdAt = value.createdAt.Add(time.Second)
				return value
			}(),
			source: first, wantInvalid: true,
		},
		{
			name: "different stream", currentMeta: metadata, current: first, sourceMeta: metadata,
			source: claimStreamState{
				streamID:     strings.Repeat("b", journalIdentityBytes*2),
				lastSequence: 1, lastPreparedAt: firstAt,
			},
			wantInvalid: true,
		},
		{
			name: "current head time regression", currentMeta: metadata,
			current: claimStreamState{
				streamID: metadata.journalID, lastSequence: 2, lastPreparedAt: firstAt,
			},
			sourceMeta: metadata,
			source: claimStreamState{
				streamID: metadata.journalID, lastSequence: 1, lastPreparedAt: secondAt,
			},
			wantInvalid: true,
		},
		{
			name: "source head time regression", currentMeta: metadata,
			current: claimStreamState{
				streamID: metadata.journalID, lastSequence: 1, lastPreparedAt: secondAt,
			},
			sourceMeta: metadata,
			source: claimStreamState{
				streamID: metadata.journalID, lastSequence: 2, lastPreparedAt: firstAt,
			},
			wantInvalid: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := selectRestoreClaimStreamTarget(
				test.currentMeta, test.current, test.sourceMeta, test.source,
			)
			if test.wantInvalid {
				if !errors.Is(err, ErrInvalidBackup) {
					t.Fatalf("selectRestoreClaimStreamTarget() error = %v, want ErrInvalidBackup", err)
				}
				return
			}
			if err != nil || got != test.want {
				t.Fatalf("selectRestoreClaimStreamTarget() = %+v, err=%v, want %+v", got, err, test.want)
			}
		})
	}
}

func TestClaimStreamVerifierAllowsRestorePreservedHead(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	prepared, err := journal.PrepareAssignmentClaim(
		context.Background(), testAssignmentEpochIdentity, 5*time.Minute,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.database.Exec(`
UPDATE executor_claim_stream_state
SET last_sequence = 2, preserved_through_sequence = 2
WHERE singleton = 1
`); err != nil {
		t.Fatal(err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() preserved head error = %v", err)
	}
	state, err := loadClaimStreamState(context.Background(), journal.database)
	if err != nil || state.lastSequence != 2 ||
		!state.lastPreparedAt.Equal(prepared.Claim.PreparedAt) {
		t.Fatalf("claim stream state = %+v, err=%v", state, err)
	}
}

func TestClaimStreamVerifierRejectsLedgerAndStateCorruption(t *testing.T) {
	tests := []struct {
		name      string
		statement string
	}{
		{
			name: "journal stream mismatch",
			statement: `UPDATE executor_claim_stream_state
SET stream_id = 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb' WHERE singleton = 1`,
		},
		{
			name: "row stream mismatch",
			statement: `UPDATE executor_assignment_claims
SET claim_stream_id = 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb'`,
		},
		{
			name: "sequence gap",
			statement: `UPDATE executor_assignment_claims SET claim_sequence = 2;
UPDATE executor_claim_stream_state SET last_sequence = 2`,
		},
		{
			name: "head behind ledger",
			statement: `UPDATE executor_claim_stream_state
SET last_sequence = 0, last_prepared_at = NULL WHERE singleton = 1`,
		},
		{
			name: "head time mismatch",
			statement: `UPDATE executor_claim_stream_state
SET last_prepared_at = '2030-01-01T00:00:00Z' WHERE singleton = 1`,
		},
		{
			name: "preserved position beyond head",
			statement: `UPDATE executor_claim_stream_state
SET preserved_through_sequence = 2 WHERE singleton = 1`,
		},
		{
			name: "unpreserved suffix missing",
			statement: `UPDATE executor_claim_stream_state
SET last_sequence = 3, preserved_through_sequence = 1 WHERE singleton = 1`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
			defer journal.Close() //nolint:errcheck
			if _, err := journal.PrepareAssignmentClaim(
				context.Background(), testAssignmentEpochIdentity, 5*time.Minute,
			); err != nil {
				t.Fatal(err)
			}
			if _, err := journal.database.Exec(`PRAGMA ignore_check_constraints=ON`); err != nil {
				t.Fatal(err)
			}
			if _, err := journal.database.Exec(test.statement); err != nil {
				t.Fatal(err)
			}
			if err := journal.Verify(context.Background()); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Verify() error = %v, want ErrCorrupt", err)
			}
		})
	}
}

func TestNextClaimStreamSequenceRejectsExhaustion(t *testing.T) {
	if _, err := nextClaimStreamSequence(claimStreamState{lastSequence: math.MaxInt64}); err == nil {
		t.Fatal("nextClaimStreamSequence() exhaustion error = nil")
	}
}

func TestCompareAndSwapClaimStreamStateRejectsStaleHead(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	defer journal.Close() //nolint:errcheck
	before, err := loadClaimStreamState(context.Background(), journal.database)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := journal.PrepareAssignmentClaim(
		context.Background(), testAssignmentEpochIdentity, 5*time.Minute,
	)
	if err != nil {
		t.Fatal(err)
	}
	staleNext := before
	staleNext.lastSequence = prepared.Claim.Sequence
	staleNext.lastPreparedAt = prepared.Claim.PreparedAt
	if err := compareAndSwapClaimStreamState(
		context.Background(), journal.database, before, staleNext,
	); !errors.Is(err, ErrAssignmentClaimConflict) {
		t.Fatalf("compareAndSwapClaimStreamState() error = %v, want ErrAssignmentClaimConflict", err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() after rejected stale update error = %v", err)
	}
}
