package executor

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Diagnostics reports the journal identity, durability policy, and bounded
// queue cardinalities without exposing assignment or receipt payloads.
type Diagnostics struct {
	JournalID                        string
	ExecutorID                       string
	SchemaVersion                    int
	CreatedAt                        time.Time
	ClaimStreamID                    string
	LastClaimSequence                int64
	PreservedClaimSequence           int64
	LastClaimPreparedAt              time.Time
	SQLiteVersion                    string
	ApplicationID                    int64
	JournalMode                      string
	Synchronous                      string
	ForeignKeys                      bool
	TrustedSchema                    bool
	QueryOnly                        bool
	BusyTimeout                      time.Duration
	MaxConnections                   int
	AssignmentCount                  int64
	AssignmentLimit                  int64
	AssignmentClaimCount             int64
	AssignmentClaimLimit             int64
	PendingAssignmentClaimCount      int64
	ResolvedAssignmentClaimCount     int64
	RetiredAssignmentClaimCount      int64
	ClaimAcknowledgementCount        int64
	PendingClaimAcknowledgements     int64
	RetiredClaimAcknowledgements     int64
	UnavailableClaimAcknowledgements int64
	HeartbeatCount                   int64
	PendingHeartbeatCount            int64
	HeartbeatPerClaimLimit           int64
	StartupGeneration                int64
	StartupPhase                     string
	StartupAssignmentCount           int64
	StartupActiveCount               int64
	StartupInactiveCount             int64
}

// Diagnostics returns effective journal settings and aggregate local state.
func (j *Journal) Diagnostics(ctx context.Context) (Diagnostics, error) {
	if ctx == nil {
		return Diagnostics{}, fmt.Errorf("executor journal diagnostics context is required")
	}
	if err := ctx.Err(); err != nil {
		return Diagnostics{}, err
	}
	var result Diagnostics
	err := j.withDatabase(func(database *sql.DB) error {
		settings, err := validateDatabaseSettings(ctx, database, false)
		if err != nil {
			return err
		}
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		identity, err := readSchemaIdentity(ctx, tx)
		if err != nil {
			return err
		}
		if identity.applicationID != executorApplicationID || identity.version != currentSchema {
			return fmt.Errorf("%w: executor journal identity changed", ErrWrongJournal)
		}
		metadata, err := validateSchemaMetadata(ctx, tx, currentSchema)
		if err != nil {
			return err
		}
		if err := j.validateMetadata(metadata); err != nil {
			return err
		}
		startup, err := loadStartupState(ctx, tx)
		if err != nil {
			return err
		}
		stream, err := loadClaimStreamState(ctx, tx)
		if err != nil {
			return err
		}
		var sqliteVersion string
		var assignments, claims, pendingClaims, resolvedClaims, retiredClaims int64
		var acknowledgements, pendingAcknowledgements, heartbeats, pending, active, inactive int64
		var retiredAcknowledgements int64
		var unavailableAcknowledgements int64
		if err := tx.QueryRowContext(ctx, `SELECT sqlite_version()`).Scan(&sqliteVersion); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `
SELECT
    (SELECT count(*) FROM executor_assignments),
	(SELECT count(*) FROM executor_assignment_claims),
	(SELECT count(*) FROM executor_assignment_claims WHERE resolution_kind IS NULL),
	(SELECT count(*) FROM executor_assignment_claims WHERE resolution_kind = 'claim_resolution'),
	(SELECT count(*) FROM executor_assignment_claims WHERE resolution_kind = 'claim_retirement'),
	(SELECT count(*) FROM executor_claim_outcome_acknowledgements),
	(SELECT count(*) FROM executor_claim_outcome_acknowledgements WHERE acknowledged_at IS NULL),
	(SELECT count(*) FROM executor_claim_outcome_acknowledgements WHERE receipt_kind = 'retirement'),
	(SELECT count(*) FROM executor_claim_outcome_acknowledgements WHERE receipt_kind = 'unavailable_after_restore'),
    (SELECT count(*) FROM executor_heartbeats),
    (SELECT count(*) FROM executor_heartbeats WHERE acknowledged_at IS NULL),
    (SELECT count(*) FROM executor_startup_dispositions WHERE disposition = 'active'),
    (SELECT count(*) FROM executor_startup_dispositions WHERE disposition = 'inactive')
`).Scan(
			&assignments, &claims, &pendingClaims, &resolvedClaims, &retiredClaims,
			&acknowledgements, &pendingAcknowledgements,
			&retiredAcknowledgements,
			&unavailableAcknowledgements,
			&heartbeats, &pending, &active, &inactive,
		); err != nil {
			return err
		}
		result = Diagnostics{
			JournalID:                        metadata.journalID,
			ExecutorID:                       metadata.executorID,
			SchemaVersion:                    metadata.schema,
			CreatedAt:                        metadata.createdAt,
			ClaimStreamID:                    stream.streamID,
			LastClaimSequence:                stream.lastSequence,
			PreservedClaimSequence:           stream.preservedThrough,
			LastClaimPreparedAt:              stream.lastPreparedAt,
			SQLiteVersion:                    sqliteVersion,
			ApplicationID:                    identity.applicationID,
			JournalMode:                      settings.journalMode,
			Synchronous:                      synchronousName(settings.synchronous),
			ForeignKeys:                      settings.foreignKeys == 1,
			TrustedSchema:                    settings.trustedSchema == 1,
			QueryOnly:                        settings.queryOnly == 1,
			BusyTimeout:                      time.Duration(settings.busyTimeoutMS) * time.Millisecond,
			MaxConnections:                   1,
			AssignmentCount:                  assignments,
			AssignmentLimit:                  maxRetainedAssignments,
			AssignmentClaimCount:             claims,
			AssignmentClaimLimit:             maxRetainedAssignmentClaims,
			PendingAssignmentClaimCount:      pendingClaims,
			ResolvedAssignmentClaimCount:     resolvedClaims,
			RetiredAssignmentClaimCount:      retiredClaims,
			ClaimAcknowledgementCount:        acknowledgements,
			PendingClaimAcknowledgements:     pendingAcknowledgements,
			RetiredClaimAcknowledgements:     retiredAcknowledgements,
			UnavailableClaimAcknowledgements: unavailableAcknowledgements,
			HeartbeatCount:                   heartbeats,
			PendingHeartbeatCount:            pending,
			HeartbeatPerClaimLimit:           maxHeartbeatsPerClaim,
			StartupGeneration:                startup.generation,
			StartupPhase:                     startup.phase,
			StartupAssignmentCount:           int64(startup.assignmentCount),
			StartupActiveCount:               active,
			StartupInactiveCount:             inactive,
		}
		return tx.Commit()
	})
	if err != nil {
		return Diagnostics{}, fmt.Errorf("read executor journal diagnostics: %w", err)
	}
	return result, nil
}

func synchronousName(value int64) string {
	switch value {
	case 0:
		return "off"
	case 1:
		return "normal"
	case 2:
		return "full"
	case 3:
		return "extra"
	default:
		return fmt.Sprintf("unknown(%d)", value)
	}
}
