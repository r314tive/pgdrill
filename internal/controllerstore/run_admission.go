package controllerstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/r314tive/pgdrill/internal/jsonutil"
)

const (
	maxAdmittedRunPayloadBytes = 1 << 20
	maxAdmittedRunListLimit    = 1000
)

var (
	plannedRunIDPattern = regexp.MustCompile(`^plan-[0-9a-f]{24}$`)

	// ErrRunAdmissionConflict identifies an attempt to reuse an admitted run
	// identity with different immutable input or admission context.
	ErrRunAdmissionConflict = errors.New("controller run admission conflict")
	// ErrRunAdmissionCorrupt identifies an admitted-run record, sequence, event,
	// or inventory binding whose durable invariants do not agree.
	ErrRunAdmissionCorrupt = errors.New("controller run admission is corrupt")
)

// AdmittedRunInput is one planner-produced immutable run and the plan that
// proved it. Payload must be the canonical JSON object for that planned run.
type AdmittedRunInput struct {
	RunID       string
	InputDigest string
	PlanDigest  string
	SpecDigest  string
	Payload     json.RawMessage
}

// AdmittedRun is an immutable pre-mutation admission record. It is not a
// scheduler state, assignment, lease, or recovery verdict.
type AdmittedRun struct {
	Sequence            int64
	EventID             string
	RunID               string
	InventoryGeneration int64
	InputDigest         string
	PlanDigest          string
	SpecDigest          string
	ActorID             string
	Reason              string
	AdmittedAt          time.Time
	Payload             json.RawMessage
	PayloadSHA256       string
}

// RunAdmissionResult distinguishes a new commit from an exact idempotent
// retry of an already committed admission.
type RunAdmissionResult struct {
	Run     AdmittedRun
	Created bool
}

type runAdmissionOptions struct {
	now   func() time.Time
	fault func(string)
}

type canonicalAdmittedRunInput struct {
	runID         string
	inputDigest   string
	planDigest    string
	specDigest    string
	payload       []byte
	payloadDigest string
}

type runAdmissionEventEnvelope struct {
	DatabaseID          string `json:"database_id"`
	Sequence            int64  `json:"sequence"`
	RunID               string `json:"run_id"`
	InventoryGeneration int64  `json:"inventory_generation"`
	InputDigest         string `json:"input_digest"`
	PlanDigest          string `json:"plan_digest"`
	SpecDigest          string `json:"spec_digest"`
	ActorID             string `json:"actor_id"`
	Reason              string `json:"reason"`
	AdmittedAt          string `json:"admitted_at"`
	PayloadSHA256       string `json:"payload_sha256"`
}

type runAdmissionState struct {
	lastSequence   int64
	lastAdmittedAt time.Time
}

// AdmitRun atomically binds one planner-proven run to the exact current
// inventory generation before any execution side effect. Exact retries return
// the original record; conflicting reuse fails closed.
func (s *Store) AdmitRun(
	ctx context.Context,
	expectedInventoryGeneration int64,
	actorID string,
	reason string,
	input AdmittedRunInput,
) (RunAdmissionResult, error) {
	return s.admitRun(ctx, expectedInventoryGeneration, actorID, reason, input, runAdmissionOptions{now: time.Now})
}

func (s *Store) admitRun(
	ctx context.Context,
	expectedInventoryGeneration int64,
	actorID string,
	reason string,
	input AdmittedRunInput,
	options runAdmissionOptions,
) (RunAdmissionResult, error) {
	if ctx == nil {
		return RunAdmissionResult{}, fmt.Errorf("controller run admission context is required")
	}
	if err := ctx.Err(); err != nil {
		return RunAdmissionResult{}, err
	}
	if expectedInventoryGeneration < 1 {
		return RunAdmissionResult{}, fmt.Errorf("expected inventory generation must be positive")
	}
	if options.now == nil {
		return RunAdmissionResult{}, fmt.Errorf("controller run admission clock is required")
	}
	if err := validateInventoryID("actor_id", actorID); err != nil {
		return RunAdmissionResult{}, err
	}
	if reason == "" || strings.TrimSpace(reason) != reason {
		return RunAdmissionResult{}, fmt.Errorf("run admission reason is required without surrounding whitespace")
	}
	if err := validateInventoryText("reason", reason, maxInventoryReasonBytes); err != nil {
		return RunAdmissionResult{}, err
	}
	canonical, err := canonicalizeAdmittedRunInput(input)
	if err != nil {
		return RunAdmissionResult{}, err
	}

	var result RunAdmissionResult
	err = s.withDatabase(func(database *sql.DB) error {
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck

		metadata, err := validateSchemaMetadata(ctx, tx, currentSchema)
		if err != nil {
			return err
		}
		existing, found, err := loadAdmittedRunByID(ctx, tx, metadata.databaseID, canonical.runID)
		if err != nil {
			return err
		}
		if found {
			if !sameRunAdmission(existing, expectedInventoryGeneration, actorID, reason, canonical) {
				return fmt.Errorf("%w: run_id %q is already admitted with different input", ErrRunAdmissionConflict, canonical.runID)
			}
			result = RunAdmissionResult{Run: existing}
			return nil
		}

		inventory, err := loadInventorySnapshot(ctx, tx)
		if err != nil {
			return err
		}
		if inventory.Generation != expectedInventoryGeneration {
			return fmt.Errorf(
				"%w: expected %d, current %d",
				ErrInventoryConflict,
				expectedInventoryGeneration,
				inventory.Generation,
			)
		}
		var inventoryOccurredAtRaw string
		if err := tx.QueryRowContext(ctx, `
SELECT occurred_at
FROM controller_inventory_audit
WHERE generation = ?
`, expectedInventoryGeneration).Scan(&inventoryOccurredAtRaw); err != nil {
			return fmt.Errorf("%w: inventory audit generation is missing", ErrRunAdmissionCorrupt)
		}
		inventoryOccurredAt, err := parseCanonicalTime(inventoryOccurredAtRaw)
		if err != nil {
			return fmt.Errorf("%w: inventory audit time is invalid", ErrRunAdmissionCorrupt)
		}
		state, err := loadRunAdmissionState(ctx, tx)
		if err != nil {
			return err
		}
		if state.lastSequence == math.MaxInt64 {
			return fmt.Errorf("controller run admission sequence is exhausted")
		}
		admittedAt := options.now().UTC()
		if admittedAt.IsZero() {
			return fmt.Errorf("controller run admission time is required")
		}
		if admittedAt.Before(metadata.createdAt) || admittedAt.Before(inventoryOccurredAt) {
			return fmt.Errorf("controller run admission time precedes durable inventory state")
		}
		if state.lastSequence > 0 && admittedAt.Before(state.lastAdmittedAt) {
			return fmt.Errorf("controller run admission time precedes the previous admission")
		}
		sequence := state.lastSequence + 1
		admittedAtRaw := admittedAt.Format(time.RFC3339Nano)
		eventPayload, err := json.Marshal(runAdmissionEventEnvelope{
			DatabaseID:          metadata.databaseID,
			Sequence:            sequence,
			RunID:               canonical.runID,
			InventoryGeneration: expectedInventoryGeneration,
			InputDigest:         canonical.inputDigest,
			PlanDigest:          canonical.planDigest,
			SpecDigest:          canonical.specDigest,
			ActorID:             actorID,
			Reason:              reason,
			AdmittedAt:          admittedAtRaw,
			PayloadSHA256:       canonical.payloadDigest,
		})
		if err != nil {
			return err
		}
		eventID := sha256Hex(eventPayload)
		if _, err := tx.ExecContext(ctx, `
INSERT INTO controller_admitted_runs (
    sequence,
    event_id,
    run_id,
    inventory_generation,
    input_digest,
    plan_digest,
    spec_digest,
    actor_id,
    reason,
    admitted_at,
    payload,
    payload_sha256
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, sequence, eventID, canonical.runID, expectedInventoryGeneration,
			canonical.inputDigest, canonical.planDigest, canonical.specDigest,
			actorID, reason, admittedAtRaw, canonical.payload, canonical.payloadDigest); err != nil {
			return err
		}
		updated, err := tx.ExecContext(ctx, `
UPDATE controller_run_admission_state
SET last_sequence = ?, last_admitted_at = ?
WHERE singleton = 1 AND last_sequence = ?
`, sequence, admittedAtRaw, state.lastSequence)
		if err != nil {
			return err
		}
		rows, err := updated.RowsAffected()
		if err != nil {
			return err
		}
		if rows != 1 {
			return fmt.Errorf("%w: admission sequence changed during commit", ErrRunAdmissionConflict)
		}
		if options.fault != nil {
			options.fault("before-commit")
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if options.fault != nil {
			options.fault("after-commit")
		}
		result = RunAdmissionResult{
			Created: true,
			Run: AdmittedRun{
				Sequence:            sequence,
				EventID:             eventID,
				RunID:               canonical.runID,
				InventoryGeneration: expectedInventoryGeneration,
				InputDigest:         canonical.inputDigest,
				PlanDigest:          canonical.planDigest,
				SpecDigest:          canonical.specDigest,
				ActorID:             actorID,
				Reason:              reason,
				AdmittedAt:          admittedAt,
				Payload:             append(json.RawMessage(nil), canonical.payload...),
				PayloadSHA256:       canonical.payloadDigest,
			},
		}
		return nil
	})
	if err != nil {
		return RunAdmissionResult{}, fmt.Errorf("admit controller run: %w", err)
	}
	return result, nil
}

// AdmittedRun returns one immutable admission by planned run identity.
func (s *Store) AdmittedRun(ctx context.Context, runID string) (AdmittedRun, bool, error) {
	if ctx == nil {
		return AdmittedRun{}, false, fmt.Errorf("controller run admission context is required")
	}
	if !plannedRunIDPattern.MatchString(runID) {
		return AdmittedRun{}, false, fmt.Errorf("invalid planned run id %q", runID)
	}
	var result AdmittedRun
	var found bool
	err := s.withDatabase(func(database *sql.DB) error {
		metadata, err := validateSchemaMetadata(ctx, database, currentSchema)
		if err != nil {
			return err
		}
		result, found, err = loadAdmittedRunByID(ctx, database, metadata.databaseID, runID)
		return err
	})
	if err != nil {
		return AdmittedRun{}, false, fmt.Errorf("read admitted controller run: %w", err)
	}
	return result, found, nil
}

// AdmittedRuns lists immutable admissions after one sequence in commit order.
func (s *Store) AdmittedRuns(ctx context.Context, afterSequence int64, limit int) ([]AdmittedRun, error) {
	if ctx == nil {
		return nil, fmt.Errorf("controller run admission context is required")
	}
	if afterSequence < 0 {
		return nil, fmt.Errorf("run admission sequence must not be negative")
	}
	if limit < 1 || limit > maxAdmittedRunListLimit {
		return nil, fmt.Errorf("run admission limit must be between 1 and %d", maxAdmittedRunListLimit)
	}
	var result []AdmittedRun
	err := s.withDatabase(func(database *sql.DB) error {
		metadata, err := validateSchemaMetadata(ctx, database, currentSchema)
		if err != nil {
			return err
		}
		rows, err := database.QueryContext(ctx, `
SELECT
    sequence,
    event_id,
    run_id,
    inventory_generation,
    input_digest,
    plan_digest,
    spec_digest,
    actor_id,
    reason,
    admitted_at,
    payload,
    payload_sha256
FROM controller_admitted_runs
WHERE sequence > ?
ORDER BY sequence
LIMIT ?
`, afterSequence, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			record, err := scanAdmittedRun(rows)
			if err != nil {
				return err
			}
			if err := validateAdmittedRun(metadata.databaseID, record); err != nil {
				return err
			}
			result = append(result, record)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("list admitted controller runs: %w", err)
	}
	return result, nil
}

func canonicalizeAdmittedRunInput(input AdmittedRunInput) (canonicalAdmittedRunInput, error) {
	if !plannedRunIDPattern.MatchString(input.RunID) {
		return canonicalAdmittedRunInput{}, fmt.Errorf("invalid planned run id %q", input.RunID)
	}
	for _, digest := range []struct {
		field string
		value string
	}{
		{field: "input_digest", value: input.InputDigest},
		{field: "plan_digest", value: input.PlanDigest},
		{field: "spec_digest", value: input.SpecDigest},
	} {
		if !validRunDigest(digest.value) {
			return canonicalAdmittedRunInput{}, fmt.Errorf("%s must be a sha256 digest", digest.field)
		}
	}
	payload, digest, err := canonicalRunPayload(input.Payload)
	if err != nil {
		return canonicalAdmittedRunInput{}, err
	}
	return canonicalAdmittedRunInput{
		runID:         input.RunID,
		inputDigest:   input.InputDigest,
		planDigest:    input.PlanDigest,
		specDigest:    input.SpecDigest,
		payload:       payload,
		payloadDigest: digest,
	}, nil
}

func canonicalRunPayload(payload []byte) ([]byte, string, error) {
	if len(payload) == 0 {
		return nil, "", fmt.Errorf("planned run payload is required")
	}
	if len(payload) > maxAdmittedRunPayloadBytes {
		return nil, "", fmt.Errorf("planned run payload exceeds %d bytes", maxAdmittedRunPayloadBytes)
	}
	var value any
	if err := jsonutil.DecodeOne(payload, &value); err != nil {
		return nil, "", fmt.Errorf("parse planned run payload: %w", err)
	}
	object, ok := value.(map[string]any)
	if !ok || object == nil {
		return nil, "", fmt.Errorf("planned run payload must be a JSON object")
	}
	canonical, err := json.Marshal(object)
	if err != nil {
		return nil, "", fmt.Errorf("encode canonical planned run payload: %w", err)
	}
	if len(canonical) > maxAdmittedRunPayloadBytes {
		return nil, "", fmt.Errorf("canonical planned run payload exceeds %d bytes", maxAdmittedRunPayloadBytes)
	}
	return canonical, sha256Hex(canonical), nil
}

func loadAdmittedRunByID(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	runID string,
) (AdmittedRun, bool, error) {
	row := queryer.QueryRowContext(ctx, `
SELECT
    sequence,
    event_id,
    run_id,
    inventory_generation,
    input_digest,
    plan_digest,
    spec_digest,
    actor_id,
    reason,
    admitted_at,
    payload,
    payload_sha256
FROM controller_admitted_runs
WHERE run_id = ?
`, runID)
	record, err := scanAdmittedRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return AdmittedRun{}, false, nil
	}
	if err != nil {
		return AdmittedRun{}, false, err
	}
	if err := validateAdmittedRun(databaseID, record); err != nil {
		return AdmittedRun{}, false, err
	}
	return record, true, nil
}

func scanAdmittedRun(scanner interface {
	Scan(...any) error
}) (AdmittedRun, error) {
	var record AdmittedRun
	var admittedAt string
	var payload []byte
	if err := scanner.Scan(
		&record.Sequence,
		&record.EventID,
		&record.RunID,
		&record.InventoryGeneration,
		&record.InputDigest,
		&record.PlanDigest,
		&record.SpecDigest,
		&record.ActorID,
		&record.Reason,
		&admittedAt,
		&payload,
		&record.PayloadSHA256,
	); err != nil {
		return AdmittedRun{}, err
	}
	parsed, err := parseCanonicalTime(admittedAt)
	if err != nil {
		return AdmittedRun{}, fmt.Errorf("%w: invalid admission time", ErrRunAdmissionCorrupt)
	}
	record.AdmittedAt = parsed
	record.Payload = append(json.RawMessage(nil), payload...)
	return record, nil
}

func validateAdmittedRun(databaseID string, record AdmittedRun) error {
	if record.Sequence < 1 || !plannedRunIDPattern.MatchString(record.RunID) || record.InventoryGeneration < 1 {
		return fmt.Errorf("%w: invalid admitted run identity", ErrRunAdmissionCorrupt)
	}
	if !validRawSHA256(record.EventID) || !validRunDigest(record.InputDigest) ||
		!validRunDigest(record.PlanDigest) || !validRunDigest(record.SpecDigest) {
		return fmt.Errorf("%w: invalid admitted run digest", ErrRunAdmissionCorrupt)
	}
	if err := validateInventoryID("actor_id", record.ActorID); err != nil {
		return fmt.Errorf("%w: invalid admitted run actor", ErrRunAdmissionCorrupt)
	}
	if record.Reason == "" || strings.TrimSpace(record.Reason) != record.Reason {
		return fmt.Errorf("%w: invalid admitted run reason", ErrRunAdmissionCorrupt)
	}
	if err := validateInventoryText("reason", record.Reason, maxInventoryReasonBytes); err != nil {
		return fmt.Errorf("%w: invalid admitted run reason", ErrRunAdmissionCorrupt)
	}
	canonical, digest, err := canonicalRunPayload(record.Payload)
	if err != nil || !bytes.Equal(canonical, record.Payload) || digest != record.PayloadSHA256 {
		return fmt.Errorf("%w: non-canonical or mismatched admitted run payload", ErrRunAdmissionCorrupt)
	}
	payload, err := json.Marshal(runAdmissionEventEnvelope{
		DatabaseID:          databaseID,
		Sequence:            record.Sequence,
		RunID:               record.RunID,
		InventoryGeneration: record.InventoryGeneration,
		InputDigest:         record.InputDigest,
		PlanDigest:          record.PlanDigest,
		SpecDigest:          record.SpecDigest,
		ActorID:             record.ActorID,
		Reason:              record.Reason,
		AdmittedAt:          record.AdmittedAt.Format(time.RFC3339Nano),
		PayloadSHA256:       record.PayloadSHA256,
	})
	if err != nil || sha256Hex(payload) != record.EventID {
		return fmt.Errorf("%w: admitted run event identity mismatch", ErrRunAdmissionCorrupt)
	}
	return nil
}

func sameRunAdmission(
	existing AdmittedRun,
	expectedInventoryGeneration int64,
	actorID string,
	reason string,
	input canonicalAdmittedRunInput,
) bool {
	return existing.RunID == input.runID &&
		existing.InventoryGeneration == expectedInventoryGeneration &&
		existing.InputDigest == input.inputDigest &&
		existing.PlanDigest == input.planDigest &&
		existing.SpecDigest == input.specDigest &&
		existing.ActorID == actorID &&
		existing.Reason == reason &&
		existing.PayloadSHA256 == input.payloadDigest &&
		bytes.Equal(existing.Payload, input.payload)
}

func loadRunAdmissionState(ctx context.Context, queryer schemaQueryer) (runAdmissionState, error) {
	var state runAdmissionState
	var admittedAt sql.NullString
	if err := queryer.QueryRowContext(ctx, `
SELECT last_sequence, last_admitted_at
FROM controller_run_admission_state
WHERE singleton = 1
`).Scan(&state.lastSequence, &admittedAt); err != nil {
		return runAdmissionState{}, fmt.Errorf("%w: read admission state: %v", ErrRunAdmissionCorrupt, err)
	}
	if state.lastSequence < 0 || (state.lastSequence == 0 && admittedAt.Valid) ||
		(state.lastSequence > 0 && !admittedAt.Valid) {
		return runAdmissionState{}, fmt.Errorf("%w: invalid admission sequence state", ErrRunAdmissionCorrupt)
	}
	if admittedAt.Valid {
		parsed, err := parseCanonicalTime(admittedAt.String)
		if err != nil {
			return runAdmissionState{}, fmt.Errorf("%w: invalid admission state time", ErrRunAdmissionCorrupt)
		}
		state.lastAdmittedAt = parsed
	}
	return state, nil
}

func verifyAdmittedRuns(ctx context.Context, queryer schemaQueryer, schemaVersion int) error {
	if schemaVersion < 3 || schemaVersion > currentSchema {
		return fmt.Errorf("%w: run admission is unavailable in schema version %d", ErrUnsupportedSchema, schemaVersion)
	}
	metadata, err := validateSchemaMetadata(ctx, queryer, schemaVersion)
	if err != nil {
		return err
	}
	state, err := loadRunAdmissionState(ctx, queryer)
	if err != nil {
		return err
	}
	rows, err := queryer.QueryContext(ctx, `
SELECT
    r.sequence,
    r.event_id,
    r.run_id,
    r.inventory_generation,
    r.input_digest,
    r.plan_digest,
    r.spec_digest,
    r.actor_id,
    r.reason,
    r.admitted_at,
    r.payload,
    r.payload_sha256,
    a.occurred_at
FROM controller_admitted_runs AS r
LEFT JOIN controller_inventory_audit AS a
  ON a.generation = r.inventory_generation
ORDER BY r.sequence
`)
	if err != nil {
		return err
	}
	defer rows.Close()

	var count int64
	var lastAdmittedAt time.Time
	for rows.Next() {
		var record AdmittedRun
		var admittedAtRaw string
		var inventoryOccurredAtRaw sql.NullString
		var payload []byte
		if err := rows.Scan(
			&record.Sequence,
			&record.EventID,
			&record.RunID,
			&record.InventoryGeneration,
			&record.InputDigest,
			&record.PlanDigest,
			&record.SpecDigest,
			&record.ActorID,
			&record.Reason,
			&admittedAtRaw,
			&payload,
			&record.PayloadSHA256,
			&inventoryOccurredAtRaw,
		); err != nil {
			return err
		}
		count++
		if record.Sequence != count {
			return fmt.Errorf("%w: admission sequences are not contiguous", ErrRunAdmissionCorrupt)
		}
		record.AdmittedAt, err = parseCanonicalTime(admittedAtRaw)
		if err != nil {
			return fmt.Errorf("%w: invalid admission time", ErrRunAdmissionCorrupt)
		}
		record.Payload = append(json.RawMessage(nil), payload...)
		if err := validateAdmittedRun(metadata.databaseID, record); err != nil {
			return err
		}
		if !inventoryOccurredAtRaw.Valid {
			return fmt.Errorf("%w: admission references missing inventory generation", ErrRunAdmissionCorrupt)
		}
		inventoryOccurredAt, err := parseCanonicalTime(inventoryOccurredAtRaw.String)
		if err != nil || record.AdmittedAt.Before(inventoryOccurredAt) {
			return fmt.Errorf("%w: admission predates its inventory generation", ErrRunAdmissionCorrupt)
		}
		if record.AdmittedAt.Before(metadata.createdAt) ||
			(count > 1 && record.AdmittedAt.Before(lastAdmittedAt)) {
			return fmt.Errorf("%w: admission times are not monotonic", ErrRunAdmissionCorrupt)
		}
		lastAdmittedAt = record.AdmittedAt
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count != state.lastSequence {
		return fmt.Errorf(
			"%w: admission state sequence %d has %d records",
			ErrRunAdmissionCorrupt,
			state.lastSequence,
			count,
		)
	}
	if count == 0 && !state.lastAdmittedAt.IsZero() {
		return fmt.Errorf("%w: empty admission state has a timestamp", ErrRunAdmissionCorrupt)
	}
	if count > 0 && !state.lastAdmittedAt.Equal(lastAdmittedAt) {
		return fmt.Errorf("%w: admission state time does not match the latest record", ErrRunAdmissionCorrupt)
	}
	return nil
}

func validRunDigest(value string) bool {
	return validInventoryRevision(value)
}

func validRawSHA256(value string) bool {
	if len(value) != sha256.Size*2 || value != strings.ToLower(value) {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size
}
