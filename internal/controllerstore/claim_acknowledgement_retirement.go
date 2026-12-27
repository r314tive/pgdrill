package controllerstore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/jsonutil"
)

const retiredClaimAcknowledgementSchema = "pgdrill.controller-retired-claim-acknowledgement-receipt/v1"

// RetiredClaimAcknowledgementReceipt closes delivery for a retired position.
// It binds the submitted request, not acceptance of its claimed outcome, and
// grants no execution, deletion, or retention authority.
type RetiredClaimAcknowledgementReceipt struct {
	Acknowledgement        ClaimOutcomeAcknowledgement
	ReceiptID              string
	ControllerEpoch        string
	RetiredThroughSequence int64
	RetirementCheckpointID string
	RetiredAt              time.Time
}

type retiredClaimAcknowledgementDocument struct {
	SchemaVersion          string          `json:"schema_version"`
	ReceiptID              string          `json:"receipt_id,omitempty"`
	Acknowledgement        json.RawMessage `json:"acknowledgement"`
	ControllerEpoch        string          `json:"controller_epoch"`
	RetiredThroughSequence int64           `json:"retired_through_sequence"`
	RetirementCheckpointID string          `json:"retirement_checkpoint_id"`
	RetiredAt              string          `json:"retired_at"`
}

func (r RetiredClaimAcknowledgementReceipt) document() (retiredClaimAcknowledgementDocument, error) {
	request, err := r.Acknowledgement.CanonicalJSON()
	if err != nil {
		return retiredClaimAcknowledgementDocument{}, err
	}
	return retiredClaimAcknowledgementDocument{
		SchemaVersion: retiredClaimAcknowledgementSchema, ReceiptID: r.ReceiptID,
		Acknowledgement: request, ControllerEpoch: r.ControllerEpoch,
		RetiredThroughSequence: r.RetiredThroughSequence,
		RetirementCheckpointID: r.RetirementCheckpointID,
		RetiredAt:              r.RetiredAt.Format(time.RFC3339Nano),
	}, nil
}

func retiredClaimAcknowledgementIdentity(r RetiredClaimAcknowledgementReceipt) (string, error) {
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

// Validate checks the exact request and canonical retirement identity.
func (r RetiredClaimAcknowledgementReceipt) Validate() error {
	if err := r.Acknowledgement.Validate(); err != nil {
		return err
	}
	if !validRawSHA256(r.ReceiptID) || !validRawSHA256(r.ControllerEpoch) ||
		!validRawSHA256(r.RetirementCheckpointID) ||
		r.RetiredThroughSequence < r.Acknowledgement.ClaimSequence ||
		r.RetiredAt.IsZero() || r.RetiredAt.Location() != time.UTC {
		return fmt.Errorf("invalid controller retired claim acknowledgement receipt")
	}
	want, err := retiredClaimAcknowledgementIdentity(r)
	if err != nil {
		return err
	}
	if r.ReceiptID != want {
		return fmt.Errorf("controller retired claim acknowledgement identity mismatch")
	}
	return nil
}

// CanonicalJSON returns a bounded internal receipt, not a signed wire message.
func (r RetiredClaimAcknowledgementReceipt) CanonicalJSON() ([]byte, error) {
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
		return nil, fmt.Errorf("controller retired claim acknowledgement receipt is too large")
	}
	return payload, nil
}

// ParseRetiredClaimAcknowledgementReceipt rejects noncanonical or mixed evidence.
func ParseRetiredClaimAcknowledgementReceipt(payload []byte) (RetiredClaimAcknowledgementReceipt, error) {
	if len(payload) == 0 || len(payload) > maxClaimOutcomeAcknowledgementBytes {
		return RetiredClaimAcknowledgementReceipt{}, fmt.Errorf("controller retired claim acknowledgement receipt size is invalid")
	}
	var document retiredClaimAcknowledgementDocument
	if err := jsonutil.DecodeOneStrict(payload, &document); err != nil {
		return RetiredClaimAcknowledgementReceipt{}, err
	}
	if document.SchemaVersion != retiredClaimAcknowledgementSchema {
		return RetiredClaimAcknowledgementReceipt{}, fmt.Errorf("unsupported controller retired claim acknowledgement schema")
	}
	request, err := ParseClaimOutcomeAcknowledgement(document.Acknowledgement)
	if err != nil {
		return RetiredClaimAcknowledgementReceipt{}, err
	}
	retiredAt, err := time.Parse(time.RFC3339Nano, document.RetiredAt)
	if err != nil {
		return RetiredClaimAcknowledgementReceipt{}, err
	}
	r := RetiredClaimAcknowledgementReceipt{
		Acknowledgement: request, ReceiptID: document.ReceiptID,
		ControllerEpoch:        document.ControllerEpoch,
		RetiredThroughSequence: document.RetiredThroughSequence,
		RetirementCheckpointID: document.RetirementCheckpointID, RetiredAt: retiredAt,
	}
	canonical, err := r.CanonicalJSON()
	if err != nil {
		return RetiredClaimAcknowledgementReceipt{}, err
	}
	if !bytes.Equal(canonical, payload) {
		return RetiredClaimAcknowledgementReceipt{}, fmt.Errorf("controller retired claim acknowledgement receipt is not canonical")
	}
	return r, nil
}

// Validate requires exactly one response kind. Negative closure is not acceptance.
func (r ClaimOutcomeAcknowledgementResult) Validate() error {
	if r.Unavailable != nil {
		if r.Retired != nil || r.Created || r.Receipt != (ClaimOutcomeAcknowledgementReceipt{}) {
			return fmt.Errorf("controller claim acknowledgement reply mixes unavailable outcome with another result")
		}
		return r.Unavailable.Validate()
	}
	if r.Retired != nil {
		if r.Created || r.Receipt != (ClaimOutcomeAcknowledgementReceipt{}) {
			return fmt.Errorf("controller claim acknowledgement reply mixes acceptance and retirement")
		}
		return r.Retired.Validate()
	}
	return r.Receipt.Validate()
}
