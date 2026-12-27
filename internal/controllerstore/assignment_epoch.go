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

const assignmentEpochSchema = "pgdrill.controller-assignment-epoch/v1"

// AssignmentEpochIdentity is the minimum controller lineage identity that an
// executor must bind to a claim before it can cross the assignment boundary.
type AssignmentEpochIdentity struct {
	DatabaseID string
	EpochID    string
}

// Validate checks the controller database and assignment-lineage pair.
func (i AssignmentEpochIdentity) Validate() error {
	if !validLowerHex(i.DatabaseID, databaseIdentityLen) {
		return fmt.Errorf("controller database identity must be 32 lowercase hexadecimal characters")
	}
	if !validRawSHA256(i.EpochID) {
		return fmt.Errorf("controller assignment epoch must be 64 lowercase hexadecimal characters")
	}
	return nil
}

// AssignmentEpoch identifies one controller state lineage for assignment.
// Completion of a restore gate does not change the epoch; publishing a later
// restore gate does.
type AssignmentEpoch struct {
	DatabaseID     string
	EpochID        string
	GateGeneration int64
	RestoreID      string
	SourceSHA256   string
	ActivatedAt    time.Time
}

type assignmentEpochEnvelope struct {
	SchemaVersion  string `json:"schema_version"`
	DatabaseID     string `json:"database_id"`
	GateGeneration int64  `json:"gate_generation"`
	RestoreID      string `json:"restore_id,omitempty"`
	SourceSHA256   string `json:"source_sha256,omitempty"`
	ActivatedAt    string `json:"activated_at"`
}

// Identity returns the controller and epoch pair required by assignment
// requests and executor-local claim records.
func (e AssignmentEpoch) Identity() AssignmentEpochIdentity {
	return AssignmentEpochIdentity{DatabaseID: e.DatabaseID, EpochID: e.EpochID}
}

// Validate checks the complete content-bound epoch identity.
func (e AssignmentEpoch) Validate() error {
	if err := e.Identity().Validate(); err != nil {
		return err
	}
	if e.ActivatedAt.IsZero() || e.ActivatedAt.Location() != time.UTC {
		return fmt.Errorf("controller assignment epoch activation must be a non-zero UTC timestamp")
	}
	if e.GateGeneration == 0 {
		if e.RestoreID != "" || e.SourceSHA256 != "" {
			return fmt.Errorf("genesis controller assignment epoch contains restore identity")
		}
	} else if e.GateGeneration < 0 || !validLowerHex(e.RestoreID, 8) ||
		!validSHA256(e.SourceSHA256) {
		return fmt.Errorf("invalid restored controller assignment epoch")
	}
	expected, err := assignmentEpochIdentity(e)
	if err != nil {
		return err
	}
	if expected != e.EpochID {
		return fmt.Errorf("controller assignment epoch content identity mismatch")
	}
	return nil
}

// CurrentAssignmentEpoch returns the assignment lineage represented by the
// current controller database and its latest restore gate.
func (s *Store) CurrentAssignmentEpoch(ctx context.Context) (AssignmentEpoch, error) {
	if ctx == nil {
		return AssignmentEpoch{}, fmt.Errorf("controller assignment epoch context is required")
	}
	if err := ctx.Err(); err != nil {
		return AssignmentEpoch{}, err
	}
	var result AssignmentEpoch
	err := s.withDatabase(func(database *sql.DB) error {
		metadata, err := validateSchemaMetadata(ctx, database, currentSchema)
		if err != nil {
			return err
		}
		result, err = currentAssignmentEpoch(ctx, database, metadata)
		return err
	})
	if err != nil {
		return AssignmentEpoch{}, fmt.Errorf("read controller assignment epoch: %w", err)
	}
	return result, nil
}

func currentAssignmentEpoch(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
) (AssignmentEpoch, error) {
	gate, found, err := loadCurrentReconciliationGate(ctx, queryer, metadata.databaseID)
	if err != nil {
		return AssignmentEpoch{}, err
	}
	result := AssignmentEpoch{
		DatabaseID:  metadata.databaseID,
		ActivatedAt: metadata.createdAt,
	}
	if found {
		result.GateGeneration = gate.Generation
		result.RestoreID = gate.RestoreID
		result.SourceSHA256 = gate.SourceSHA256
		result.ActivatedAt = gate.CreatedAt
	}
	result.EpochID, err = assignmentEpochIdentity(result)
	if err != nil {
		return AssignmentEpoch{}, err
	}
	if err := result.Validate(); err != nil {
		return AssignmentEpoch{}, err
	}
	return result, nil
}

func assignmentEpochIdentity(epoch AssignmentEpoch) (string, error) {
	payload, err := json.Marshal(assignmentEpochEnvelope{
		SchemaVersion:  assignmentEpochSchema,
		DatabaseID:     epoch.DatabaseID,
		GateGeneration: epoch.GateGeneration,
		RestoreID:      epoch.RestoreID,
		SourceSHA256:   epoch.SourceSHA256,
		ActivatedAt:    epoch.ActivatedAt.UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		return "", fmt.Errorf("encode controller assignment epoch: %w", err)
	}
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:]), nil
}
