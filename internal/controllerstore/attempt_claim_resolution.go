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
	"time"

	"github.com/r314tive/pgdrill/internal/jsonutil"
)

const (
	attemptClaimResolutionSchemaV1 = "pgdrill.controller-attempt-claim-resolution/v1"
	attemptClaimResolutionSchemaV2 = "pgdrill.controller-attempt-claim-resolution/v2"
	attemptClaimResolutionSchema   = "pgdrill.controller-attempt-claim-resolution/v3"
	maxAttemptClaimResolutionBytes = 16 << 10
)

var (
	// ErrAttemptClaimResolved identifies a claim identity that the controller
	// has durably closed without an active assignment in its current state.
	ErrAttemptClaimResolved = errors.New("controller attempt claim is resolved")
)

// AttemptClaimDisposition describes why an exact claim identity can no longer
// produce an assignment.
type AttemptClaimDisposition string

const (
	// AttemptClaimUnassigned means the controller atomically reserved a claim
	// identity that had never acquired a lease.
	AttemptClaimUnassigned AttemptClaimDisposition = "unassigned"
	// AttemptClaimInactive means the claim acquired a lease whose authority was
	// durably ended by a later controller event.
	AttemptClaimInactive AttemptClaimDisposition = "inactive"
)

// AttemptClaimResolutionLease identifies the historical lease associated with
// an inactive claim resolution.
type AttemptClaimResolutionLease struct {
	AttemptID        string
	LeaseID          string
	Generation       int64
	FencingToken     int64
	IssuedAt         time.Time
	InitialExpiresAt time.Time
}

// AttemptClaimResolutionEvent identifies the controller event that ended a
// historical claim's authority.
type AttemptClaimResolutionEvent struct {
	Sequence   int64
	EventID    string
	Kind       string
	OccurredAt time.Time
}

// AttemptClaimResolution is immutable controller evidence that one claim
// identity cannot acquire work in the named controller state. ClaimEpoch names
// the request lineage, ControllerEpoch names the lineage that returned or
// confirmed the evidence, and ResolvedAt remains the original closure time.
// ResolutionID binds all fields to one controller database, but is not a
// signature.
type AttemptClaimResolution struct {
	DatabaseID      string
	ClaimEpoch      string
	ControllerEpoch string
	StreamID        string
	ClaimSequence   int64
	Sequence        int64
	ResolutionID    string
	ClaimID         string
	HolderID        string
	LeaseDuration   time.Duration
	Disposition     AttemptClaimDisposition
	Lease           *AttemptClaimResolutionLease
	InactiveEvent   *AttemptClaimResolutionEvent
	ResolvedAt      time.Time
}

// AttemptClaimReconcileResult returns either the still-active assignment or
// immutable evidence that the exact claim identity has been closed in the
// current controller state.
type AttemptClaimReconcileResult struct {
	Assignment        *Attempt
	Resolution        *AttemptClaimResolution
	Retired           *RetiredClaimReceipt
	ResolutionCreated bool
}

type attemptClaimResolutionState struct {
	lastSequence   int64
	lastResolvedAt time.Time
}

type attemptClaimResolutionDocument struct {
	SchemaVersion   string                               `json:"schema_version"`
	DatabaseID      string                               `json:"database_id"`
	ClaimEpoch      string                               `json:"claim_epoch,omitempty"`
	ControllerEpoch string                               `json:"controller_epoch,omitempty"`
	StreamID        string                               `json:"claim_stream_id,omitempty"`
	ClaimSequence   int64                                `json:"claim_sequence,omitempty"`
	Sequence        int64                                `json:"sequence"`
	ResolutionID    string                               `json:"resolution_id"`
	ClaimID         string                               `json:"claim_id"`
	HolderID        string                               `json:"holder_id"`
	LeaseDuration   int64                                `json:"lease_duration_ns"`
	Disposition     AttemptClaimDisposition              `json:"disposition"`
	Lease           *attemptClaimResolutionLeaseDocument `json:"lease,omitempty"`
	InactiveEvent   *attemptClaimResolutionEventDocument `json:"inactive_event,omitempty"`
	ResolvedAt      string                               `json:"resolved_at"`
}

type attemptClaimResolutionEnvelope struct {
	SchemaVersion   string                               `json:"schema_version"`
	DatabaseID      string                               `json:"database_id"`
	ClaimEpoch      string                               `json:"claim_epoch,omitempty"`
	ControllerEpoch string                               `json:"controller_epoch,omitempty"`
	StreamID        string                               `json:"claim_stream_id,omitempty"`
	ClaimSequence   int64                                `json:"claim_sequence,omitempty"`
	Sequence        int64                                `json:"sequence"`
	ClaimID         string                               `json:"claim_id"`
	HolderID        string                               `json:"holder_id"`
	LeaseDuration   int64                                `json:"lease_duration_ns"`
	Disposition     AttemptClaimDisposition              `json:"disposition"`
	Lease           *attemptClaimResolutionLeaseDocument `json:"lease,omitempty"`
	InactiveEvent   *attemptClaimResolutionEventDocument `json:"inactive_event,omitempty"`
	ResolvedAt      string                               `json:"resolved_at"`
}

type attemptClaimResolutionLeaseDocument struct {
	AttemptID        string `json:"attempt_id"`
	LeaseID          string `json:"lease_id"`
	Generation       int64  `json:"generation"`
	FencingToken     int64  `json:"fencing_token"`
	IssuedAt         string `json:"issued_at"`
	InitialExpiresAt string `json:"initial_expires_at"`
}

type attemptClaimResolutionEventDocument struct {
	Sequence   int64  `json:"sequence"`
	EventID    string `json:"event_id"`
	Kind       string `json:"kind"`
	OccurredAt string `json:"occurred_at"`
}

// Validate checks the complete content-bound resolution receipt.
func (r AttemptClaimResolution) Validate() error {
	if !validLowerHex(r.DatabaseID, databaseIdentityLen) || r.Sequence < 1 ||
		!validRawSHA256(r.ResolutionID) || !claimIDPattern.MatchString(r.ClaimID) {
		return fmt.Errorf("invalid controller attempt claim resolution identity")
	}
	if _, err := attemptClaimResolutionSchemaFor(r); err != nil {
		return err
	}
	if err := validateInventoryID("holder_id", r.HolderID); err != nil {
		return err
	}
	if err := validateLeaseDuration(r.LeaseDuration); err != nil {
		return err
	}
	if r.ResolvedAt.IsZero() || r.ResolvedAt.Location() != time.UTC {
		return fmt.Errorf("controller attempt claim resolution time must be a non-zero UTC timestamp")
	}
	switch r.Disposition {
	case AttemptClaimUnassigned:
		if r.Lease != nil || r.InactiveEvent != nil {
			return fmt.Errorf("unassigned controller attempt claim resolution contains lease evidence")
		}
	case AttemptClaimInactive:
		if err := validateAttemptClaimResolutionLease(r); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported controller attempt claim disposition %q", r.Disposition)
	}
	expected, err := attemptClaimResolutionIdentity(r)
	if err != nil {
		return err
	}
	if expected != r.ResolutionID {
		return fmt.Errorf("controller attempt claim resolution identity mismatch")
	}
	return nil
}

func validateAttemptClaimResolutionLease(r AttemptClaimResolution) error {
	if r.Lease == nil || r.InactiveEvent == nil {
		return fmt.Errorf("inactive controller attempt claim resolution lacks lease evidence")
	}
	lease := r.Lease
	event := r.InactiveEvent
	if !attemptIDPattern.MatchString(lease.AttemptID) || !validRawSHA256(lease.LeaseID) ||
		lease.Generation < 1 || lease.FencingToken < 1 ||
		lease.IssuedAt.IsZero() || lease.IssuedAt.Location() != time.UTC ||
		lease.InitialExpiresAt.IsZero() || lease.InitialExpiresAt.Location() != time.UTC ||
		!lease.InitialExpiresAt.After(lease.IssuedAt) ||
		lease.InitialExpiresAt.Sub(lease.IssuedAt) != r.LeaseDuration {
		return fmt.Errorf("invalid inactive controller attempt claim lease evidence")
	}
	if event.Sequence < 1 || !validRawSHA256(event.EventID) ||
		!isAttemptClaimDeactivationKind(attemptEventKind(event.Kind)) ||
		event.OccurredAt.IsZero() || event.OccurredAt.Location() != time.UTC ||
		event.OccurredAt.Before(lease.IssuedAt) || r.ResolvedAt.Before(event.OccurredAt) {
		return fmt.Errorf("invalid inactive controller attempt claim event evidence")
	}
	return nil
}

// CanonicalJSON returns the canonical internal receipt representation.
func (r AttemptClaimResolution) CanonicalJSON() ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(attemptClaimResolutionDocumentFor(r))
	if err != nil {
		return nil, fmt.Errorf("encode controller attempt claim resolution: %w", err)
	}
	if len(payload) == 0 || len(payload) > maxAttemptClaimResolutionBytes {
		return nil, fmt.Errorf(
			"controller attempt claim resolution exceeds %d bytes",
			maxAttemptClaimResolutionBytes,
		)
	}
	return payload, nil
}

// ParseAttemptClaimResolution parses the supported canonical internal receipt
// schemas.
func ParseAttemptClaimResolution(payload []byte) (AttemptClaimResolution, error) {
	if len(payload) == 0 || len(payload) > maxAttemptClaimResolutionBytes {
		return AttemptClaimResolution{}, fmt.Errorf("controller attempt claim resolution size is invalid")
	}
	var document attemptClaimResolutionDocument
	if err := jsonutil.DecodeOneStrict(payload, &document); err != nil {
		return AttemptClaimResolution{}, fmt.Errorf("parse controller attempt claim resolution: %w", err)
	}
	resolution, err := document.attemptClaimResolution()
	if err != nil {
		return AttemptClaimResolution{}, err
	}
	canonical, err := resolution.CanonicalJSON()
	if err != nil {
		return AttemptClaimResolution{}, err
	}
	if !bytes.Equal(payload, canonical) {
		return AttemptClaimResolution{}, fmt.Errorf("controller attempt claim resolution is not canonical")
	}
	return resolution, nil
}

// ReconcileAttemptClaim atomically returns an existing active assignment or
// durably closes the exact claim identity in the current controller state. A
// delayed ClaimNextAttempt call against that state cannot reuse the identity.
func (s *Store) ReconcileAttemptClaim(
	ctx context.Context,
	request ClaimRequest,
) (AttemptClaimReconcileResult, error) {
	return s.reconcileAttemptClaim(ctx, request, attemptOptions{now: time.Now})
}

func (s *Store) reconcileAttemptClaim(
	ctx context.Context,
	request ClaimRequest,
	options attemptOptions,
) (AttemptClaimReconcileResult, error) {
	if err := validateClaimRequest(ctx, request, options.now); err != nil {
		return AttemptClaimReconcileResult{}, err
	}
	var result AttemptClaimReconcileResult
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
		retired, found, err := retiredClaimReceiptForRequest(
			ctx, tx, metadata, epoch.EpochID, request,
		)
		if err != nil {
			return err
		}
		if found {
			result.Retired = &retired
			return tx.Commit()
		}
		existing, found, err := loadAttemptClaimResolutionByClaim(ctx, tx, metadata, request.ClaimID)
		if err != nil {
			return err
		}
		if found {
			if !matchesAttemptClaimResolutionRequest(existing, request) {
				return fmt.Errorf(
					"%w: claim_id %q resolution is bound to different input",
					ErrAttemptConflict,
					request.ClaimID,
				)
			}
			confirmed, err := confirmAttemptClaimResolution(existing, epoch.EpochID)
			if err != nil {
				return err
			}
			result.Resolution = &confirmed
			return tx.Commit()
		}
		lease, leaseFound, err := loadLeaseByClaim(ctx, tx, metadata.databaseID, request.ClaimID)
		if err != nil {
			return err
		}
		if leaseFound {
			if !matchesLeaseRequest(lease, request) {
				return fmt.Errorf(
					"%w: claim_id %q is already bound to different input",
					ErrAttemptConflict,
					request.ClaimID,
				)
			}
			attempt, attemptFound, err := loadAttempt(ctx, tx, metadata.databaseID, lease.AttemptID)
			if err != nil {
				return err
			}
			if !attemptFound {
				return fmt.Errorf("%w: resolved claim attempt is absent", ErrAttemptCorrupt)
			}
			if attempt.Lease != nil && attempt.Lease.ClaimID == request.ClaimID &&
				(attempt.State == AttemptStateLeased || attempt.State == AttemptStateRunning) {
				if request.AssignmentEpoch != epoch.EpochID {
					return fmt.Errorf(
						"%w: stale claim_id %q collides with active authority",
						ErrAttemptConflict,
						request.ClaimID,
					)
				}
				if err := requireAssignmentAllowed(ctx, tx); err != nil {
					return err
				}
				assignment := attempt
				result.Assignment = &assignment
				return tx.Commit()
			}
		}

		var streamPosition claimStreamPosition
		advanceStream := false
		if !leaseFound && request.AssignmentEpoch == epoch.EpochID && claimRequestHasStream(request) {
			streamPosition, err = requireNextClaimStreamPosition(ctx, tx, metadata, request)
			if err != nil {
				return err
			}
			advanceStream = true
		}

		resolvedAt, sequence, err := nextAttemptClaimResolution(ctx, tx, metadata, options.now)
		if err != nil {
			return err
		}
		resolution := AttemptClaimResolution{
			DatabaseID: metadata.databaseID,
			ClaimEpoch: request.AssignmentEpoch, ControllerEpoch: epoch.EpochID,
			StreamID: request.StreamID, ClaimSequence: request.Sequence,
			Sequence: sequence,
			ClaimID:  request.ClaimID, HolderID: request.HolderID,
			LeaseDuration: request.LeaseDuration, ResolvedAt: resolvedAt,
			Disposition: AttemptClaimUnassigned,
		}
		if leaseFound {
			event, err := loadAttemptClaimDeactivationEvent(ctx, tx, metadata.databaseID, lease)
			if err != nil {
				return err
			}
			resolution.Disposition = AttemptClaimInactive
			resolution.Lease = resolutionLeaseFrom(lease)
			resolution.InactiveEvent = resolutionEventFrom(event)
		}
		resolution.ResolutionID, err = attemptClaimResolutionIdentity(resolution)
		if err != nil {
			return err
		}
		if err := insertAttemptClaimResolution(ctx, tx, resolution); err != nil {
			return err
		}
		if advanceStream {
			if err := advanceClaimStreamPosition(ctx, tx, streamPosition, request); err != nil {
				return err
			}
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
		result.Resolution = &resolution
		result.ResolutionCreated = true
		return nil
	})
	if err != nil {
		return AttemptClaimReconcileResult{}, fmt.Errorf("reconcile controller attempt claim: %w", err)
	}
	return result, nil
}

func validateClaimRequest(ctx context.Context, request ClaimRequest, now func() time.Time) error {
	if ctx == nil {
		return fmt.Errorf("controller attempt claim context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !claimIDPattern.MatchString(request.ClaimID) {
		return fmt.Errorf("invalid controller claim id %q", request.ClaimID)
	}
	if !validRawSHA256(request.AssignmentEpoch) {
		return fmt.Errorf("invalid controller assignment epoch")
	}
	hasStreamID := request.StreamID != ""
	hasSequence := request.Sequence != 0
	if hasStreamID != hasSequence {
		return fmt.Errorf("controller claim stream id and sequence must be supplied together")
	}
	if hasStreamID && (!validLowerHex(request.StreamID, databaseIdentityLen) || request.Sequence < 1) {
		return fmt.Errorf("invalid controller claim stream position")
	}
	if err := validateInventoryID("holder_id", request.HolderID); err != nil {
		return err
	}
	if err := validateLeaseDuration(request.LeaseDuration); err != nil {
		return err
	}
	if now == nil {
		return fmt.Errorf("controller attempt clock is required")
	}
	return nil
}

func matchesLeaseRequest(lease attemptLeaseRecord, request ClaimRequest) bool {
	if lease.ClaimID != request.ClaimID ||
		lease.HolderID != request.HolderID ||
		lease.InitialExpiresAt.Sub(lease.IssuedAt) != request.LeaseDuration {
		return false
	}
	if lease.StreamID == "" && lease.ClaimSequence == 0 && lease.AssignmentEpoch == "" {
		return request.StreamID == "" && request.Sequence == 0
	}
	return lease.StreamID == request.StreamID &&
		lease.ClaimSequence == request.Sequence &&
		lease.AssignmentEpoch == request.AssignmentEpoch
}

func nextAttemptClaimResolution(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
	now func() time.Time,
) (time.Time, int64, error) {
	resolvedAt, _, err := attemptObservationTime(ctx, queryer, metadata, now)
	if err != nil {
		return time.Time{}, 0, err
	}
	state, err := loadAttemptClaimResolutionState(ctx, queryer)
	if err != nil {
		return time.Time{}, 0, err
	}
	if state.lastSequence == math.MaxInt64 {
		return time.Time{}, 0, fmt.Errorf("controller attempt claim resolution sequence is exhausted")
	}
	if !state.lastResolvedAt.IsZero() && resolvedAt.Before(state.lastResolvedAt) {
		return time.Time{}, 0, fmt.Errorf("controller attempt claim resolution time precedes durable state")
	}
	return resolvedAt, state.lastSequence + 1, nil
}

func insertAttemptClaimResolution(
	ctx context.Context,
	tx *sql.Tx,
	resolution AttemptClaimResolution,
) error {
	if err := resolution.Validate(); err != nil {
		return err
	}
	var attemptID, leaseID, inactiveEventSequence any
	if resolution.Lease != nil {
		attemptID = resolution.Lease.AttemptID
		leaseID = resolution.Lease.LeaseID
		inactiveEventSequence = resolution.InactiveEvent.Sequence
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO controller_attempt_claim_resolutions (
    sequence, resolution_id, claim_id, claim_epoch, controller_epoch,
    claim_stream_id, claim_sequence,
    holder_id, lease_duration_ns,
    disposition, attempt_id, lease_id, inactive_event_sequence, resolved_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, resolution.Sequence, resolution.ResolutionID, resolution.ClaimID,
		resolution.ClaimEpoch, resolution.ControllerEpoch,
		nullable(resolution.StreamID), nullableInt64(resolution.ClaimSequence),
		resolution.HolderID, int64(resolution.LeaseDuration), string(resolution.Disposition),
		attemptID, leaseID, inactiveEventSequence,
		resolution.ResolvedAt.UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	updated, err := tx.ExecContext(ctx, `
UPDATE controller_attempt_claim_resolution_state
SET last_sequence = ?, last_resolved_at = ?
WHERE singleton = 1 AND last_sequence = ?
`, resolution.Sequence, resolution.ResolvedAt.UTC().Format(time.RFC3339Nano), resolution.Sequence-1)
	if err != nil {
		return err
	}
	rows, err := updated.RowsAffected()
	if err != nil {
		return err
	}
	if rows != 1 {
		return fmt.Errorf("%w: claim resolution state changed during commit", ErrAttemptConflict)
	}
	return nil
}

func loadAttemptClaimResolutionState(
	ctx context.Context,
	queryer schemaQueryer,
) (attemptClaimResolutionState, error) {
	var result attemptClaimResolutionState
	var resolvedAt sql.NullString
	if err := queryer.QueryRowContext(ctx, `
SELECT last_sequence, last_resolved_at
FROM controller_attempt_claim_resolution_state
WHERE singleton = 1
`).Scan(&result.lastSequence, &resolvedAt); err != nil {
		return attemptClaimResolutionState{}, fmt.Errorf("%w: read claim resolution state: %v", ErrAttemptCorrupt, err)
	}
	if result.lastSequence < 0 || (result.lastSequence == 0 && resolvedAt.Valid) ||
		(result.lastSequence > 0 && !resolvedAt.Valid) {
		return attemptClaimResolutionState{}, fmt.Errorf("%w: invalid claim resolution state", ErrAttemptCorrupt)
	}
	if resolvedAt.Valid {
		parsed, err := parseCanonicalTime(resolvedAt.String)
		if err != nil {
			return attemptClaimResolutionState{}, fmt.Errorf("%w: invalid claim resolution state time", ErrAttemptCorrupt)
		}
		result.lastResolvedAt = parsed
	}
	return result, nil
}

func loadAttemptClaimResolutionByClaim(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
	claimID string,
) (AttemptClaimResolution, bool, error) {
	var resolution AttemptClaimResolution
	var leaseDuration int64
	var disposition, resolvedAt string
	var claimEpoch, controllerEpoch, streamID sql.NullString
	var claimSequence sql.NullInt64
	var attemptID, leaseID sql.NullString
	var inactiveEventSequence sql.NullInt64
	var err error
	if metadata.schema >= 10 {
		err = queryer.QueryRowContext(ctx, `
SELECT sequence, resolution_id, claim_id, claim_epoch, controller_epoch,
       claim_stream_id, claim_sequence,
       holder_id, lease_duration_ns, disposition, attempt_id, lease_id,
       inactive_event_sequence, resolved_at
FROM controller_attempt_claim_resolutions
WHERE claim_id = ?
`, claimID).Scan(&resolution.Sequence, &resolution.ResolutionID, &resolution.ClaimID,
			&claimEpoch, &controllerEpoch, &streamID, &claimSequence,
			&resolution.HolderID, &leaseDuration, &disposition, &attemptID,
			&leaseID, &inactiveEventSequence, &resolvedAt)
	} else if metadata.schema >= 8 {
		err = queryer.QueryRowContext(ctx, `
SELECT sequence, resolution_id, claim_id, claim_epoch, controller_epoch,
       holder_id, lease_duration_ns, disposition, attempt_id, lease_id,
       inactive_event_sequence, resolved_at
FROM controller_attempt_claim_resolutions
WHERE claim_id = ?
`, claimID).Scan(&resolution.Sequence, &resolution.ResolutionID, &resolution.ClaimID,
			&claimEpoch, &controllerEpoch, &resolution.HolderID, &leaseDuration,
			&disposition, &attemptID, &leaseID, &inactiveEventSequence, &resolvedAt)
	} else {
		err = queryer.QueryRowContext(ctx, `
SELECT sequence, resolution_id, claim_id, holder_id, lease_duration_ns,
       disposition, attempt_id, lease_id, inactive_event_sequence, resolved_at
FROM controller_attempt_claim_resolutions
WHERE claim_id = ?
`, claimID).Scan(&resolution.Sequence, &resolution.ResolutionID, &resolution.ClaimID,
			&resolution.HolderID, &leaseDuration, &disposition, &attemptID, &leaseID,
			&inactiveEventSequence, &resolvedAt)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return AttemptClaimResolution{}, false, nil
	}
	if err != nil {
		return AttemptClaimResolution{}, false, err
	}
	resolution.DatabaseID = metadata.databaseID
	if claimEpoch.Valid != controllerEpoch.Valid {
		return AttemptClaimResolution{}, false, fmt.Errorf("%w: incomplete claim resolution epoch", ErrAttemptCorrupt)
	}
	if claimEpoch.Valid {
		resolution.ClaimEpoch = claimEpoch.String
		resolution.ControllerEpoch = controllerEpoch.String
	}
	if streamID.Valid != claimSequence.Valid {
		return AttemptClaimResolution{}, false, fmt.Errorf("%w: incomplete claim resolution stream position", ErrAttemptCorrupt)
	}
	if streamID.Valid {
		resolution.StreamID = streamID.String
		resolution.ClaimSequence = claimSequence.Int64
	}
	resolution.LeaseDuration = time.Duration(leaseDuration)
	resolution.Disposition = AttemptClaimDisposition(disposition)
	resolution.ResolvedAt, err = parseCanonicalTime(resolvedAt)
	if err != nil || resolution.ResolvedAt.Before(metadata.createdAt) {
		return AttemptClaimResolution{}, false, fmt.Errorf("%w: invalid claim resolution time", ErrAttemptCorrupt)
	}
	if resolution.Disposition == AttemptClaimUnassigned {
		if attemptID.Valid || leaseID.Valid || inactiveEventSequence.Valid {
			return AttemptClaimResolution{}, false, fmt.Errorf("%w: invalid unassigned claim resolution", ErrAttemptCorrupt)
		}
		if _, found, err := loadLeaseByClaimForSchema(
			ctx, queryer, metadata.databaseID, resolution.ClaimID, metadata.schema,
		); err != nil {
			return AttemptClaimResolution{}, false, err
		} else if found {
			return AttemptClaimResolution{}, false, fmt.Errorf("%w: unassigned claim has a lease", ErrAttemptCorrupt)
		}
	} else if resolution.Disposition == AttemptClaimInactive {
		if !attemptID.Valid || !leaseID.Valid || !inactiveEventSequence.Valid {
			return AttemptClaimResolution{}, false, fmt.Errorf("%w: incomplete inactive claim resolution", ErrAttemptCorrupt)
		}
		lease, found, err := loadLeaseByClaimForSchema(
			ctx, queryer, metadata.databaseID, resolution.ClaimID, metadata.schema,
		)
		if err != nil {
			return AttemptClaimResolution{}, false, err
		}
		if !found || lease.AttemptID != attemptID.String || lease.LeaseID != leaseID.String ||
			lease.HolderID != resolution.HolderID ||
			!matchesResolutionLeaseCoordinates(lease, resolution) ||
			lease.InitialExpiresAt.Sub(lease.IssuedAt) != resolution.LeaseDuration {
			return AttemptClaimResolution{}, false, fmt.Errorf("%w: inactive claim lease mismatch", ErrAttemptCorrupt)
		}
		event, found, err := loadAttemptEventBySequence(
			ctx, queryer, metadata.databaseID, inactiveEventSequence.Int64, lease,
		)
		if err != nil {
			return AttemptClaimResolution{}, false, err
		}
		if !found || event.AttemptID != lease.AttemptID || event.ClaimID != lease.ClaimID ||
			!isAttemptClaimDeactivationKind(event.Kind) {
			return AttemptClaimResolution{}, false, fmt.Errorf("%w: inactive claim event mismatch", ErrAttemptCorrupt)
		}
		resolution.Lease = resolutionLeaseFrom(lease)
		resolution.InactiveEvent = resolutionEventFrom(event)
	} else {
		return AttemptClaimResolution{}, false, fmt.Errorf("%w: invalid claim resolution disposition", ErrAttemptCorrupt)
	}
	if err := resolution.Validate(); err != nil {
		return AttemptClaimResolution{}, false, fmt.Errorf("%w: invalid claim resolution: %v", ErrAttemptCorrupt, err)
	}
	return resolution, true, nil
}

func loadAttemptClaimDeactivationEvent(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	lease attemptLeaseRecord,
) (attemptEvent, error) {
	var sequence int64
	if err := queryer.QueryRowContext(ctx, `
SELECT sequence
FROM controller_attempt_events
WHERE claim_id = ? AND kind IN ('lease_released', 'lease_expired', 'terminal')
ORDER BY sequence
LIMIT 1
`, lease.ClaimID).Scan(&sequence); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return attemptEvent{}, fmt.Errorf("%w: inactive claim has no deactivation event", ErrAttemptCorrupt)
		}
		return attemptEvent{}, err
	}
	event, found, err := loadAttemptEventBySequence(ctx, queryer, databaseID, sequence, lease)
	if err != nil {
		return attemptEvent{}, err
	}
	if !found || event.AttemptID != lease.AttemptID || event.ClaimID != lease.ClaimID ||
		!isAttemptClaimDeactivationKind(event.Kind) {
		return attemptEvent{}, fmt.Errorf("%w: inactive claim deactivation event mismatch", ErrAttemptCorrupt)
	}
	return event, nil
}

func verifyAttemptClaimResolutions(
	ctx context.Context,
	queryer schemaQueryer,
	schemaVersion int,
) error {
	if schemaVersion < 7 || schemaVersion > currentSchema {
		return fmt.Errorf("%w: claim resolutions are unavailable in schema version %d", ErrUnsupportedSchema, schemaVersion)
	}
	metadata, err := validateSchemaMetadata(ctx, queryer, schemaVersion)
	if err != nil {
		return err
	}
	state, err := loadAttemptClaimResolutionState(ctx, queryer)
	if err != nil {
		return err
	}
	rows, err := queryer.QueryContext(ctx, `
SELECT claim_id
FROM controller_attempt_claim_resolutions
ORDER BY sequence
`)
	if err != nil {
		return err
	}
	var claimIDs []string
	for rows.Next() {
		var claimID string
		if err := rows.Scan(&claimID); err != nil {
			_ = rows.Close()
			return err
		}
		claimIDs = append(claimIDs, claimID)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var lastResolvedAt time.Time
	for index, claimID := range claimIDs {
		resolution, found, err := loadAttemptClaimResolutionByClaim(ctx, queryer, metadata, claimID)
		if err != nil {
			return err
		}
		if !found || resolution.Sequence != int64(index+1) ||
			(index > 0 && resolution.ResolvedAt.Before(lastResolvedAt)) {
			return fmt.Errorf("%w: claim resolution ledger order is invalid", ErrAttemptCorrupt)
		}
		lastResolvedAt = resolution.ResolvedAt
	}
	if state.lastSequence != int64(len(claimIDs)) ||
		(len(claimIDs) == 0 && !state.lastResolvedAt.IsZero()) ||
		(len(claimIDs) > 0 && !state.lastResolvedAt.Equal(lastResolvedAt)) {
		return fmt.Errorf("%w: claim resolution state does not match ledger", ErrAttemptCorrupt)
	}
	return nil
}

func matchesAttemptClaimResolutionRequest(
	resolution AttemptClaimResolution,
	request ClaimRequest,
) bool {
	return resolution.ClaimID == request.ClaimID &&
		resolution.HolderID == request.HolderID &&
		resolution.LeaseDuration == request.LeaseDuration &&
		resolution.ClaimEpoch == request.AssignmentEpoch &&
		resolution.StreamID == request.StreamID &&
		resolution.ClaimSequence == request.Sequence
}

func matchesResolutionLeaseCoordinates(
	lease attemptLeaseRecord,
	resolution AttemptClaimResolution,
) bool {
	if resolution.StreamID == "" && resolution.ClaimSequence == 0 {
		return lease.StreamID == "" && lease.ClaimSequence == 0 && lease.AssignmentEpoch == ""
	}
	return lease.StreamID == resolution.StreamID &&
		lease.ClaimSequence == resolution.ClaimSequence &&
		lease.AssignmentEpoch == resolution.ClaimEpoch
}

// confirmAttemptClaimResolution binds an existing epoch-aware tombstone to the
// current controller lineage without rewriting its append-only ledger row or
// changing the original sequence and closure time. Repeated confirmation in one
// epoch is byte-identical.
func confirmAttemptClaimResolution(
	resolution AttemptClaimResolution,
	controllerEpoch string,
) (AttemptClaimResolution, error) {
	if resolution.ClaimEpoch == "" || !validRawSHA256(controllerEpoch) {
		return AttemptClaimResolution{}, fmt.Errorf("controller attempt claim resolution cannot be confirmed for the current epoch")
	}
	if resolution.ControllerEpoch == controllerEpoch {
		return resolution, nil
	}
	confirmed := resolution
	confirmed.ControllerEpoch = controllerEpoch
	confirmed.ResolutionID = ""
	identity, err := attemptClaimResolutionIdentity(confirmed)
	if err != nil {
		return AttemptClaimResolution{}, err
	}
	confirmed.ResolutionID = identity
	if err := confirmed.Validate(); err != nil {
		return AttemptClaimResolution{}, err
	}
	return confirmed, nil
}

func isAttemptClaimDeactivationKind(kind attemptEventKind) bool {
	return kind == eventLeaseReleased || kind == eventLeaseExpired || kind == eventTerminal
}

func resolutionLeaseFrom(lease attemptLeaseRecord) *AttemptClaimResolutionLease {
	return &AttemptClaimResolutionLease{
		AttemptID: lease.AttemptID, LeaseID: lease.LeaseID,
		Generation: lease.Generation, FencingToken: lease.FencingToken,
		IssuedAt: lease.IssuedAt, InitialExpiresAt: lease.InitialExpiresAt,
	}
}

func resolutionEventFrom(event attemptEvent) *AttemptClaimResolutionEvent {
	return &AttemptClaimResolutionEvent{
		Sequence: event.Sequence, EventID: event.EventID, Kind: string(event.Kind),
		OccurredAt: event.OccurredAt,
	}
}

func attemptClaimResolutionIdentity(resolution AttemptClaimResolution) (string, error) {
	if _, err := attemptClaimResolutionSchemaFor(resolution); err != nil {
		return "", err
	}
	payload, err := json.Marshal(attemptClaimResolutionEnvelopeFor(resolution))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]), nil
}

func attemptClaimResolutionDocumentFor(
	resolution AttemptClaimResolution,
) attemptClaimResolutionDocument {
	envelope := attemptClaimResolutionEnvelopeFor(resolution)
	return attemptClaimResolutionDocument{
		SchemaVersion: envelope.SchemaVersion,
		DatabaseID:    envelope.DatabaseID,
		ClaimEpoch:    envelope.ClaimEpoch, ControllerEpoch: envelope.ControllerEpoch,
		StreamID: envelope.StreamID, ClaimSequence: envelope.ClaimSequence,
		Sequence:     envelope.Sequence,
		ResolutionID: resolution.ResolutionID, ClaimID: envelope.ClaimID,
		HolderID: envelope.HolderID, LeaseDuration: envelope.LeaseDuration,
		Disposition: envelope.Disposition, Lease: envelope.Lease,
		InactiveEvent: envelope.InactiveEvent, ResolvedAt: envelope.ResolvedAt,
	}
}

func attemptClaimResolutionEnvelopeFor(
	resolution AttemptClaimResolution,
) attemptClaimResolutionEnvelope {
	schema, _ := attemptClaimResolutionSchemaFor(resolution)
	result := attemptClaimResolutionEnvelope{
		SchemaVersion: schema,
		DatabaseID:    resolution.DatabaseID, Sequence: resolution.Sequence,
		ClaimEpoch: resolution.ClaimEpoch, ControllerEpoch: resolution.ControllerEpoch,
		StreamID: resolution.StreamID, ClaimSequence: resolution.ClaimSequence,
		ClaimID: resolution.ClaimID, HolderID: resolution.HolderID,
		LeaseDuration: int64(resolution.LeaseDuration), Disposition: resolution.Disposition,
		ResolvedAt: resolution.ResolvedAt.UTC().Format(time.RFC3339Nano),
	}
	if resolution.Lease != nil {
		result.Lease = &attemptClaimResolutionLeaseDocument{
			AttemptID: resolution.Lease.AttemptID, LeaseID: resolution.Lease.LeaseID,
			Generation:       resolution.Lease.Generation,
			FencingToken:     resolution.Lease.FencingToken,
			IssuedAt:         resolution.Lease.IssuedAt.UTC().Format(time.RFC3339Nano),
			InitialExpiresAt: resolution.Lease.InitialExpiresAt.UTC().Format(time.RFC3339Nano),
		}
	}
	if resolution.InactiveEvent != nil {
		result.InactiveEvent = &attemptClaimResolutionEventDocument{
			Sequence:   resolution.InactiveEvent.Sequence,
			EventID:    resolution.InactiveEvent.EventID,
			Kind:       resolution.InactiveEvent.Kind,
			OccurredAt: resolution.InactiveEvent.OccurredAt.UTC().Format(time.RFC3339Nano),
		}
	}
	return result
}

func (document attemptClaimResolutionDocument) attemptClaimResolution() (AttemptClaimResolution, error) {
	if document.SchemaVersion != attemptClaimResolutionSchemaV1 &&
		document.SchemaVersion != attemptClaimResolutionSchemaV2 &&
		document.SchemaVersion != attemptClaimResolutionSchema {
		return AttemptClaimResolution{}, fmt.Errorf(
			"unsupported controller attempt claim resolution schema %q",
			document.SchemaVersion,
		)
	}
	resolvedAt, err := parseCanonicalTime(document.ResolvedAt)
	if err != nil {
		return AttemptClaimResolution{}, fmt.Errorf("invalid controller attempt claim resolution time")
	}
	result := AttemptClaimResolution{
		DatabaseID: document.DatabaseID, Sequence: document.Sequence,
		ClaimEpoch: document.ClaimEpoch, ControllerEpoch: document.ControllerEpoch,
		StreamID: document.StreamID, ClaimSequence: document.ClaimSequence,
		ResolutionID: document.ResolutionID, ClaimID: document.ClaimID,
		HolderID: document.HolderID, LeaseDuration: time.Duration(document.LeaseDuration),
		Disposition: document.Disposition, ResolvedAt: resolvedAt,
	}
	if document.SchemaVersion == attemptClaimResolutionSchemaV1 &&
		(document.ClaimEpoch != "" || document.ControllerEpoch != "" ||
			document.StreamID != "" || document.ClaimSequence != 0) {
		return AttemptClaimResolution{}, fmt.Errorf("legacy controller attempt claim resolution contains epoch identity")
	}
	if document.SchemaVersion == attemptClaimResolutionSchemaV2 &&
		(!validRawSHA256(document.ClaimEpoch) || !validRawSHA256(document.ControllerEpoch)) {
		return AttemptClaimResolution{}, fmt.Errorf("controller attempt claim resolution epoch identity is invalid")
	}
	if document.SchemaVersion == attemptClaimResolutionSchemaV2 &&
		(document.StreamID != "" || document.ClaimSequence != 0) {
		return AttemptClaimResolution{}, fmt.Errorf("controller attempt claim resolution v2 contains stream position")
	}
	if document.SchemaVersion == attemptClaimResolutionSchema &&
		(!validRawSHA256(document.ClaimEpoch) || !validRawSHA256(document.ControllerEpoch) ||
			!validLowerHex(document.StreamID, databaseIdentityLen) || document.ClaimSequence < 1) {
		return AttemptClaimResolution{}, fmt.Errorf("controller attempt claim resolution stream identity is invalid")
	}
	if document.Lease != nil {
		issuedAt, err := parseCanonicalTime(document.Lease.IssuedAt)
		if err != nil {
			return AttemptClaimResolution{}, fmt.Errorf("invalid controller attempt claim lease issue time")
		}
		expiresAt, err := parseCanonicalTime(document.Lease.InitialExpiresAt)
		if err != nil {
			return AttemptClaimResolution{}, fmt.Errorf("invalid controller attempt claim lease expiry")
		}
		result.Lease = &AttemptClaimResolutionLease{
			AttemptID: document.Lease.AttemptID, LeaseID: document.Lease.LeaseID,
			Generation: document.Lease.Generation, FencingToken: document.Lease.FencingToken,
			IssuedAt: issuedAt, InitialExpiresAt: expiresAt,
		}
	}
	if document.InactiveEvent != nil {
		occurredAt, err := parseCanonicalTime(document.InactiveEvent.OccurredAt)
		if err != nil {
			return AttemptClaimResolution{}, fmt.Errorf("invalid controller attempt claim event time")
		}
		result.InactiveEvent = &AttemptClaimResolutionEvent{
			Sequence: document.InactiveEvent.Sequence, EventID: document.InactiveEvent.EventID,
			Kind: document.InactiveEvent.Kind, OccurredAt: occurredAt,
		}
	}
	return result, nil
}

func attemptClaimResolutionSchemaFor(resolution AttemptClaimResolution) (string, error) {
	if resolution.ClaimEpoch == "" && resolution.ControllerEpoch == "" {
		if resolution.StreamID != "" || resolution.ClaimSequence != 0 {
			return "", fmt.Errorf("legacy controller attempt claim resolution contains stream position")
		}
		return attemptClaimResolutionSchemaV1, nil
	}
	if !validRawSHA256(resolution.ClaimEpoch) ||
		!validRawSHA256(resolution.ControllerEpoch) {
		return "", fmt.Errorf("controller attempt claim resolution epoch identity is invalid")
	}
	if resolution.StreamID == "" && resolution.ClaimSequence == 0 {
		return attemptClaimResolutionSchemaV2, nil
	}
	if !validLowerHex(resolution.StreamID, databaseIdentityLen) || resolution.ClaimSequence < 1 {
		return "", fmt.Errorf("controller attempt claim resolution stream identity is invalid")
	}
	return attemptClaimResolutionSchema, nil
}
