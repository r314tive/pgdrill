package controllerstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	claimStreamEventSchema       = "pgdrill.controller-claim-stream-event/v1"
	maxClaimStreamEnrollments    = 10_000
	maxClaimStreamEventListLimit = 1000
)

var (
	// ErrClaimStreamConflict identifies reuse of a stream identity with a
	// different executor or assignment epoch.
	ErrClaimStreamConflict = errors.New("controller claim stream enrollment conflict")
	// ErrClaimStreamNotEnrolled identifies a stream that has no enrollment in
	// the requested assignment epoch.
	ErrClaimStreamNotEnrolled = errors.New("controller claim stream is not enrolled")
	// ErrClaimStreamRevoked identifies an enrollment that cannot be activated
	// again in the same assignment epoch.
	ErrClaimStreamRevoked = errors.New("controller claim stream enrollment is revoked")
	// ErrClaimStreamEpochMismatch identifies a request bound to a controller
	// assignment epoch other than the current one.
	ErrClaimStreamEpochMismatch = errors.New("controller claim stream assignment epoch mismatch")
	// ErrClaimStreamSequence identifies a request whose position regresses or
	// skips the next accepted sequence in one enrolled stream and epoch.
	ErrClaimStreamSequence = errors.New("controller claim stream sequence is not next")
	// ErrClaimStreamRequired identifies a legacy request that cannot exercise
	// new queue authority without durable stream coordinates.
	ErrClaimStreamRequired = errors.New("controller claim stream coordinates are required")
	// ErrClaimStreamCorrupt identifies enrollment state whose sequence, event,
	// lineage, or materialized status invariants do not agree.
	ErrClaimStreamCorrupt = errors.New("controller claim stream enrollment is corrupt")
)

// ClaimStreamStatus is the durable state of one executor stream enrollment.
type ClaimStreamStatus string

const (
	ClaimStreamActive  ClaimStreamStatus = "active"
	ClaimStreamRevoked ClaimStreamStatus = "revoked"
)

// ClaimStreamEventKind identifies one immutable enrollment transition.
type ClaimStreamEventKind string

const (
	ClaimStreamEnrolledEvent ClaimStreamEventKind = "enrolled"
	ClaimStreamRevokedEvent  ClaimStreamEventKind = "revoked"
)

// ClaimStreamIdentity binds an executor-local durable stream to one controller
// assignment lineage. The transport must authenticate ExecutorID separately;
// this value alone is not an authentication credential.
type ClaimStreamIdentity struct {
	StreamID        string
	ExecutorID      string
	AssignmentEpoch string
}

// Validate checks the canonical claim-stream identity.
func (i ClaimStreamIdentity) Validate() error {
	if !validLowerHex(i.StreamID, databaseIdentityLen) {
		return fmt.Errorf("claim stream identity must be 32 lowercase hexadecimal characters")
	}
	if err := validateInventoryID("executor_id", i.ExecutorID); err != nil {
		return err
	}
	if !validRawSHA256(i.AssignmentEpoch) {
		return fmt.Errorf("claim stream assignment epoch must be 64 lowercase hexadecimal characters")
	}
	return nil
}

// ClaimStreamEvent is one immutable operator action in the enrollment ledger.
type ClaimStreamEvent struct {
	Sequence   int64
	EventID    string
	Identity   ClaimStreamIdentity
	Kind       ClaimStreamEventKind
	ActorID    string
	Reason     string
	OccurredAt time.Time
}

// ClaimStreamEnrollment is the materialized status derived from immutable
// enrollment events for one stream and assignment epoch.
type ClaimStreamEnrollment struct {
	DatabaseID string
	Identity   ClaimStreamIdentity
	Status     ClaimStreamStatus
	Enrolled   ClaimStreamEvent
	Revoked    *ClaimStreamEvent
}

// ClaimStreamMutationResult distinguishes a committed event from an exact
// idempotent retry of the already materialized state.
type ClaimStreamMutationResult struct {
	Enrollment ClaimStreamEnrollment
	Created    bool
}

type claimStreamMutationOptions struct {
	now   func() time.Time
	fault func(string)
}

type claimStreamEventState struct {
	lastSequence   int64
	lastOccurredAt time.Time
}

type claimStreamQueryer interface {
	schemaQueryer
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

type claimStreamEventEnvelope struct {
	SchemaVersion   string `json:"schema_version"`
	DatabaseID      string `json:"database_id"`
	Sequence        int64  `json:"sequence"`
	StreamID        string `json:"stream_id"`
	ExecutorID      string `json:"executor_id"`
	AssignmentEpoch string `json:"assignment_epoch"`
	Kind            string `json:"kind"`
	ActorID         string `json:"actor_id"`
	Reason          string `json:"reason"`
	OccurredAt      string `json:"occurred_at"`
}

// EnrollClaimStream records explicit operator approval for one executor stream
// in the current assignment epoch. New sequenced claims require this state,
// but it does not authenticate a remote peer.
func (s *Store) EnrollClaimStream(
	ctx context.Context,
	actorID string,
	reason string,
	identity ClaimStreamIdentity,
) (ClaimStreamMutationResult, error) {
	return s.enrollClaimStream(ctx, actorID, reason, identity, claimStreamMutationOptions{now: time.Now})
}

func (s *Store) enrollClaimStream(
	ctx context.Context,
	actorID string,
	reason string,
	identity ClaimStreamIdentity,
	options claimStreamMutationOptions,
) (ClaimStreamMutationResult, error) {
	if err := validateClaimStreamMutation(ctx, actorID, reason, identity, options); err != nil {
		return ClaimStreamMutationResult{}, err
	}

	var result ClaimStreamMutationResult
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
		epoch, err := currentAssignmentEpoch(ctx, tx, metadata)
		if err != nil {
			return err
		}
		if identity.AssignmentEpoch != epoch.EpochID {
			return fmt.Errorf(
				"%w: request %s, current %s",
				ErrClaimStreamEpochMismatch,
				identity.AssignmentEpoch,
				epoch.EpochID,
			)
		}
		if err := requireAssignmentAllowed(ctx, tx); err != nil {
			return err
		}

		existing, found, err := loadClaimStreamEnrollment(ctx, tx, metadata.databaseID, identity)
		if err != nil {
			return err
		}
		if found {
			if existing.Identity.ExecutorID != identity.ExecutorID {
				return fmt.Errorf("%w: stream is bound to another executor", ErrClaimStreamConflict)
			}
			if existing.Status == ClaimStreamRevoked {
				return fmt.Errorf("%w: stream %s", ErrClaimStreamRevoked, identity.StreamID)
			}
			result.Enrollment = existing
			return nil
		}

		boundExecutor, bound, err := claimStreamExecutorBinding(ctx, tx, identity.StreamID)
		if err != nil {
			return err
		}
		if bound && boundExecutor != identity.ExecutorID {
			return fmt.Errorf("%w: stream is bound to executor %q", ErrClaimStreamConflict, boundExecutor)
		}
		var enrollmentCount int64
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM controller_claim_streams`).Scan(&enrollmentCount); err != nil {
			return err
		}
		if enrollmentCount >= maxClaimStreamEnrollments {
			return fmt.Errorf("controller claim stream enrollment limit %d reached", maxClaimStreamEnrollments)
		}

		event, state, err := newClaimStreamEvent(
			ctx, tx, metadata, identity, ClaimStreamEnrolledEvent, actorID, reason, options.now,
		)
		if err != nil {
			return err
		}
		if event.OccurredAt.Before(epoch.ActivatedAt) {
			return fmt.Errorf("claim stream enrollment time precedes the current assignment epoch")
		}
		if err := insertClaimStreamEvent(ctx, tx, event); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO controller_claim_streams (
    stream_id,
    executor_id,
    assignment_epoch,
    status,
    enrolled_event_sequence,
    revoked_event_sequence
) VALUES (?, ?, ?, ?, ?, NULL)
`, identity.StreamID, identity.ExecutorID, identity.AssignmentEpoch,
			string(ClaimStreamActive), event.Sequence); err != nil {
			return err
		}
		if err := advanceClaimStreamEventState(ctx, tx, state, event); err != nil {
			return err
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
		result = ClaimStreamMutationResult{
			Created: true,
			Enrollment: ClaimStreamEnrollment{
				DatabaseID: metadata.databaseID,
				Identity:   identity,
				Status:     ClaimStreamActive,
				Enrolled:   event,
			},
		}
		return nil
	})
	if err != nil {
		return ClaimStreamMutationResult{}, fmt.Errorf("enroll controller claim stream: %w", err)
	}
	return result, nil
}

// RevokeClaimStream permanently disables one enrollment in the current
// assignment epoch. A later controller epoch requires a new explicit
// enrollment; revocation does not terminate already issued leases.
func (s *Store) RevokeClaimStream(
	ctx context.Context,
	actorID string,
	reason string,
	identity ClaimStreamIdentity,
) (ClaimStreamMutationResult, error) {
	return s.revokeClaimStream(ctx, actorID, reason, identity, claimStreamMutationOptions{now: time.Now})
}

func (s *Store) revokeClaimStream(
	ctx context.Context,
	actorID string,
	reason string,
	identity ClaimStreamIdentity,
	options claimStreamMutationOptions,
) (ClaimStreamMutationResult, error) {
	if err := validateClaimStreamMutation(ctx, actorID, reason, identity, options); err != nil {
		return ClaimStreamMutationResult{}, err
	}

	var result ClaimStreamMutationResult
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
		epoch, err := currentAssignmentEpoch(ctx, tx, metadata)
		if err != nil {
			return err
		}
		if identity.AssignmentEpoch != epoch.EpochID {
			return fmt.Errorf(
				"%w: request %s, current %s",
				ErrClaimStreamEpochMismatch,
				identity.AssignmentEpoch,
				epoch.EpochID,
			)
		}
		existing, found, err := loadClaimStreamEnrollment(ctx, tx, metadata.databaseID, identity)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: stream %s", ErrClaimStreamNotEnrolled, identity.StreamID)
		}
		if existing.Identity.ExecutorID != identity.ExecutorID {
			return fmt.Errorf("%w: stream is bound to another executor", ErrClaimStreamConflict)
		}
		if existing.Status == ClaimStreamRevoked {
			result.Enrollment = existing
			return nil
		}

		event, state, err := newClaimStreamEvent(
			ctx, tx, metadata, identity, ClaimStreamRevokedEvent, actorID, reason, options.now,
		)
		if err != nil {
			return err
		}
		if event.OccurredAt.Before(existing.Enrolled.OccurredAt) {
			return fmt.Errorf("claim stream revocation time precedes enrollment")
		}
		if err := insertClaimStreamEvent(ctx, tx, event); err != nil {
			return err
		}
		updated, err := tx.ExecContext(ctx, `
UPDATE controller_claim_streams
SET status = ?, revoked_event_sequence = ?
WHERE stream_id = ? AND assignment_epoch = ? AND status = ?
`, string(ClaimStreamRevoked), event.Sequence, identity.StreamID,
			identity.AssignmentEpoch, string(ClaimStreamActive))
		if err != nil {
			return err
		}
		rows, err := updated.RowsAffected()
		if err != nil {
			return err
		}
		if rows != 1 {
			return fmt.Errorf("%w: enrollment status changed during revocation", ErrClaimStreamConflict)
		}
		if err := advanceClaimStreamEventState(ctx, tx, state, event); err != nil {
			return err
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
		result = ClaimStreamMutationResult{
			Created: true,
			Enrollment: ClaimStreamEnrollment{
				DatabaseID: metadata.databaseID,
				Identity:   identity,
				Status:     ClaimStreamRevoked,
				Enrolled:   existing.Enrolled,
				Revoked:    &event,
			},
		}
		return nil
	})
	if err != nil {
		return ClaimStreamMutationResult{}, fmt.Errorf("revoke controller claim stream: %w", err)
	}
	return result, nil
}

// ClaimStreamEnrollment returns enrollment state for an exact stream and
// assignment epoch, including historical epochs.
func (s *Store) ClaimStreamEnrollment(
	ctx context.Context,
	identity ClaimStreamIdentity,
) (ClaimStreamEnrollment, bool, error) {
	if ctx == nil {
		return ClaimStreamEnrollment{}, false, fmt.Errorf("controller claim stream context is required")
	}
	if err := ctx.Err(); err != nil {
		return ClaimStreamEnrollment{}, false, err
	}
	if err := identity.Validate(); err != nil {
		return ClaimStreamEnrollment{}, false, err
	}
	var result ClaimStreamEnrollment
	var found bool
	err := s.withDatabase(func(database *sql.DB) error {
		metadata, err := validateSchemaMetadata(ctx, database, currentSchema)
		if err != nil {
			return err
		}
		result, found, err = loadClaimStreamEnrollment(ctx, database, metadata.databaseID, identity)
		if err == nil && found && result.Identity.ExecutorID != identity.ExecutorID {
			return fmt.Errorf("%w: stream is bound to another executor", ErrClaimStreamConflict)
		}
		return err
	})
	if err != nil {
		return ClaimStreamEnrollment{}, false, fmt.Errorf("read controller claim stream enrollment: %w", err)
	}
	return result, found, nil
}

// ClaimStreamEvents lists immutable enrollment events after one global
// sequence in commit order.
func (s *Store) ClaimStreamEvents(
	ctx context.Context,
	afterSequence int64,
	limit int,
) ([]ClaimStreamEvent, error) {
	if ctx == nil {
		return nil, fmt.Errorf("controller claim stream context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if afterSequence < 0 {
		return nil, fmt.Errorf("claim stream event sequence must not be negative")
	}
	if limit < 1 || limit > maxClaimStreamEventListLimit {
		return nil, fmt.Errorf("claim stream event limit must be between 1 and %d", maxClaimStreamEventListLimit)
	}

	var result []ClaimStreamEvent
	err := s.withDatabase(func(database *sql.DB) error {
		metadata, err := validateSchemaMetadata(ctx, database, currentSchema)
		if err != nil {
			return err
		}
		rows, err := database.QueryContext(ctx, `
SELECT sequence, event_id, stream_id, executor_id, assignment_epoch,
       kind, actor_id, reason, occurred_at
FROM controller_claim_stream_events
WHERE sequence > ?
ORDER BY sequence
LIMIT ?
`, afterSequence, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			event, err := scanClaimStreamEvent(rows)
			if err != nil {
				return err
			}
			if err := validateClaimStreamEvent(metadata.databaseID, event); err != nil {
				return err
			}
			result = append(result, event)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("list controller claim stream events: %w", err)
	}
	return result, nil
}

func validateClaimStreamMutation(
	ctx context.Context,
	actorID string,
	reason string,
	identity ClaimStreamIdentity,
	options claimStreamMutationOptions,
) error {
	if ctx == nil {
		return fmt.Errorf("controller claim stream context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if options.now == nil {
		return fmt.Errorf("controller claim stream clock is required")
	}
	if err := identity.Validate(); err != nil {
		return err
	}
	if err := validateInventoryID("actor_id", actorID); err != nil {
		return err
	}
	if reason == "" || strings.TrimSpace(reason) != reason {
		return fmt.Errorf("claim stream reason is required without surrounding whitespace")
	}
	return validateInventoryText("reason", reason, maxInventoryReasonBytes)
}

func newClaimStreamEvent(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
	identity ClaimStreamIdentity,
	kind ClaimStreamEventKind,
	actorID string,
	reason string,
	now func() time.Time,
) (ClaimStreamEvent, claimStreamEventState, error) {
	state, err := loadClaimStreamEventState(ctx, queryer)
	if err != nil {
		return ClaimStreamEvent{}, claimStreamEventState{}, err
	}
	if state.lastSequence == math.MaxInt64 {
		return ClaimStreamEvent{}, claimStreamEventState{}, fmt.Errorf("controller claim stream event sequence is exhausted")
	}
	occurredAt := now().UTC()
	if occurredAt.IsZero() || occurredAt.Before(metadata.createdAt) ||
		(state.lastSequence > 0 && occurredAt.Before(state.lastOccurredAt)) {
		return ClaimStreamEvent{}, claimStreamEventState{}, fmt.Errorf("controller claim stream event time precedes durable state")
	}
	event := ClaimStreamEvent{
		Sequence:   state.lastSequence + 1,
		Identity:   identity,
		Kind:       kind,
		ActorID:    actorID,
		Reason:     reason,
		OccurredAt: occurredAt,
	}
	event.EventID, err = claimStreamEventIdentity(metadata.databaseID, event)
	if err != nil {
		return ClaimStreamEvent{}, claimStreamEventState{}, err
	}
	return event, state, nil
}

func insertClaimStreamEvent(ctx context.Context, queryer claimStreamQueryer, event ClaimStreamEvent) error {
	_, err := queryer.ExecContext(ctx, `
INSERT INTO controller_claim_stream_events (
    sequence, event_id, stream_id, executor_id, assignment_epoch,
    kind, actor_id, reason, occurred_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
`, event.Sequence, event.EventID, event.Identity.StreamID, event.Identity.ExecutorID,
		event.Identity.AssignmentEpoch, string(event.Kind), event.ActorID,
		event.Reason, event.OccurredAt.Format(time.RFC3339Nano))
	return err
}

func advanceClaimStreamEventState(
	ctx context.Context,
	queryer claimStreamQueryer,
	previous claimStreamEventState,
	event ClaimStreamEvent,
) error {
	updated, err := queryer.ExecContext(ctx, `
UPDATE controller_claim_stream_event_state
SET last_sequence = ?, last_occurred_at = ?
WHERE singleton = 1 AND last_sequence = ?
`, event.Sequence, event.OccurredAt.Format(time.RFC3339Nano), previous.lastSequence)
	if err != nil {
		return err
	}
	rows, err := updated.RowsAffected()
	if err != nil {
		return err
	}
	if rows != 1 {
		return fmt.Errorf("%w: event sequence changed during commit", ErrClaimStreamConflict)
	}
	return nil
}

func loadClaimStreamEventState(ctx context.Context, queryer schemaQueryer) (claimStreamEventState, error) {
	var state claimStreamEventState
	var occurredAt sql.NullString
	if err := queryer.QueryRowContext(ctx, `
SELECT last_sequence, last_occurred_at
FROM controller_claim_stream_event_state
WHERE singleton = 1
`).Scan(&state.lastSequence, &occurredAt); err != nil {
		return claimStreamEventState{}, fmt.Errorf("%w: read event state: %v", ErrClaimStreamCorrupt, err)
	}
	if state.lastSequence < 0 || (state.lastSequence == 0 && occurredAt.Valid) ||
		(state.lastSequence > 0 && !occurredAt.Valid) {
		return claimStreamEventState{}, fmt.Errorf("%w: invalid event sequence state", ErrClaimStreamCorrupt)
	}
	if occurredAt.Valid {
		parsed, err := parseCanonicalTime(occurredAt.String)
		if err != nil {
			return claimStreamEventState{}, fmt.Errorf("%w: invalid event state time", ErrClaimStreamCorrupt)
		}
		state.lastOccurredAt = parsed
	}
	return state, nil
}

func claimStreamExecutorBinding(
	ctx context.Context,
	queryer schemaQueryer,
	streamID string,
) (string, bool, error) {
	var executorID string
	err := queryer.QueryRowContext(ctx, `
SELECT executor_id
FROM controller_claim_streams
WHERE stream_id = ?
ORDER BY assignment_epoch
LIMIT 1
`, streamID).Scan(&executorID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return executorID, err == nil, err
}

func loadClaimStreamEnrollment(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	identity ClaimStreamIdentity,
) (ClaimStreamEnrollment, bool, error) {
	var status string
	var enrolledSequence int64
	var revokedSequence sql.NullInt64
	err := queryer.QueryRowContext(ctx, `
SELECT status, enrolled_event_sequence, revoked_event_sequence, executor_id
FROM controller_claim_streams
WHERE stream_id = ? AND assignment_epoch = ?
`, identity.StreamID, identity.AssignmentEpoch).Scan(
		&status, &enrolledSequence, &revokedSequence, &identity.ExecutorID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ClaimStreamEnrollment{}, false, nil
	}
	if err != nil {
		return ClaimStreamEnrollment{}, false, err
	}
	enrolled, err := loadClaimStreamEvent(ctx, queryer, databaseID, enrolledSequence)
	if err != nil {
		return ClaimStreamEnrollment{}, false, err
	}
	result := ClaimStreamEnrollment{
		DatabaseID: databaseID,
		Identity:   identity,
		Status:     ClaimStreamStatus(status),
		Enrolled:   enrolled,
	}
	if revokedSequence.Valid {
		revoked, err := loadClaimStreamEvent(ctx, queryer, databaseID, revokedSequence.Int64)
		if err != nil {
			return ClaimStreamEnrollment{}, false, err
		}
		result.Revoked = &revoked
	}
	if err := validateClaimStreamEnrollment(result); err != nil {
		return ClaimStreamEnrollment{}, false, err
	}
	return result, true, nil
}

func loadClaimStreamEvent(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	sequence int64,
) (ClaimStreamEvent, error) {
	event, err := scanClaimStreamEvent(queryer.QueryRowContext(ctx, `
SELECT sequence, event_id, stream_id, executor_id, assignment_epoch,
       kind, actor_id, reason, occurred_at
FROM controller_claim_stream_events
WHERE sequence = ?
`, sequence))
	if errors.Is(err, sql.ErrNoRows) {
		return ClaimStreamEvent{}, fmt.Errorf("%w: referenced event %d is absent", ErrClaimStreamCorrupt, sequence)
	}
	if err != nil {
		return ClaimStreamEvent{}, err
	}
	if err := validateClaimStreamEvent(databaseID, event); err != nil {
		return ClaimStreamEvent{}, err
	}
	return event, nil
}

func scanClaimStreamEvent(scanner interface{ Scan(...any) error }) (ClaimStreamEvent, error) {
	var event ClaimStreamEvent
	var kind, occurredAt string
	if err := scanner.Scan(
		&event.Sequence,
		&event.EventID,
		&event.Identity.StreamID,
		&event.Identity.ExecutorID,
		&event.Identity.AssignmentEpoch,
		&kind,
		&event.ActorID,
		&event.Reason,
		&occurredAt,
	); err != nil {
		return ClaimStreamEvent{}, err
	}
	event.Kind = ClaimStreamEventKind(kind)
	parsed, err := parseCanonicalTime(occurredAt)
	if err != nil {
		return ClaimStreamEvent{}, fmt.Errorf("%w: invalid event time", ErrClaimStreamCorrupt)
	}
	event.OccurredAt = parsed
	return event, nil
}

func validateClaimStreamEvent(databaseID string, event ClaimStreamEvent) error {
	if event.Sequence < 1 || !validRawSHA256(event.EventID) {
		return fmt.Errorf("%w: invalid event identity", ErrClaimStreamCorrupt)
	}
	if err := event.Identity.Validate(); err != nil {
		return fmt.Errorf("%w: invalid stream identity", ErrClaimStreamCorrupt)
	}
	if event.Kind != ClaimStreamEnrolledEvent && event.Kind != ClaimStreamRevokedEvent {
		return fmt.Errorf("%w: invalid event kind", ErrClaimStreamCorrupt)
	}
	if err := validateInventoryID("actor_id", event.ActorID); err != nil {
		return fmt.Errorf("%w: invalid event actor", ErrClaimStreamCorrupt)
	}
	if event.Reason == "" || strings.TrimSpace(event.Reason) != event.Reason {
		return fmt.Errorf("%w: invalid event reason", ErrClaimStreamCorrupt)
	}
	if err := validateInventoryText("reason", event.Reason, maxInventoryReasonBytes); err != nil {
		return fmt.Errorf("%w: invalid event reason", ErrClaimStreamCorrupt)
	}
	if event.OccurredAt.IsZero() || event.OccurredAt.Location() != time.UTC {
		return fmt.Errorf("%w: invalid event time", ErrClaimStreamCorrupt)
	}
	expected, err := claimStreamEventIdentity(databaseID, event)
	if err != nil || expected != event.EventID {
		return fmt.Errorf("%w: event content identity mismatch", ErrClaimStreamCorrupt)
	}
	return nil
}

func validateClaimStreamEnrollment(enrollment ClaimStreamEnrollment) error {
	if !validLowerHex(enrollment.DatabaseID, databaseIdentityLen) {
		return fmt.Errorf("%w: invalid database identity", ErrClaimStreamCorrupt)
	}
	if err := enrollment.Identity.Validate(); err != nil {
		return fmt.Errorf("%w: invalid stream identity", ErrClaimStreamCorrupt)
	}
	if enrollment.Enrolled.Kind != ClaimStreamEnrolledEvent ||
		enrollment.Enrolled.Identity != enrollment.Identity {
		return fmt.Errorf("%w: enrollment event does not match materialized state", ErrClaimStreamCorrupt)
	}
	switch enrollment.Status {
	case ClaimStreamActive:
		if enrollment.Revoked != nil {
			return fmt.Errorf("%w: active stream has a revocation event", ErrClaimStreamCorrupt)
		}
	case ClaimStreamRevoked:
		if enrollment.Revoked == nil || enrollment.Revoked.Kind != ClaimStreamRevokedEvent ||
			enrollment.Revoked.Identity != enrollment.Identity ||
			enrollment.Revoked.Sequence <= enrollment.Enrolled.Sequence ||
			enrollment.Revoked.OccurredAt.Before(enrollment.Enrolled.OccurredAt) {
			return fmt.Errorf("%w: invalid stream revocation", ErrClaimStreamCorrupt)
		}
	default:
		return fmt.Errorf("%w: invalid materialized stream status", ErrClaimStreamCorrupt)
	}
	return nil
}

func claimStreamEventIdentity(databaseID string, event ClaimStreamEvent) (string, error) {
	payload, err := json.Marshal(claimStreamEventEnvelope{
		SchemaVersion:   claimStreamEventSchema,
		DatabaseID:      databaseID,
		Sequence:        event.Sequence,
		StreamID:        event.Identity.StreamID,
		ExecutorID:      event.Identity.ExecutorID,
		AssignmentEpoch: event.Identity.AssignmentEpoch,
		Kind:            string(event.Kind),
		ActorID:         event.ActorID,
		Reason:          event.Reason,
		OccurredAt:      event.OccurredAt.UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		return "", fmt.Errorf("encode controller claim stream event: %w", err)
	}
	return sha256Hex(payload), nil
}

func verifyClaimStreams(ctx context.Context, queryer schemaQueryer, schemaVersion int) error {
	if schemaVersion < 9 || schemaVersion > currentSchema {
		return fmt.Errorf("%w: claim stream enrollment is unavailable in schema version %d", ErrUnsupportedSchema, schemaVersion)
	}
	metadata, err := validateSchemaMetadata(ctx, queryer, schemaVersion)
	if err != nil {
		return err
	}
	state, err := loadClaimStreamEventState(ctx, queryer)
	if err != nil {
		return err
	}
	knownEpochs, err := knownAssignmentEpochs(ctx, queryer, metadata)
	if err != nil {
		return err
	}

	rows, err := queryer.QueryContext(ctx, `
SELECT sequence, event_id, stream_id, executor_id, assignment_epoch,
       kind, actor_id, reason, occurred_at
FROM controller_claim_stream_events
ORDER BY sequence
`)
	if err != nil {
		return err
	}
	events := make(map[int64]ClaimStreamEvent)
	bindings := make(map[string]string)
	var count int64
	var lastOccurredAt time.Time
	for rows.Next() {
		event, err := scanClaimStreamEvent(rows)
		if err != nil {
			rows.Close() //nolint:errcheck
			return err
		}
		count++
		if count > 2*maxClaimStreamEnrollments {
			rows.Close() //nolint:errcheck
			return fmt.Errorf("%w: event limit exceeded", ErrClaimStreamCorrupt)
		}
		if event.Sequence != count {
			rows.Close() //nolint:errcheck
			return fmt.Errorf("%w: event sequences are not contiguous", ErrClaimStreamCorrupt)
		}
		if err := validateClaimStreamEvent(metadata.databaseID, event); err != nil {
			rows.Close() //nolint:errcheck
			return err
		}
		epochActivatedAt, ok := knownEpochs[event.Identity.AssignmentEpoch]
		if !ok {
			rows.Close() //nolint:errcheck
			return fmt.Errorf("%w: event references an unknown assignment epoch", ErrClaimStreamCorrupt)
		}
		if event.OccurredAt.Before(metadata.createdAt) || event.OccurredAt.Before(epochActivatedAt) ||
			(count > 1 && event.OccurredAt.Before(lastOccurredAt)) {
			rows.Close() //nolint:errcheck
			return fmt.Errorf("%w: event times are not monotonic", ErrClaimStreamCorrupt)
		}
		if executorID, ok := bindings[event.Identity.StreamID]; ok && executorID != event.Identity.ExecutorID {
			rows.Close() //nolint:errcheck
			return fmt.Errorf("%w: stream is bound to multiple executors", ErrClaimStreamCorrupt)
		}
		bindings[event.Identity.StreamID] = event.Identity.ExecutorID
		events[event.Sequence] = event
		lastOccurredAt = event.OccurredAt
	}
	if err := rows.Err(); err != nil {
		rows.Close() //nolint:errcheck
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if count != state.lastSequence {
		return fmt.Errorf("%w: event state sequence %d has %d records", ErrClaimStreamCorrupt, state.lastSequence, count)
	}
	if count == 0 && !state.lastOccurredAt.IsZero() {
		return fmt.Errorf("%w: empty event state has a timestamp", ErrClaimStreamCorrupt)
	}
	if count > 0 && !state.lastOccurredAt.Equal(lastOccurredAt) {
		return fmt.Errorf("%w: event state time does not match the latest event", ErrClaimStreamCorrupt)
	}

	rows, err = queryer.QueryContext(ctx, `
SELECT stream_id, executor_id, assignment_epoch, status,
       enrolled_event_sequence, revoked_event_sequence
FROM controller_claim_streams
ORDER BY stream_id, assignment_epoch
`)
	if err != nil {
		return err
	}
	usedEvents := make(map[int64]bool)
	var enrollmentCount int
	for rows.Next() {
		var enrollment ClaimStreamEnrollment
		var status string
		var enrolledSequence int64
		var revokedSequence sql.NullInt64
		if err := rows.Scan(
			&enrollment.Identity.StreamID,
			&enrollment.Identity.ExecutorID,
			&enrollment.Identity.AssignmentEpoch,
			&status,
			&enrolledSequence,
			&revokedSequence,
		); err != nil {
			rows.Close() //nolint:errcheck
			return err
		}
		enrollmentCount++
		if enrollmentCount > maxClaimStreamEnrollments {
			rows.Close() //nolint:errcheck
			return fmt.Errorf("%w: enrollment limit exceeded", ErrClaimStreamCorrupt)
		}
		enrollment.DatabaseID = metadata.databaseID
		enrollment.Status = ClaimStreamStatus(status)
		var ok bool
		enrollment.Enrolled, ok = events[enrolledSequence]
		if !ok || usedEvents[enrolledSequence] {
			rows.Close() //nolint:errcheck
			return fmt.Errorf("%w: invalid enrolled event reference", ErrClaimStreamCorrupt)
		}
		usedEvents[enrolledSequence] = true
		if revokedSequence.Valid {
			revoked, ok := events[revokedSequence.Int64]
			if !ok || usedEvents[revokedSequence.Int64] {
				rows.Close() //nolint:errcheck
				return fmt.Errorf("%w: invalid revoked event reference", ErrClaimStreamCorrupt)
			}
			usedEvents[revokedSequence.Int64] = true
			enrollment.Revoked = &revoked
		}
		if err := validateClaimStreamEnrollment(enrollment); err != nil {
			rows.Close() //nolint:errcheck
			return err
		}
		if _, ok := knownEpochs[enrollment.Identity.AssignmentEpoch]; !ok {
			rows.Close() //nolint:errcheck
			return fmt.Errorf("%w: enrollment references an unknown assignment epoch", ErrClaimStreamCorrupt)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close() //nolint:errcheck
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(usedEvents) != len(events) {
		return fmt.Errorf("%w: orphan enrollment events are present", ErrClaimStreamCorrupt)
	}
	if schemaVersion >= 10 {
		return verifyClaimStreamPositions(ctx, queryer, metadata)
	}
	return nil
}

func knownAssignmentEpochs(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
) (map[string]time.Time, error) {
	genesis := AssignmentEpoch{DatabaseID: metadata.databaseID, ActivatedAt: metadata.createdAt}
	var err error
	genesis.EpochID, err = assignmentEpochIdentity(genesis)
	if err != nil {
		return nil, err
	}
	result := map[string]time.Time{genesis.EpochID: genesis.ActivatedAt}
	rows, err := queryer.QueryContext(ctx, `SELECT generation FROM controller_reconciliation_gates ORDER BY generation`)
	if err != nil {
		return nil, err
	}
	var generations []int64
	for rows.Next() {
		var generation int64
		if err := rows.Scan(&generation); err != nil {
			rows.Close() //nolint:errcheck
			return nil, err
		}
		generations = append(generations, generation)
	}
	if err := rows.Err(); err != nil {
		rows.Close() //nolint:errcheck
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for _, generation := range generations {
		gate, err := loadReconciliationGate(ctx, queryer, metadata.databaseID, generation)
		if err != nil {
			return nil, err
		}
		epoch := AssignmentEpoch{
			DatabaseID:     metadata.databaseID,
			GateGeneration: gate.Generation,
			RestoreID:      gate.RestoreID,
			SourceSHA256:   gate.SourceSHA256,
			ActivatedAt:    gate.CreatedAt,
		}
		epoch.EpochID, err = assignmentEpochIdentity(epoch)
		if err != nil {
			return nil, err
		}
		if err := epoch.Validate(); err != nil {
			return nil, err
		}
		result[epoch.EpochID] = epoch.ActivatedAt
	}
	return result, nil
}
