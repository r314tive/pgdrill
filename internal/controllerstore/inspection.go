package controllerstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/sqliteinspect"
)

// Inspection describes verified stored state, not process liveness or recovery
// readiness. Optional fields are absent when a historical schema lacks them.
type Inspection struct {
	DatabaseID      string                 `json:"database_id"`
	StateSchema     int                    `json:"state_schema"`
	CreatedAt       time.Time              `json:"created_at"`
	SourceSHA256    string                 `json:"source_sha256"`
	AssignmentEpoch string                 `json:"assignment_epoch,omitempty"`
	RestoreGate     *InspectedRestoreGate  `json:"restore_gate,omitempty"`
	Attempts        map[AttemptState]int64 `json:"attempts,omitempty"`
}

// InspectedRestoreGate omits operator free text and exposes only evidence
// identities and the ordered requirements for the stored restore boundary.
type InspectedRestoreGate struct {
	Generation   int64                  `json:"generation"`
	RestoreID    string                 `json:"restore_id"`
	SourceSHA256 string                 `json:"source_sha256"`
	CreatedAt    time.Time              `json:"created_at"`
	CompletedAt  *time.Time             `json:"completed_at,omitempty"`
	Requirements []InspectedRequirement `json:"requirements"`
}

type InspectedRequirement struct {
	Requirement    ReconciliationRequirement `json:"requirement"`
	SubjectDigest  string                    `json:"subject_digest,omitempty"`
	EvidenceDigest string                    `json:"evidence_digest,omitempty"`
	CompletedAt    *time.Time                `json:"completed_at,omitempty"`
}

// Inspect reads an existing offline store without initializing, migrating,
// changing permissions, recovering SQLite, or clearing the restore gate.
func Inspect(ctx context.Context, root string) (result Inspection, returnErr error) {
	defer func() {
		if returnErr != nil {
			result = Inspection{}
		}
	}()
	if ctx == nil {
		return result, fmt.Errorf("controller inspection context is required")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	root, err := validateRoot(root)
	if err != nil {
		return result, err
	}
	if err := requirePrivateDirectory(root); err != nil {
		return result, err
	}
	root, err = canonicalPath(root)
	if err != nil {
		return result, err
	}
	if err := requirePrivateDirectory(root); err != nil {
		return result, err
	}
	file, err := sqliteinspect.Open(ctx, root, lockFileName, databaseFileName)
	if err != nil {
		return result, err
	}
	defer func() { returnErr = errors.Join(returnErr, file.Close()) }()
	if err := rejectPendingRestore(root); err != nil {
		return result, err
	}
	database, err := openDatabase(file.Path, true)
	if err != nil {
		return result, err
	}
	defer func() { returnErr = errors.Join(returnErr, database.Close()) }()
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
		return result, ErrUnsupportedSchema
	}
	metadata, err := verifyControllerSchemaSnapshot(ctx, tx, identity.version, verifyOptions{})
	if err != nil {
		return result, err
	}
	result = Inspection{DatabaseID: metadata.databaseID, StateSchema: metadata.schema, CreatedAt: metadata.createdAt}
	if metadata.schema >= 4 {
		attempts, err := loadAttemptsForSchema(ctx, tx, metadata.databaseID, metadata.schema)
		if err != nil {
			return result, err
		}
		result.Attempts = map[AttemptState]int64{AttemptStateQueued: 0, AttemptStateLeased: 0, AttemptStateRunning: 0, AttemptStateReconciliationRequired: 0, AttemptStateTerminal: 0}
		for _, attempt := range attempts {
			result.Attempts[attempt.State]++
		}
	}
	if metadata.schema >= 5 {
		epoch, err := currentAssignmentEpoch(ctx, tx, metadata)
		if err != nil {
			return result, err
		}
		result.AssignmentEpoch = epoch.EpochID
		gate, found, err := loadCurrentReconciliationGate(ctx, tx, metadata.databaseID)
		if err != nil {
			return result, err
		}
		if found {
			result.RestoreGate = &InspectedRestoreGate{Generation: gate.Generation, RestoreID: gate.RestoreID, SourceSHA256: gate.SourceSHA256, CreatedAt: gate.CreatedAt, CompletedAt: gate.CompletedAt, Requirements: []InspectedRequirement{}}
			for _, requirement := range gate.Requirements {
				result.RestoreGate.Requirements = append(result.RestoreGate.Requirements, InspectedRequirement{Requirement: requirement.Requirement, SubjectDigest: requirement.SubjectDigest, EvidenceDigest: requirement.EvidenceDigest, CompletedAt: requirement.CompletedAt})
			}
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
