package executor

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/r314tive/pgdrill/internal/sqliteinspect"
)

const MaxInspectionPage = 1000

// InspectionOptions page pending and unavailable acknowledgements by claim ID.
// Pages are independent verified snapshots, not an atomic multi-page export.
type InspectionOptions struct {
	AfterClaimID string
	Limit        int
}

func (o InspectionOptions) Validate() error {
	if o.Limit < 1 || o.Limit > MaxInspectionPage {
		return fmt.Errorf("inspection limit must be between 1 and %d", MaxInspectionPage)
	}
	if o.AfterClaimID != "" && !claimIDPattern.MatchString(o.AfterClaimID) {
		return fmt.Errorf("invalid inspection claim cursor")
	}
	return nil
}

// Inspection exposes stored identity, counters, and outstanding delivery, never
// assignment configuration, raw evidence, SQL output, or live target state.
type Inspection struct {
	JournalID         string                     `json:"journal_id"`
	ExecutorID        string                     `json:"executor_id"`
	StateSchema       int                        `json:"state_schema"`
	CreatedAt         time.Time                  `json:"created_at"`
	SourceSHA256      string                     `json:"source_sha256"`
	Assignments       int64                      `json:"assignments"`
	PendingHeartbeats int64                      `json:"pending_heartbeats"`
	Startup           *InspectedStartup          `json:"startup,omitempty"`
	Claims            *InspectedClaims           `json:"claims,omitempty"`
	Acknowledgements  *InspectedAcknowledgements `json:"acknowledgements,omitempty"`
}

type InspectedStartup struct {
	Generation int64  `json:"generation"`
	Phase      string `json:"phase"`
}

type InspectedClaims struct {
	Total            int64  `json:"total"`
	PendingClaimID   string `json:"pending_claim_id,omitempty"`
	StreamID         string `json:"stream_id,omitempty"`
	LastSequence     *int64 `json:"last_sequence,omitempty"`
	PreservedThrough *int64 `json:"preserved_through,omitempty"`
}

type InspectedAcknowledgements struct {
	Total                   int64                      `json:"total"`
	Pending                 int64                      `json:"pending"`
	UnavailableAfterRestore *int64                     `json:"unavailable_after_restore,omitempty"`
	AfterClaimID            string                     `json:"after_claim_id,omitempty"`
	NextAfterClaimID        string                     `json:"next_after_claim_id,omitempty"`
	Items                   []InspectedAcknowledgement `json:"items"`
}

type InspectedAcknowledgement struct {
	ClaimID                string     `json:"claim_id"`
	DatabaseID             string     `json:"database_id"`
	AssignmentEpoch        string     `json:"assignment_epoch"`
	StreamID               string     `json:"stream_id"`
	ClaimSequence          int64      `json:"claim_sequence"`
	AcknowledgementID      string     `json:"acknowledgement_id"`
	OutcomeKind            string     `json:"outcome_kind"`
	OutcomeDigest          string     `json:"outcome_digest"`
	PreparedAt             time.Time  `json:"prepared_at"`
	State                  string     `json:"state"`
	ReceiptID              string     `json:"receipt_id,omitempty"`
	ReceiptControllerEpoch string     `json:"receipt_controller_epoch,omitempty"`
	UnavailableAt          *time.Time `json:"unavailable_at,omitempty"`
}

// Inspect reads an existing offline journal without invoking Open, whose
// startup invalidation is a write. It accepts verified historical schemas.
func Inspect(ctx context.Context, root string, options InspectionOptions) (result Inspection, returnErr error) {
	defer func() {
		if returnErr != nil {
			result = Inspection{}
		}
	}()
	if ctx == nil {
		return result, fmt.Errorf("executor inspection context is required")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := options.Validate(); err != nil {
		return result, err
	}
	if !filepath.IsAbs(root) || filepath.Dir(filepath.Clean(root)) == filepath.Clean(root) {
		return result, fmt.Errorf("executor inspection requires an absolute non-root directory")
	}
	if err := requirePrivateDirectory(root); err != nil {
		return result, err
	}
	root, err := canonicalDirectory(root)
	if err != nil {
		return result, err
	}
	if err := requirePrivateDirectory(root); err != nil {
		return result, err
	}
	file, err := sqliteinspect.Open(ctx, root, lockFileName, journalFileName)
	if err != nil {
		return result, err
	}
	defer func() { returnErr = errors.Join(returnErr, file.Close()) }()
	if err := rejectPendingRestore(root); err != nil {
		return result, err
	}
	database, err := openReadOnlyBackupDatabase(file.Path)
	if err != nil {
		return result, err
	}
	defer func() { returnErr = errors.Join(returnErr, database.Close()) }()
	if _, err := validateDatabaseSettings(ctx, database, true); err != nil {
		return result, err
	}
	tx, err := database.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return result, err
	}
	defer tx.Rollback() //nolint:errcheck
	identity, err := readSchemaIdentity(ctx, tx)
	if err != nil {
		return result, err
	}
	if identity.version < oldestSchema || identity.version > currentSchema {
		return result, ErrUnsupportedJournalSchema
	}
	metadata, err := verifyJournalTransaction(ctx, tx, journalMetadata{schema: identity.version})
	if err != nil {
		return result, err
	}
	result = Inspection{JournalID: metadata.journalID, ExecutorID: metadata.executorID, StateSchema: metadata.schema, CreatedAt: metadata.createdAt}
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM executor_assignments), (SELECT count(*) FROM executor_heartbeats WHERE acknowledged_at IS NULL)`).Scan(&result.Assignments, &result.PendingHeartbeats); err != nil {
		return result, err
	}
	if metadata.schema >= 2 {
		startup, err := loadStartupState(ctx, tx)
		if err != nil {
			return result, err
		}
		result.Startup = &InspectedStartup{Generation: startup.generation, Phase: startup.phase}
	}
	if metadata.schema >= 3 {
		claims := &InspectedClaims{}
		pendingColumn := "resolution_kind"
		if metadata.schema == 3 {
			pendingColumn = "assignment_digest"
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*), coalesce(min(CASE WHEN `+pendingColumn+` IS NULL THEN claim_id END), '') FROM executor_assignment_claims`).Scan(&claims.Total, &claims.PendingClaimID); err != nil {
			return result, err
		}
		if metadata.schema >= 6 {
			stream, err := loadClaimStreamState(ctx, tx)
			if err != nil {
				return result, err
			}
			claims.StreamID, claims.LastSequence, claims.PreservedThrough = stream.streamID, &stream.lastSequence, &stream.preservedThrough
		}
		result.Claims = claims
	}
	if metadata.schema >= 7 {
		result.Acknowledgements, err = inspectAcknowledgements(ctx, tx, metadata.schema, options)
		if err != nil {
			return result, err
		}
	}
	result.SourceSHA256, err = file.Digest(ctx)
	if err != nil {
		return result, err
	}
	if err := tx.Commit(); err != nil {
		return result, err
	}
	return result, errors.Join(file.Check(), rejectPendingRestore(root))
}

func inspectAcknowledgements(ctx context.Context, queryer schemaQueryer, schema int, options InspectionOptions) (*InspectedAcknowledgements, error) {
	result := &InspectedAcknowledgements{AfterClaimID: options.AfterClaimID, Items: []InspectedAcknowledgement{}}
	unavailable := "0"
	if schema >= 10 {
		unavailable = "receipt_kind = 'unavailable_after_restore'"
	}
	var unavailableCount int64
	if err := queryer.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(receipt_id IS NULL), 0), coalesce(sum(`+unavailable+`), 0) FROM executor_claim_outcome_acknowledgements`).Scan(&result.Total, &result.Pending, &unavailableCount); err != nil {
		return nil, err
	}
	if schema >= 10 {
		result.UnavailableAfterRestore = &unavailableCount
	}
	rows, err := queryer.QueryContext(ctx, `SELECT claim_id FROM executor_claim_outcome_acknowledgements WHERE (receipt_id IS NULL OR `+unavailable+`) AND claim_id > ? ORDER BY claim_id LIMIT ?`, options.AfterClaimID, options.Limit+1)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, options.Limit+1)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(ids) > options.Limit {
		ids = ids[:options.Limit]
		result.NextAfterClaimID = ids[len(ids)-1]
	}
	for _, id := range ids {
		row, found, err := loadClaimOutcomeAcknowledgementForSchema(ctx, queryer, id, schema)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, ErrCorrupt
		}
		request := row.Request
		item := InspectedAcknowledgement{ClaimID: request.ClaimID, DatabaseID: request.DatabaseID, AssignmentEpoch: request.AssignmentEpoch, StreamID: request.StreamID, ClaimSequence: request.ClaimSequence, AcknowledgementID: request.AcknowledgementID, OutcomeKind: string(request.OutcomeKind), OutcomeDigest: request.OutcomeDigest, PreparedAt: row.PreparedAt, State: "pending"}
		if row.Unavailable != nil {
			item.State, item.ReceiptID = "unavailable_after_restore", row.Unavailable.ReceiptID
			item.ReceiptControllerEpoch, item.UnavailableAt = row.Unavailable.ControllerEpoch.EpochID, &row.UnavailableAt
		}
		result.Items = append(result.Items, item)
	}
	return result, nil
}
