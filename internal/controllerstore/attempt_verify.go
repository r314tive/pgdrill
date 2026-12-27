package controllerstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

func loadAttempt(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	attemptID string,
) (Attempt, bool, error) {
	return loadAttemptForSchema(ctx, queryer, databaseID, attemptID, currentSchema)
}

func loadAttemptForSchema(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	attemptID string,
	schemaVersion int,
) (Attempt, bool, error) {
	record, found, err := loadAttemptRecord(ctx, queryer, attemptID)
	if err != nil || !found {
		return Attempt{}, found, err
	}
	leases, err := loadAttemptLeasesForSchema(ctx, queryer, databaseID, attemptID, schemaVersion)
	if err != nil {
		return Attempt{}, false, err
	}
	events, err := loadAttemptEvents(ctx, queryer, databaseID, attemptID, leases)
	if err != nil {
		return Attempt{}, false, err
	}
	result, err := reconstructAttempt(record, leases, events)
	if err != nil {
		return Attempt{}, false, err
	}
	return result, true, nil
}

func loadAttempts(ctx context.Context, queryer schemaQueryer, databaseID string) ([]Attempt, error) {
	return loadAttemptsForSchema(ctx, queryer, databaseID, currentSchema)
}

func loadAttemptsForSchema(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	schemaVersion int,
) ([]Attempt, error) {
	rows, err := queryer.QueryContext(ctx, `
SELECT a.attempt_id
FROM controller_attempts AS a
JOIN controller_attempt_events AS e
  ON e.attempt_id = a.attempt_id AND e.kind = 'queued'
ORDER BY e.sequence
`)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	result := make([]Attempt, 0, len(ids))
	for _, id := range ids {
		attempt, found, err := loadAttemptForSchema(ctx, queryer, databaseID, id, schemaVersion)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("%w: attempt disappeared while loading", ErrAttemptCorrupt)
		}
		result = append(result, attempt)
	}
	return result, nil
}

func loadAttemptRecord(ctx context.Context, queryer schemaQueryer, attemptID string) (attemptRecord, bool, error) {
	var record attemptRecord
	var createdAt, admittedAt string
	err := queryer.QueryRowContext(ctx, `
SELECT a.attempt_id, a.run_id, r.spec_digest, a.attempt_number,
       a.mutation_scope, a.actor_id, a.reason, a.created_at, r.admitted_at
FROM controller_attempts AS a
LEFT JOIN controller_admitted_runs AS r ON r.run_id = a.run_id
WHERE a.attempt_id = ?
`, attemptID).Scan(&record.AttemptID, &record.RunID, &record.SpecDigest,
		&record.AttemptNumber, &record.MutationScope, &record.ActorID, &record.Reason,
		&createdAt, &admittedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return attemptRecord{}, false, nil
	}
	if err != nil {
		return attemptRecord{}, false, err
	}
	if !attemptIDPattern.MatchString(record.AttemptID) || !plannedRunIDPattern.MatchString(record.RunID) ||
		!validRunDigest(record.SpecDigest) || record.AttemptNumber < 1 {
		return attemptRecord{}, false, fmt.Errorf("%w: invalid attempt identity", ErrAttemptCorrupt)
	}
	if err := validateMutationScope(record.MutationScope); err != nil {
		return attemptRecord{}, false, fmt.Errorf("%w: invalid mutation scope", ErrAttemptCorrupt)
	}
	if err := validateInventoryID("actor_id", record.ActorID); err != nil {
		return attemptRecord{}, false, fmt.Errorf("%w: invalid attempt actor", ErrAttemptCorrupt)
	}
	if record.Reason == "" || strings.TrimSpace(record.Reason) != record.Reason {
		return attemptRecord{}, false, fmt.Errorf("%w: invalid attempt reason", ErrAttemptCorrupt)
	}
	var parseErr error
	record.CreatedAt, parseErr = parseCanonicalTime(createdAt)
	if parseErr != nil {
		return attemptRecord{}, false, fmt.Errorf("%w: invalid attempt creation time", ErrAttemptCorrupt)
	}
	record.admittedAt, parseErr = parseCanonicalTime(admittedAt)
	if parseErr != nil || record.CreatedAt.Before(record.admittedAt) {
		return attemptRecord{}, false, fmt.Errorf("%w: attempt predates run admission", ErrAttemptCorrupt)
	}
	return record, true, nil
}

func loadAttemptLeases(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	attemptID string,
) (map[string]attemptLeaseRecord, error) {
	return loadAttemptLeasesForSchema(ctx, queryer, databaseID, attemptID, currentSchema)
}

func loadAttemptLeasesForSchema(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	attemptID string,
	schemaVersion int,
) (map[string]attemptLeaseRecord, error) {
	var rows *sql.Rows
	var err error
	if schemaVersion >= 10 {
		rows, err = queryer.QueryContext(ctx, `
SELECT claim_id, lease_id, attempt_id, lease_generation, fencing_token,
       holder_id, issued_at, initial_expires_at,
       claim_stream_id, claim_epoch, claim_sequence
FROM controller_attempt_leases
WHERE attempt_id = ?
ORDER BY lease_generation
`, attemptID)
	} else {
		rows, err = queryer.QueryContext(ctx, `
SELECT claim_id, lease_id, attempt_id, lease_generation, fencing_token,
       holder_id, issued_at, initial_expires_at
FROM controller_attempt_leases
WHERE attempt_id = ?
ORDER BY lease_generation
`, attemptID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]attemptLeaseRecord)
	var expectedGeneration int64 = 1
	for rows.Next() {
		lease, err := scanLeaseForSchema(rows, schemaVersion)
		if err != nil {
			return nil, err
		}
		if err := validateLease(databaseID, lease); err != nil {
			return nil, err
		}
		if lease.Generation != expectedGeneration {
			return nil, fmt.Errorf("%w: lease generations are not contiguous", ErrAttemptCorrupt)
		}
		expectedGeneration++
		result[lease.ClaimID] = lease
	}
	return result, rows.Err()
}

func loadAttemptEvents(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	attemptID string,
	leases map[string]attemptLeaseRecord,
) ([]attemptEvent, error) {
	rows, err := queryer.QueryContext(ctx, `
SELECT sequence, event_id, attempt_id, kind, state_after, actor_id, reason,
       occurred_at, claim_id, expires_at, reconciliation_digest,
       terminal_status, report_digest
FROM controller_attempt_events
WHERE attempt_id = ?
ORDER BY sequence
`, attemptID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []attemptEvent
	for rows.Next() {
		event, err := scanAttemptEvent(rows)
		if err != nil {
			return nil, err
		}
		if err := validateAttemptEvent(databaseID, event, leases); err != nil {
			return nil, err
		}
		result = append(result, event)
	}
	return result, rows.Err()
}

func scanAttemptEvent(scanner interface{ Scan(...any) error }) (attemptEvent, error) {
	var event attemptEvent
	var kind, state, occurredAt string
	var claimID, expiresAt, reconciliationDigest, terminalStatus, reportDigest sql.NullString
	if err := scanner.Scan(&event.Sequence, &event.EventID, &event.AttemptID, &kind, &state,
		&event.ActorID, &event.Reason, &occurredAt, &claimID, &expiresAt,
		&reconciliationDigest, &terminalStatus, &reportDigest); err != nil {
		return attemptEvent{}, err
	}
	event.Kind, event.StateAfter = attemptEventKind(kind), AttemptState(state)
	var err error
	event.OccurredAt, err = parseCanonicalTime(occurredAt)
	if err != nil {
		return attemptEvent{}, fmt.Errorf("%w: invalid attempt event time", ErrAttemptCorrupt)
	}
	if claimID.Valid {
		event.ClaimID = claimID.String
	}
	if expiresAt.Valid {
		event.ExpiresAt, err = parseCanonicalTime(expiresAt.String)
		if err != nil {
			return attemptEvent{}, fmt.Errorf("%w: invalid attempt event expiry", ErrAttemptCorrupt)
		}
	}
	if reconciliationDigest.Valid {
		event.ReconciliationDigest = reconciliationDigest.String
	}
	if terminalStatus.Valid {
		event.TerminalStatus = terminalStatus.String
	}
	if reportDigest.Valid {
		event.ReportDigest = reportDigest.String
	}
	return event, nil
}

func validateAttemptEvent(
	databaseID string,
	event attemptEvent,
	leases map[string]attemptLeaseRecord,
) error {
	if event.Sequence < 1 || !validRawSHA256(event.EventID) || !attemptIDPattern.MatchString(event.AttemptID) {
		return fmt.Errorf("%w: invalid attempt event identity", ErrAttemptCorrupt)
	}
	if err := validateInventoryID("actor_id", event.ActorID); err != nil {
		return fmt.Errorf("%w: invalid attempt event actor", ErrAttemptCorrupt)
	}
	if event.Reason == "" || strings.TrimSpace(event.Reason) != event.Reason {
		return fmt.Errorf("%w: invalid attempt event reason", ErrAttemptCorrupt)
	}
	if event.ClaimID != "" {
		lease, ok := leases[event.ClaimID]
		if !ok || lease.AttemptID != event.AttemptID {
			return fmt.Errorf("%w: attempt event references an invalid lease", ErrAttemptCorrupt)
		}
	}
	validShape := false
	switch event.Kind {
	case eventQueued:
		validShape = event.StateAfter == AttemptStateQueued && event.ClaimID == "" && event.ExpiresAt.IsZero()
	case eventLeaseAcquired:
		validShape = event.StateAfter == AttemptStateLeased && event.ClaimID != "" && !event.ExpiresAt.IsZero()
	case eventLeaseRenewed:
		validShape = (event.StateAfter == AttemptStateLeased || event.StateAfter == AttemptStateRunning) &&
			event.ClaimID != "" && !event.ExpiresAt.IsZero()
	case eventExecutionStarted:
		validShape = event.StateAfter == AttemptStateRunning && event.ClaimID != "" && event.ExpiresAt.IsZero()
	case eventLeaseReleased:
		validShape = event.StateAfter == AttemptStateQueued && event.ClaimID != "" && event.ExpiresAt.IsZero()
	case eventLeaseExpired:
		validShape = (event.StateAfter == AttemptStateQueued || event.StateAfter == AttemptStateReconciliationRequired) &&
			event.ClaimID != "" && event.ExpiresAt.IsZero()
	case eventReconciliationCompleted:
		validShape = event.StateAfter == AttemptStateQueued && event.ClaimID != "" &&
			validRunDigest(event.ReconciliationDigest) && event.ExpiresAt.IsZero()
	case eventTerminal:
		validShape = event.StateAfter == AttemptStateTerminal && event.ClaimID != "" &&
			validTerminalStatus(event.TerminalStatus) && validRunDigest(event.ReportDigest) && event.ExpiresAt.IsZero()
	}
	if event.Kind != eventReconciliationCompleted && event.ReconciliationDigest != "" {
		validShape = false
	}
	if event.Kind != eventTerminal && (event.TerminalStatus != "" || event.ReportDigest != "") {
		validShape = false
	}
	if !validShape {
		return fmt.Errorf("%w: invalid attempt event shape", ErrAttemptCorrupt)
	}
	payload, err := json.Marshal(eventEnvelope(databaseID, event))
	if err != nil || sha256Hex(payload) != event.EventID {
		return fmt.Errorf("%w: attempt event identity mismatch", ErrAttemptCorrupt)
	}
	return nil
}

func reconstructAttempt(
	record attemptRecord,
	leases map[string]attemptLeaseRecord,
	events []attemptEvent,
) (Attempt, error) {
	if len(events) == 0 {
		return Attempt{}, fmt.Errorf("%w: attempt has no creation event", ErrAttemptCorrupt)
	}
	result := record.Attempt
	var active *AttemptLease
	var lastEventAt time.Time
	usedLeases := make(map[string]struct{})
	for index, event := range events {
		if event.AttemptID != record.AttemptID || event.OccurredAt.Before(record.CreatedAt) ||
			(index > 0 && event.OccurredAt.Before(lastEventAt)) {
			return Attempt{}, fmt.Errorf("%w: attempt event order is invalid", ErrAttemptCorrupt)
		}
		if index == 0 {
			if event.Kind != eventQueued || !event.OccurredAt.Equal(record.CreatedAt) ||
				event.ActorID != record.ActorID || event.Reason != record.Reason {
				return Attempt{}, fmt.Errorf("%w: attempt creation event mismatch", ErrAttemptCorrupt)
			}
			result.State = AttemptStateQueued
			result.CreatedSequence = event.Sequence
			lastEventAt = event.OccurredAt
			result.LastEventSequence = event.Sequence
			continue
		}
		lease := leases[event.ClaimID]
		switch event.Kind {
		case eventLeaseAcquired:
			if result.State != AttemptStateQueued || !event.OccurredAt.Equal(lease.IssuedAt) ||
				!event.ExpiresAt.Equal(lease.InitialExpiresAt) || event.ActorID != lease.HolderID {
				return Attempt{}, fmt.Errorf("%w: invalid lease acquisition transition", ErrAttemptCorrupt)
			}
			if _, exists := usedLeases[event.ClaimID]; exists {
				return Attempt{}, fmt.Errorf("%w: lease was acquired more than once", ErrAttemptCorrupt)
			}
			usedLeases[event.ClaimID] = struct{}{}
			active = cloneLease(&lease.AttemptLease)
			result.State = AttemptStateLeased
		case eventLeaseRenewed:
			if active == nil || active.ClaimID != event.ClaimID ||
				(result.State != AttemptStateLeased && result.State != AttemptStateRunning) ||
				!event.OccurredAt.Before(active.ExpiresAt) || !event.ExpiresAt.After(active.ExpiresAt) {
				return Attempt{}, fmt.Errorf("%w: invalid lease renewal transition", ErrAttemptCorrupt)
			}
			active.ExpiresAt = event.ExpiresAt
		case eventExecutionStarted:
			if result.State != AttemptStateLeased || active == nil || active.ClaimID != event.ClaimID ||
				!event.OccurredAt.Before(active.ExpiresAt) {
				return Attempt{}, fmt.Errorf("%w: invalid execution-start transition", ErrAttemptCorrupt)
			}
			result.State = AttemptStateRunning
		case eventLeaseReleased:
			if result.State != AttemptStateLeased || active == nil || active.ClaimID != event.ClaimID ||
				!event.OccurredAt.Before(active.ExpiresAt) {
				return Attempt{}, fmt.Errorf("%w: invalid lease-release transition", ErrAttemptCorrupt)
			}
			active = nil
			result.State = AttemptStateQueued
		case eventLeaseExpired:
			if active == nil || active.ClaimID != event.ClaimID || event.OccurredAt.Before(active.ExpiresAt) {
				return Attempt{}, fmt.Errorf("%w: invalid lease-expiry transition", ErrAttemptCorrupt)
			}
			if result.State == AttemptStateLeased && event.StateAfter == AttemptStateQueued {
				active = nil
				result.State = AttemptStateQueued
			} else if result.State == AttemptStateRunning && event.StateAfter == AttemptStateReconciliationRequired {
				result.State = AttemptStateReconciliationRequired
			} else {
				return Attempt{}, fmt.Errorf("%w: invalid expired-lease state", ErrAttemptCorrupt)
			}
		case eventReconciliationCompleted:
			if result.State != AttemptStateReconciliationRequired || active == nil || active.ClaimID != event.ClaimID {
				return Attempt{}, fmt.Errorf("%w: invalid reconciliation transition", ErrAttemptCorrupt)
			}
			active = nil
			result.State = AttemptStateQueued
		case eventTerminal:
			if result.State != AttemptStateRunning || active == nil || active.ClaimID != event.ClaimID ||
				!event.OccurredAt.Before(active.ExpiresAt) {
				return Attempt{}, fmt.Errorf("%w: invalid terminal transition", ErrAttemptCorrupt)
			}
			result.Terminal = &AttemptTerminalRecord{Status: event.TerminalStatus, ReportDigest: event.ReportDigest, OccurredAt: event.OccurredAt}
			active = nil
			result.State = AttemptStateTerminal
		default:
			return Attempt{}, fmt.Errorf("%w: duplicate attempt creation event", ErrAttemptCorrupt)
		}
		if result.State != event.StateAfter {
			return Attempt{}, fmt.Errorf("%w: attempt event state does not match transition", ErrAttemptCorrupt)
		}
		lastEventAt = event.OccurredAt
		result.LastEventSequence = event.Sequence
	}
	if len(usedLeases) != len(leases) {
		return Attempt{}, fmt.Errorf("%w: attempt contains an unused lease", ErrAttemptCorrupt)
	}
	result.Lease = active
	result.UpdatedAt = lastEventAt
	return result, nil
}

func cloneLease(value *AttemptLease) *AttemptLease {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func verifyAttempts(ctx context.Context, queryer schemaQueryer, schemaVersion int) error {
	if schemaVersion < 4 || schemaVersion > currentSchema {
		return fmt.Errorf("%w: attempts are unavailable in schema version %d", ErrUnsupportedSchema, schemaVersion)
	}
	metadata, err := validateSchemaMetadata(ctx, queryer, schemaVersion)
	if err != nil {
		return err
	}
	head, err := loadAttemptState(ctx, queryer)
	if err != nil {
		return err
	}
	attempts, err := loadAttemptsForSchema(ctx, queryer, metadata.databaseID, schemaVersion)
	if err != nil {
		return err
	}
	var storedAttemptCount int
	if err := queryer.QueryRowContext(ctx, `SELECT count(*) FROM controller_attempts`).Scan(&storedAttemptCount); err != nil {
		return err
	}
	if storedAttemptCount != len(attempts) {
		return fmt.Errorf(
			"%w: found %d reconstructable attempts for %d records",
			ErrAttemptCorrupt,
			len(attempts),
			storedAttemptCount,
		)
	}
	activeRuns := make(map[string]string)
	activeScopes := make(map[string]string)
	for _, attempt := range attempts {
		if attempt.State != AttemptStateTerminal {
			if previous, exists := activeRuns[attempt.RunID]; exists {
				return fmt.Errorf("%w: run has active attempts %q and %q", ErrAttemptCorrupt, previous, attempt.AttemptID)
			}
			activeRuns[attempt.RunID] = attempt.AttemptID
		}
		if attempt.State == AttemptStateLeased || attempt.State == AttemptStateRunning ||
			attempt.State == AttemptStateReconciliationRequired {
			if previous, exists := activeScopes[attempt.MutationScope]; exists {
				return fmt.Errorf("%w: mutation scope is held by %q and %q", ErrAttemptCorrupt, previous, attempt.AttemptID)
			}
			activeScopes[attempt.MutationScope] = attempt.AttemptID
		}
	}

	rows, err := queryer.QueryContext(ctx, `
SELECT sequence, occurred_at FROM controller_attempt_events ORDER BY sequence
`)
	if err != nil {
		return err
	}
	var count int64
	var lastTime time.Time
	for rows.Next() {
		var sequence int64
		var raw string
		if err := rows.Scan(&sequence, &raw); err != nil {
			rows.Close()
			return err
		}
		count++
		if sequence != count {
			rows.Close()
			return fmt.Errorf("%w: attempt event sequences are not contiguous", ErrAttemptCorrupt)
		}
		parsed, err := parseCanonicalTime(raw)
		if err != nil || parsed.Before(metadata.createdAt) || (count > 1 && parsed.Before(lastTime)) {
			rows.Close()
			return fmt.Errorf("%w: attempt event times are not monotonic", ErrAttemptCorrupt)
		}
		lastTime = parsed
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count != head.lastSequence || (count == 0 && !head.lastEventAt.IsZero()) ||
		(count > 0 && !head.lastEventAt.Equal(lastTime)) {
		return fmt.Errorf("%w: attempt event head does not match ledger", ErrAttemptCorrupt)
	}

	var leaseRows *sql.Rows
	if schemaVersion >= 10 {
		leaseRows, err = queryer.QueryContext(ctx, `
SELECT claim_id, lease_id, attempt_id, lease_generation, fencing_token,
       holder_id, issued_at, initial_expires_at,
       claim_stream_id, claim_epoch, claim_sequence
FROM controller_attempt_leases
ORDER BY fencing_token
`)
	} else {
		leaseRows, err = queryer.QueryContext(ctx, `
SELECT claim_id, lease_id, attempt_id, lease_generation, fencing_token,
       holder_id, issued_at, initial_expires_at
FROM controller_attempt_leases
ORDER BY fencing_token
`)
	}
	if err != nil {
		return err
	}
	var token int64
	for leaseRows.Next() {
		lease, err := scanLeaseForSchema(leaseRows, schemaVersion)
		if err != nil {
			leaseRows.Close()
			return err
		}
		if err := validateLease(metadata.databaseID, lease); err != nil {
			leaseRows.Close()
			return err
		}
		token++
		if lease.FencingToken != token {
			leaseRows.Close()
			return fmt.Errorf("%w: fencing tokens are not contiguous", ErrAttemptCorrupt)
		}
	}
	if err := leaseRows.Close(); err != nil {
		return err
	}
	if err := leaseRows.Err(); err != nil {
		return err
	}
	if token != head.lastFencingToken {
		return fmt.Errorf("%w: fencing token head does not match leases", ErrAttemptCorrupt)
	}
	return nil
}
