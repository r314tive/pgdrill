package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"time"

	"github.com/r314tive/pgdrill/internal/jsonutil"
)

const (
	// MaxStartupPageLimit bounds durable dispositions returned by one page.
	MaxStartupPageLimit = 128

	startupSessionIdentityBytes = 12
	startupObservationSchema    = "pgdrill.executor-startup-observation/v1"
	startupDispositionSchema    = "pgdrill.executor-startup-dispositions/v1"
	maxStartupObservationBytes  = 64 << 10
	maxStartupPageBytes         = 16 << 20
	startupPhaseIdle            = "idle"
	startupPhaseUnresolved      = "unresolved"
)

type startupStateRow struct {
	generation        int64
	sessionID         string
	controllerID      string
	phase             string
	snapshotDigest    string
	assignmentCount   int
	startedAt         time.Time
	committedAt       time.Time
	dispositionDigest string
}

type startupObservationDocument struct {
	Schema              string                `json:"schema"`
	ControllerID        string                `json:"controller_id"`
	SessionID           string                `json:"session_id"`
	Generation          int64                 `json:"generation"`
	ClaimID             string                `json:"claim_id"`
	AssignmentDigest    string                `json:"assignment_digest"`
	AttemptID           string                `json:"attempt_id"`
	LeaseID             string                `json:"lease_id"`
	HolderID            string                `json:"holder_id"`
	LeaseGeneration     int64                 `json:"lease_generation"`
	FencingToken        int64                 `json:"fencing_token"`
	Disposition         StartupDisposition    `json:"disposition"`
	AuthorityState      StartupAuthorityState `json:"authority_state"`
	ObservedAt          string                `json:"observed_at"`
	ControllerExpiresAt string                `json:"controller_expires_at,omitempty"`
	EventSequence       int64                 `json:"event_sequence"`
}

type startupDispositionDocument struct {
	Schema         string            `json:"schema"`
	JournalID      string            `json:"journal_id"`
	ExecutorID     string            `json:"executor_id"`
	ControllerID   string            `json:"controller_id"`
	SessionID      string            `json:"session_id"`
	Generation     int64             `json:"generation"`
	SnapshotDigest string            `json:"snapshot_digest"`
	Observations   []json.RawMessage `json:"observations"`
}

// BeginStartupReconciliation invalidates any older session and durably starts
// a new pass over one fully verified assignment snapshot.
func (j *Journal) BeginStartupReconciliation(
	ctx context.Context,
	controllerID string,
) (StartupSession, error) {
	if ctx == nil {
		return StartupSession{}, fmt.Errorf("executor startup context is required")
	}
	if err := ctx.Err(); err != nil {
		return StartupSession{}, err
	}
	if !validLowerHex(controllerID, journalIdentityBytes) {
		return StartupSession{}, fmt.Errorf("executor startup controller identity is invalid")
	}
	var result StartupSession
	err := j.withDatabase(func(database *sql.DB) error {
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		metadata, err := verifyJournalTransaction(ctx, tx, journalMetadata{
			journalID: j.journalID, executorID: j.executorID,
		})
		if err != nil {
			return err
		}
		if err := requireNoPendingAssignmentClaim(ctx, tx); err != nil {
			return err
		}
		snapshot, err := loadReconciliationSnapshot(ctx, tx, metadata)
		if err != nil {
			return err
		}
		current, err := loadStartupState(ctx, tx)
		if err != nil {
			return err
		}
		if current.generation == math.MaxInt64 {
			return fmt.Errorf("executor startup generation is exhausted")
		}
		if current.phase == string(StartupPhaseSupervising) {
			return ErrStartupSessionActive
		}
		startedAt, err := j.operationTime(metadata)
		if err != nil {
			return err
		}
		sessionID, err := j.newStartupSessionID()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM executor_startup_dispositions`); err != nil {
			return err
		}
		generation := current.generation + 1
		update, err := tx.ExecContext(ctx, `
UPDATE executor_startup_state
SET generation = ?, session_id = ?, controller_id = ?, phase = 'reconciling',
    snapshot_digest = ?, assignment_count = ?, started_at = ?,
    committed_at = NULL, disposition_digest = NULL
WHERE singleton = 1 AND generation = ?
`,
			generation,
			sessionID,
			controllerID,
			snapshot.StateDigest,
			snapshot.AssignmentCount,
			canonicalTime(startedAt),
			current.generation,
		)
		if err != nil {
			return err
		}
		changed, err := update.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 1 {
			return ErrStartupSessionChanged
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		result = StartupSession{
			SessionID: sessionID, ControllerID: controllerID,
			Generation: generation, Phase: StartupPhaseReconciling,
			Snapshot: snapshot, StartedAt: startedAt,
		}
		return nil
	})
	if err != nil {
		return StartupSession{}, fmt.Errorf("begin executor startup reconciliation: %w", err)
	}
	return result, nil
}

// CommitStartupReconciliation atomically verifies complete observations and
// records one disposition for every assignment in the unchanged snapshot.
func (j *Journal) CommitStartupReconciliation(
	ctx context.Context,
	session StartupSession,
	observations []StartupObservation,
) (StartupSession, error) {
	if ctx == nil {
		return StartupSession{}, fmt.Errorf("executor startup context is required")
	}
	if err := ctx.Err(); err != nil {
		return StartupSession{}, err
	}
	if err := validateStartupSession(session, StartupPhaseReconciling); err != nil {
		return StartupSession{}, err
	}
	if len(observations) != session.Snapshot.AssignmentCount ||
		len(observations) > maxRetainedAssignments {
		return StartupSession{}, fmt.Errorf(
			"%w: observed %d assignments, expected %d",
			ErrStartupObservationInvalid,
			len(observations),
			session.Snapshot.AssignmentCount,
		)
	}
	ordered := append([]StartupObservation(nil), observations...)
	sort.Slice(ordered, func(left, right int) bool {
		return ordered[left].ClaimID < ordered[right].ClaimID
	})
	for index := 1; index < len(ordered); index++ {
		if ordered[index-1].ClaimID == ordered[index].ClaimID {
			return StartupSession{}, fmt.Errorf(
				"%w: duplicate claim_id %q",
				ErrStartupObservationInvalid,
				ordered[index].ClaimID,
			)
		}
	}

	var result StartupSession
	err := j.withDatabase(func(database *sql.DB) error {
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		metadata, err := verifyJournalTransaction(ctx, tx, journalMetadata{
			journalID: j.journalID, executorID: j.executorID,
		})
		if err != nil {
			return err
		}
		currentState, err := loadStartupState(ctx, tx)
		if err != nil {
			return err
		}
		if err := requireStartupSessionState(session, currentState, StartupPhaseReconciling); err != nil {
			return err
		}
		currentSnapshot, err := loadReconciliationSnapshot(ctx, tx, metadata)
		if err != nil {
			return err
		}
		if err := requireReconciliationSnapshot(session.Snapshot, currentSnapshot); err != nil {
			return err
		}

		payloads := make([][]byte, 0, len(ordered))
		commitFloors := []time.Time{session.StartedAt}
		for _, observation := range ordered {
			assignment, found, err := loadAssignmentByClaim(ctx, tx, observation.ClaimID)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf(
					"%w: claim_id %q is absent",
					ErrStartupObservationInvalid,
					observation.ClaimID,
				)
			}
			latestEventSequence, err := latestAssignmentEventSequence(ctx, tx, assignment)
			if err != nil {
				return err
			}
			payload, err := canonicalStartupObservation(
				observation,
				assignment.AssignmentRecord,
				session,
				latestEventSequence,
				true,
			)
			if err != nil {
				return err
			}
			payloads = append(payloads, payload)
			commitFloors = append(commitFloors, observation.ObservedAt)
		}
		committedAt, err := j.operationTime(metadata, commitFloors...)
		if err != nil {
			return err
		}
		for _, observation := range ordered {
			if observation.Disposition == StartupDispositionActive &&
				!observation.ControllerExpiresAt.After(committedAt) {
				return fmt.Errorf(
					"%w: active claim_id %q expires no later than commit time",
					ErrStartupObservationInvalid,
					observation.ClaimID,
				)
			}
		}
		dispositionDigest, err := startupDispositionDigest(metadata, session, payloads)
		if err != nil {
			return err
		}
		var existing int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM executor_startup_dispositions`).Scan(&existing); err != nil {
			return err
		}
		if existing != 0 {
			return fmt.Errorf("%w: reconciling session already has dispositions", ErrCorrupt)
		}
		for index, observation := range ordered {
			payloadDigest := sha256.Sum256(payloads[index])
			if _, err := tx.ExecContext(ctx, `
INSERT INTO executor_startup_dispositions (
    claim_id, generation, session_id, disposition, observed_at,
    observation_payload, observation_sha256
) VALUES (?, ?, ?, ?, ?, ?, ?)
`,
				observation.ClaimID,
				session.Generation,
				session.SessionID,
				observation.Disposition,
				canonicalTime(observation.ObservedAt),
				payloads[index],
				hex.EncodeToString(payloadDigest[:]),
			); err != nil {
				return err
			}
		}
		update, err := tx.ExecContext(ctx, `
UPDATE executor_startup_state
SET phase = 'ready', committed_at = ?, disposition_digest = ?
WHERE singleton = 1 AND generation = ? AND session_id = ? AND
    controller_id = ? AND phase = 'reconciling' AND
    snapshot_digest = ? AND assignment_count = ?
`,
			canonicalTime(committedAt),
			dispositionDigest,
			session.Generation,
			session.SessionID,
			session.ControllerID,
			session.Snapshot.StateDigest,
			session.Snapshot.AssignmentCount,
		)
		if err != nil {
			return err
		}
		changed, err := update.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 1 {
			return ErrStartupSessionChanged
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		result = session
		result.Phase = StartupPhaseReady
		result.CommittedAt = committedAt
		result.DispositionDigest = dispositionDigest
		return nil
	})
	if err != nil {
		return StartupSession{}, fmt.Errorf("commit executor startup reconciliation: %w", err)
	}
	return result, nil
}

// StartupAssignments returns one bounded page for the exact current ready
// session. Beginning a later session invalidates the page handle and cursor.
func (j *Journal) StartupAssignments(
	ctx context.Context,
	session StartupSession,
	disposition StartupDisposition,
	cursor StartupCursor,
	limit int,
) (StartupPage, error) {
	if ctx == nil {
		return StartupPage{}, fmt.Errorf("executor startup context is required")
	}
	if err := ctx.Err(); err != nil {
		return StartupPage{}, err
	}
	if err := validateStartupSession(session, StartupPhaseReady); err != nil {
		return StartupPage{}, err
	}
	if disposition != StartupDispositionActive && disposition != StartupDispositionInactive {
		return StartupPage{}, fmt.Errorf("executor startup disposition is invalid")
	}
	if limit < 1 || limit > MaxStartupPageLimit {
		return StartupPage{}, fmt.Errorf(
			"executor startup limit must be between 1 and %d",
			MaxStartupPageLimit,
		)
	}
	if err := validateStartupCursor(cursor, session); err != nil {
		return StartupPage{}, err
	}

	var result StartupPage
	err := j.withDatabase(func(database *sql.DB) error {
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		metadata, err := verifyJournalTransaction(ctx, tx, journalMetadata{
			journalID: j.journalID, executorID: j.executorID,
		})
		if err != nil {
			return err
		}
		state, err := loadStartupState(ctx, tx)
		if err != nil {
			return err
		}
		if err := requireStartupSessionState(session, state, StartupPhaseReady); err != nil {
			return err
		}
		claimIDs, err := startupClaimIDs(
			ctx,
			tx,
			session,
			disposition,
			cursor.claimID,
			limit+1,
		)
		if err != nil {
			return err
		}
		candidateCount := len(claimIDs)
		if candidateCount > limit {
			claimIDs = claimIDs[:limit]
		}
		payloadBytes := 0
		for _, claimID := range claimIDs {
			assignment, found, err := loadAssignmentByClaim(ctx, tx, claimID)
			if err != nil {
				return err
			}
			if !found || assignment.HolderID != metadata.executorID {
				return fmt.Errorf("%w: invalid startup assignment %q", ErrCorrupt, claimID)
			}
			observation, payloadSize, err := loadStartupObservation(
				ctx,
				tx,
				session,
				assignment.AssignmentRecord,
				disposition,
			)
			if err != nil {
				return err
			}
			entryBytes := len(assignment.Snapshot.CanonicalJSON()) + payloadSize
			if len(result.Assignments) > 0 && payloadBytes+entryBytes > maxStartupPageBytes {
				break
			}
			result.Assignments = append(result.Assignments, StartupAssignment{
				Assignment:  assignment.AssignmentRecord,
				Disposition: disposition,
				Observation: observation,
			})
			payloadBytes += entryBytes
		}
		result.Complete = len(result.Assignments) == candidateCount && candidateCount <= limit
		if !result.Complete {
			if len(result.Assignments) == 0 {
				return fmt.Errorf("executor startup page made no progress")
			}
			result.Next = StartupCursor{
				claimID:   result.Assignments[len(result.Assignments)-1].Assignment.ClaimID,
				sessionID: session.SessionID, generation: session.Generation,
			}
		}
		return tx.Commit()
	})
	if err != nil {
		return StartupPage{}, fmt.Errorf("read executor startup assignments: %w", err)
	}
	return result, nil
}

// ActivateStartupSession atomically grants the current process exclusive
// ownership of all workers described by one ready session.
func (j *Journal) ActivateStartupSession(
	ctx context.Context,
	session StartupSession,
) (StartupSession, error) {
	if ctx == nil {
		return StartupSession{}, fmt.Errorf("executor startup context is required")
	}
	if err := ctx.Err(); err != nil {
		return StartupSession{}, err
	}
	if err := validateStartupSession(session, StartupPhaseReady); err != nil {
		return StartupSession{}, err
	}
	var result StartupSession
	err := j.withDatabase(func(database *sql.DB) error {
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		metadata, err := verifyJournalTransaction(ctx, tx, journalMetadata{
			journalID: j.journalID, executorID: j.executorID,
		})
		if err != nil {
			return err
		}
		state, err := loadStartupState(ctx, tx)
		if err != nil {
			return err
		}
		if err := requireStartupSessionState(session, state, StartupPhaseReady); err != nil {
			return err
		}
		activatedAt, err := j.operationTime(metadata, session.CommittedAt)
		if err != nil {
			return err
		}
		if err := requireActiveStartupAuthorityCurrent(ctx, tx, session, activatedAt); err != nil {
			return err
		}
		update, err := tx.ExecContext(ctx, `
UPDATE executor_startup_state
SET phase = 'supervising'
WHERE singleton = 1 AND generation = ? AND session_id = ? AND phase = 'ready'
`, session.Generation, session.SessionID)
		if err != nil {
			return err
		}
		changed, err := update.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 1 {
			return ErrStartupSessionChanged
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		result = session
		result.Phase = StartupPhaseSupervising
		return nil
	})
	if err != nil {
		return StartupSession{}, fmt.Errorf("activate executor startup session: %w", err)
	}
	return result, nil
}

// ReleaseStartupSession stops durable worker ownership and invalidates the
// session. The retained assignments require a new authority observation pass
// before any workers may start again.
func (j *Journal) ReleaseStartupSession(
	ctx context.Context,
	session StartupSession,
) error {
	if ctx == nil {
		return fmt.Errorf("executor startup context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateStartupSession(session, StartupPhaseSupervising); err != nil {
		return err
	}
	err := j.withDatabase(func(database *sql.DB) error {
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		if _, err := verifyJournalTransaction(ctx, tx, journalMetadata{
			journalID: j.journalID, executorID: j.executorID,
		}); err != nil {
			return err
		}
		state, err := loadStartupState(ctx, tx)
		if err != nil {
			return err
		}
		if err := requireStartupSessionState(session, state, StartupPhaseSupervising); err != nil {
			return err
		}
		if state.generation == math.MaxInt64 {
			return fmt.Errorf("executor startup generation is exhausted")
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM executor_startup_dispositions`); err != nil {
			return err
		}
		update, err := tx.ExecContext(ctx, `
UPDATE executor_startup_state
SET generation = ?, session_id = NULL, controller_id = NULL,
    phase = 'unresolved', snapshot_digest = NULL, assignment_count = NULL,
    started_at = NULL, committed_at = NULL, disposition_digest = NULL
WHERE singleton = 1 AND generation = ? AND session_id = ? AND phase = 'supervising'
`, state.generation+1, state.generation, state.sessionID)
		if err != nil {
			return err
		}
		changed, err := update.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 1 {
			return ErrStartupSessionChanged
		}
		return tx.Commit()
	})
	if err != nil {
		return fmt.Errorf("release executor startup session: %w", err)
	}
	return nil
}

func verifyStartupState(
	ctx context.Context,
	queryer schemaQueryer,
	metadata journalMetadata,
) error {
	state, err := loadStartupState(ctx, queryer)
	if err != nil {
		return err
	}
	var dispositionCount int
	if err := queryer.QueryRowContext(
		ctx,
		`SELECT count(*) FROM executor_startup_dispositions`,
	).Scan(&dispositionCount); err != nil {
		return err
	}
	if state.generation == 0 {
		if state.phase != startupPhaseIdle || dispositionCount != 0 {
			return fmt.Errorf("%w: invalid idle startup state", ErrCorrupt)
		}
		return nil
	}
	if state.phase == startupPhaseUnresolved {
		if state.sessionID != "" || state.controllerID != "" ||
			state.snapshotDigest != "" || state.assignmentCount != 0 ||
			!state.startedAt.IsZero() || !state.committedAt.IsZero() ||
			state.dispositionDigest != "" || dispositionCount != 0 {
			return fmt.Errorf("%w: invalid unresolved startup state", ErrCorrupt)
		}
		return nil
	}
	if !startupSessionIDPattern(state.sessionID) ||
		!validLowerHex(state.controllerID, journalIdentityBytes) ||
		!validPrefixedDigest(state.snapshotDigest) ||
		state.assignmentCount < 0 || state.assignmentCount > maxRetainedAssignments ||
		state.startedAt.IsZero() || state.startedAt.Before(metadata.createdAt) {
		return fmt.Errorf("%w: invalid executor startup state", ErrCorrupt)
	}
	if state.phase == string(StartupPhaseReconciling) {
		if !state.committedAt.IsZero() || state.dispositionDigest != "" || dispositionCount != 0 {
			return fmt.Errorf("%w: invalid reconciling startup state", ErrCorrupt)
		}
		return nil
	}
	acquiring := metadata.schema >= 11 && state.phase == string(StartupPhaseAcquiring)
	if (state.phase != string(StartupPhaseReady) &&
		state.phase != string(StartupPhaseSupervising) && !acquiring) ||
		state.committedAt.Before(state.startedAt) ||
		!validPrefixedDigest(state.dispositionDigest) || dispositionCount != state.assignmentCount {
		return fmt.Errorf("%w: invalid ready startup state", ErrCorrupt)
	}
	if acquiring {
		claim, pending, err := loadPendingAssignmentClaim(ctx, queryer)
		if err != nil || !pending || claim.ControllerID != state.controllerID || claim.PreparedAt.Before(state.committedAt) {
			return fmt.Errorf("%w: acquiring startup state has no matching pending request", ErrCorrupt)
		}
		snapshot, err := loadReconciliationSnapshot(ctx, queryer, metadata)
		if err != nil {
			return err
		}
		if err := requireReconciliationSnapshot(startupSessionFromState(metadata, state).Snapshot, snapshot); err != nil {
			return fmt.Errorf("%w: acquisition snapshot changed", ErrCorrupt)
		}
	}
	var assignmentCount int
	if err := queryer.QueryRowContext(
		ctx,
		`SELECT count(*) FROM executor_assignments`,
	).Scan(&assignmentCount); err != nil {
		return err
	}
	if assignmentCount != state.assignmentCount {
		return fmt.Errorf("%w: startup dispositions do not cover every assignment", ErrCorrupt)
	}

	session := startupSessionFromState(metadata, state)
	rows, err := queryer.QueryContext(ctx, `
SELECT claim_id, generation, session_id, disposition, observed_at,
       observation_payload, observation_sha256
FROM executor_startup_dispositions
ORDER BY claim_id
`)
	if err != nil {
		return err
	}
	defer rows.Close()
	payloads := make([][]byte, 0, dispositionCount)
	for rows.Next() {
		var claimID, rowSessionID, disposition, observedAt, payloadSHA256 string
		var rowGeneration int64
		var payload []byte
		if err := rows.Scan(
			&claimID,
			&rowGeneration,
			&rowSessionID,
			&disposition,
			&observedAt,
			&payload,
			&payloadSHA256,
		); err != nil {
			return err
		}
		assignment, found, err := loadAssignmentByClaim(ctx, queryer, claimID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: startup assignment %q is absent", ErrCorrupt, claimID)
		}
		observation, err := parseStartupObservation(payload)
		if err != nil {
			return fmt.Errorf("%w: invalid startup observation for %q: %v", ErrCorrupt, claimID, err)
		}
		if observation.ObservedAt.After(state.committedAt) ||
			(observation.Disposition == StartupDispositionActive &&
				!observation.ControllerExpiresAt.After(state.committedAt)) {
			return fmt.Errorf("%w: startup observation time is inconsistent for %q", ErrCorrupt, claimID)
		}
		fresh := state.phase == string(StartupPhaseReady) || acquiring ||
			observation.Disposition == StartupDispositionInactive
		latestEventSequence := int64(0)
		if fresh {
			latestEventSequence, err = latestAssignmentEventSequence(ctx, queryer, assignment)
			if err != nil {
				return err
			}
		}
		canonical, err := canonicalStartupObservation(
			observation,
			assignment.AssignmentRecord,
			session,
			latestEventSequence,
			fresh,
		)
		if err != nil || !bytes.Equal(canonical, payload) {
			return fmt.Errorf("%w: startup observation changed for %q", ErrCorrupt, claimID)
		}
		digest := sha256.Sum256(payload)
		if rowGeneration != state.generation || rowSessionID != state.sessionID ||
			hex.EncodeToString(digest[:]) != payloadSHA256 ||
			disposition != string(observation.Disposition) ||
			observedAt != canonicalTime(observation.ObservedAt) ||
			observation.ClaimID != claimID {
			return fmt.Errorf("%w: startup observation identity mismatch for %q", ErrCorrupt, claimID)
		}
		payloads = append(payloads, payload)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	digest, err := startupDispositionDigest(metadata, session, payloads)
	if err != nil {
		return err
	}
	if digest != state.dispositionDigest {
		return fmt.Errorf("%w: startup disposition digest mismatch", ErrCorrupt)
	}
	return nil
}

func loadStartupState(ctx context.Context, queryer schemaQueryer) (startupStateRow, error) {
	var result startupStateRow
	var sessionID, controllerID, snapshotDigest sql.NullString
	var assignmentCount sql.NullInt64
	var startedAt, committedAt, dispositionDigest sql.NullString
	if err := queryer.QueryRowContext(ctx, `
SELECT generation, session_id, controller_id, phase, snapshot_digest,
       assignment_count, started_at, committed_at, disposition_digest
FROM executor_startup_state
WHERE singleton = 1
`).Scan(
		&result.generation,
		&sessionID,
		&controllerID,
		&result.phase,
		&snapshotDigest,
		&assignmentCount,
		&startedAt,
		&committedAt,
		&dispositionDigest,
	); err != nil {
		return startupStateRow{}, fmt.Errorf("read executor startup state: %w", err)
	}
	if result.generation == 0 {
		if sessionID.Valid || controllerID.Valid || snapshotDigest.Valid || assignmentCount.Valid ||
			startedAt.Valid || committedAt.Valid || dispositionDigest.Valid {
			return startupStateRow{}, fmt.Errorf("%w: invalid empty startup state", ErrCorrupt)
		}
		return result, nil
	}
	if result.phase == startupPhaseUnresolved {
		if result.generation < 1 || sessionID.Valid || controllerID.Valid || snapshotDigest.Valid ||
			assignmentCount.Valid || startedAt.Valid || committedAt.Valid || dispositionDigest.Valid {
			return startupStateRow{}, fmt.Errorf("%w: invalid unresolved startup state", ErrCorrupt)
		}
		return result, nil
	}
	if !sessionID.Valid || !controllerID.Valid || !snapshotDigest.Valid ||
		!assignmentCount.Valid || !startedAt.Valid {
		return startupStateRow{}, fmt.Errorf("%w: incomplete startup state", ErrCorrupt)
	}
	result.sessionID = sessionID.String
	result.controllerID = controllerID.String
	result.snapshotDigest = snapshotDigest.String
	if assignmentCount.Int64 < 0 || assignmentCount.Int64 > maxRetainedAssignments {
		return startupStateRow{}, fmt.Errorf("%w: invalid startup assignment count", ErrCorrupt)
	}
	result.assignmentCount = int(assignmentCount.Int64)
	var err error
	result.startedAt, err = parseCanonicalTime(startedAt.String)
	if err != nil {
		return startupStateRow{}, fmt.Errorf("%w: invalid startup time", ErrCorrupt)
	}
	if committedAt.Valid {
		result.committedAt, err = parseCanonicalTime(committedAt.String)
		if err != nil {
			return startupStateRow{}, fmt.Errorf("%w: invalid startup commit time", ErrCorrupt)
		}
	}
	if dispositionDigest.Valid {
		result.dispositionDigest = dispositionDigest.String
	}
	return result, nil
}

func canonicalStartupObservation(
	observation StartupObservation,
	assignment AssignmentRecord,
	session StartupSession,
	latestEventSequence int64,
	fresh bool,
) ([]byte, error) {
	if observation.ControllerID != session.ControllerID ||
		!validLowerHex(observation.ControllerID, journalIdentityBytes) ||
		observation.SessionID != session.SessionID ||
		observation.Generation != session.Generation ||
		observation.ClaimID != assignment.ClaimID ||
		observation.AssignmentDigest != assignment.AssignmentDigest ||
		observation.AttemptID != assignment.AttemptID ||
		observation.LeaseID != assignment.LeaseID ||
		observation.HolderID != assignment.HolderID ||
		observation.LeaseGeneration != assignment.LeaseGeneration ||
		observation.FencingToken != assignment.FencingToken ||
		observation.ObservedAt.IsZero() || observation.ObservedAt.Location() != time.UTC ||
		observation.ObservedAt.Before(session.StartedAt) ||
		observation.ObservedAt.Before(assignment.AdmittedAt) {
		return nil, fmt.Errorf("%w: observation does not identify the retained assignment", ErrStartupObservationInvalid)
	}
	assignmentValue, err := assignment.Snapshot.Assignment()
	if err != nil {
		return nil, fmt.Errorf("%w: retained assignment is invalid", ErrCorrupt)
	}
	minimumEventSequence := assignmentValue.Attempt.LastEventSequence
	if fresh && latestEventSequence > minimumEventSequence {
		minimumEventSequence = latestEventSequence
	}

	switch observation.Disposition {
	case StartupDispositionActive:
		if observation.AuthorityState != StartupAuthorityLeased &&
			observation.AuthorityState != StartupAuthorityRunning {
			return nil, fmt.Errorf("%w: active authority state is invalid", ErrStartupObservationInvalid)
		}
		if observation.EventSequence < minimumEventSequence ||
			observation.ControllerExpiresAt.IsZero() ||
			observation.ControllerExpiresAt.Location() != time.UTC ||
			!observation.ControllerExpiresAt.After(observation.ObservedAt) {
			return nil, fmt.Errorf("%w: active authority evidence is stale", ErrStartupObservationInvalid)
		}
		minimumDeadline := assignment.InitialExpiresAt
		if fresh {
			minimumDeadline = assignment.KnownExpiresAt
		}
		if observation.ControllerExpiresAt.Before(minimumDeadline) {
			return nil, fmt.Errorf("%w: controller deadline regressed", ErrStartupObservationInvalid)
		}
	case StartupDispositionInactive:
		if !observation.ControllerExpiresAt.IsZero() {
			return nil, fmt.Errorf("%w: inactive authority has a deadline", ErrStartupObservationInvalid)
		}
		switch observation.AuthorityState {
		case StartupAuthorityReleased, StartupAuthorityExpired,
			StartupAuthorityTerminal, StartupAuthoritySuperseded:
			if observation.EventSequence <= minimumEventSequence {
				return nil, fmt.Errorf("%w: inactive authority evidence is stale", ErrStartupObservationInvalid)
			}
		case StartupAuthorityAbsent:
			if observation.EventSequence != 0 {
				return nil, fmt.Errorf("%w: absent authority has an event sequence", ErrStartupObservationInvalid)
			}
		default:
			return nil, fmt.Errorf("%w: inactive authority state is invalid", ErrStartupObservationInvalid)
		}
	default:
		return nil, fmt.Errorf("%w: unsupported disposition", ErrStartupObservationInvalid)
	}

	document := startupObservationDocument{
		Schema: startupObservationSchema, ControllerID: observation.ControllerID,
		SessionID: observation.SessionID, Generation: observation.Generation,
		ClaimID: observation.ClaimID, AssignmentDigest: observation.AssignmentDigest,
		AttemptID: observation.AttemptID, LeaseID: observation.LeaseID,
		HolderID: observation.HolderID, LeaseGeneration: observation.LeaseGeneration,
		FencingToken: observation.FencingToken,
		Disposition:  observation.Disposition, AuthorityState: observation.AuthorityState,
		ObservedAt: canonicalTime(observation.ObservedAt), EventSequence: observation.EventSequence,
	}
	if !observation.ControllerExpiresAt.IsZero() {
		document.ControllerExpiresAt = canonicalTime(observation.ControllerExpiresAt)
	}
	payload, err := json.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("encode executor startup observation: %w", err)
	}
	if len(payload) == 0 || len(payload) > maxStartupObservationBytes {
		return nil, fmt.Errorf("executor startup observation exceeds %d bytes", maxStartupObservationBytes)
	}
	return payload, nil
}

func parseStartupObservation(payload []byte) (StartupObservation, error) {
	if len(payload) == 0 || len(payload) > maxStartupObservationBytes {
		return StartupObservation{}, fmt.Errorf("executor startup observation size is invalid")
	}
	var document startupObservationDocument
	if err := jsonutil.DecodeOneStrict(payload, &document); err != nil {
		return StartupObservation{}, err
	}
	if document.Schema != startupObservationSchema {
		return StartupObservation{}, fmt.Errorf("unsupported executor startup observation schema %q", document.Schema)
	}
	observedAt, err := parseCanonicalTime(document.ObservedAt)
	if err != nil {
		return StartupObservation{}, err
	}
	var expiresAt time.Time
	if document.ControllerExpiresAt != "" {
		expiresAt, err = parseCanonicalTime(document.ControllerExpiresAt)
		if err != nil {
			return StartupObservation{}, err
		}
	}
	canonical, err := json.Marshal(document)
	if err != nil {
		return StartupObservation{}, err
	}
	if !bytes.Equal(canonical, payload) {
		return StartupObservation{}, fmt.Errorf("executor startup observation is not canonical")
	}
	return StartupObservation{
		ControllerID: document.ControllerID, SessionID: document.SessionID,
		Generation: document.Generation, ClaimID: document.ClaimID,
		AssignmentDigest: document.AssignmentDigest, AttemptID: document.AttemptID,
		LeaseID: document.LeaseID, HolderID: document.HolderID,
		LeaseGeneration: document.LeaseGeneration, FencingToken: document.FencingToken,
		Disposition:    document.Disposition,
		AuthorityState: document.AuthorityState, ObservedAt: observedAt,
		ControllerExpiresAt: expiresAt, EventSequence: document.EventSequence,
	}, nil
}

func startupDispositionDigest(
	metadata journalMetadata,
	session StartupSession,
	payloads [][]byte,
) (string, error) {
	raw := make([]json.RawMessage, len(payloads))
	for index, payload := range payloads {
		raw[index] = append(json.RawMessage(nil), payload...)
	}
	payload, err := json.Marshal(startupDispositionDocument{
		Schema: startupDispositionSchema, JournalID: metadata.journalID,
		ExecutorID: metadata.executorID, ControllerID: session.ControllerID,
		SessionID: session.SessionID, Generation: session.Generation,
		SnapshotDigest: session.Snapshot.StateDigest, Observations: raw,
	})
	if err != nil {
		return "", fmt.Errorf("encode executor startup dispositions: %w", err)
	}
	digest := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(digest[:]), nil
}

func latestAssignmentEventSequence(
	ctx context.Context,
	queryer schemaQueryer,
	assignment assignmentRow,
) (int64, error) {
	assignmentValue, err := assignment.Snapshot.Assignment()
	if err != nil {
		return 0, fmt.Errorf("%w: invalid assignment snapshot", ErrCorrupt)
	}
	latest := assignmentValue.Attempt.LastEventSequence
	var payload []byte
	err = queryer.QueryRowContext(ctx, `
SELECT receipt_payload
FROM executor_heartbeats
WHERE claim_id = ? AND acknowledged_at IS NOT NULL
ORDER BY sequence DESC
LIMIT 1
`, assignment.ClaimID).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return latest, nil
	}
	if err != nil {
		return 0, err
	}
	receipt, err := parseCanonicalReceipt(payload)
	if err != nil || receipt.EventSequence < latest {
		return 0, fmt.Errorf("%w: invalid latest heartbeat receipt", ErrCorrupt)
	}
	return receipt.EventSequence, nil
}

func startupClaimIDs(
	ctx context.Context,
	queryer schemaQueryer,
	session StartupSession,
	disposition StartupDisposition,
	afterClaimID string,
	limit int,
) ([]string, error) {
	rows, err := queryer.QueryContext(ctx, `
SELECT claim_id
FROM executor_startup_dispositions
WHERE generation = ? AND session_id = ? AND disposition = ? AND claim_id > ?
ORDER BY claim_id
LIMIT ?
`, session.Generation, session.SessionID, disposition, afterClaimID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]string, 0, limit)
	for rows.Next() {
		var claimID string
		if err := rows.Scan(&claimID); err != nil {
			return nil, err
		}
		if !claimIDPattern.MatchString(claimID) {
			return nil, fmt.Errorf("%w: invalid startup claim identity", ErrCorrupt)
		}
		result = append(result, claimID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func loadStartupObservation(
	ctx context.Context,
	queryer schemaQueryer,
	session StartupSession,
	assignment AssignmentRecord,
	disposition StartupDisposition,
) (StartupObservation, int, error) {
	var generation int64
	var sessionID, storedDisposition, observedAt, payloadSHA256 string
	var payload []byte
	if err := queryer.QueryRowContext(ctx, `
SELECT generation, session_id, disposition, observed_at,
       observation_payload, observation_sha256
FROM executor_startup_dispositions
WHERE claim_id = ?
`, assignment.ClaimID).Scan(
		&generation,
		&sessionID,
		&storedDisposition,
		&observedAt,
		&payload,
		&payloadSHA256,
	); err != nil {
		return StartupObservation{}, 0, err
	}
	observation, err := parseStartupObservation(payload)
	if err != nil {
		return StartupObservation{}, 0, fmt.Errorf("%w: invalid startup observation", ErrCorrupt)
	}
	canonical, err := canonicalStartupObservation(
		observation,
		assignment,
		session,
		0,
		false,
	)
	if err != nil || !bytes.Equal(canonical, payload) {
		return StartupObservation{}, 0, fmt.Errorf("%w: startup observation changed", ErrCorrupt)
	}
	digest := sha256.Sum256(payload)
	if generation != session.Generation || sessionID != session.SessionID ||
		storedDisposition != string(disposition) || observation.Disposition != disposition ||
		observedAt != canonicalTime(observation.ObservedAt) ||
		payloadSHA256 != hex.EncodeToString(digest[:]) {
		return StartupObservation{}, 0, fmt.Errorf("%w: startup observation identity mismatch", ErrCorrupt)
	}
	return observation, len(payload), nil
}

func requireActiveStartupAuthorityCurrent(
	ctx context.Context,
	queryer schemaQueryer,
	session StartupSession,
	activatedAt time.Time,
) error {
	rows, err := queryer.QueryContext(ctx, `
SELECT claim_id, observation_payload
FROM executor_startup_dispositions
WHERE generation = ? AND session_id = ? AND disposition = 'active'
ORDER BY claim_id
`, session.Generation, session.SessionID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var claimID string
		var payload []byte
		if err := rows.Scan(&claimID, &payload); err != nil {
			return err
		}
		observation, err := parseStartupObservation(payload)
		if err != nil || observation.ClaimID != claimID {
			return fmt.Errorf("%w: invalid active observation for %q", ErrCorrupt, claimID)
		}
		if !observation.ControllerExpiresAt.After(activatedAt) {
			return fmt.Errorf("%w: claim_id %q", ErrStartupAuthorityExpired, claimID)
		}
	}
	return rows.Err()
}

func validateStartupSession(session StartupSession, phase StartupPhase) error {
	if !startupSessionIDPattern(session.SessionID) ||
		!validLowerHex(session.ControllerID, journalIdentityBytes) ||
		session.Generation <= 0 || session.Phase != phase ||
		validateReconciliationSnapshot(session.Snapshot) != nil ||
		session.StartedAt.IsZero() || session.StartedAt.Location() != time.UTC {
		return fmt.Errorf("executor startup session is invalid")
	}
	if phase == StartupPhaseReconciling {
		if !session.CommittedAt.IsZero() || session.DispositionDigest != "" {
			return fmt.Errorf("executor startup session is invalid")
		}
		return nil
	}
	if session.CommittedAt.IsZero() || session.CommittedAt.Location() != time.UTC ||
		session.CommittedAt.Before(session.StartedAt) ||
		!validPrefixedDigest(session.DispositionDigest) {
		return fmt.Errorf("executor startup session is invalid")
	}
	return nil
}

func requireStartupSessionState(
	session StartupSession,
	state startupStateRow,
	phase StartupPhase,
) error {
	if state.generation != session.Generation || state.sessionID != session.SessionID ||
		state.controllerID != session.ControllerID || state.phase != string(phase) ||
		state.snapshotDigest != session.Snapshot.StateDigest ||
		state.assignmentCount != session.Snapshot.AssignmentCount ||
		!state.startedAt.Equal(session.StartedAt) {
		return ErrStartupSessionChanged
	}
	if (phase == StartupPhaseReady || phase == StartupPhaseSupervising) &&
		(!state.committedAt.Equal(session.CommittedAt) ||
			state.dispositionDigest != session.DispositionDigest) {
		return ErrStartupSessionChanged
	}
	return nil
}

func startupSessionFromState(metadata journalMetadata, state startupStateRow) StartupSession {
	return StartupSession{
		SessionID: state.sessionID, ControllerID: state.controllerID,
		Generation: state.generation, Phase: StartupPhase(state.phase),
		Snapshot: ReconciliationSnapshot{
			JournalID: metadata.journalID, ExecutorID: metadata.executorID,
			SchemaVersion: metadata.schema, AssignmentCount: state.assignmentCount,
			StateDigest: state.snapshotDigest,
		},
		StartedAt: state.startedAt, CommittedAt: state.committedAt,
		DispositionDigest: state.dispositionDigest,
	}
}

func validateStartupCursor(cursor StartupCursor, session StartupSession) error {
	if cursor.claimID == "" && cursor.sessionID == "" && cursor.generation == 0 {
		return nil
	}
	if !claimIDPattern.MatchString(cursor.claimID) || cursor.sessionID != session.SessionID ||
		cursor.generation != session.Generation {
		return fmt.Errorf("executor startup cursor is invalid")
	}
	return nil
}

func requireStartupAssignmentSetMutable(
	ctx context.Context,
	queryer schemaQueryer,
) error {
	state, err := loadStartupState(ctx, queryer)
	if err != nil {
		return err
	}
	switch state.phase {
	case startupPhaseIdle, startupPhaseUnresolved, string(StartupPhaseReconciling):
		return nil
	case string(StartupPhaseReady), string(StartupPhaseSupervising), string(StartupPhaseAcquiring):
		return ErrStartupMutationBlocked
	default:
		return fmt.Errorf("%w: invalid executor startup phase %q", ErrCorrupt, state.phase)
	}
}

func requireStartupHeartbeatMutationAllowed(
	ctx context.Context,
	queryer schemaQueryer,
	claimID string,
) error {
	state, err := loadStartupState(ctx, queryer)
	if err != nil {
		return err
	}
	switch state.phase {
	case startupPhaseIdle, startupPhaseUnresolved, string(StartupPhaseReconciling):
		return nil
	case string(StartupPhaseReady), string(StartupPhaseAcquiring):
		return ErrStartupMutationBlocked
	case string(StartupPhaseSupervising):
		var disposition string
		if err := queryer.QueryRowContext(ctx, `
SELECT disposition
FROM executor_startup_dispositions
WHERE claim_id = ? AND generation = ? AND session_id = ?
`, claimID, state.generation, state.sessionID).Scan(&disposition); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: supervising claim_id %q has no disposition", ErrCorrupt, claimID)
			}
			return err
		}
		if disposition != string(StartupDispositionActive) {
			return ErrStartupMutationBlocked
		}
		return nil
	default:
		return fmt.Errorf("%w: invalid executor startup phase %q", ErrCorrupt, state.phase)
	}
}

func (j *Journal) newStartupSessionID() (string, error) {
	j.randomMu.Lock()
	defer j.randomMu.Unlock()
	buffer := make([]byte, startupSessionIdentityBytes)
	if _, err := io.ReadFull(j.random, buffer); err != nil {
		return "", fmt.Errorf("generate executor startup identity: %w", err)
	}
	return "startup-" + hex.EncodeToString(buffer), nil
}

func invalidateStartupState(ctx context.Context, database *sql.DB) error {
	tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := loadStartupState(ctx, tx)
	if err != nil {
		return err
	}
	// The frozen acquisition snapshot is not executable authority. Preserve it
	// across reopen until its exact pending request is resolved transactionally.
	if state.phase != string(StartupPhaseAcquiring) {
		if err := resetStartupState(ctx, tx, state); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func resetStartupState(ctx context.Context, tx *sql.Tx, state startupStateRow) error {
	if state.generation == math.MaxInt64 {
		return fmt.Errorf("executor startup generation is exhausted")
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM executor_startup_dispositions`); err != nil {
		return err
	}
	update, err := tx.ExecContext(ctx, `
UPDATE executor_startup_state
SET generation = ?, session_id = NULL, controller_id = NULL,
    phase = 'unresolved', snapshot_digest = NULL, assignment_count = NULL,
    started_at = NULL, committed_at = NULL, disposition_digest = NULL
WHERE singleton = 1 AND generation = ?
`, state.generation+1, state.generation)
	if err != nil {
		return err
	}
	changed, err := update.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return ErrStartupSessionChanged
	}
	return nil
}

func startupSessionIDPattern(value string) bool {
	return len(value) == len("startup-")+startupSessionIdentityBytes*2 &&
		len(value) > len("startup-") && value[:len("startup-")] == "startup-" &&
		validLowerHex(value[len("startup-"):], startupSessionIdentityBytes)
}
