package controllerstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

const maxTerminalReportReferences = 10_000

var (
	// ErrAssignmentBlocked reports that restored controller state has not yet
	// been reconciled with its external durability and execution domains.
	ErrAssignmentBlocked = errors.New("controller assignment is blocked by post-restore reconciliation")
	// ErrReconciliationNotFound reports that no current post-restore gate exists.
	ErrReconciliationNotFound = errors.New("controller reconciliation gate not found")
	// ErrReconciliationConflict identifies stale gate input or a non-identical
	// retry of an already completed requirement.
	ErrReconciliationConflict = errors.New("controller reconciliation conflict")
	// ErrReconciliationPrerequisite reports an attempt to audit terminal
	// reports before execution state and external ownership are stable.
	ErrReconciliationPrerequisite = errors.New("controller reconciliation prerequisite is incomplete")
	// ErrReconciliationUnsafe reports that controller-side execution authority
	// remains in a state that an exact claim retry could return to an executor.
	ErrReconciliationUnsafe = errors.New("controller execution state is not quiescent")
	// ErrReconciliationCorrupt identifies invalid durable gate state.
	ErrReconciliationCorrupt = errors.New("controller reconciliation state is corrupt")
)

// ReconciliationRequirement is one independently evidenced condition that
// must be complete before restored controller state may issue work.
type ReconciliationRequirement string

const (
	ReconciliationTerminalReports ReconciliationRequirement = "terminal_reports"
	ReconciliationExecutionState  ReconciliationRequirement = "execution_state"
	ReconciliationOwnedResources  ReconciliationRequirement = "owned_resources"
)

var reconciliationRequirements = [...]ReconciliationRequirement{
	ReconciliationExecutionState,
	ReconciliationOwnedResources,
	ReconciliationTerminalReports,
}

// ReconciliationRequirementState records one pending condition or its exact
// content-addressed completion evidence.
type ReconciliationRequirementState struct {
	Requirement    ReconciliationRequirement
	SubjectDigest  string
	EvidenceDigest string
	ActorID        string
	Reason         string
	CompletedAt    *time.Time
}

// ReconciliationGate is the current durable assignment gate created by an
// offline controller restore.
type ReconciliationGate struct {
	Generation   int64
	RestoreID    string
	DatabaseID   string
	SourceSHA256 string
	CreatedAt    time.Time
	CompletedAt  *time.Time
	Requirements []ReconciliationRequirementState
}

// ReconciliationGateIdentity binds a completion request to one exact restore
// gate, including across controller snapshot rewinds that may reuse a local
// generation number.
type ReconciliationGateIdentity struct {
	DatabaseID string
	Generation int64
	RestoreID  string
}

// Identity returns the exact durable identity required to complete one of the
// gate's reconciliation requirements.
func (g ReconciliationGate) Identity() ReconciliationGateIdentity {
	return ReconciliationGateIdentity{
		DatabaseID: g.DatabaseID,
		Generation: g.Generation,
		RestoreID:  g.RestoreID,
	}
}

// ReconciliationCompleteResult distinguishes a new completion from an exact
// retry after an uncertain response.
type ReconciliationCompleteResult struct {
	Gate    ReconciliationGate
	Created bool
}

// TerminalReportReference is the complete controller-side identity expected
// for one immutable terminal engine report.
type TerminalReportReference struct {
	CreatedSequence int64  `json:"created_sequence"`
	AttemptID       string `json:"attempt_id"`
	RunID           string `json:"run_id"`
	SpecDigest      string `json:"spec_digest"`
	Status          string `json:"status"`
	ReportDigest    string `json:"report_digest"`
}

// TerminalReportSnapshot is a bounded, deterministic view used to prevent a
// terminal-report audit from completing against a changed controller subject.
type TerminalReportSnapshot struct {
	References []TerminalReportReference
	Digest     string
}

type reconciliationOptions struct {
	now   func() time.Time
	fault func(string)
}

// CurrentReconciliationGate returns the latest restore gate. A fresh database
// that has never been restored has no gate and may assign work.
func (s *Store) CurrentReconciliationGate(ctx context.Context) (ReconciliationGate, bool, error) {
	if ctx == nil {
		return ReconciliationGate{}, false, fmt.Errorf("controller reconciliation context is required")
	}
	if err := ctx.Err(); err != nil {
		return ReconciliationGate{}, false, err
	}
	var result ReconciliationGate
	var found bool
	err := s.withDatabase(func(database *sql.DB) error {
		metadata, err := validateSchemaMetadata(ctx, database, currentSchema)
		if err != nil {
			return err
		}
		result, found, err = loadCurrentReconciliationGate(ctx, database, metadata.databaseID)
		return err
	})
	if err != nil {
		return ReconciliationGate{}, false, fmt.Errorf("read controller reconciliation gate: %w", err)
	}
	return result, found, nil
}

// TerminalReportSnapshot returns all terminal report references in stable
// attempt-creation order and a digest bound to the controller database.
func (s *Store) TerminalReportSnapshot(ctx context.Context) (TerminalReportSnapshot, error) {
	if ctx == nil {
		return TerminalReportSnapshot{}, fmt.Errorf("controller terminal report snapshot context is required")
	}
	if err := ctx.Err(); err != nil {
		return TerminalReportSnapshot{}, err
	}
	var result TerminalReportSnapshot
	err := s.withDatabase(func(database *sql.DB) error {
		metadata, err := validateSchemaMetadata(ctx, database, currentSchema)
		if err != nil {
			return err
		}
		result, err = terminalReportSnapshot(ctx, database, metadata.databaseID)
		return err
	})
	if err != nil {
		return TerminalReportSnapshot{}, fmt.Errorf("read controller terminal report snapshot: %w", err)
	}
	return result, nil
}

// CompleteReconciliationRequirement publishes one content-addressed
// completion against the exact current restore-gate identity.
func (s *Store) CompleteReconciliationRequirement(
	ctx context.Context,
	gateIdentity ReconciliationGateIdentity,
	requirement ReconciliationRequirement,
	subjectDigest string,
	evidenceDigest string,
	actorID string,
	reason string,
) (ReconciliationCompleteResult, error) {
	return s.completeReconciliationRequirement(ctx, gateIdentity, requirement, subjectDigest,
		evidenceDigest, actorID, reason, reconciliationOptions{now: time.Now})
}

func (s *Store) completeReconciliationRequirement(
	ctx context.Context,
	gateIdentity ReconciliationGateIdentity,
	requirement ReconciliationRequirement,
	subjectDigest string,
	evidenceDigest string,
	actorID string,
	reason string,
	options reconciliationOptions,
) (ReconciliationCompleteResult, error) {
	if ctx == nil {
		return ReconciliationCompleteResult{}, fmt.Errorf("controller reconciliation context is required")
	}
	if err := ctx.Err(); err != nil {
		return ReconciliationCompleteResult{}, err
	}
	if gateIdentity.Generation < 1 ||
		!validLowerHex(gateIdentity.DatabaseID, databaseIdentityLen) ||
		!validLowerHex(gateIdentity.RestoreID, 8) ||
		!validReconciliationRequirement(requirement) {
		return ReconciliationCompleteResult{}, fmt.Errorf("controller reconciliation identity is invalid")
	}
	if !validRunDigest(subjectDigest) || !validRunDigest(evidenceDigest) {
		return ReconciliationCompleteResult{}, fmt.Errorf("controller reconciliation digests must be sha256 digests")
	}
	if err := validateInventoryID("actor_id", actorID); err != nil {
		return ReconciliationCompleteResult{}, err
	}
	if reason == "" || strings.TrimSpace(reason) != reason {
		return ReconciliationCompleteResult{}, fmt.Errorf("controller reconciliation reason is required without surrounding whitespace")
	}
	if err := validateInventoryText("reason", reason, maxInventoryReasonBytes); err != nil {
		return ReconciliationCompleteResult{}, err
	}
	if options.now == nil {
		return ReconciliationCompleteResult{}, fmt.Errorf("controller reconciliation clock is required")
	}

	var result ReconciliationCompleteResult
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
		gate, found, err := loadCurrentReconciliationGate(ctx, tx, metadata.databaseID)
		if err != nil {
			return err
		}
		if !found {
			return ErrReconciliationNotFound
		}
		if gate.Identity() != gateIdentity {
			return fmt.Errorf("%w: completion does not identify the current restore gate",
				ErrReconciliationConflict)
		}
		state := reconciliationRequirementState(gate, requirement)
		if state == nil {
			return fmt.Errorf("%w: requirement %q is absent", ErrReconciliationCorrupt, requirement)
		}
		if state.CompletedAt != nil {
			if state.SubjectDigest != subjectDigest || state.EvidenceDigest != evidenceDigest ||
				state.ActorID != actorID || state.Reason != reason {
				return fmt.Errorf("%w: requirement %q is already bound to different evidence",
					ErrReconciliationConflict, requirement)
			}
			result.Gate = gate
			return nil
		}
		switch requirement {
		case ReconciliationExecutionState:
			snapshot, err := executionStateSnapshot(ctx, tx, metadata.databaseID)
			if err != nil {
				return err
			}
			if snapshot.Digest != subjectDigest {
				return fmt.Errorf("%w: execution authorities changed during audit",
					ErrReconciliationConflict)
			}
			for _, authority := range snapshot.Authorities {
				if authority.State == AttemptStateLeased || authority.State == AttemptStateRunning {
					return fmt.Errorf(
						"%w: attempt %q remains %s",
						ErrReconciliationUnsafe,
						authority.AttemptID,
						authority.State,
					)
				}
			}
		case ReconciliationOwnedResources:
			execution := reconciliationRequirementState(gate, ReconciliationExecutionState)
			if execution == nil {
				return fmt.Errorf("%w: requirement %q is absent",
					ErrReconciliationCorrupt, ReconciliationExecutionState)
			}
			if execution.CompletedAt == nil {
				return fmt.Errorf("%w: %s",
					ErrReconciliationPrerequisite, ReconciliationExecutionState)
			}
			snapshot, err := ownedResourceSnapshot(ctx, tx, metadata.databaseID)
			if err != nil {
				return err
			}
			if snapshot.Digest != subjectDigest {
				return fmt.Errorf("%w: owned resource references changed during audit",
					ErrReconciliationConflict)
			}
			for _, reference := range snapshot.References {
				if reference.State == AttemptStateLeased || reference.State == AttemptStateRunning {
					return fmt.Errorf(
						"%w: attempt %q remains %s",
						ErrReconciliationUnsafe,
						reference.AttemptID,
						reference.State,
					)
				}
			}
		case ReconciliationTerminalReports:
			for _, prerequisite := range []ReconciliationRequirement{
				ReconciliationExecutionState,
				ReconciliationOwnedResources,
			} {
				prerequisiteState := reconciliationRequirementState(gate, prerequisite)
				if prerequisiteState == nil {
					return fmt.Errorf("%w: requirement %q is absent",
						ErrReconciliationCorrupt, prerequisite)
				}
				if prerequisiteState.CompletedAt == nil {
					return fmt.Errorf("%w: %s", ErrReconciliationPrerequisite, prerequisite)
				}
			}
			snapshot, err := terminalReportSnapshot(ctx, tx, metadata.databaseID)
			if err != nil {
				return err
			}
			if snapshot.Digest != subjectDigest {
				return fmt.Errorf("%w: terminal report references changed during audit",
					ErrReconciliationConflict)
			}
		}
		completedAt := options.now().UTC()
		if completedAt.IsZero() || completedAt.Before(gate.CreatedAt) {
			return fmt.Errorf("controller reconciliation completion time precedes gate creation")
		}
		completedAtRaw := completedAt.Format(time.RFC3339Nano)
		updated, err := tx.ExecContext(ctx, `
UPDATE controller_reconciliation_requirements
SET subject_digest = ?, evidence_digest = ?, actor_id = ?, reason = ?, completed_at = ?
WHERE gate_generation = ? AND requirement = ? AND completed_at IS NULL
`, subjectDigest, evidenceDigest, actorID, reason, completedAtRaw,
			gateIdentity.Generation, string(requirement))
		if err != nil {
			return err
		}
		rows, err := updated.RowsAffected()
		if err != nil {
			return err
		}
		if rows != 1 {
			return fmt.Errorf("%w: requirement changed during completion", ErrReconciliationConflict)
		}
		var pending int
		if err := tx.QueryRowContext(ctx, `
SELECT count(*)
FROM controller_reconciliation_requirements
WHERE gate_generation = ? AND completed_at IS NULL
`, gateIdentity.Generation).Scan(&pending); err != nil {
			return err
		}
		if pending == 0 {
			updated, err := tx.ExecContext(ctx, `
UPDATE controller_reconciliation_gates
SET completed_at = ?
WHERE generation = ? AND completed_at IS NULL
`, completedAtRaw, gateIdentity.Generation)
			if err != nil {
				return err
			}
			rows, err := updated.RowsAffected()
			if err != nil {
				return err
			}
			if rows != 1 {
				return fmt.Errorf("%w: gate changed during completion", ErrReconciliationConflict)
			}
		}
		if options.fault != nil {
			options.fault("before-commit")
		}
		result.Gate, err = loadReconciliationGate(ctx, tx, metadata.databaseID, gateIdentity.Generation)
		if err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if options.fault != nil {
			options.fault("after-commit")
		}
		result.Created = true
		return nil
	})
	if err != nil {
		return ReconciliationCompleteResult{}, fmt.Errorf("complete controller reconciliation requirement: %w", err)
	}
	return result, nil
}

func createRestoreReconciliation(
	ctx context.Context,
	database *sql.DB,
	metadata metadata,
	marker restoreMarker,
) (ReconciliationGate, error) {
	if err := validateRestoreMarker(marker); err != nil {
		return ReconciliationGate{}, err
	}
	tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return ReconciliationGate{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	verified, err := validateSchemaMetadata(ctx, tx, currentSchema)
	if err != nil {
		return ReconciliationGate{}, err
	}
	if verified.databaseID != metadata.databaseID || marker.DatabaseID != metadata.databaseID {
		return ReconciliationGate{}, fmt.Errorf("%w: reconciliation database identity mismatch", ErrReconciliationConflict)
	}
	var existingGeneration int64
	err = tx.QueryRowContext(ctx, `
SELECT generation
FROM controller_reconciliation_gates
WHERE restore_id = ?
`, marker.RestoreID).Scan(&existingGeneration)
	if err == nil {
		gate, loadErr := loadReconciliationGate(ctx, tx, metadata.databaseID, existingGeneration)
		if loadErr != nil {
			return ReconciliationGate{}, loadErr
		}
		if gate.SourceSHA256 != marker.SourceSHA256 {
			return ReconciliationGate{}, fmt.Errorf("%w: restore identity is bound to another source",
				ErrReconciliationConflict)
		}
		var current sql.NullInt64
		if err := tx.QueryRowContext(ctx, `
SELECT current_generation FROM controller_reconciliation_state WHERE singleton = 1
`).Scan(&current); err != nil {
			return ReconciliationGate{}, err
		}
		if !current.Valid || current.Int64 != existingGeneration {
			return ReconciliationGate{}, fmt.Errorf("%w: restore gate is not current", ErrReconciliationConflict)
		}
		return gate, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ReconciliationGate{}, err
	}
	var lastGeneration int64
	if err := tx.QueryRowContext(ctx, `
SELECT coalesce(max(generation), 0) FROM controller_reconciliation_gates
`).Scan(&lastGeneration); err != nil {
		return ReconciliationGate{}, err
	}
	if lastGeneration == math.MaxInt64 {
		return ReconciliationGate{}, fmt.Errorf("controller reconciliation generation is exhausted")
	}
	createdAt, err := parseCanonicalTime(marker.CreatedAt)
	if err != nil || createdAt.Before(metadata.createdAt) {
		return ReconciliationGate{}, fmt.Errorf("controller reconciliation creation time is invalid")
	}
	generation := lastGeneration + 1
	if _, err := tx.ExecContext(ctx, `
INSERT INTO controller_reconciliation_gates (
    generation, restore_id, source_sha256, created_at, completed_at
) VALUES (?, ?, ?, ?, NULL)
`, generation, marker.RestoreID, marker.SourceSHA256, marker.CreatedAt); err != nil {
		return ReconciliationGate{}, err
	}
	for _, requirement := range reconciliationRequirements {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO controller_reconciliation_requirements (
    gate_generation, requirement, subject_digest, evidence_digest,
    actor_id, reason, completed_at
) VALUES (?, ?, NULL, NULL, NULL, NULL, NULL)
`, generation, string(requirement)); err != nil {
			return ReconciliationGate{}, err
		}
	}
	updated, err := tx.ExecContext(ctx, `
UPDATE controller_reconciliation_state
SET current_generation = ?
WHERE singleton = 1
`, generation)
	if err != nil {
		return ReconciliationGate{}, err
	}
	rows, err := updated.RowsAffected()
	if err != nil {
		return ReconciliationGate{}, err
	}
	if rows != 1 {
		return ReconciliationGate{}, fmt.Errorf("%w: reconciliation state row is absent", ErrReconciliationCorrupt)
	}
	gate, err := loadReconciliationGate(ctx, tx, metadata.databaseID, generation)
	if err != nil {
		return ReconciliationGate{}, err
	}
	if err := tx.Commit(); err != nil {
		return ReconciliationGate{}, err
	}
	return gate, nil
}

func requireAssignmentAllowed(ctx context.Context, queryer schemaQueryer) error {
	metadata, err := validateSchemaMetadata(ctx, queryer, currentSchema)
	if err != nil {
		return err
	}
	gate, found, err := loadCurrentReconciliationGate(ctx, queryer, metadata.databaseID)
	if err != nil {
		return err
	}
	if !found || gate.CompletedAt != nil {
		return nil
	}
	var pending []string
	for _, requirement := range gate.Requirements {
		if requirement.CompletedAt == nil {
			pending = append(pending, string(requirement.Requirement))
		}
	}
	return fmt.Errorf("%w: generation %d pending %s", ErrAssignmentBlocked,
		gate.Generation, strings.Join(pending, ","))
}

func loadCurrentReconciliationGate(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
) (ReconciliationGate, bool, error) {
	var generation sql.NullInt64
	if err := queryer.QueryRowContext(ctx, `
SELECT current_generation
FROM controller_reconciliation_state
WHERE singleton = 1
`).Scan(&generation); err != nil {
		return ReconciliationGate{}, false, fmt.Errorf("%w: read current gate: %v", ErrReconciliationCorrupt, err)
	}
	if !generation.Valid {
		return ReconciliationGate{}, false, nil
	}
	gate, err := loadReconciliationGate(ctx, queryer, databaseID, generation.Int64)
	if err != nil {
		return ReconciliationGate{}, false, err
	}
	return gate, true, nil
}

func loadReconciliationGate(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	generation int64,
) (ReconciliationGate, error) {
	var result ReconciliationGate
	var createdAt string
	var completedAt sql.NullString
	err := queryer.QueryRowContext(ctx, `
SELECT generation, restore_id, source_sha256, created_at, completed_at
FROM controller_reconciliation_gates
WHERE generation = ?
`, generation).Scan(&result.Generation, &result.RestoreID, &result.SourceSHA256, &createdAt, &completedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ReconciliationGate{}, fmt.Errorf("%w: generation %d is absent", ErrReconciliationCorrupt, generation)
	}
	if err != nil {
		return ReconciliationGate{}, err
	}
	result.DatabaseID = databaseID
	result.CreatedAt, err = parseCanonicalTime(createdAt)
	if err != nil {
		return ReconciliationGate{}, fmt.Errorf("%w: invalid gate creation time", ErrReconciliationCorrupt)
	}
	if completedAt.Valid {
		value, parseErr := parseCanonicalTime(completedAt.String)
		if parseErr != nil {
			return ReconciliationGate{}, fmt.Errorf("%w: invalid gate completion time", ErrReconciliationCorrupt)
		}
		result.CompletedAt = &value
	}
	rows, err := queryer.QueryContext(ctx, `
SELECT requirement, subject_digest, evidence_digest, actor_id, reason, completed_at
FROM controller_reconciliation_requirements
WHERE gate_generation = ?
`, generation)
	if err != nil {
		return ReconciliationGate{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var requirement string
		var subject, evidence, actor, reason, completed sql.NullString
		if err := rows.Scan(&requirement, &subject, &evidence, &actor, &reason, &completed); err != nil {
			return ReconciliationGate{}, err
		}
		state := ReconciliationRequirementState{Requirement: ReconciliationRequirement(requirement)}
		present := []bool{subject.Valid, evidence.Valid, actor.Valid, reason.Valid, completed.Valid}
		for _, value := range present[1:] {
			if value != present[0] {
				return ReconciliationGate{}, fmt.Errorf(
					"%w: partial completion data for requirement %q",
					ErrReconciliationCorrupt, requirement,
				)
			}
		}
		if subject.Valid {
			state.SubjectDigest = subject.String
			state.EvidenceDigest = evidence.String
			state.ActorID = actor.String
			state.Reason = reason.String
			value, parseErr := parseCanonicalTime(completed.String)
			if parseErr != nil {
				return ReconciliationGate{}, fmt.Errorf("%w: invalid requirement completion time", ErrReconciliationCorrupt)
			}
			state.CompletedAt = &value
		}
		result.Requirements = append(result.Requirements, state)
	}
	if err := rows.Err(); err != nil {
		return ReconciliationGate{}, err
	}
	sort.Slice(result.Requirements, func(i, j int) bool {
		return reconciliationRequirementIndex(result.Requirements[i].Requirement) <
			reconciliationRequirementIndex(result.Requirements[j].Requirement)
	})
	if err := validateReconciliationGate(result); err != nil {
		return ReconciliationGate{}, err
	}
	return result, nil
}

func terminalReportSnapshot(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
) (TerminalReportSnapshot, error) {
	rows, err := queryer.QueryContext(ctx, `
SELECT queued.sequence, attempts.attempt_id, attempts.run_id, runs.spec_digest,
       terminal.terminal_status, terminal.report_digest
FROM controller_attempts AS attempts
JOIN controller_admitted_runs AS runs ON runs.run_id = attempts.run_id
JOIN controller_attempt_events AS queued
  ON queued.attempt_id = attempts.attempt_id AND queued.kind = 'queued'
JOIN controller_attempt_events AS terminal
  ON terminal.attempt_id = attempts.attempt_id AND terminal.kind = 'terminal'
ORDER BY queued.sequence
LIMIT ?
`, maxTerminalReportReferences+1)
	if err != nil {
		return TerminalReportSnapshot{}, err
	}
	defer rows.Close()
	result := TerminalReportSnapshot{References: []TerminalReportReference{}}
	var previous int64
	seen := make(map[string]struct{})
	for rows.Next() {
		var reference TerminalReportReference
		if err := rows.Scan(&reference.CreatedSequence, &reference.AttemptID, &reference.RunID,
			&reference.SpecDigest, &reference.Status, &reference.ReportDigest); err != nil {
			return TerminalReportSnapshot{}, err
		}
		if len(result.References) == maxTerminalReportReferences {
			return TerminalReportSnapshot{}, fmt.Errorf("terminal report reference count exceeds maximum %d",
				maxTerminalReportReferences)
		}
		if reference.CreatedSequence <= previous || !attemptIDPattern.MatchString(reference.AttemptID) ||
			!plannedRunIDPattern.MatchString(reference.RunID) || !validRunDigest(reference.SpecDigest) ||
			!validTerminalStatus(reference.Status) || !validRunDigest(reference.ReportDigest) {
			return TerminalReportSnapshot{}, fmt.Errorf("%w: invalid terminal report reference", ErrAttemptCorrupt)
		}
		if _, exists := seen[reference.AttemptID]; exists {
			return TerminalReportSnapshot{}, fmt.Errorf("%w: duplicate terminal report reference", ErrAttemptCorrupt)
		}
		seen[reference.AttemptID] = struct{}{}
		previous = reference.CreatedSequence
		result.References = append(result.References, reference)
	}
	if err := rows.Err(); err != nil {
		return TerminalReportSnapshot{}, err
	}
	payload, err := json.Marshal(struct {
		Schema     string                    `json:"schema"`
		DatabaseID string                    `json:"database_id"`
		References []TerminalReportReference `json:"references"`
	}{
		Schema:     "pgdrill.controller-terminal-report-subject/v1",
		DatabaseID: databaseID,
		References: result.References,
	})
	if err != nil {
		return TerminalReportSnapshot{}, err
	}
	digest := sha256.Sum256(payload)
	result.Digest = "sha256:" + hex.EncodeToString(digest[:])
	return result, nil
}

func validateReconciliationGate(gate ReconciliationGate) error {
	if gate.Generation < 1 || !validLowerHex(gate.RestoreID, 8) ||
		!validLowerHex(gate.DatabaseID, databaseIdentityLen) || !validRunDigest(gate.SourceSHA256) ||
		gate.CreatedAt.IsZero() || len(gate.Requirements) != len(reconciliationRequirements) {
		return fmt.Errorf("%w: invalid gate identity", ErrReconciliationCorrupt)
	}
	completedCount := 0
	var latestCompletion time.Time
	for index, requirement := range gate.Requirements {
		if requirement.Requirement != reconciliationRequirements[index] {
			return fmt.Errorf("%w: invalid requirement set", ErrReconciliationCorrupt)
		}
		if requirement.CompletedAt == nil {
			if requirement.SubjectDigest != "" || requirement.EvidenceDigest != "" ||
				requirement.ActorID != "" || requirement.Reason != "" {
				return fmt.Errorf("%w: pending requirement contains completion data", ErrReconciliationCorrupt)
			}
			continue
		}
		completedCount++
		if !validRunDigest(requirement.SubjectDigest) || !validRunDigest(requirement.EvidenceDigest) ||
			requirement.CompletedAt.Before(gate.CreatedAt) {
			return fmt.Errorf("%w: invalid requirement evidence", ErrReconciliationCorrupt)
		}
		if err := validateInventoryID("actor_id", requirement.ActorID); err != nil ||
			requirement.Reason == "" || strings.TrimSpace(requirement.Reason) != requirement.Reason {
			return fmt.Errorf("%w: invalid requirement attribution", ErrReconciliationCorrupt)
		}
		if err := validateInventoryText("reason", requirement.Reason, maxInventoryReasonBytes); err != nil {
			return fmt.Errorf("%w: invalid requirement reason", ErrReconciliationCorrupt)
		}
		if requirement.CompletedAt.After(latestCompletion) {
			latestCompletion = *requirement.CompletedAt
		}
	}
	if completedCount == len(reconciliationRequirements) {
		if gate.CompletedAt == nil || !gate.CompletedAt.Equal(latestCompletion) {
			return fmt.Errorf("%w: completed gate time does not match requirements", ErrReconciliationCorrupt)
		}
	} else if gate.CompletedAt != nil {
		return fmt.Errorf("%w: incomplete gate has completion time", ErrReconciliationCorrupt)
	}
	if terminal := reconciliationRequirementState(gate, ReconciliationTerminalReports); terminal != nil && terminal.CompletedAt != nil && completedCount != len(reconciliationRequirements) {
		return fmt.Errorf("%w: terminal reports completed before prerequisites", ErrReconciliationCorrupt)
	}
	execution := reconciliationRequirementState(gate, ReconciliationExecutionState)
	owned := reconciliationRequirementState(gate, ReconciliationOwnedResources)
	terminal := reconciliationRequirementState(gate, ReconciliationTerminalReports)
	if owned != nil && owned.CompletedAt != nil {
		if execution == nil || execution.CompletedAt == nil || owned.CompletedAt.Before(*execution.CompletedAt) {
			return fmt.Errorf("%w: owned resources completed before execution state", ErrReconciliationCorrupt)
		}
	}
	if terminal != nil && terminal.CompletedAt != nil {
		if execution == nil || execution.CompletedAt == nil || owned == nil || owned.CompletedAt == nil ||
			terminal.CompletedAt.Before(*execution.CompletedAt) || terminal.CompletedAt.Before(*owned.CompletedAt) {
			return fmt.Errorf("%w: terminal reports completed before prerequisites", ErrReconciliationCorrupt)
		}
	}
	return nil
}

func verifyReconciliation(ctx context.Context, queryer schemaQueryer, schemaVersion int) error {
	if schemaVersion < 5 || schemaVersion > currentSchema {
		return fmt.Errorf("%w: reconciliation gates are unavailable in schema version %d",
			ErrUnsupportedSchema, schemaVersion)
	}
	metadata, err := validateSchemaMetadata(ctx, queryer, schemaVersion)
	if err != nil {
		return err
	}
	rows, err := queryer.QueryContext(ctx, `
SELECT generation FROM controller_reconciliation_gates ORDER BY generation
`)
	if err != nil {
		return err
	}
	var generations []int64
	for rows.Next() {
		var generation int64
		if err := rows.Scan(&generation); err != nil {
			rows.Close()
			return err
		}
		generations = append(generations, generation)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for index, generation := range generations {
		if generation != int64(index+1) {
			return fmt.Errorf("%w: gate generations are not contiguous", ErrReconciliationCorrupt)
		}
		if _, err := loadReconciliationGate(ctx, queryer, metadata.databaseID, generation); err != nil {
			return err
		}
	}
	var current sql.NullInt64
	if err := queryer.QueryRowContext(ctx, `
SELECT current_generation FROM controller_reconciliation_state WHERE singleton = 1
`).Scan(&current); err != nil {
		return fmt.Errorf("%w: read reconciliation state: %v", ErrReconciliationCorrupt, err)
	}
	if len(generations) == 0 {
		if current.Valid {
			return fmt.Errorf("%w: current gate exists without history", ErrReconciliationCorrupt)
		}
		return nil
	}
	if !current.Valid || current.Int64 != generations[len(generations)-1] {
		return fmt.Errorf("%w: current gate is not the latest generation", ErrReconciliationCorrupt)
	}
	gate, err := loadReconciliationGate(ctx, queryer, metadata.databaseID, current.Int64)
	if err != nil {
		return err
	}
	execution := reconciliationRequirementState(gate, ReconciliationExecutionState)
	if gate.CompletedAt == nil && execution != nil && execution.CompletedAt != nil {
		snapshot, err := executionStateSnapshot(ctx, queryer, metadata.databaseID)
		if err != nil {
			return err
		}
		for _, authority := range snapshot.Authorities {
			if authority.State == AttemptStateLeased || authority.State == AttemptStateRunning {
				return fmt.Errorf(
					"%w: completed execution_state retains attempt %q in %s",
					ErrReconciliationCorrupt,
					authority.AttemptID,
					authority.State,
				)
			}
		}
	}
	return nil
}

func validReconciliationRequirement(value ReconciliationRequirement) bool {
	return reconciliationRequirementIndex(value) < len(reconciliationRequirements)
}

func reconciliationRequirementIndex(value ReconciliationRequirement) int {
	for index, requirement := range reconciliationRequirements {
		if value == requirement {
			return index
		}
	}
	return len(reconciliationRequirements)
}

func reconciliationRequirementState(
	gate ReconciliationGate,
	requirement ReconciliationRequirement,
) *ReconciliationRequirementState {
	for index := range gate.Requirements {
		if gate.Requirements[index].Requirement == requirement {
			return &gate.Requirements[index]
		}
	}
	return nil
}
