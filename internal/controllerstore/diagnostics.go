package controllerstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrIntegrity identifies a failed SQLite or foreign-key integrity check.
var ErrIntegrity = errors.New("controller database integrity check failed")

// Diagnostics reports the effective database identity and durability settings.
type Diagnostics struct {
	DatabaseID                              string
	AssignmentEpoch                         string
	SchemaVersion                           int
	CreatedAt                               time.Time
	SQLiteVersion                           string
	ApplicationID                           int64
	JournalMode                             string
	Synchronous                             string
	ForeignKeys                             bool
	TrustedSchema                           bool
	BusyTimeout                             time.Duration
	MaxConnections                          int
	AssignmentBlocked                       bool
	ReconciliationGeneration                int64
	PendingReconciliation                   []ReconciliationRequirement
	ClaimResolutionCount                    int64
	LastClaimResolutionSequence             int64
	ClaimStreamEnrollmentCount              int64
	CurrentActiveClaimStreams               int64
	CurrentRevokedClaimStreams              int64
	LastClaimStreamEventSequence            int64
	ClaimAcknowledgementCount               int64
	UnacknowledgedClaimOutcomeCount         int64
	ClaimPositionsBeyondAcknowledgedPrefix  int64
	ClaimRetirementCheckpointCount          int64
	RetiredClaimPositionCount               int64
	AcknowledgedPositionsAwaitingRetirement int64
	ClaimStreamsWithRetirementProgress      int64
}

type connectionSettings struct {
	journalMode   string
	synchronous   int
	foreignKeys   int
	trustedSchema int
	busyTimeoutMS int64
}

// Diagnostics returns the effective store identity and durability settings.
func (s *Store) Diagnostics(ctx context.Context) (Diagnostics, error) {
	if ctx == nil {
		return Diagnostics{}, fmt.Errorf("controller store context is required")
	}
	var result Diagnostics
	err := s.withDatabase(func(database *sql.DB) error {
		settings, err := validateConnectionSettings(ctx, database)
		if err != nil {
			return err
		}
		identity, err := readSchemaIdentity(ctx, database)
		if err != nil {
			return err
		}
		metadata, err := validateSchemaMetadata(ctx, database, identity.version)
		if err != nil {
			return err
		}
		var sqliteVersion string
		if err := database.QueryRowContext(ctx, `SELECT sqlite_version()`).Scan(&sqliteVersion); err != nil {
			return err
		}
		gate, gateFound, err := loadCurrentReconciliationGate(ctx, database, metadata.databaseID)
		if err != nil {
			return err
		}
		epoch, err := currentAssignmentEpoch(ctx, database, metadata)
		if err != nil {
			return err
		}
		var resolutionCount, lastResolution int64
		if err := database.QueryRowContext(ctx, `
SELECT
    (SELECT count(*) FROM controller_attempt_claim_resolutions),
    (SELECT last_sequence FROM controller_attempt_claim_resolution_state WHERE singleton = 1)
`).Scan(&resolutionCount, &lastResolution); err != nil {
			return err
		}
		var enrollmentCount, activeStreams, revokedStreams, lastStreamEvent int64
		if err := database.QueryRowContext(ctx, `
SELECT
    (SELECT count(*) FROM controller_claim_streams),
    (SELECT count(*) FROM controller_claim_streams
        WHERE assignment_epoch = ? AND status = 'active'),
    (SELECT count(*) FROM controller_claim_streams
        WHERE assignment_epoch = ? AND status = 'revoked'),
    (SELECT last_sequence FROM controller_claim_stream_event_state WHERE singleton = 1)
`, epoch.EpochID, epoch.EpochID).Scan(
			&enrollmentCount, &activeStreams, &revokedStreams, &lastStreamEvent,
		); err != nil {
			return err
		}
		var acknowledgementCount, unacknowledgedOutcomes, positionsBeyondPrefix int64
		if err := database.QueryRowContext(ctx, `
SELECT
    (SELECT count(*) FROM controller_claim_outcome_acknowledgements),
    (SELECT coalesce(sum(last_sequence - baseline_sequence + 1), 0)
       FROM controller_claim_stream_positions) -
        (SELECT count(*) FROM controller_claim_outcome_acknowledgements),
    (SELECT coalesce(sum(positions.last_sequence - acknowledgements.acknowledged_through_sequence), 0)
       FROM controller_claim_stream_positions AS positions
       JOIN controller_claim_acknowledgement_positions AS acknowledgements
         ON acknowledgements.stream_id = positions.stream_id AND
            acknowledgements.assignment_epoch = positions.assignment_epoch)
`).Scan(&acknowledgementCount, &unacknowledgedOutcomes, &positionsBeyondPrefix); err != nil {
			return err
		}
		var retirementCheckpoints, retiredPositions, awaitingRetirement, retiredStreams int64
		if err := database.QueryRowContext(ctx, `
SELECT
    (SELECT count(*) FROM controller_claim_retirement_checkpoints),
    (SELECT coalesce(sum(
        CASE WHEN retired_through_sequence >= baseline_sequence
             THEN retired_through_sequence - baseline_sequence + 1
             ELSE 0 END
    ), 0) FROM controller_claim_retirement_positions),
    (SELECT coalesce(sum(
        acknowledgements.acknowledged_through_sequence - retirements.retired_through_sequence
    ), 0)
     FROM controller_claim_retirement_positions AS retirements
     JOIN controller_claim_acknowledgement_positions AS acknowledgements
       ON acknowledgements.stream_id = retirements.stream_id AND
          acknowledgements.assignment_epoch = retirements.assignment_epoch),
    (SELECT count(*) FROM controller_claim_retirement_positions
     WHERE retired_through_sequence >= baseline_sequence)
`).Scan(
			&retirementCheckpoints, &retiredPositions, &awaitingRetirement, &retiredStreams,
		); err != nil {
			return err
		}
		result = Diagnostics{
			DatabaseID:                              metadata.databaseID,
			AssignmentEpoch:                         epoch.EpochID,
			SchemaVersion:                           metadata.schema,
			CreatedAt:                               metadata.createdAt,
			SQLiteVersion:                           sqliteVersion,
			ApplicationID:                           identity.applicationID,
			JournalMode:                             settings.journalMode,
			Synchronous:                             synchronousName(settings.synchronous),
			ForeignKeys:                             settings.foreignKeys == 1,
			TrustedSchema:                           settings.trustedSchema == 1,
			BusyTimeout:                             time.Duration(settings.busyTimeoutMS) * time.Millisecond,
			MaxConnections:                          1,
			PendingReconciliation:                   []ReconciliationRequirement{},
			ClaimResolutionCount:                    resolutionCount,
			LastClaimResolutionSequence:             lastResolution,
			ClaimStreamEnrollmentCount:              enrollmentCount,
			CurrentActiveClaimStreams:               activeStreams,
			CurrentRevokedClaimStreams:              revokedStreams,
			LastClaimStreamEventSequence:            lastStreamEvent,
			ClaimAcknowledgementCount:               acknowledgementCount,
			UnacknowledgedClaimOutcomeCount:         unacknowledgedOutcomes,
			ClaimPositionsBeyondAcknowledgedPrefix:  positionsBeyondPrefix,
			ClaimRetirementCheckpointCount:          retirementCheckpoints,
			RetiredClaimPositionCount:               retiredPositions,
			AcknowledgedPositionsAwaitingRetirement: awaitingRetirement,
			ClaimStreamsWithRetirementProgress:      retiredStreams,
		}
		if gateFound {
			result.ReconciliationGeneration = gate.Generation
			for _, requirement := range gate.Requirements {
				if requirement.CompletedAt == nil {
					result.PendingReconciliation = append(result.PendingReconciliation, requirement.Requirement)
				}
			}
			result.AssignmentBlocked = len(result.PendingReconciliation) > 0
		}
		return nil
	})
	if err != nil {
		return Diagnostics{}, fmt.Errorf("read controller store diagnostics: %w", err)
	}
	return result, nil
}

func validateConnectionSettings(ctx context.Context, database *sql.DB) (connectionSettings, error) {
	var settings connectionSettings
	if err := database.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&settings.journalMode); err != nil {
		return connectionSettings{}, err
	}
	settings.journalMode = strings.ToLower(settings.journalMode)
	if err := database.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&settings.synchronous); err != nil {
		return connectionSettings{}, err
	}
	if err := database.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&settings.foreignKeys); err != nil {
		return connectionSettings{}, err
	}
	if err := database.QueryRowContext(ctx, `PRAGMA trusted_schema`).Scan(&settings.trustedSchema); err != nil {
		return connectionSettings{}, err
	}
	if err := database.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&settings.busyTimeoutMS); err != nil {
		return connectionSettings{}, err
	}

	if settings.journalMode != "delete" {
		return connectionSettings{}, fmt.Errorf("journal_mode is %q, expected delete", settings.journalMode)
	}
	if settings.synchronous != 3 {
		return connectionSettings{}, fmt.Errorf("synchronous is %s, expected extra", synchronousName(settings.synchronous))
	}
	if settings.foreignKeys != 1 {
		return connectionSettings{}, fmt.Errorf("foreign_keys is %d, expected 1", settings.foreignKeys)
	}
	if settings.trustedSchema != 0 {
		return connectionSettings{}, fmt.Errorf("trusted_schema is %d, expected 0", settings.trustedSchema)
	}
	if settings.busyTimeoutMS != busyTimeout.Milliseconds() {
		return connectionSettings{}, fmt.Errorf(
			"busy_timeout is %dms, expected %dms",
			settings.busyTimeoutMS,
			busyTimeout.Milliseconds(),
		)
	}
	return settings, nil
}

func synchronousName(value int) string {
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

// Verify checks the schema identity, SQLite integrity, foreign-key state, and
// controller-domain invariants from one transaction snapshot.
func (s *Store) Verify(ctx context.Context) error {
	return s.verify(ctx, verifyOptions{})
}

type verifyOptions struct {
	checkpoint func(string)
}

func (s *Store) verify(ctx context.Context, options verifyOptions) error {
	if ctx == nil {
		return fmt.Errorf("controller store context is required")
	}
	err := s.withDatabase(func(database *sql.DB) error {
		return verifyCurrentDatabaseWith(ctx, database, options)
	})
	if err != nil {
		return fmt.Errorf("verify controller store: %w", err)
	}
	return nil
}

func verifySQLiteIntegrity(ctx context.Context, queryer schemaQueryer) error {
	rows, err := queryer.QueryContext(ctx, `PRAGMA integrity_check(100)`)
	if err != nil {
		return err
	}
	defer rows.Close()

	results := make([]string, 0, 4)
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			return err
		}
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(results) != 1 || !strings.EqualFold(results[0], "ok") {
		return fmt.Errorf("%w: %s", ErrIntegrity, strings.Join(results, "; "))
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
		return fmt.Errorf("%w: foreign-key violations are present", ErrIntegrity)
	}
	return rows.Err()
}
