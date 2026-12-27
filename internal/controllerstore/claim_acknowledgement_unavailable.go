package controllerstore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/jsonutil"
)

const unavailableClaimAcknowledgementSchema = "pgdrill.controller-unavailable-claim-acknowledgement-receipt/v1"

// UnavailableClaimAcknowledgementReceipt rejects delivery for an unavailable
// outcome from another epoch after controller restore. It requires subsequent
// reconciliation, preserves executor evidence, and grants no authority.
type UnavailableClaimAcknowledgementReceipt struct {
	Acknowledgement ClaimOutcomeAcknowledgement
	ReceiptID       string
	ControllerEpoch AssignmentEpoch
}

type unavailableClaimAcknowledgementDocument struct {
	SchemaVersion     string                  `json:"schema_version"`
	ReceiptID         string                  `json:"receipt_id,omitempty"`
	Acknowledgement   json.RawMessage         `json:"acknowledgement"`
	ControllerEpochID string                  `json:"controller_epoch_id"`
	ControllerEpoch   assignmentEpochEnvelope `json:"controller_epoch"`
}

func (r UnavailableClaimAcknowledgementReceipt) document() (unavailableClaimAcknowledgementDocument, error) {
	request, err := r.Acknowledgement.CanonicalJSON()
	if err != nil {
		return unavailableClaimAcknowledgementDocument{}, err
	}
	e := r.ControllerEpoch
	return unavailableClaimAcknowledgementDocument{
		SchemaVersion: unavailableClaimAcknowledgementSchema, ReceiptID: r.ReceiptID,
		Acknowledgement: request, ControllerEpochID: e.EpochID,
		ControllerEpoch: assignmentEpochEnvelope{
			SchemaVersion: assignmentEpochSchema, DatabaseID: e.DatabaseID,
			GateGeneration: e.GateGeneration, RestoreID: e.RestoreID,
			SourceSHA256: e.SourceSHA256, ActivatedAt: e.ActivatedAt.Format(time.RFC3339Nano),
		},
	}, nil
}

func unavailableClaimAcknowledgementIdentity(r UnavailableClaimAcknowledgementReceipt) (string, error) {
	document, err := r.document()
	if err != nil {
		return "", err
	}
	document.ReceiptID = ""
	payload, err := json.Marshal(document)
	if err != nil {
		return "", err
	}
	return sha256Hex(payload), nil
}

// Validate requires a content-bound restored epoch, not an arbitrary new ID.
func (r UnavailableClaimAcknowledgementReceipt) Validate() error {
	if err := r.Acknowledgement.Validate(); err != nil {
		return err
	}
	if err := r.ControllerEpoch.Validate(); err != nil {
		return err
	}
	if !validRawSHA256(r.ReceiptID) || r.ControllerEpoch.GateGeneration < 1 ||
		r.ControllerEpoch.DatabaseID != r.Acknowledgement.DatabaseID ||
		r.ControllerEpoch.EpochID == r.Acknowledgement.AssignmentEpoch {
		return fmt.Errorf("invalid unavailable claim acknowledgement restore identity")
	}
	want, err := unavailableClaimAcknowledgementIdentity(r)
	if err != nil {
		return err
	}
	if r.ReceiptID != want {
		return fmt.Errorf("unavailable claim acknowledgement identity mismatch")
	}
	return nil
}

// CanonicalJSON returns bounded internal evidence, not a signed wire message.
func (r UnavailableClaimAcknowledgementReceipt) CanonicalJSON() ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	document, err := r.document()
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(document)
	if err != nil {
		return nil, err
	}
	if len(payload) > maxClaimOutcomeAcknowledgementBytes {
		return nil, fmt.Errorf("unavailable claim acknowledgement receipt is too large")
	}
	return payload, nil
}

// ParseUnavailableClaimAcknowledgementReceipt rejects noncanonical evidence.
func ParseUnavailableClaimAcknowledgementReceipt(payload []byte) (UnavailableClaimAcknowledgementReceipt, error) {
	if len(payload) == 0 || len(payload) > maxClaimOutcomeAcknowledgementBytes {
		return UnavailableClaimAcknowledgementReceipt{}, fmt.Errorf("unavailable claim acknowledgement receipt size is invalid")
	}
	var document unavailableClaimAcknowledgementDocument
	if err := jsonutil.DecodeOneStrict(payload, &document); err != nil {
		return UnavailableClaimAcknowledgementReceipt{}, err
	}
	if document.SchemaVersion != unavailableClaimAcknowledgementSchema || document.ControllerEpoch.SchemaVersion != assignmentEpochSchema {
		return UnavailableClaimAcknowledgementReceipt{}, fmt.Errorf("unsupported unavailable claim acknowledgement schema")
	}
	request, err := ParseClaimOutcomeAcknowledgement(document.Acknowledgement)
	if err != nil {
		return UnavailableClaimAcknowledgementReceipt{}, err
	}
	e := document.ControllerEpoch
	activatedAt, err := time.Parse(time.RFC3339Nano, e.ActivatedAt)
	if err != nil {
		return UnavailableClaimAcknowledgementReceipt{}, err
	}
	receipt := UnavailableClaimAcknowledgementReceipt{
		Acknowledgement: request, ReceiptID: document.ReceiptID,
		ControllerEpoch: AssignmentEpoch{
			DatabaseID: e.DatabaseID, EpochID: document.ControllerEpochID,
			GateGeneration: e.GateGeneration, RestoreID: e.RestoreID,
			SourceSHA256: e.SourceSHA256, ActivatedAt: activatedAt,
		},
	}
	canonical, err := receipt.CanonicalJSON()
	if err != nil {
		return UnavailableClaimAcknowledgementReceipt{}, err
	}
	if !bytes.Equal(payload, canonical) {
		return UnavailableClaimAcknowledgementReceipt{}, fmt.Errorf("unavailable claim acknowledgement receipt is not canonical")
	}
	return receipt, nil
}

func unavailableClaimAcknowledgementAfterRestore(
	ctx context.Context, queryer schemaQueryer, metadata metadata, request ClaimOutcomeAcknowledgement,
) (*UnavailableClaimAcknowledgementReceipt, error) {
	epoch, err := currentAssignmentEpoch(ctx, queryer, metadata)
	if err != nil {
		return nil, err
	}
	if epoch.GateGeneration == 0 || epoch.EpochID == request.AssignmentEpoch {
		return nil, nil
	}
	// Absence is meaningful only in a valid snapshot. In particular, a missing
	// accepted position must not be recast as ordinary restore disagreement.
	if _, err := verifyControllerSnapshot(ctx, queryer, verifyOptions{}); err != nil {
		return nil, err
	}
	owner, known, err := claimStreamExecutorBinding(ctx, queryer, request.StreamID)
	if err != nil {
		return nil, err
	}
	if known && owner != request.HolderID {
		return nil, ErrClaimStreamConflict
	}
	position, err := loadClaimStreamPosition(ctx, queryer, request.StreamID, request.AssignmentEpoch)
	if err != nil {
		return nil, err
	}
	if position.found && request.ClaimSequence >= position.baseline && request.ClaimSequence <= position.lastSequence {
		return nil, ErrClaimOutcomeAcknowledgementConflict
	}
	if _, found, err := loadLeaseByClaim(ctx, queryer, metadata.databaseID, request.ClaimID); err != nil {
		return nil, err
	} else if found {
		return nil, ErrClaimOutcomeAcknowledgementConflict
	}
	if _, found, err := loadAttemptClaimResolutionByClaim(ctx, queryer, metadata, request.ClaimID); err != nil {
		return nil, err
	} else if found {
		return nil, ErrClaimOutcomeAcknowledgementConflict
	}
	receipt := UnavailableClaimAcknowledgementReceipt{Acknowledgement: request, ControllerEpoch: epoch}
	receipt.ReceiptID, err = unavailableClaimAcknowledgementIdentity(receipt)
	if err != nil {
		return nil, err
	}
	if err := receipt.Validate(); err != nil {
		return nil, err
	}
	return &receipt, nil
}
