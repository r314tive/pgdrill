package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/model"
)

const (
	assignmentClaimIdentityBytes        = 12
	assignmentClaimIdentityAttempts     = 8
	maxRetainedAssignmentClaims         = 10_000
	assignmentClaimResolutionAssignment = "assignment"
	assignmentClaimResolutionController = "claim_resolution"
	assignmentClaimResolutionRetirement = "claim_retirement"
)

type assignmentClaimRow struct {
	AssignmentClaim
	protocol          int
	resolutionKind    string
	assignmentDigest  string
	resolutionPayload []byte
	resolutionSHA256  string
	resolution        *controllerstore.AttemptClaimResolution
	retirement        *controllerstore.RetiredClaimReceipt
	resolvedAt        time.Time
}

// Validate checks the immutable request before it crosses the controller
// boundary or is compared with durable journal state.
func (c AssignmentClaim) Validate() error {
	if err := validateLegacyAssignmentClaim(c); err != nil {
		return err
	}
	if err := (controllerstore.AssignmentEpochIdentity{
		DatabaseID: c.ControllerID,
		EpochID:    c.AssignmentEpoch,
	}).Validate(); err != nil {
		return fmt.Errorf("executor assignment claim controller identity is invalid")
	}
	if !validLowerHex(c.StreamID, journalIdentityBytes) || c.Sequence < 1 {
		return fmt.Errorf("executor assignment claim stream identity or sequence is invalid")
	}
	return nil
}

func validateLegacyAssignmentClaim(c AssignmentClaim) error {
	if !claimIDPattern.MatchString(c.ClaimID) {
		return fmt.Errorf("executor assignment claim id %q is invalid", c.ClaimID)
	}
	if !executorIDPattern.MatchString(c.HolderID) {
		return fmt.Errorf("executor assignment claim holder %q is invalid", c.HolderID)
	}
	if err := validateAssignmentClaimLeaseDuration(c.LeaseDuration); err != nil {
		return err
	}
	if !isUTCTime(c.PreparedAt) {
		return fmt.Errorf("executor assignment claim preparation time must be a non-zero UTC timestamp")
	}
	return nil
}

// PrepareAssignmentClaim creates one controller request before it can be sent,
// or returns the unresolved request unchanged. A changed lease duration never
// replaces durable pending input.
func (j *Journal) PrepareAssignmentClaim(
	ctx context.Context,
	controller controllerstore.AssignmentEpochIdentity,
	leaseDuration time.Duration,
) (PrepareAssignmentClaimResult, error) {
	return j.prepareAssignmentClaim(ctx, controller, leaseDuration, operationOptions{})
}

func (j *Journal) prepareAssignmentClaim(
	ctx context.Context,
	controller controllerstore.AssignmentEpochIdentity,
	leaseDuration time.Duration,
	options operationOptions,
) (PrepareAssignmentClaimResult, error) {
	if ctx == nil {
		return PrepareAssignmentClaimResult{}, fmt.Errorf("executor assignment claim context is required")
	}
	if err := ctx.Err(); err != nil {
		return PrepareAssignmentClaimResult{}, err
	}
	var result PrepareAssignmentClaimResult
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
		pending, found, err := loadPendingAssignmentClaim(ctx, tx)
		if err != nil {
			return err
		}
		if found {
			result.Claim = pending
			return nil
		}
		if err := controller.Validate(); err != nil {
			return fmt.Errorf("executor assignment claim controller identity is invalid")
		}
		if err := validateAssignmentClaimLeaseDuration(leaseDuration); err != nil {
			return err
		}
		startupFloor, err := beginAssignmentAcquisition(ctx, tx, metadata, controller)
		if err != nil {
			return err
		}
		var claimCount int
		if err := tx.QueryRowContext(
			ctx,
			`SELECT count(*) FROM executor_assignment_claims`,
		).Scan(&claimCount); err != nil {
			return err
		}
		if claimCount >= maxRetainedAssignmentClaims {
			return fmt.Errorf(
				"executor journal retains the maximum %d assignment claims",
				maxRetainedAssignmentClaims,
			)
		}
		claimID, err := j.uniqueAssignmentClaimID(ctx, tx)
		if err != nil {
			return err
		}
		stream, err := loadClaimStreamState(ctx, tx)
		if err != nil {
			return err
		}
		if stream.streamID != metadata.journalID {
			return fmt.Errorf("%w: claim stream does not match journal identity", ErrCorrupt)
		}
		sequence, err := nextClaimStreamSequence(stream)
		if err != nil {
			return err
		}
		preparedAt, err := j.operationTime(metadata, stream.lastPreparedAt, startupFloor)
		if err != nil {
			return err
		}
		claim := AssignmentClaim{
			ClaimID: claimID, HolderID: j.executorID,
			ControllerID: controller.DatabaseID, AssignmentEpoch: controller.EpochID,
			StreamID: stream.streamID, Sequence: sequence,
			LeaseDuration: leaseDuration, PreparedAt: preparedAt,
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO executor_assignment_claims (
	    claim_id, holder_id, claim_protocol, controller_id, assignment_epoch,
	    claim_stream_id, claim_sequence,
	    lease_duration_ns, prepared_at,
	    resolution_kind, assignment_digest, resolution_payload,
	    resolution_sha256, resolved_at
) VALUES (?, ?, 3, ?, ?, ?, ?, ?, ?, NULL, NULL, NULL, NULL, NULL)
`, claim.ClaimID, claim.HolderID, claim.ControllerID, claim.AssignmentEpoch,
			claim.StreamID, claim.Sequence, int64(claim.LeaseDuration),
			canonicalTime(claim.PreparedAt)); err != nil {
			return err
		}
		if err := advanceClaimStreamState(ctx, tx, stream, claim.Sequence, claim.PreparedAt); err != nil {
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
		result = PrepareAssignmentClaimResult{Claim: claim, Created: true}
		return nil
	})
	if err != nil {
		return PrepareAssignmentClaimResult{}, fmt.Errorf("prepare executor assignment claim: %w", err)
	}
	return result, nil
}

// PendingAssignmentClaim returns the one request that must be retried before
// startup reconciliation or another assignment claim may begin.
func (j *Journal) PendingAssignmentClaim(
	ctx context.Context,
) (AssignmentClaim, bool, error) {
	if ctx == nil {
		return AssignmentClaim{}, false, fmt.Errorf("executor assignment claim context is required")
	}
	if err := ctx.Err(); err != nil {
		return AssignmentClaim{}, false, err
	}
	var result AssignmentClaim
	var found bool
	err := j.withDatabase(func(database *sql.DB) error {
		metadata, err := validateSchemaMetadata(ctx, database, currentSchema)
		if err != nil {
			return err
		}
		if err := j.validateMetadata(metadata); err != nil {
			return err
		}
		result, found, err = loadPendingAssignmentClaim(ctx, database)
		return err
	})
	if err != nil {
		return AssignmentClaim{}, false, fmt.Errorf("read pending executor assignment claim: %w", err)
	}
	return result, found, nil
}

// AdmitClaimedAssignment atomically admits the exact response to the pending
// request and resolves that outbox record. An exact retry after the
// transaction committed returns the already admitted assignment.
func (j *Journal) AdmitClaimedAssignment(
	ctx context.Context,
	snapshot attemptdispatch.AssignmentSnapshot,
) (AdmissionResult, error) {
	return j.admitClaimedAssignment(ctx, snapshot, operationOptions{})
}

func (j *Journal) admitClaimedAssignment(
	ctx context.Context,
	snapshot attemptdispatch.AssignmentSnapshot,
	options operationOptions,
) (AdmissionResult, error) {
	if ctx == nil {
		return AdmissionResult{}, fmt.Errorf("executor claimed assignment context is required")
	}
	if err := ctx.Err(); err != nil {
		return AdmissionResult{}, err
	}
	payload, assignment, err := validateAssignmentAdmissionInput(j, snapshot)
	if err != nil {
		return AdmissionResult{}, err
	}
	var result AdmissionResult
	err = j.withDatabase(func(database *sql.DB) error {
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		metadata, err := verifyJournalTransaction(ctx, tx, journalMetadata{journalID: j.journalID, executorID: j.executorID})
		if err != nil {
			return err
		}
		existing, found, err := loadAssignmentByClaim(ctx, tx, assignment.Proof.ClaimID)
		if err != nil {
			return err
		}
		if found {
			if existing.AssignmentDigest != snapshot.Digest() ||
				!bytes.Equal(existing.Snapshot.CanonicalJSON(), payload) {
				return fmt.Errorf(
					"%w: claim_id %q is already bound to different content",
					ErrAssignmentConflict,
					assignment.Proof.ClaimID,
				)
			}
			claim, claimFound, err := loadAssignmentClaimByID(ctx, tx, assignment.Proof.ClaimID)
			if err != nil {
				return err
			}
			if !claimFound {
				return ErrAssignmentClaimNotFound
			}
			if claim.resolutionKind != assignmentClaimResolutionAssignment ||
				claim.assignmentDigest == "" ||
				claim.assignmentDigest != existing.AssignmentDigest ||
				!claim.resolvedAt.Equal(existing.AdmittedAt) {
				return fmt.Errorf("%w: admitted claim resolution is inconsistent", ErrCorrupt)
			}
			if err := matchAssignmentClaim(claim.AssignmentClaim, assignment); err != nil {
				return fmt.Errorf("%w: admitted claim input is inconsistent", ErrCorrupt)
			}
			result.Assignment = existing.AssignmentRecord
			return nil
		}
		claim, claimFound, err := loadAssignmentClaimByID(ctx, tx, assignment.Proof.ClaimID)
		if err != nil {
			return err
		}
		if claimFound && (claim.resolutionKind == assignmentClaimResolutionController ||
			claim.resolutionKind == assignmentClaimResolutionRetirement) {
			return fmt.Errorf(
				"%w: claim_id %q was closed by controller evidence",
				ErrAssignmentClaimConflict,
				assignment.Proof.ClaimID,
			)
		}
		pending, found, err := loadPendingAssignmentClaim(ctx, tx)
		if err != nil {
			return err
		}
		if !found {
			return ErrAssignmentClaimNotFound
		}
		if err := matchAssignmentClaim(pending, assignment); err != nil {
			return err
		}
		if err := finishAssignmentAcquisition(ctx, tx); err != nil {
			return err
		}
		result, err = j.insertAssignment(
			ctx,
			tx,
			metadata,
			snapshot,
			payload,
			assignment,
			pending.PreparedAt,
		)
		if err != nil {
			return err
		}
		resolved, err := tx.ExecContext(ctx, `
UPDATE executor_assignment_claims
SET resolution_kind = 'assignment', assignment_digest = ?, resolved_at = ?
WHERE claim_id = ? AND resolution_kind IS NULL
`, result.Assignment.AssignmentDigest, canonicalTime(result.Assignment.AdmittedAt), pending.ClaimID)
		if err != nil {
			return err
		}
		changed, err := resolved.RowsAffected()
		if err != nil || changed != 1 {
			return fmt.Errorf("%w: pending assignment claim changed before resolution", ErrAssignmentClaimConflict)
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
		return nil
	})
	if err != nil {
		return AdmissionResult{}, fmt.Errorf("admit claimed executor assignment: %w", err)
	}
	return result, nil
}

// ResolveAssignmentClaim durably records canonical controller evidence that
// the exact pending claim did not produce an active assignment. An exact retry
// after response loss returns the original local record.
func (j *Journal) ResolveAssignmentClaim(
	ctx context.Context,
	resolution controllerstore.AttemptClaimResolution,
) (ResolveAssignmentClaimResult, error) {
	return j.resolveAssignmentClaim(ctx, resolution, operationOptions{})
}

func (j *Journal) resolveAssignmentClaim(
	ctx context.Context,
	resolution controllerstore.AttemptClaimResolution,
	options operationOptions,
) (ResolveAssignmentClaimResult, error) {
	if ctx == nil {
		return ResolveAssignmentClaimResult{}, fmt.Errorf("executor assignment claim resolution context is required")
	}
	if err := ctx.Err(); err != nil {
		return ResolveAssignmentClaimResult{}, err
	}
	payload, err := resolution.CanonicalJSON()
	if err != nil {
		return ResolveAssignmentClaimResult{}, fmt.Errorf("validate controller assignment claim resolution: %w", err)
	}
	if j == nil {
		return ResolveAssignmentClaimResult{}, ErrClosed
	}
	claim, created, err := j.recordAssignmentClaimControllerEvidence(
		ctx,
		assignmentClaimControllerEvidence{
			kind:       assignmentClaimResolutionController,
			claimID:    resolution.ClaimID,
			payload:    payload,
			evidenceAt: resolution.ResolvedAt,
			match: func(claim AssignmentClaim) error {
				return matchAssignmentClaimResolution(claim, resolution)
			},
			bind: func(claim *assignmentClaimRow) {
				value := resolution
				claim.resolution = &value
			},
		},
		options,
	)
	if err != nil {
		return ResolveAssignmentClaimResult{}, fmt.Errorf("resolve executor assignment claim: %w", err)
	}
	return ResolveAssignmentClaimResult{
		Record: assignmentClaimResolutionRecord(claim), Created: created,
	}, nil
}

func assignmentClaimResolutionRecord(claim assignmentClaimRow) AssignmentClaimResolutionRecord {
	return AssignmentClaimResolutionRecord{
		Claim:      claim.AssignmentClaim,
		Resolution: *claim.resolution,
		ResolvedAt: claim.resolvedAt,
	}
}

// RetireAssignmentClaim durably records canonical controller evidence that
// the exact pending request falls within a retired claim-stream prefix. An
// exact retry after response loss returns the original local record.
func (j *Journal) RetireAssignmentClaim(
	ctx context.Context,
	retirement controllerstore.RetiredClaimReceipt,
) (RetireAssignmentClaimResult, error) {
	return j.retireAssignmentClaim(ctx, retirement, operationOptions{})
}

func (j *Journal) retireAssignmentClaim(
	ctx context.Context,
	retirement controllerstore.RetiredClaimReceipt,
	options operationOptions,
) (RetireAssignmentClaimResult, error) {
	if ctx == nil {
		return RetireAssignmentClaimResult{}, fmt.Errorf("executor assignment claim retirement context is required")
	}
	if err := ctx.Err(); err != nil {
		return RetireAssignmentClaimResult{}, err
	}
	payload, err := retirement.CanonicalJSON()
	if err != nil {
		return RetireAssignmentClaimResult{}, fmt.Errorf("validate controller assignment claim retirement: %w", err)
	}
	if j == nil {
		return RetireAssignmentClaimResult{}, ErrClosed
	}
	claim, created, err := j.recordAssignmentClaimControllerEvidence(
		ctx,
		assignmentClaimControllerEvidence{
			kind:       assignmentClaimResolutionRetirement,
			claimID:    retirement.ClaimID,
			payload:    payload,
			evidenceAt: retirement.RetiredAt,
			match: func(claim AssignmentClaim) error {
				return matchAssignmentClaimRetirement(claim, retirement)
			},
			bind: func(claim *assignmentClaimRow) {
				value := retirement
				claim.retirement = &value
			},
		},
		options,
	)
	if err != nil {
		return RetireAssignmentClaimResult{}, fmt.Errorf("retire executor assignment claim: %w", err)
	}
	return RetireAssignmentClaimResult{
		Record: assignmentClaimRetirementRecord(claim), Created: created,
	}, nil
}

func assignmentClaimRetirementRecord(claim assignmentClaimRow) AssignmentClaimRetirementRecord {
	return AssignmentClaimRetirementRecord{
		Claim:      claim.AssignmentClaim,
		Retirement: *claim.retirement,
		ResolvedAt: claim.resolvedAt,
	}
}

type assignmentClaimControllerEvidence struct {
	kind       string
	claimID    string
	payload    []byte
	evidenceAt time.Time
	match      func(AssignmentClaim) error
	bind       func(*assignmentClaimRow)
}

func (j *Journal) recordAssignmentClaimControllerEvidence(
	ctx context.Context,
	evidence assignmentClaimControllerEvidence,
	options operationOptions,
) (assignmentClaimRow, bool, error) {
	if evidence.kind != assignmentClaimResolutionController &&
		evidence.kind != assignmentClaimResolutionRetirement {
		return assignmentClaimRow{}, false, fmt.Errorf("%w: unsupported controller evidence kind", ErrCorrupt)
	}
	digest := sha256.Sum256(evidence.payload)
	digestText := hex.EncodeToString(digest[:])
	var result assignmentClaimRow
	created := false
	err := j.withDatabase(func(database *sql.DB) error {
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		metadata, err := verifyJournalTransaction(ctx, tx, journalMetadata{journalID: j.journalID, executorID: j.executorID})
		if err != nil {
			return err
		}
		claim, found, err := loadAssignmentClaimByID(ctx, tx, evidence.claimID)
		if err != nil {
			return err
		}
		if !found {
			return ErrAssignmentClaimNotFound
		}
		if err := evidence.match(claim.AssignmentClaim); err != nil {
			return err
		}
		switch claim.resolutionKind {
		case assignmentClaimResolutionAssignment:
			return fmt.Errorf(
				"%w: claim_id %q already produced an assignment",
				ErrAssignmentClaimConflict,
				claim.ClaimID,
			)
		case evidence.kind:
			if claim.resolutionSHA256 != digestText ||
				!bytes.Equal(claim.resolutionPayload, evidence.payload) {
				return fmt.Errorf(
					"%w: claim_id %q is bound to different controller evidence",
					ErrAssignmentClaimConflict,
					claim.ClaimID,
				)
			}
			result = claim
			return nil
		case assignmentClaimResolutionController, assignmentClaimResolutionRetirement:
			return fmt.Errorf(
				"%w: claim_id %q is bound to different controller evidence",
				ErrAssignmentClaimConflict,
				claim.ClaimID,
			)
		case "":
			// Continue with the pending request.
		default:
			return fmt.Errorf("%w: unsupported assignment claim resolution kind", ErrCorrupt)
		}
		resolvedAt, err := j.operationTime(metadata, claim.PreparedAt, evidence.evidenceAt)
		if err != nil {
			return err
		}
		updated, err := tx.ExecContext(ctx, `
UPDATE executor_assignment_claims
SET resolution_kind = ?, resolution_payload = ?,
    resolution_sha256 = ?, resolved_at = ?
WHERE claim_id = ? AND resolution_kind IS NULL
`, evidence.kind, evidence.payload, digestText, canonicalTime(resolvedAt), claim.ClaimID)
		if err != nil {
			return err
		}
		changed, err := updated.RowsAffected()
		if err != nil || changed != 1 {
			return fmt.Errorf(
				"%w: pending assignment claim changed before controller evidence commit",
				ErrAssignmentClaimConflict,
			)
		}
		if err := finishAssignmentAcquisition(ctx, tx); err != nil {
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
		claim.resolutionKind = evidence.kind
		claim.resolutionPayload = bytes.Clone(evidence.payload)
		claim.resolutionSHA256 = digestText
		evidence.bind(&claim)
		claim.resolvedAt = resolvedAt
		result = claim
		created = true
		return nil
	})
	return result, created, err
}

func validateAssignmentClaimLeaseDuration(value time.Duration) error {
	if value < controllerstore.MinAttemptLeaseDuration ||
		value > controllerstore.MaxAttemptLeaseDuration {
		return fmt.Errorf(
			"executor assignment claim lease duration must be between %s and %s",
			controllerstore.MinAttemptLeaseDuration,
			controllerstore.MaxAttemptLeaseDuration,
		)
	}
	return nil
}

func matchAssignmentClaim(claim AssignmentClaim, assignment attemptdispatch.Assignment) error {
	lease := assignment.Attempt.Lease
	mismatch := lease == nil || claim.ClaimID != assignment.Proof.ClaimID ||
		claim.HolderID != assignment.Proof.HolderID ||
		claim.ControllerID != assignment.Controller.DatabaseID ||
		claim.AssignmentEpoch != assignment.Controller.EpochID ||
		claim.LeaseDuration != lease.ExpiresAt.Sub(lease.IssuedAt)
	if !mismatch {
		switch {
		case claim.StreamID == "" && claim.Sequence == 0:
			mismatch = lease.StreamID != "" || lease.ClaimSequence != 0 ||
				lease.AssignmentEpoch != ""
		case claim.StreamID != "" && claim.Sequence > 0:
			mismatch = claim.StreamID != lease.StreamID ||
				claim.Sequence != lease.ClaimSequence ||
				claim.AssignmentEpoch != lease.AssignmentEpoch
		default:
			mismatch = true
		}
	}
	if mismatch {
		return fmt.Errorf(
			"%w: controller assignment does not match pending claim_id %q",
			ErrAssignmentClaimConflict,
			claim.ClaimID,
		)
	}
	return nil
}

func matchAssignmentClaimResolution(
	claim AssignmentClaim,
	resolution controllerstore.AttemptClaimResolution,
) error {
	mismatch := claim.ClaimID != resolution.ClaimID || claim.HolderID != resolution.HolderID ||
		claim.LeaseDuration != resolution.LeaseDuration
	if !mismatch {
		switch {
		case claim.ControllerID == "" && claim.AssignmentEpoch == "" &&
			claim.StreamID == "" && claim.Sequence == 0:
			mismatch = resolution.ClaimEpoch != "" || resolution.ControllerEpoch != "" ||
				resolution.StreamID != "" || resolution.ClaimSequence != 0
		case claim.ControllerID != "" && claim.AssignmentEpoch != "" &&
			claim.StreamID == "" && claim.Sequence == 0:
			mismatch = claim.ControllerID != resolution.DatabaseID ||
				claim.AssignmentEpoch != resolution.ClaimEpoch ||
				resolution.StreamID != "" || resolution.ClaimSequence != 0
		case claim.ControllerID != "" && claim.AssignmentEpoch != "" &&
			claim.StreamID != "" && claim.Sequence > 0:
			mismatch = claim.ControllerID != resolution.DatabaseID ||
				claim.AssignmentEpoch != resolution.ClaimEpoch ||
				claim.StreamID != resolution.StreamID ||
				claim.Sequence != resolution.ClaimSequence
		default:
			mismatch = true
		}
	}
	if mismatch {
		return fmt.Errorf(
			"%w: controller resolution does not match pending claim_id %q",
			ErrAssignmentClaimConflict,
			claim.ClaimID,
		)
	}
	return nil
}

func matchAssignmentClaimRetirement(
	claim AssignmentClaim,
	retirement controllerstore.RetiredClaimReceipt,
) error {
	if claim.ClaimID != retirement.ClaimID ||
		claim.HolderID != retirement.HolderID ||
		claim.ControllerID != retirement.DatabaseID ||
		claim.AssignmentEpoch != retirement.ClaimEpoch ||
		claim.StreamID != retirement.StreamID ||
		claim.Sequence != retirement.ClaimSequence ||
		claim.LeaseDuration != retirement.LeaseDuration {
		return fmt.Errorf(
			"%w: controller retirement does not match pending claim_id %q",
			ErrAssignmentClaimConflict,
			claim.ClaimID,
		)
	}
	return nil
}

func loadPendingAssignmentClaim(
	ctx context.Context,
	queryer schemaQueryer,
) (AssignmentClaim, bool, error) {
	result, found, err := scanAssignmentClaim(queryer.QueryRowContext(ctx, `
SELECT claim_id, holder_id, lease_duration_ns, prepared_at,
	       claim_protocol, controller_id, assignment_epoch,
	       claim_stream_id, claim_sequence,
	       resolution_kind, assignment_digest, resolution_payload,
       resolution_sha256, resolved_at
FROM executor_assignment_claims
WHERE resolution_kind IS NULL
`))
	return result.AssignmentClaim, found, err
}

func loadAssignmentClaimByID(
	ctx context.Context,
	queryer schemaQueryer,
	claimID string,
) (assignmentClaimRow, bool, error) {
	return scanAssignmentClaim(queryer.QueryRowContext(ctx, `
SELECT claim_id, holder_id, lease_duration_ns, prepared_at,
	       claim_protocol, controller_id, assignment_epoch,
	       claim_stream_id, claim_sequence,
	       resolution_kind, assignment_digest, resolution_payload,
       resolution_sha256, resolved_at
FROM executor_assignment_claims
WHERE claim_id = ?
`, claimID))
}

func loadAssignmentClaimByIDV3(
	ctx context.Context,
	queryer schemaQueryer,
	claimID string,
) (assignmentClaimRow, bool, error) {
	return scanAssignmentClaimVersion(queryer.QueryRowContext(ctx, `
SELECT claim_id, holder_id, lease_duration_ns, prepared_at,
	       1, NULL, NULL, NULL, NULL,
       CASE WHEN assignment_digest IS NULL THEN NULL ELSE 'assignment' END,
       assignment_digest, NULL, NULL, resolved_at
FROM executor_assignment_claims
WHERE claim_id = ?
`, claimID), true)
}

func loadAssignmentClaimByIDV4(
	ctx context.Context,
	queryer schemaQueryer,
	claimID string,
) (assignmentClaimRow, bool, error) {
	return scanAssignmentClaimVersion(queryer.QueryRowContext(ctx, `
SELECT claim_id, holder_id, lease_duration_ns, prepared_at,
	       1, NULL, NULL, NULL, NULL,
       resolution_kind, assignment_digest, resolution_payload,
       resolution_sha256, resolved_at
FROM executor_assignment_claims
WHERE claim_id = ?
`, claimID), true)
}

func loadAssignmentClaimByIDV5(
	ctx context.Context,
	queryer schemaQueryer,
	claimID string,
) (assignmentClaimRow, bool, error) {
	return scanAssignmentClaimVersion(queryer.QueryRowContext(ctx, `
SELECT claim_id, holder_id, lease_duration_ns, prepared_at,
	       claim_protocol, controller_id, assignment_epoch, NULL, NULL,
	       resolution_kind, assignment_digest, resolution_payload,
	       resolution_sha256, resolved_at
FROM executor_assignment_claims
WHERE claim_id = ?
`, claimID), true)
}

type assignmentClaimScanner interface {
	Scan(...any) error
}

func scanAssignmentClaim(row assignmentClaimScanner) (assignmentClaimRow, bool, error) {
	return scanAssignmentClaimVersion(row, false)
}

func scanAssignmentClaimVersion(
	row assignmentClaimScanner,
	allowLegacy bool,
) (assignmentClaimRow, bool, error) {
	var result assignmentClaimRow
	var leaseDuration int64
	var preparedAt string
	var controllerID, assignmentEpoch, streamID sql.NullString
	var claimSequence sql.NullInt64
	var resolutionKind, assignmentDigest, resolutionSHA256, resolvedAt sql.NullString
	var resolutionPayload []byte
	err := row.Scan(
		&result.ClaimID,
		&result.HolderID,
		&leaseDuration,
		&preparedAt,
		&result.protocol,
		&controllerID,
		&assignmentEpoch,
		&streamID,
		&claimSequence,
		&resolutionKind,
		&assignmentDigest,
		&resolutionPayload,
		&resolutionSHA256,
		&resolvedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return assignmentClaimRow{}, false, nil
	}
	if err != nil {
		return assignmentClaimRow{}, false, err
	}
	result.LeaseDuration = time.Duration(leaseDuration)
	result.PreparedAt, err = parseCanonicalTime(preparedAt)
	if err != nil {
		return assignmentClaimRow{}, false, fmt.Errorf("%w: invalid assignment claim preparation time", ErrCorrupt)
	}
	if resolutionKind.Valid {
		result.resolutionKind = resolutionKind.String
	}
	switch result.protocol {
	case 1:
		if controllerID.Valid || assignmentEpoch.Valid || streamID.Valid || claimSequence.Valid ||
			(!allowLegacy && result.resolutionKind == "") {
			return assignmentClaimRow{}, false, fmt.Errorf("%w: invalid legacy assignment claim context", ErrCorrupt)
		}
		if err := validateLegacyAssignmentClaim(result.AssignmentClaim); err != nil {
			return assignmentClaimRow{}, false, fmt.Errorf("%w: invalid legacy assignment claim: %v", ErrCorrupt, err)
		}
	case 2:
		if !controllerID.Valid || !assignmentEpoch.Valid || streamID.Valid || claimSequence.Valid {
			return assignmentClaimRow{}, false, fmt.Errorf("%w: incomplete assignment claim controller identity", ErrCorrupt)
		}
		result.ControllerID = controllerID.String
		result.AssignmentEpoch = assignmentEpoch.String
		if err := validateLegacyAssignmentClaim(result.AssignmentClaim); err != nil {
			return assignmentClaimRow{}, false, fmt.Errorf("%w: invalid assignment claim: %v", ErrCorrupt, err)
		}
		if err := (controllerstore.AssignmentEpochIdentity{
			DatabaseID: result.ControllerID,
			EpochID:    result.AssignmentEpoch,
		}).Validate(); err != nil {
			return assignmentClaimRow{}, false, fmt.Errorf("%w: invalid assignment claim: %v", ErrCorrupt, err)
		}
	case 3:
		if !controllerID.Valid || !assignmentEpoch.Valid || !streamID.Valid || !claimSequence.Valid {
			return assignmentClaimRow{}, false, fmt.Errorf("%w: incomplete sequenced assignment claim context", ErrCorrupt)
		}
		result.ControllerID = controllerID.String
		result.AssignmentEpoch = assignmentEpoch.String
		result.StreamID = streamID.String
		result.Sequence = claimSequence.Int64
		if err := result.Validate(); err != nil {
			return assignmentClaimRow{}, false, fmt.Errorf("%w: invalid assignment claim: %v", ErrCorrupt, err)
		}
	default:
		return assignmentClaimRow{}, false, fmt.Errorf("%w: unsupported assignment claim protocol", ErrCorrupt)
	}
	switch result.resolutionKind {
	case "":
		if assignmentDigest.Valid || resolutionPayload != nil || resolutionSHA256.Valid || resolvedAt.Valid {
			return assignmentClaimRow{}, false, fmt.Errorf("%w: incomplete pending assignment claim", ErrCorrupt)
		}
	case assignmentClaimResolutionAssignment:
		if !assignmentDigest.Valid || resolutionPayload != nil || resolutionSHA256.Valid || !resolvedAt.Valid {
			return assignmentClaimRow{}, false, fmt.Errorf("%w: incomplete assignment claim resolution", ErrCorrupt)
		}
		if !model.IsSHA256Digest(assignmentDigest.String) {
			return assignmentClaimRow{}, false, fmt.Errorf("%w: invalid assignment claim resolution digest", ErrCorrupt)
		}
		result.assignmentDigest = assignmentDigest.String
	case assignmentClaimResolutionController, assignmentClaimResolutionRetirement:
		if assignmentDigest.Valid || len(resolutionPayload) == 0 || !resolutionSHA256.Valid || !resolvedAt.Valid ||
			!rawDigestPattern.MatchString(resolutionSHA256.String) {
			return assignmentClaimRow{}, false, fmt.Errorf("%w: incomplete controller assignment claim resolution", ErrCorrupt)
		}
		payloadDigest := sha256.Sum256(resolutionPayload)
		if hex.EncodeToString(payloadDigest[:]) != resolutionSHA256.String {
			return assignmentClaimRow{}, false, fmt.Errorf("%w: controller assignment claim resolution digest mismatch", ErrCorrupt)
		}
		result.resolutionPayload = bytes.Clone(resolutionPayload)
		result.resolutionSHA256 = resolutionSHA256.String
		if result.resolutionKind == assignmentClaimResolutionController {
			resolution, resolutionErr := controllerstore.ParseAttemptClaimResolution(resolutionPayload)
			if resolutionErr != nil {
				return assignmentClaimRow{}, false, fmt.Errorf(
					"%w: invalid controller assignment claim resolution: %v",
					ErrCorrupt,
					resolutionErr,
				)
			}
			result.resolution = &resolution
			break
		}
		retirement, retirementErr := controllerstore.ParseRetiredClaimReceipt(resolutionPayload)
		if retirementErr != nil {
			return assignmentClaimRow{}, false, fmt.Errorf(
				"%w: invalid controller assignment claim retirement: %v",
				ErrCorrupt,
				retirementErr,
			)
		}
		result.retirement = &retirement
	default:
		return assignmentClaimRow{}, false, fmt.Errorf("%w: unsupported assignment claim resolution kind", ErrCorrupt)
	}
	if resolvedAt.Valid {
		result.resolvedAt, err = parseCanonicalTime(resolvedAt.String)
		if err != nil || result.resolvedAt.Before(result.PreparedAt) {
			return assignmentClaimRow{}, false, fmt.Errorf("%w: invalid assignment claim resolution time", ErrCorrupt)
		}
	}
	if result.resolution != nil && result.resolvedAt.Before(result.resolution.ResolvedAt) {
		return assignmentClaimRow{}, false, fmt.Errorf("%w: controller assignment claim resolution predates its receipt", ErrCorrupt)
	}
	if result.retirement != nil && result.resolvedAt.Before(result.retirement.RetiredAt) {
		return assignmentClaimRow{}, false, fmt.Errorf("%w: controller assignment claim retirement predates its receipt", ErrCorrupt)
	}
	return result, true, nil
}

func requireAssignmentClaimPreparationAllowed(
	ctx context.Context,
	queryer schemaQueryer,
) error {
	state, err := loadStartupState(ctx, queryer)
	if err != nil {
		return err
	}
	var assignmentCount int
	if err := queryer.QueryRowContext(ctx, `SELECT count(*) FROM executor_assignments`).Scan(&assignmentCount); err != nil {
		return err
	}
	if state.phase != startupPhaseUnresolved || assignmentCount != 0 {
		return ErrAssignmentClaimBlocked
	}
	return nil
}

func requireNoPendingAssignmentClaim(ctx context.Context, queryer schemaQueryer) error {
	_, found, err := loadPendingAssignmentClaim(ctx, queryer)
	if err != nil {
		return err
	}
	if found {
		return ErrAssignmentClaimPending
	}
	return nil
}

func verifyAssignmentClaim(
	ctx context.Context,
	queryer schemaQueryer,
	metadata journalMetadata,
) error {
	rows, err := queryer.QueryContext(ctx, `
SELECT claim_id
FROM executor_assignment_claims
ORDER BY claim_id
`)
	if err != nil {
		return err
	}
	var claimIDs []string
	for rows.Next() {
		if len(claimIDs) == maxRetainedAssignmentClaims {
			_ = rows.Close()
			return fmt.Errorf(
				"%w: executor journal exceeds %d assignment claims",
				ErrCorrupt,
				maxRetainedAssignmentClaims,
			)
		}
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
	pendingCount := 0
	for _, claimID := range claimIDs {
		var claim assignmentClaimRow
		var found bool
		if metadata.schema == 3 {
			claim, found, err = loadAssignmentClaimByIDV3(ctx, queryer, claimID)
		} else if metadata.schema == 4 {
			claim, found, err = loadAssignmentClaimByIDV4(ctx, queryer, claimID)
		} else if metadata.schema == 5 {
			claim, found, err = loadAssignmentClaimByIDV5(ctx, queryer, claimID)
		} else {
			claim, found, err = loadAssignmentClaimByID(ctx, queryer, claimID)
		}
		if err != nil {
			return err
		}
		if !found || claim.HolderID != metadata.executorID ||
			(claim.protocol == 3 && claim.StreamID != metadata.journalID) ||
			claim.PreparedAt.Before(metadata.createdAt) {
			return fmt.Errorf("%w: assignment claim does not match journal metadata", ErrCorrupt)
		}
		switch claim.resolutionKind {
		case "":
			pendingCount++
			if err := requirePendingAcquisitionBoundary(ctx, queryer, metadata, claim.AssignmentClaim); err != nil {
				return fmt.Errorf("%w: pending assignment claim violates startup boundary", ErrCorrupt)
			}
		case assignmentClaimResolutionAssignment:
			assignment, found, err := loadAssignmentByClaim(ctx, queryer, claim.ClaimID)
			if err != nil {
				return err
			}
			if !found || claim.assignmentDigest != assignment.AssignmentDigest ||
				!claim.resolvedAt.Equal(assignment.AdmittedAt) {
				return fmt.Errorf("%w: assignment claim resolution does not match admission", ErrCorrupt)
			}
			assignmentValue, err := assignment.Snapshot.Assignment()
			if err != nil || matchAssignmentClaim(claim.AssignmentClaim, assignmentValue) != nil {
				return fmt.Errorf("%w: assignment claim input does not match admission", ErrCorrupt)
			}
		case assignmentClaimResolutionController:
			if claim.resolution == nil || claim.retirement != nil ||
				matchAssignmentClaimResolution(claim.AssignmentClaim, *claim.resolution) != nil {
				return fmt.Errorf("%w: controller resolution does not match assignment claim", ErrCorrupt)
			}
			if _, found, err := loadAssignmentByClaim(ctx, queryer, claim.ClaimID); err != nil {
				return err
			} else if found {
				return fmt.Errorf("%w: controller-resolved claim also has an assignment", ErrCorrupt)
			}
		case assignmentClaimResolutionRetirement:
			if claim.retirement == nil || claim.resolution != nil ||
				matchAssignmentClaimRetirement(claim.AssignmentClaim, *claim.retirement) != nil {
				return fmt.Errorf("%w: controller retirement does not match assignment claim", ErrCorrupt)
			}
			if _, found, err := loadAssignmentByClaim(ctx, queryer, claim.ClaimID); err != nil {
				return err
			} else if found {
				return fmt.Errorf("%w: controller-retired claim also has an assignment", ErrCorrupt)
			}
		default:
			return fmt.Errorf("%w: invalid assignment claim resolution kind", ErrCorrupt)
		}
	}
	if pendingCount > 1 {
		return fmt.Errorf("%w: multiple pending assignment claims", ErrCorrupt)
	}
	return nil
}

func (j *Journal) uniqueAssignmentClaimID(
	ctx context.Context,
	queryer schemaQueryer,
) (string, error) {
	for range assignmentClaimIdentityAttempts {
		j.randomMu.Lock()
		buffer := make([]byte, assignmentClaimIdentityBytes)
		_, err := io.ReadFull(j.random, buffer)
		j.randomMu.Unlock()
		if err != nil {
			return "", fmt.Errorf("generate executor assignment claim identity: %w", err)
		}
		candidate := "claim-" + hex.EncodeToString(buffer)
		var exists int
		err = queryer.QueryRowContext(ctx, `
SELECT EXISTS(
    SELECT 1 FROM executor_assignment_claims WHERE claim_id = ?
    UNION ALL
    SELECT 1 FROM executor_assignments WHERE claim_id = ?
)
`, candidate, candidate).Scan(&exists)
		if err != nil {
			return "", err
		}
		if exists == 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%w: generate unique executor assignment claim identity", ErrAssignmentClaimConflict)
}
