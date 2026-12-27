package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/r314tive/pgdrill/internal/controllerstore"
)

type claimOutcomeAcknowledgementRow struct {
	ClaimOutcomeAcknowledgement
	receiptKind    string
	requestPayload []byte
	requestSHA256  string
	receiptPayload []byte
	receiptSHA256  string
}

// PrepareClaimOutcomeAcknowledgement derives and durably records the exact
// acknowledgement for one already committed sequenced claim outcome.
func (j *Journal) PrepareClaimOutcomeAcknowledgement(
	ctx context.Context,
	claimID string,
) (PrepareClaimOutcomeAcknowledgementResult, error) {
	return j.prepareClaimOutcomeAcknowledgement(ctx, claimID, operationOptions{})
}

func (j *Journal) prepareClaimOutcomeAcknowledgement(
	ctx context.Context,
	claimID string,
	options operationOptions,
) (PrepareClaimOutcomeAcknowledgementResult, error) {
	if ctx == nil {
		return PrepareClaimOutcomeAcknowledgementResult{}, fmt.Errorf(
			"executor claim outcome acknowledgement context is required",
		)
	}
	if err := ctx.Err(); err != nil {
		return PrepareClaimOutcomeAcknowledgementResult{}, err
	}
	if !claimIDPattern.MatchString(claimID) {
		return PrepareClaimOutcomeAcknowledgementResult{}, fmt.Errorf(
			"executor claim outcome acknowledgement claim id %q is invalid",
			claimID,
		)
	}

	var result PrepareClaimOutcomeAcknowledgementResult
	err := j.withDatabase(func(database *sql.DB) error {
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		metadata, err := validateSchemaMetadata(ctx, tx, currentSchema)
		if err != nil {
			return err
		}
		if err := j.validateMetadata(metadata); err != nil {
			return err
		}

		existing, found, err := loadClaimOutcomeAcknowledgementByClaim(ctx, tx, claimID)
		if err != nil {
			return err
		}
		if found {
			result.Acknowledgement = existing.ClaimOutcomeAcknowledgement
			return nil
		}
		claim, found, err := loadAssignmentClaimByID(ctx, tx, claimID)
		if err != nil {
			return err
		}
		if !found {
			return ErrAssignmentClaimNotFound
		}
		acknowledgement, err := deriveClaimOutcomeAcknowledgement(ctx, tx, claim)
		if err != nil {
			return err
		}
		payload, err := acknowledgement.CanonicalJSON()
		if err != nil {
			return err
		}
		payloadDigest := sha256.Sum256(payload)
		preparedAt, err := j.operationTime(metadata, claim.resolvedAt)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO executor_claim_outcome_acknowledgements (
    claim_id, acknowledgement_id, request_payload, request_sha256,
    prepared_at, receipt_id, receipt_payload, receipt_sha256, acknowledged_at
) VALUES (?, ?, ?, ?, ?, NULL, NULL, NULL, NULL)
`, claimID, acknowledgement.AcknowledgementID, payload,
			hex.EncodeToString(payloadDigest[:]), canonicalTime(preparedAt)); err != nil {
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
		result = PrepareClaimOutcomeAcknowledgementResult{
			Acknowledgement: ClaimOutcomeAcknowledgement{
				Request:    acknowledgement,
				PreparedAt: preparedAt,
			},
			Created: true,
		}
		return nil
	})
	if err != nil {
		return PrepareClaimOutcomeAcknowledgementResult{}, fmt.Errorf(
			"prepare executor claim outcome acknowledgement: %w",
			err,
		)
	}
	return result, nil
}

// PendingClaimOutcomeAcknowledgement returns the exact prepared request until
// its matching controller receipt has been committed locally.
func (j *Journal) PendingClaimOutcomeAcknowledgement(
	ctx context.Context,
	claimID string,
) (ClaimOutcomeAcknowledgement, bool, error) {
	if ctx == nil {
		return ClaimOutcomeAcknowledgement{}, false, fmt.Errorf(
			"executor claim outcome acknowledgement context is required",
		)
	}
	if err := ctx.Err(); err != nil {
		return ClaimOutcomeAcknowledgement{}, false, err
	}
	if !claimIDPattern.MatchString(claimID) {
		return ClaimOutcomeAcknowledgement{}, false, fmt.Errorf(
			"executor claim outcome acknowledgement claim id %q is invalid",
			claimID,
		)
	}
	var result ClaimOutcomeAcknowledgement
	var found bool
	err := j.withDatabase(func(database *sql.DB) error {
		metadata, err := validateSchemaMetadata(ctx, database, currentSchema)
		if err != nil {
			return err
		}
		if err := j.validateMetadata(metadata); err != nil {
			return err
		}
		row, exists, err := loadClaimOutcomeAcknowledgementByClaim(ctx, database, claimID)
		if err != nil {
			return err
		}
		if exists && len(row.receiptPayload) == 0 {
			result = row.ClaimOutcomeAcknowledgement
			found = true
		}
		return nil
	})
	if err != nil {
		return ClaimOutcomeAcknowledgement{}, false, fmt.Errorf(
			"read pending executor claim outcome acknowledgement: %w",
			err,
		)
	}
	return result, found, nil
}

// AcknowledgeClaimOutcome commits only the exact immutable controller receipt
// for a prepared request. Exact retries return the retained record unchanged.
func (j *Journal) AcknowledgeClaimOutcome(
	ctx context.Context,
	receipt controllerstore.ClaimOutcomeAcknowledgementReceipt,
) (AcknowledgeClaimOutcomeResult, error) {
	return j.acknowledgeClaimOutcome(ctx, receipt, operationOptions{})
}

func (j *Journal) acknowledgeClaimOutcome(
	ctx context.Context,
	receipt controllerstore.ClaimOutcomeAcknowledgementReceipt,
	options operationOptions,
) (AcknowledgeClaimOutcomeResult, error) {
	if ctx == nil {
		return AcknowledgeClaimOutcomeResult{}, fmt.Errorf(
			"executor claim outcome receipt context is required",
		)
	}
	if err := ctx.Err(); err != nil {
		return AcknowledgeClaimOutcomeResult{}, err
	}
	receiptPayload, err := receipt.CanonicalJSON()
	if err != nil {
		return AcknowledgeClaimOutcomeResult{}, fmt.Errorf(
			"validate controller claim outcome acknowledgement receipt: %w",
			err,
		)
	}
	return j.recordClaimOutcomeReceipt(ctx, receipt.Acknowledgement, receipt.ReceiptID,
		"acknowledgement", receiptPayload, options)
}

// RetireClaimOutcomeAcknowledgement closes a pending outbox request using
// distinct retirement evidence. It does not alter the claim or assignment.
func (j *Journal) RetireClaimOutcomeAcknowledgement(
	ctx context.Context, receipt controllerstore.RetiredClaimAcknowledgementReceipt,
) (AcknowledgeClaimOutcomeResult, error) {
	return j.retireClaimOutcomeAcknowledgement(ctx, receipt, operationOptions{})
}

func (j *Journal) retireClaimOutcomeAcknowledgement(
	ctx context.Context, receipt controllerstore.RetiredClaimAcknowledgementReceipt,
	options operationOptions,
) (AcknowledgeClaimOutcomeResult, error) {
	if ctx == nil {
		return AcknowledgeClaimOutcomeResult{}, fmt.Errorf("executor claim outcome retirement context is required")
	}
	if err := ctx.Err(); err != nil {
		return AcknowledgeClaimOutcomeResult{}, err
	}
	payload, err := receipt.CanonicalJSON()
	if err != nil {
		return AcknowledgeClaimOutcomeResult{}, err
	}
	return j.recordClaimOutcomeReceipt(ctx, receipt.Acknowledgement, receipt.ReceiptID,
		"retirement", payload, options)
}

// MarkClaimOutcomeUnavailable stops delivery while retaining the request and
// its original outcome as a visible restore-reconciliation disagreement.
func (j *Journal) MarkClaimOutcomeUnavailable(
	ctx context.Context, receipt controllerstore.UnavailableClaimAcknowledgementReceipt,
) (AcknowledgeClaimOutcomeResult, error) {
	return j.markClaimOutcomeUnavailable(ctx, receipt, operationOptions{})
}

func (j *Journal) markClaimOutcomeUnavailable(
	ctx context.Context, receipt controllerstore.UnavailableClaimAcknowledgementReceipt,
	options operationOptions,
) (AcknowledgeClaimOutcomeResult, error) {
	if ctx == nil {
		return AcknowledgeClaimOutcomeResult{}, fmt.Errorf("executor unavailable claim outcome context is required")
	}
	if err := ctx.Err(); err != nil {
		return AcknowledgeClaimOutcomeResult{}, err
	}
	payload, err := receipt.CanonicalJSON()
	if err != nil {
		return AcknowledgeClaimOutcomeResult{}, err
	}
	return j.recordClaimOutcomeReceipt(ctx, receipt.Acknowledgement, receipt.ReceiptID,
		"unavailable_after_restore", payload, options)
}

func (j *Journal) recordClaimOutcomeReceipt(
	ctx context.Context, request controllerstore.ClaimOutcomeAcknowledgement,
	receiptID, kind string, receiptPayload []byte, options operationOptions,
) (AcknowledgeClaimOutcomeResult, error) {
	receiptDigest := sha256.Sum256(receiptPayload)
	receiptSHA256 := hex.EncodeToString(receiptDigest[:])

	var result AcknowledgeClaimOutcomeResult
	err := j.withDatabase(func(database *sql.DB) error {
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		metadata, err := validateSchemaMetadata(ctx, tx, currentSchema)
		if err != nil {
			return err
		}
		if err := j.validateMetadata(metadata); err != nil {
			return err
		}
		row, found, err := loadClaimOutcomeAcknowledgementByClaim(
			ctx, tx, request.ClaimID,
		)
		if err != nil {
			return err
		}
		if !found {
			return ErrClaimOutcomeAcknowledgementNotFound
		}
		if row.Request != request {
			return ErrClaimOutcomeAcknowledgementConflict
		}
		if len(row.receiptPayload) != 0 {
			if row.receiptKind != kind ||
				row.receiptSHA256 != receiptSHA256 ||
				!bytes.Equal(row.receiptPayload, receiptPayload) {
				return ErrClaimOutcomeAcknowledgementConflict
			}
			result.Acknowledgement = row.ClaimOutcomeAcknowledgement
			return nil
		}
		acknowledgedAt, err := j.operationTime(metadata, row.PreparedAt)
		if err != nil {
			return err
		}
		updated, err := tx.ExecContext(ctx, `
UPDATE executor_claim_outcome_acknowledgements
SET receipt_id = ?, receipt_payload = ?, receipt_sha256 = ?, acknowledged_at = ?, receipt_kind = ?
WHERE claim_id = ? AND receipt_id IS NULL
`, receiptID, receiptPayload, receiptSHA256,
			canonicalTime(acknowledgedAt), kind, request.ClaimID)
		if err != nil {
			return err
		}
		changed, err := updated.RowsAffected()
		if err != nil || changed != 1 {
			return ErrClaimOutcomeAcknowledgementConflict
		}
		committed, found, err := loadClaimOutcomeAcknowledgementByClaim(ctx, tx, request.ClaimID)
		if err != nil {
			return err
		}
		if !found {
			return ErrClaimOutcomeAcknowledgementNotFound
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
		result = AcknowledgeClaimOutcomeResult{
			Acknowledgement: committed.ClaimOutcomeAcknowledgement,
			Created:         true,
		}
		return nil
	})
	if err != nil {
		return AcknowledgeClaimOutcomeResult{}, fmt.Errorf(
			"acknowledge executor claim outcome: %w",
			err,
		)
	}
	return result, nil
}

func deriveClaimOutcomeAcknowledgement(
	ctx context.Context,
	queryer schemaQueryer,
	claim assignmentClaimRow,
) (controllerstore.ClaimOutcomeAcknowledgement, error) {
	if claim.protocol != 3 || claim.StreamID == "" || claim.Sequence < 1 ||
		claim.resolutionKind == "" || claim.resolvedAt.IsZero() {
		return controllerstore.ClaimOutcomeAcknowledgement{},
			ErrClaimOutcomeAcknowledgementUnavailable
	}
	var kind controllerstore.ClaimOutcomeKind
	var outcomeDigest string
	switch claim.resolutionKind {
	case assignmentClaimResolutionAssignment:
		assignment, found, err := loadAssignmentByClaim(ctx, queryer, claim.ClaimID)
		if err != nil {
			return controllerstore.ClaimOutcomeAcknowledgement{}, err
		}
		if !found || assignment.AssignmentDigest != claim.assignmentDigest {
			return controllerstore.ClaimOutcomeAcknowledgement{}, ErrCorrupt
		}
		kind = controllerstore.ClaimOutcomeAssignment
		outcomeDigest = "sha256:" + assignment.LeaseID
	case assignmentClaimResolutionController:
		if claim.resolution == nil || claim.resolution.ResolutionID == "" {
			return controllerstore.ClaimOutcomeAcknowledgement{}, ErrCorrupt
		}
		kind = controllerstore.ClaimOutcomeResolution
		outcomeDigest = "sha256:" + claim.resolution.ResolutionID
	case assignmentClaimResolutionRetirement:
		return controllerstore.ClaimOutcomeAcknowledgement{},
			ErrClaimOutcomeAcknowledgementUnavailable
	default:
		return controllerstore.ClaimOutcomeAcknowledgement{}, ErrCorrupt
	}
	return controllerstore.NewClaimOutcomeAcknowledgement(
		claim.ControllerID, claim.AssignmentEpoch, claim.StreamID, claim.Sequence,
		claim.ClaimID, claim.HolderID, kind, outcomeDigest,
	)
}

func loadClaimOutcomeAcknowledgementByClaim(
	ctx context.Context,
	queryer schemaQueryer,
	claimID string,
) (claimOutcomeAcknowledgementRow, bool, error) {
	return loadClaimOutcomeAcknowledgementForSchema(ctx, queryer, claimID, currentSchema)
}

func loadClaimOutcomeAcknowledgementForSchema(
	ctx context.Context, queryer schemaQueryer, claimID string, schema int,
) (claimOutcomeAcknowledgementRow, bool, error) {
	var row claimOutcomeAcknowledgementRow
	var preparedAt string
	var receiptID, receiptSHA256, acknowledgedAt sql.NullString
	kindColumn := "receipt_kind"
	if schema < 9 {
		kindColumn = "'acknowledgement'"
	}
	err := queryer.QueryRowContext(ctx, `
SELECT acknowledgement_id, request_payload, request_sha256, prepared_at,
       receipt_id, receipt_payload, receipt_sha256, acknowledged_at, `+kindColumn+`
FROM executor_claim_outcome_acknowledgements
WHERE claim_id = ?
`, claimID).Scan(
		&row.Request.AcknowledgementID,
		&row.requestPayload,
		&row.requestSHA256,
		&preparedAt,
		&receiptID,
		&row.receiptPayload,
		&receiptSHA256,
		&acknowledgedAt,
		&row.receiptKind,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return claimOutcomeAcknowledgementRow{}, false, nil
	}
	if err != nil {
		return claimOutcomeAcknowledgementRow{}, false, err
	}
	request, err := controllerstore.ParseClaimOutcomeAcknowledgement(row.requestPayload)
	if err != nil {
		return claimOutcomeAcknowledgementRow{}, false, fmt.Errorf(
			"%w: invalid claim outcome acknowledgement request: %v",
			ErrCorrupt,
			err,
		)
	}
	requestDigest := sha256.Sum256(row.requestPayload)
	if hex.EncodeToString(requestDigest[:]) != row.requestSHA256 ||
		request.AcknowledgementID != row.Request.AcknowledgementID ||
		request.ClaimID != claimID {
		return claimOutcomeAcknowledgementRow{}, false, fmt.Errorf(
			"%w: claim outcome acknowledgement request identity mismatch",
			ErrCorrupt,
		)
	}
	row.Request = request
	row.PreparedAt, err = parseCanonicalTime(preparedAt)
	if err != nil {
		return claimOutcomeAcknowledgementRow{}, false, fmt.Errorf(
			"%w: invalid claim outcome acknowledgement preparation time",
			ErrCorrupt,
		)
	}
	if receiptID.Valid != acknowledgedAt.Valid ||
		receiptID.Valid != (len(row.receiptPayload) != 0) ||
		receiptID.Valid != receiptSHA256.Valid {
		return claimOutcomeAcknowledgementRow{}, false, fmt.Errorf(
			"%w: incomplete claim outcome acknowledgement receipt",
			ErrCorrupt,
		)
	}
	validKind := row.receiptKind == "acknowledgement" || row.receiptKind == "retirement" ||
		(schema >= 10 && row.receiptKind == "unavailable_after_restore")
	if !validKind || row.receiptKind != "acknowledgement" && !receiptID.Valid {
		return claimOutcomeAcknowledgementRow{}, false, fmt.Errorf("%w: invalid claim outcome receipt kind", ErrCorrupt)
	}
	if receiptID.Valid {
		row.receiptSHA256 = receiptSHA256.String
		var receivedRequest controllerstore.ClaimOutcomeAcknowledgement
		var receivedID string
		if row.receiptKind == "unavailable_after_restore" {
			var receipt controllerstore.UnavailableClaimAcknowledgementReceipt
			receipt, err = controllerstore.ParseUnavailableClaimAcknowledgementReceipt(row.receiptPayload)
			row.Unavailable = &receipt
			receivedRequest, receivedID = receipt.Acknowledgement, receipt.ReceiptID
		} else if row.receiptKind == "retirement" {
			var receipt controllerstore.RetiredClaimAcknowledgementReceipt
			receipt, err = controllerstore.ParseRetiredClaimAcknowledgementReceipt(row.receiptPayload)
			row.Retirement = &receipt
			receivedRequest, receivedID = receipt.Acknowledgement, receipt.ReceiptID
		} else {
			var receipt controllerstore.ClaimOutcomeAcknowledgementReceipt
			receipt, err = controllerstore.ParseClaimOutcomeAcknowledgementReceipt(row.receiptPayload)
			row.Receipt = &receipt
			receivedRequest, receivedID = receipt.Acknowledgement, receipt.ReceiptID
		}
		if err != nil {
			return claimOutcomeAcknowledgementRow{}, false, fmt.Errorf(
				"%w: invalid claim outcome acknowledgement receipt: %v",
				ErrCorrupt,
				err,
			)
		}
		receiptDigest := sha256.Sum256(row.receiptPayload)
		if receivedID != receiptID.String ||
			hex.EncodeToString(receiptDigest[:]) != row.receiptSHA256 ||
			receivedRequest != request {
			return claimOutcomeAcknowledgementRow{}, false, fmt.Errorf(
				"%w: claim outcome acknowledgement receipt identity mismatch",
				ErrCorrupt,
			)
		}
		completedAt, err := parseCanonicalTime(acknowledgedAt.String)
		if err != nil || completedAt.Before(row.PreparedAt) {
			return claimOutcomeAcknowledgementRow{}, false, fmt.Errorf(
				"%w: invalid claim outcome acknowledgement commit time",
				ErrCorrupt,
			)
		}
		if row.Unavailable != nil {
			row.UnavailableAt = completedAt
		} else if row.Retirement != nil {
			row.RetiredAt = completedAt
		} else {
			row.AcknowledgedAt = completedAt
		}
	}
	return row, true, nil
}
