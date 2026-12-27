package controllerstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/r314tive/pgdrill/internal/jsonutil"
)

const (
	claimOutcomeAcknowledgementSchema   = "pgdrill.controller-claim-outcome-acknowledgement/v1"
	claimOutcomeReceiptSchema           = "pgdrill.controller-claim-outcome-acknowledgement-receipt/v1"
	maxClaimOutcomeAcknowledgementBytes = 16 << 10
)

var (
	// ErrClaimOutcomeAcknowledgementConflict identifies immutable
	// acknowledgement identity, claim, or stream-position reuse.
	ErrClaimOutcomeAcknowledgementConflict = errors.New("controller claim outcome acknowledgement conflict")
	// ErrClaimOutcomeNotFound identifies an acknowledgement whose exact
	// controller outcome is absent.
	ErrClaimOutcomeNotFound = errors.New("controller claim outcome not found")
)

// ClaimOutcomeKind identifies the exact controller response committed by the
// executor before acknowledgement delivery.
type ClaimOutcomeKind string

const (
	ClaimOutcomeAssignment ClaimOutcomeKind = "assignment"
	ClaimOutcomeResolution ClaimOutcomeKind = "claim_resolution"
)

// ClaimOutcomeAcknowledgement is a deterministic executor statement that one
// exact sequenced claim outcome is already durable in its journal.
type ClaimOutcomeAcknowledgement struct {
	AcknowledgementID string
	DatabaseID        string
	AssignmentEpoch   string
	StreamID          string
	ClaimSequence     int64
	ClaimID           string
	HolderID          string
	OutcomeKind       ClaimOutcomeKind
	OutcomeDigest     string
}

// ClaimOutcomeAcknowledgementReceipt is the immutable controller acceptance
// of one exact acknowledgement. It grants no execution authority.
type ClaimOutcomeAcknowledgementReceipt struct {
	Acknowledgement ClaimOutcomeAcknowledgement
	ReceiptID       string
	AcknowledgedAt  time.Time
}

// ClaimOutcomeAcknowledgementResult contains one acceptance, retirement, or
// restore-disagreement receipt. Created applies only to a new acceptance commit.
type ClaimOutcomeAcknowledgementResult struct {
	Receipt     ClaimOutcomeAcknowledgementReceipt
	Retired     *RetiredClaimAcknowledgementReceipt
	Unavailable *UnavailableClaimAcknowledgementReceipt
	Created     bool
}

type claimOutcomeAcknowledgementDocument struct {
	SchemaVersion     string           `json:"schema_version"`
	AcknowledgementID string           `json:"acknowledgement_id"`
	DatabaseID        string           `json:"database_id"`
	AssignmentEpoch   string           `json:"assignment_epoch"`
	StreamID          string           `json:"claim_stream_id"`
	ClaimSequence     int64            `json:"claim_sequence"`
	ClaimID           string           `json:"claim_id"`
	HolderID          string           `json:"holder_id"`
	OutcomeKind       ClaimOutcomeKind `json:"outcome_kind"`
	OutcomeDigest     string           `json:"outcome_digest"`
}

type claimOutcomeAcknowledgementEnvelope struct {
	SchemaVersion   string           `json:"schema_version"`
	DatabaseID      string           `json:"database_id"`
	AssignmentEpoch string           `json:"assignment_epoch"`
	StreamID        string           `json:"claim_stream_id"`
	ClaimSequence   int64            `json:"claim_sequence"`
	ClaimID         string           `json:"claim_id"`
	HolderID        string           `json:"holder_id"`
	OutcomeKind     ClaimOutcomeKind `json:"outcome_kind"`
	OutcomeDigest   string           `json:"outcome_digest"`
}

type claimOutcomeReceiptDocument struct {
	SchemaVersion     string           `json:"schema_version"`
	AcknowledgementID string           `json:"acknowledgement_id"`
	ReceiptID         string           `json:"receipt_id"`
	DatabaseID        string           `json:"database_id"`
	AssignmentEpoch   string           `json:"assignment_epoch"`
	StreamID          string           `json:"claim_stream_id"`
	ClaimSequence     int64            `json:"claim_sequence"`
	ClaimID           string           `json:"claim_id"`
	HolderID          string           `json:"holder_id"`
	OutcomeKind       ClaimOutcomeKind `json:"outcome_kind"`
	OutcomeDigest     string           `json:"outcome_digest"`
	AcknowledgedAt    string           `json:"acknowledged_at"`
}

type claimOutcomeReceiptEnvelope struct {
	SchemaVersion     string           `json:"schema_version"`
	AcknowledgementID string           `json:"acknowledgement_id"`
	DatabaseID        string           `json:"database_id"`
	AssignmentEpoch   string           `json:"assignment_epoch"`
	StreamID          string           `json:"claim_stream_id"`
	ClaimSequence     int64            `json:"claim_sequence"`
	ClaimID           string           `json:"claim_id"`
	HolderID          string           `json:"holder_id"`
	OutcomeKind       ClaimOutcomeKind `json:"outcome_kind"`
	OutcomeDigest     string           `json:"outcome_digest"`
	AcknowledgedAt    string           `json:"acknowledged_at"`
}

type claimAcknowledgementPosition struct {
	streamID              string
	assignmentEpoch       string
	baseline              int64
	acknowledgedThrough   int64
	lastAcknowledgementID string
	advancedAt            time.Time
	latestAcknowledgedAt  time.Time
}

// NewClaimOutcomeAcknowledgement validates the immutable input and derives its
// deterministic content identity.
func NewClaimOutcomeAcknowledgement(
	databaseID string,
	assignmentEpoch string,
	streamID string,
	claimSequence int64,
	claimID string,
	holderID string,
	outcomeKind ClaimOutcomeKind,
	outcomeDigest string,
) (ClaimOutcomeAcknowledgement, error) {
	result := ClaimOutcomeAcknowledgement{
		DatabaseID: databaseID, AssignmentEpoch: assignmentEpoch,
		StreamID: streamID, ClaimSequence: claimSequence,
		ClaimID: claimID, HolderID: holderID,
		OutcomeKind: outcomeKind, OutcomeDigest: outcomeDigest,
	}
	identity, err := claimOutcomeAcknowledgementIdentity(result)
	if err != nil {
		return ClaimOutcomeAcknowledgement{}, err
	}
	result.AcknowledgementID = identity
	if err := result.Validate(); err != nil {
		return ClaimOutcomeAcknowledgement{}, err
	}
	return result, nil
}

// Validate checks the complete content-bound acknowledgement.
func (a ClaimOutcomeAcknowledgement) Validate() error {
	if !validRawSHA256(a.AcknowledgementID) ||
		!validLowerHex(a.DatabaseID, databaseIdentityLen) ||
		!validRawSHA256(a.AssignmentEpoch) ||
		!validLowerHex(a.StreamID, databaseIdentityLen) ||
		a.ClaimSequence < 1 || !claimIDPattern.MatchString(a.ClaimID) ||
		!validRunDigest(a.OutcomeDigest) {
		return fmt.Errorf("invalid controller claim outcome acknowledgement identity")
	}
	if err := validateInventoryID("holder_id", a.HolderID); err != nil {
		return err
	}
	if a.OutcomeKind != ClaimOutcomeAssignment && a.OutcomeKind != ClaimOutcomeResolution {
		return fmt.Errorf("unsupported controller claim outcome kind %q", a.OutcomeKind)
	}
	expected, err := claimOutcomeAcknowledgementIdentity(a)
	if err != nil {
		return err
	}
	if expected != a.AcknowledgementID {
		return fmt.Errorf("controller claim outcome acknowledgement identity mismatch")
	}
	return nil
}

// CanonicalJSON returns the canonical internal acknowledgement representation.
func (a ClaimOutcomeAcknowledgement) CanonicalJSON() ([]byte, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(claimOutcomeAcknowledgementDocumentFor(a))
	if err != nil {
		return nil, fmt.Errorf("encode controller claim outcome acknowledgement: %w", err)
	}
	if len(payload) == 0 || len(payload) > maxClaimOutcomeAcknowledgementBytes {
		return nil, fmt.Errorf("controller claim outcome acknowledgement size is invalid")
	}
	return payload, nil
}

// ParseClaimOutcomeAcknowledgement parses the canonical internal request.
func ParseClaimOutcomeAcknowledgement(payload []byte) (ClaimOutcomeAcknowledgement, error) {
	if len(payload) == 0 || len(payload) > maxClaimOutcomeAcknowledgementBytes {
		return ClaimOutcomeAcknowledgement{}, fmt.Errorf("controller claim outcome acknowledgement size is invalid")
	}
	var document claimOutcomeAcknowledgementDocument
	if err := jsonutil.DecodeOneStrict(payload, &document); err != nil {
		return ClaimOutcomeAcknowledgement{}, fmt.Errorf("parse controller claim outcome acknowledgement: %w", err)
	}
	if document.SchemaVersion != claimOutcomeAcknowledgementSchema {
		return ClaimOutcomeAcknowledgement{}, fmt.Errorf(
			"unsupported controller claim outcome acknowledgement schema %q",
			document.SchemaVersion,
		)
	}
	result := document.acknowledgement()
	canonical, err := result.CanonicalJSON()
	if err != nil {
		return ClaimOutcomeAcknowledgement{}, err
	}
	if !bytes.Equal(payload, canonical) {
		return ClaimOutcomeAcknowledgement{}, fmt.Errorf("controller claim outcome acknowledgement is not canonical")
	}
	return result, nil
}

// Validate checks the immutable controller receipt.
func (r ClaimOutcomeAcknowledgementReceipt) Validate() error {
	if err := r.Acknowledgement.Validate(); err != nil {
		return err
	}
	if !validRawSHA256(r.ReceiptID) || r.AcknowledgedAt.IsZero() ||
		r.AcknowledgedAt.Location() != time.UTC {
		return fmt.Errorf("invalid controller claim outcome acknowledgement receipt")
	}
	expected, err := claimOutcomeReceiptIdentity(r)
	if err != nil {
		return err
	}
	if expected != r.ReceiptID {
		return fmt.Errorf("controller claim outcome acknowledgement receipt identity mismatch")
	}
	return nil
}

// CanonicalJSON returns the canonical internal receipt representation.
func (r ClaimOutcomeAcknowledgementReceipt) CanonicalJSON() ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(claimOutcomeReceiptDocumentFor(r))
	if err != nil {
		return nil, fmt.Errorf("encode controller claim outcome acknowledgement receipt: %w", err)
	}
	if len(payload) == 0 || len(payload) > maxClaimOutcomeAcknowledgementBytes {
		return nil, fmt.Errorf("controller claim outcome acknowledgement receipt size is invalid")
	}
	return payload, nil
}

// ParseClaimOutcomeAcknowledgementReceipt parses the canonical internal
// controller receipt.
func ParseClaimOutcomeAcknowledgementReceipt(
	payload []byte,
) (ClaimOutcomeAcknowledgementReceipt, error) {
	if len(payload) == 0 || len(payload) > maxClaimOutcomeAcknowledgementBytes {
		return ClaimOutcomeAcknowledgementReceipt{}, fmt.Errorf(
			"controller claim outcome acknowledgement receipt size is invalid",
		)
	}
	var document claimOutcomeReceiptDocument
	if err := jsonutil.DecodeOneStrict(payload, &document); err != nil {
		return ClaimOutcomeAcknowledgementReceipt{}, fmt.Errorf(
			"parse controller claim outcome acknowledgement receipt: %w",
			err,
		)
	}
	if document.SchemaVersion != claimOutcomeReceiptSchema {
		return ClaimOutcomeAcknowledgementReceipt{}, fmt.Errorf(
			"unsupported controller claim outcome acknowledgement receipt schema %q",
			document.SchemaVersion,
		)
	}
	acknowledgedAt, err := parseCanonicalTime(document.AcknowledgedAt)
	if err != nil {
		return ClaimOutcomeAcknowledgementReceipt{}, fmt.Errorf(
			"invalid controller claim outcome acknowledgement receipt time",
		)
	}
	result := ClaimOutcomeAcknowledgementReceipt{
		Acknowledgement: document.acknowledgement(),
		ReceiptID:       document.ReceiptID,
		AcknowledgedAt:  acknowledgedAt,
	}
	canonical, err := result.CanonicalJSON()
	if err != nil {
		return ClaimOutcomeAcknowledgementReceipt{}, err
	}
	if !bytes.Equal(payload, canonical) {
		return ClaimOutcomeAcknowledgementReceipt{}, fmt.Errorf(
			"controller claim outcome acknowledgement receipt is not canonical",
		)
	}
	return result, nil
}

// AcknowledgeClaimOutcome accepts one exact retained outcome or returns distinct
// retirement/restore-disagreement evidence. It never deletes detailed state.
func (s *Store) AcknowledgeClaimOutcome(
	ctx context.Context,
	acknowledgement ClaimOutcomeAcknowledgement,
) (ClaimOutcomeAcknowledgementResult, error) {
	return s.acknowledgeClaimOutcome(ctx, acknowledgement, attemptOptions{now: time.Now})
}

func (s *Store) acknowledgeClaimOutcome(
	ctx context.Context,
	acknowledgement ClaimOutcomeAcknowledgement,
	options attemptOptions,
) (ClaimOutcomeAcknowledgementResult, error) {
	if ctx == nil {
		return ClaimOutcomeAcknowledgementResult{}, fmt.Errorf(
			"controller claim outcome acknowledgement context is required",
		)
	}
	if err := ctx.Err(); err != nil {
		return ClaimOutcomeAcknowledgementResult{}, err
	}
	if err := acknowledgement.Validate(); err != nil {
		return ClaimOutcomeAcknowledgementResult{}, err
	}
	if options.now == nil {
		return ClaimOutcomeAcknowledgementResult{}, fmt.Errorf(
			"controller claim outcome acknowledgement clock is required",
		)
	}

	var result ClaimOutcomeAcknowledgementResult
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
		if acknowledgement.DatabaseID != metadata.databaseID {
			return fmt.Errorf(
				"%w: acknowledgement names another controller database",
				ErrClaimOutcomeAcknowledgementConflict,
			)
		}

		checkpoint, err := retiredClaimCheckpointForSequence(
			ctx, tx, metadata, acknowledgement.StreamID, acknowledgement.AssignmentEpoch,
			acknowledgement.ClaimSequence, acknowledgement.HolderID,
		)
		if err != nil {
			return err
		}
		if checkpoint != nil {
			epoch, err := currentAssignmentEpoch(ctx, tx, metadata)
			if err != nil {
				return err
			}
			receipt := RetiredClaimAcknowledgementReceipt{
				Acknowledgement: acknowledgement, ControllerEpoch: epoch.EpochID,
				RetiredThroughSequence: checkpoint.Plan.ThroughSequence,
				RetirementCheckpointID: checkpoint.CheckpointID, RetiredAt: checkpoint.RetiredAt,
			}
			receipt.ReceiptID, err = retiredClaimAcknowledgementIdentity(receipt)
			if err != nil {
				return err
			}
			if err := receipt.Validate(); err != nil {
				return err
			}
			result.Retired = &receipt
			return nil
		}

		existing, found, err := loadClaimOutcomeAcknowledgementByID(
			ctx, tx, metadata.databaseID, acknowledgement.AcknowledgementID,
		)
		if err != nil {
			return err
		}
		if found {
			if existing.Acknowledgement != acknowledgement {
				return fmt.Errorf(
					"%w: acknowledgement_id %q is bound to different input",
					ErrClaimOutcomeAcknowledgementConflict,
					acknowledgement.AcknowledgementID,
				)
			}
			result.Receipt = existing
			return nil
		}
		if conflict, err := claimOutcomeAcknowledgementIdentityConflict(
			ctx, tx, acknowledgement,
		); err != nil {
			return err
		} else if conflict {
			return ErrClaimOutcomeAcknowledgementConflict
		}

		outcomeTime, err := validateAcknowledgedClaimOutcome(
			ctx, tx, metadata, acknowledgement,
		)
		if errors.Is(err, ErrClaimOutcomeNotFound) {
			unavailable, unavailableErr := unavailableClaimAcknowledgementAfterRestore(ctx, tx, metadata, acknowledgement)
			if unavailableErr != nil {
				return unavailableErr
			}
			if unavailable != nil {
				result.Unavailable = unavailable
				return nil
			}
		}
		if err != nil {
			return err
		}
		position, err := loadClaimAcknowledgementPosition(
			ctx, tx, acknowledgement.StreamID, acknowledgement.AssignmentEpoch,
		)
		if err != nil {
			return err
		}
		acknowledgedAt := options.now().UTC()
		if acknowledgedAt.IsZero() || acknowledgedAt.Before(metadata.createdAt) ||
			acknowledgedAt.Before(outcomeTime) ||
			(!position.latestAcknowledgedAt.IsZero() &&
				acknowledgedAt.Before(position.latestAcknowledgedAt)) {
			return fmt.Errorf(
				"controller claim outcome acknowledgement time precedes durable state",
			)
		}
		receipt := ClaimOutcomeAcknowledgementReceipt{
			Acknowledgement: acknowledgement,
			AcknowledgedAt:  acknowledgedAt,
		}
		receipt.ReceiptID, err = claimOutcomeReceiptIdentity(receipt)
		if err != nil {
			return err
		}
		if err := insertClaimOutcomeAcknowledgement(ctx, tx, receipt); err != nil {
			return err
		}
		if err := advanceClaimAcknowledgementPosition(
			ctx, tx, acknowledgement.StreamID, acknowledgement.AssignmentEpoch,
			acknowledgedAt,
		); err != nil {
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
		result = ClaimOutcomeAcknowledgementResult{Receipt: receipt, Created: true}
		return nil
	})
	if err != nil {
		return ClaimOutcomeAcknowledgementResult{}, fmt.Errorf(
			"acknowledge controller claim outcome: %w",
			err,
		)
	}
	return result, nil
}

func claimOutcomeAcknowledgementIdentity(
	acknowledgement ClaimOutcomeAcknowledgement,
) (string, error) {
	payload, err := json.Marshal(claimOutcomeAcknowledgementEnvelopeFor(acknowledgement))
	if err != nil {
		return "", err
	}
	return sha256Hex(payload), nil
}

func claimOutcomeReceiptIdentity(
	receipt ClaimOutcomeAcknowledgementReceipt,
) (string, error) {
	payload, err := json.Marshal(claimOutcomeReceiptEnvelopeFor(receipt))
	if err != nil {
		return "", err
	}
	return sha256Hex(payload), nil
}

func claimOutcomeAcknowledgementDocumentFor(
	acknowledgement ClaimOutcomeAcknowledgement,
) claimOutcomeAcknowledgementDocument {
	envelope := claimOutcomeAcknowledgementEnvelopeFor(acknowledgement)
	return claimOutcomeAcknowledgementDocument{
		SchemaVersion:     envelope.SchemaVersion,
		AcknowledgementID: acknowledgement.AcknowledgementID,
		DatabaseID:        envelope.DatabaseID, AssignmentEpoch: envelope.AssignmentEpoch,
		StreamID: envelope.StreamID, ClaimSequence: envelope.ClaimSequence,
		ClaimID: envelope.ClaimID, HolderID: envelope.HolderID,
		OutcomeKind: envelope.OutcomeKind, OutcomeDigest: envelope.OutcomeDigest,
	}
}

func claimOutcomeAcknowledgementEnvelopeFor(
	acknowledgement ClaimOutcomeAcknowledgement,
) claimOutcomeAcknowledgementEnvelope {
	return claimOutcomeAcknowledgementEnvelope{
		SchemaVersion:   claimOutcomeAcknowledgementSchema,
		DatabaseID:      acknowledgement.DatabaseID,
		AssignmentEpoch: acknowledgement.AssignmentEpoch,
		StreamID:        acknowledgement.StreamID,
		ClaimSequence:   acknowledgement.ClaimSequence,
		ClaimID:         acknowledgement.ClaimID,
		HolderID:        acknowledgement.HolderID,
		OutcomeKind:     acknowledgement.OutcomeKind,
		OutcomeDigest:   acknowledgement.OutcomeDigest,
	}
}

func claimOutcomeReceiptDocumentFor(
	receipt ClaimOutcomeAcknowledgementReceipt,
) claimOutcomeReceiptDocument {
	a := receipt.Acknowledgement
	return claimOutcomeReceiptDocument{
		SchemaVersion:     claimOutcomeReceiptSchema,
		AcknowledgementID: a.AcknowledgementID, ReceiptID: receipt.ReceiptID,
		DatabaseID: a.DatabaseID, AssignmentEpoch: a.AssignmentEpoch,
		StreamID: a.StreamID, ClaimSequence: a.ClaimSequence,
		ClaimID: a.ClaimID, HolderID: a.HolderID,
		OutcomeKind: a.OutcomeKind, OutcomeDigest: a.OutcomeDigest,
		AcknowledgedAt: receipt.AcknowledgedAt.UTC().Format(time.RFC3339Nano),
	}
}

func claimOutcomeReceiptEnvelopeFor(
	receipt ClaimOutcomeAcknowledgementReceipt,
) claimOutcomeReceiptEnvelope {
	a := receipt.Acknowledgement
	return claimOutcomeReceiptEnvelope{
		SchemaVersion:     claimOutcomeReceiptSchema,
		AcknowledgementID: a.AcknowledgementID,
		DatabaseID:        a.DatabaseID, AssignmentEpoch: a.AssignmentEpoch,
		StreamID: a.StreamID, ClaimSequence: a.ClaimSequence,
		ClaimID: a.ClaimID, HolderID: a.HolderID,
		OutcomeKind: a.OutcomeKind, OutcomeDigest: a.OutcomeDigest,
		AcknowledgedAt: receipt.AcknowledgedAt.UTC().Format(time.RFC3339Nano),
	}
}

func (d claimOutcomeAcknowledgementDocument) acknowledgement() ClaimOutcomeAcknowledgement {
	return ClaimOutcomeAcknowledgement{
		AcknowledgementID: d.AcknowledgementID,
		DatabaseID:        d.DatabaseID, AssignmentEpoch: d.AssignmentEpoch,
		StreamID: d.StreamID, ClaimSequence: d.ClaimSequence,
		ClaimID: d.ClaimID, HolderID: d.HolderID,
		OutcomeKind: d.OutcomeKind, OutcomeDigest: d.OutcomeDigest,
	}
}

func (d claimOutcomeReceiptDocument) acknowledgement() ClaimOutcomeAcknowledgement {
	return ClaimOutcomeAcknowledgement{
		AcknowledgementID: d.AcknowledgementID,
		DatabaseID:        d.DatabaseID, AssignmentEpoch: d.AssignmentEpoch,
		StreamID: d.StreamID, ClaimSequence: d.ClaimSequence,
		ClaimID: d.ClaimID, HolderID: d.HolderID,
		OutcomeKind: d.OutcomeKind, OutcomeDigest: d.OutcomeDigest,
	}
}

func validateAcknowledgedClaimOutcome(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
	acknowledgement ClaimOutcomeAcknowledgement,
) (time.Time, error) {
	identity := ClaimStreamIdentity{
		StreamID:        acknowledgement.StreamID,
		ExecutorID:      acknowledgement.HolderID,
		AssignmentEpoch: acknowledgement.AssignmentEpoch,
	}
	if _, found, err := loadClaimStreamEnrollment(
		ctx, queryer, metadata.databaseID, identity,
	); err != nil {
		return time.Time{}, err
	} else if !found {
		return time.Time{}, ErrClaimOutcomeNotFound
	}

	switch acknowledgement.OutcomeKind {
	case ClaimOutcomeAssignment:
		lease, found, err := loadLeaseByClaim(
			ctx, queryer, metadata.databaseID, acknowledgement.ClaimID,
		)
		if err != nil {
			return time.Time{}, err
		}
		if !found {
			return time.Time{}, ErrClaimOutcomeNotFound
		}
		if lease.StreamID != acknowledgement.StreamID ||
			lease.AssignmentEpoch != acknowledgement.AssignmentEpoch ||
			lease.ClaimSequence != acknowledgement.ClaimSequence ||
			lease.HolderID != acknowledgement.HolderID ||
			"sha256:"+lease.LeaseID != acknowledgement.OutcomeDigest {
			return time.Time{}, ErrClaimOutcomeAcknowledgementConflict
		}
		return lease.IssuedAt, nil
	case ClaimOutcomeResolution:
		resolution, found, err := loadAttemptClaimResolutionByClaim(
			ctx, queryer, metadata, acknowledgement.ClaimID,
		)
		if err != nil {
			return time.Time{}, err
		}
		if !found {
			return time.Time{}, ErrClaimOutcomeNotFound
		}
		if resolution.StreamID != acknowledgement.StreamID ||
			resolution.ClaimEpoch != acknowledgement.AssignmentEpoch ||
			resolution.ClaimSequence != acknowledgement.ClaimSequence ||
			resolution.HolderID != acknowledgement.HolderID ||
			"sha256:"+resolution.ResolutionID != acknowledgement.OutcomeDigest {
			return time.Time{}, ErrClaimOutcomeAcknowledgementConflict
		}
		return resolution.ResolvedAt, nil
	default:
		return time.Time{}, ErrClaimOutcomeAcknowledgementConflict
	}
}

func insertClaimOutcomeAcknowledgement(
	ctx context.Context,
	queryer interface {
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	},
	receipt ClaimOutcomeAcknowledgementReceipt,
) error {
	if err := receipt.Validate(); err != nil {
		return err
	}
	a := receipt.Acknowledgement
	_, err := queryer.ExecContext(ctx, `
INSERT INTO controller_claim_outcome_acknowledgements (
    acknowledgement_id, receipt_id, stream_id, assignment_epoch,
    claim_sequence, claim_id, holder_id, outcome_kind, outcome_digest,
    acknowledged_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, a.AcknowledgementID, receipt.ReceiptID, a.StreamID, a.AssignmentEpoch,
		a.ClaimSequence, a.ClaimID, a.HolderID, string(a.OutcomeKind),
		a.OutcomeDigest, receipt.AcknowledgedAt.UTC().Format(time.RFC3339Nano))
	return err
}

func loadClaimOutcomeAcknowledgementByID(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	acknowledgementID string,
) (ClaimOutcomeAcknowledgementReceipt, bool, error) {
	return loadClaimOutcomeAcknowledgement(
		ctx, queryer, databaseID, `WHERE acknowledgement_id = ?`, acknowledgementID,
	)
}

func loadClaimOutcomeAcknowledgement(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	predicate string,
	arguments ...any,
) (ClaimOutcomeAcknowledgementReceipt, bool, error) {
	var result ClaimOutcomeAcknowledgementReceipt
	var acknowledgedAt string
	err := queryer.QueryRowContext(ctx, `
SELECT acknowledgement_id, receipt_id, stream_id, assignment_epoch,
       claim_sequence, claim_id, holder_id, outcome_kind, outcome_digest,
       acknowledged_at
FROM controller_claim_outcome_acknowledgements
`+predicate, arguments...).Scan(
		&result.Acknowledgement.AcknowledgementID,
		&result.ReceiptID,
		&result.Acknowledgement.StreamID,
		&result.Acknowledgement.AssignmentEpoch,
		&result.Acknowledgement.ClaimSequence,
		&result.Acknowledgement.ClaimID,
		&result.Acknowledgement.HolderID,
		&result.Acknowledgement.OutcomeKind,
		&result.Acknowledgement.OutcomeDigest,
		&acknowledgedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ClaimOutcomeAcknowledgementReceipt{}, false, nil
	}
	if err != nil {
		return ClaimOutcomeAcknowledgementReceipt{}, false, err
	}
	result.Acknowledgement.DatabaseID = databaseID
	result.AcknowledgedAt, err = parseCanonicalTime(acknowledgedAt)
	if err != nil {
		return ClaimOutcomeAcknowledgementReceipt{}, false, fmt.Errorf(
			"%w: invalid claim acknowledgement time",
			ErrClaimStreamCorrupt,
		)
	}
	if err := result.Validate(); err != nil {
		return ClaimOutcomeAcknowledgementReceipt{}, false, fmt.Errorf(
			"%w: %v",
			ErrClaimStreamCorrupt,
			err,
		)
	}
	return result, true, nil
}

func claimOutcomeAcknowledgementIdentityConflict(
	ctx context.Context,
	queryer schemaQueryer,
	acknowledgement ClaimOutcomeAcknowledgement,
) (bool, error) {
	var count int
	err := queryer.QueryRowContext(ctx, `
SELECT count(*)
FROM controller_claim_outcome_acknowledgements
WHERE claim_id = ? OR
      (stream_id = ? AND assignment_epoch = ? AND claim_sequence = ?)
`, acknowledgement.ClaimID, acknowledgement.StreamID,
		acknowledgement.AssignmentEpoch, acknowledgement.ClaimSequence).Scan(&count)
	return count != 0, err
}

func loadClaimAcknowledgementPosition(
	ctx context.Context,
	queryer schemaQueryer,
	streamID string,
	assignmentEpoch string,
) (claimAcknowledgementPosition, error) {
	var result claimAcknowledgementPosition
	var lastID, advancedAt, latestAcknowledgedAt sql.NullString
	err := queryer.QueryRowContext(ctx, `
SELECT stream_id, assignment_epoch, baseline_sequence,
       acknowledged_through_sequence, last_acknowledgement_id, advanced_at,
       latest_acknowledged_at
FROM controller_claim_acknowledgement_positions
WHERE stream_id = ? AND assignment_epoch = ?
`, streamID, assignmentEpoch).Scan(
		&result.streamID, &result.assignmentEpoch, &result.baseline,
		&result.acknowledgedThrough, &lastID, &advancedAt, &latestAcknowledgedAt,
	)
	if err != nil {
		return claimAcknowledgementPosition{}, err
	}
	if lastID.Valid {
		result.lastAcknowledgementID = lastID.String
	}
	if advancedAt.Valid {
		result.advancedAt, err = parseCanonicalTime(advancedAt.String)
		if err != nil {
			return claimAcknowledgementPosition{}, fmt.Errorf(
				"%w: invalid acknowledgement watermark time",
				ErrClaimStreamCorrupt,
			)
		}
	}
	if latestAcknowledgedAt.Valid {
		result.latestAcknowledgedAt, err = parseCanonicalTime(latestAcknowledgedAt.String)
		if err != nil {
			return claimAcknowledgementPosition{}, fmt.Errorf(
				"%w: invalid latest acknowledgement time",
				ErrClaimStreamCorrupt,
			)
		}
	}
	return result, nil
}

func advanceClaimAcknowledgementPosition(
	ctx context.Context,
	queryer interface {
		schemaQueryer
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	},
	streamID string,
	assignmentEpoch string,
	advancedAt time.Time,
) error {
	position, err := loadClaimAcknowledgementPosition(ctx, queryer, streamID, assignmentEpoch)
	if err != nil {
		return err
	}
	if !position.latestAcknowledgedAt.IsZero() &&
		advancedAt.Before(position.latestAcknowledgedAt) {
		return fmt.Errorf("%w: acknowledgement time regressed", ErrClaimStreamConflict)
	}
	current := position.acknowledgedThrough
	lastID := position.lastAcknowledgementID
	for current < math.MaxInt64 {
		expected := current + 1
		var acknowledgementID string
		err := queryer.QueryRowContext(ctx, `
SELECT acknowledgement_id
FROM controller_claim_outcome_acknowledgements
WHERE stream_id = ? AND assignment_epoch = ? AND claim_sequence = ?
`, streamID, assignmentEpoch, expected).Scan(&acknowledgementID)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return err
		}
		current = expected
		lastID = acknowledgementID
	}
	var lastIDValue, advancedAtValue any
	var previousLatestValue any
	if !position.latestAcknowledgedAt.IsZero() {
		previousLatestValue = position.latestAcknowledgedAt.UTC().Format(time.RFC3339Nano)
	}
	if current >= position.baseline {
		lastIDValue = lastID
		if current > position.acknowledgedThrough {
			advancedAtValue = advancedAt.UTC().Format(time.RFC3339Nano)
		} else {
			advancedAtValue = position.advancedAt.UTC().Format(time.RFC3339Nano)
		}
	}
	updated, err := queryer.ExecContext(ctx, `
UPDATE controller_claim_acknowledgement_positions
SET acknowledged_through_sequence = ?, last_acknowledgement_id = ?, advanced_at = ?,
    latest_acknowledged_at = ?
WHERE stream_id = ? AND assignment_epoch = ? AND
	  acknowledged_through_sequence = ? AND latest_acknowledged_at IS ?
`, current, lastIDValue, advancedAtValue, advancedAt.UTC().Format(time.RFC3339Nano),
		streamID, assignmentEpoch, position.acknowledgedThrough,
		previousLatestValue)
	if err != nil {
		return err
	}
	changed, err := updated.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return fmt.Errorf("%w: acknowledgement watermark changed during commit", ErrClaimStreamConflict)
	}
	return nil
}
