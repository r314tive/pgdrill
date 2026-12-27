package attemptdispatch

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/r314tive/pgdrill/internal/application/runadmission"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/jsonutil"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/planner"
)

const (
	assignmentSchemaVersionV1 = "pgdrill.controller-assignment/v1"
	assignmentSchemaVersionV2 = "pgdrill.controller-assignment/v2"
	assignmentSchemaVersion   = "pgdrill.controller-assignment/v3"
	assignmentReasonMaxBytes  = 1024

	// MaxAssignmentSnapshotBytes includes the admitted run payload and the
	// controller assignment envelope retained by an executor.
	MaxAssignmentSnapshotBytes = 2 << 20
)

var (
	assignmentAttemptIDPattern = regexp.MustCompile(`^attempt-[0-9a-f]{24}$`)
	assignmentClaimIDPattern   = regexp.MustCompile(`^claim-[0-9a-f]{24}$`)
	assignmentStreamIDPattern  = regexp.MustCompile(`^[0-9a-f]{32}$`)
	assignmentRawDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	assignmentPrincipalPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._:/-]{0,126}[A-Za-z0-9])?$`)
)

// AssignmentSnapshot is an immutable, secret-free controller assignment.
// Its canonical bytes are suitable for durable executor admission, but are not
// a public wire contract.
type AssignmentSnapshot struct {
	document  assignmentDocument
	canonical []byte
	digest    string
}

type assignmentDocument struct {
	SchemaVersion string                `json:"schema_version"`
	Controller    *assignmentController `json:"controller,omitempty"`
	Admission     assignmentAdmission   `json:"admission"`
	Attempt       assignmentAttempt     `json:"attempt"`
	Lease         assignmentLease       `json:"lease"`
	Run           planner.PlannedRun    `json:"run"`
}

type assignmentController struct {
	DatabaseID string `json:"database_id"`
	EpochID    string `json:"epoch_id"`
}

type assignmentAdmission struct {
	Sequence            int64     `json:"sequence"`
	EventID             string    `json:"event_id"`
	InventoryGeneration int64     `json:"inventory_generation"`
	InputDigest         string    `json:"input_digest"`
	PlanDigest          string    `json:"plan_digest"`
	SpecDigest          string    `json:"spec_digest"`
	ActorID             string    `json:"actor_id"`
	Reason              string    `json:"reason"`
	AdmittedAt          time.Time `json:"admitted_at"`
	PayloadDigest       string    `json:"payload_digest"`
}

type assignmentAttempt struct {
	AttemptID          string    `json:"attempt_id"`
	RunID              string    `json:"run_id"`
	SpecDigest         string    `json:"spec_digest"`
	AttemptNumber      int64     `json:"attempt_number"`
	MutationScope      string    `json:"mutation_scope"`
	ActorID            string    `json:"actor_id"`
	Reason             string    `json:"reason"`
	CreatedAt          time.Time `json:"created_at"`
	CreatedSequence    int64     `json:"created_sequence"`
	AssignmentSequence int64     `json:"assignment_sequence"`
}

type assignmentLease struct {
	ClaimID         string    `json:"claim_id"`
	StreamID        string    `json:"claim_stream_id,omitempty"`
	ClaimSequence   int64     `json:"claim_sequence,omitempty"`
	AssignmentEpoch string    `json:"claim_epoch,omitempty"`
	LeaseID         string    `json:"lease_id"`
	HolderID        string    `json:"holder_id"`
	Generation      int64     `json:"generation"`
	FencingToken    int64     `json:"fencing_token"`
	IssuedAt        time.Time `json:"issued_at"`
	ExpiresAt       time.Time `json:"expires_at"`
}

// SnapshotAssignment validates and captures one leased assignment. Current
// sequenced leases use v3; an exact retained unsequenced lease keeps the v2
// representation required for rolling compatibility.
func SnapshotAssignment(assignment Assignment) (AssignmentSnapshot, error) {
	schemaVersion := assignmentSchemaFor(assignment)
	if err := validateAssignmentForSchema(assignment, schemaVersion); err != nil {
		return AssignmentSnapshot{}, err
	}
	document := assignmentDocument{
		SchemaVersion: schemaVersion,
		Controller: &assignmentController{
			DatabaseID: assignment.Controller.DatabaseID,
			EpochID:    assignment.Controller.EpochID,
		},
		Admission: assignmentAdmission{
			Sequence:            assignment.Admission.Sequence,
			EventID:             assignment.Admission.EventID,
			InventoryGeneration: assignment.Admission.InventoryGeneration,
			InputDigest:         assignment.Admission.InputDigest,
			PlanDigest:          assignment.Admission.PlanDigest,
			SpecDigest:          assignment.Admission.SpecDigest,
			ActorID:             assignment.Admission.ActorID,
			Reason:              assignment.Admission.Reason,
			AdmittedAt:          assignment.Admission.AdmittedAt.UTC(),
			PayloadDigest:       assignment.Admission.PayloadDigest,
		},
		Attempt: assignmentAttempt{
			AttemptID:          assignment.Attempt.AttemptID,
			RunID:              assignment.Attempt.RunID,
			SpecDigest:         assignment.Attempt.SpecDigest,
			AttemptNumber:      assignment.Attempt.AttemptNumber,
			MutationScope:      assignment.Attempt.MutationScope,
			ActorID:            assignment.Attempt.ActorID,
			Reason:             assignment.Attempt.Reason,
			CreatedAt:          assignment.Attempt.CreatedAt.UTC(),
			CreatedSequence:    assignment.Attempt.CreatedSequence,
			AssignmentSequence: assignment.Attempt.LastEventSequence,
		},
		Lease: assignmentLease{
			ClaimID:         assignment.Attempt.Lease.ClaimID,
			StreamID:        assignment.Attempt.Lease.StreamID,
			ClaimSequence:   assignment.Attempt.Lease.ClaimSequence,
			AssignmentEpoch: assignment.Attempt.Lease.AssignmentEpoch,
			LeaseID:         assignment.Attempt.Lease.LeaseID,
			HolderID:        assignment.Attempt.Lease.HolderID,
			Generation:      assignment.Attempt.Lease.Generation,
			FencingToken:    assignment.Attempt.Lease.FencingToken,
			IssuedAt:        assignment.Attempt.Lease.IssuedAt.UTC(),
			ExpiresAt:       assignment.Attempt.Lease.ExpiresAt.UTC(),
		},
		Run: assignment.Admission.Run,
	}
	return snapshotAssignmentDocument(document)
}

// ParseAssignmentSnapshot reads the supported canonical internal schemas.
func ParseAssignmentSnapshot(payload []byte) (AssignmentSnapshot, error) {
	if len(payload) > MaxAssignmentSnapshotBytes {
		return AssignmentSnapshot{}, fmt.Errorf(
			"controller assignment snapshot exceeds %d bytes",
			MaxAssignmentSnapshotBytes,
		)
	}
	var document assignmentDocument
	if err := jsonutil.DecodeOneStrict(payload, &document); err != nil {
		return AssignmentSnapshot{}, fmt.Errorf("parse controller assignment snapshot: %w", err)
	}
	snapshot, err := snapshotAssignmentDocument(document)
	if err != nil {
		return AssignmentSnapshot{}, err
	}
	if !bytes.Equal(payload, snapshot.canonical) {
		return AssignmentSnapshot{}, fmt.Errorf("controller assignment snapshot is not canonical")
	}
	return snapshot, nil
}

func snapshotAssignmentDocument(document assignmentDocument) (AssignmentSnapshot, error) {
	assignment := document.assignment()
	if document.SchemaVersion != assignmentSchemaVersionV1 &&
		document.SchemaVersion != assignmentSchemaVersionV2 &&
		document.SchemaVersion != assignmentSchemaVersion {
		return AssignmentSnapshot{}, fmt.Errorf(
			"unsupported controller assignment schema %q",
			document.SchemaVersion,
		)
	}
	legacy := document.SchemaVersion == assignmentSchemaVersionV1
	if (legacy && document.Controller != nil) || (!legacy && document.Controller == nil) {
		return AssignmentSnapshot{}, fmt.Errorf("controller assignment schema has inconsistent controller identity")
	}
	if err := validateAssignmentForSchema(assignment, document.SchemaVersion); err != nil {
		return AssignmentSnapshot{}, err
	}
	canonical, err := json.Marshal(document)
	if err != nil {
		return AssignmentSnapshot{}, fmt.Errorf("encode controller assignment snapshot: %w", err)
	}
	if len(canonical) > MaxAssignmentSnapshotBytes {
		return AssignmentSnapshot{}, fmt.Errorf(
			"controller assignment snapshot exceeds %d bytes",
			MaxAssignmentSnapshotBytes,
		)
	}
	var detached assignmentDocument
	if err := jsonutil.DecodeOneStrict(canonical, &detached); err != nil {
		return AssignmentSnapshot{}, fmt.Errorf("detach controller assignment snapshot: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return AssignmentSnapshot{
		document:  detached,
		canonical: canonical,
		digest:    "sha256:" + hex.EncodeToString(sum[:]),
	}, nil
}

// Validate checks the immutable snapshot and its content identity.
func (s AssignmentSnapshot) Validate() error {
	if len(s.canonical) == 0 || !model.IsSHA256Digest(s.digest) {
		return fmt.Errorf("controller assignment snapshot is required")
	}
	if s.document.SchemaVersion != assignmentSchemaVersionV1 &&
		s.document.SchemaVersion != assignmentSchemaVersionV2 &&
		s.document.SchemaVersion != assignmentSchemaVersion {
		return fmt.Errorf("unsupported controller assignment schema %q", s.document.SchemaVersion)
	}
	legacy := s.document.SchemaVersion == assignmentSchemaVersionV1
	if (legacy && s.document.Controller != nil) || (!legacy && s.document.Controller == nil) {
		return fmt.Errorf("controller assignment schema has inconsistent controller identity")
	}
	if err := validateAssignmentForSchema(s.document.assignment(), s.document.SchemaVersion); err != nil {
		return err
	}
	canonical, err := json.Marshal(s.document)
	if err != nil {
		return fmt.Errorf("encode controller assignment snapshot: %w", err)
	}
	if !bytes.Equal(canonical, s.canonical) {
		return fmt.Errorf("controller assignment canonical snapshot is inconsistent")
	}
	sum := sha256.Sum256(canonical)
	if want := "sha256:" + hex.EncodeToString(sum[:]); s.digest != want {
		return fmt.Errorf("controller assignment digest does not match canonical content")
	}
	return nil
}

// CanonicalJSON returns a detached copy of the immutable assignment bytes.
func (s AssignmentSnapshot) CanonicalJSON() []byte {
	return append([]byte(nil), s.canonical...)
}

// Digest returns the content identity of CanonicalJSON.
func (s AssignmentSnapshot) Digest() string {
	return s.digest
}

// Assignment returns a detached typed copy of the snapshot.
func (s AssignmentSnapshot) Assignment() (Assignment, error) {
	if err := s.Validate(); err != nil {
		return Assignment{}, err
	}
	var detached assignmentDocument
	if err := jsonutil.DecodeOneStrict(s.canonical, &detached); err != nil {
		return Assignment{}, fmt.Errorf("detach controller assignment: %w", err)
	}
	return detached.assignment(), nil
}

func (document assignmentDocument) assignment() Assignment {
	lease := &controllerstore.AttemptLease{
		ClaimID:         document.Lease.ClaimID,
		StreamID:        document.Lease.StreamID,
		ClaimSequence:   document.Lease.ClaimSequence,
		AssignmentEpoch: document.Lease.AssignmentEpoch,
		LeaseID:         document.Lease.LeaseID,
		Generation:      document.Lease.Generation,
		FencingToken:    document.Lease.FencingToken,
		HolderID:        document.Lease.HolderID,
		IssuedAt:        document.Lease.IssuedAt,
		ExpiresAt:       document.Lease.ExpiresAt,
	}
	result := Assignment{
		Attempt: controllerstore.Attempt{
			AttemptID:         document.Attempt.AttemptID,
			RunID:             document.Attempt.RunID,
			SpecDigest:        document.Attempt.SpecDigest,
			AttemptNumber:     document.Attempt.AttemptNumber,
			MutationScope:     document.Attempt.MutationScope,
			ActorID:           document.Attempt.ActorID,
			Reason:            document.Attempt.Reason,
			CreatedAt:         document.Attempt.CreatedAt,
			CreatedSequence:   document.Attempt.CreatedSequence,
			State:             controllerstore.AttemptStateLeased,
			LastEventSequence: document.Attempt.AssignmentSequence,
			UpdatedAt:         document.Lease.IssuedAt,
			Lease:             lease,
		},
		Admission: runadmission.Admission{
			Sequence:            document.Admission.Sequence,
			EventID:             document.Admission.EventID,
			InventoryGeneration: document.Admission.InventoryGeneration,
			InputDigest:         document.Admission.InputDigest,
			PlanDigest:          document.Admission.PlanDigest,
			SpecDigest:          document.Admission.SpecDigest,
			ActorID:             document.Admission.ActorID,
			Reason:              document.Admission.Reason,
			AdmittedAt:          document.Admission.AdmittedAt,
			PayloadDigest:       document.Admission.PayloadDigest,
			Run:                 document.Run,
		},
		Proof: controllerstore.LeaseProof{
			AttemptID:    document.Attempt.AttemptID,
			ClaimID:      document.Lease.ClaimID,
			LeaseID:      document.Lease.LeaseID,
			HolderID:     document.Lease.HolderID,
			FencingToken: document.Lease.FencingToken,
		},
	}
	if document.Controller != nil {
		result.Controller = controllerstore.AssignmentEpochIdentity{
			DatabaseID: document.Controller.DatabaseID,
			EpochID:    document.Controller.EpochID,
		}
	}
	return result
}

func assignmentSchemaFor(assignment Assignment) string {
	lease := assignment.Attempt.Lease
	if lease != nil && lease.StreamID == "" && lease.ClaimSequence == 0 &&
		lease.AssignmentEpoch == "" {
		return assignmentSchemaVersionV2
	}
	return assignmentSchemaVersion
}

func validateAssignmentForSchema(assignment Assignment, schemaVersion string) error {
	legacy := schemaVersion == assignmentSchemaVersionV1
	sequenced := schemaVersion == assignmentSchemaVersion
	if legacy {
		if assignment.Controller != (controllerstore.AssignmentEpochIdentity{}) {
			return fmt.Errorf("legacy controller assignment contains controller identity")
		}
	} else if !validAssignmentControllerIdentity(assignment.Controller) {
		return fmt.Errorf("controller assignment controller identity is invalid")
	}
	attempt := assignment.Attempt
	admission := assignment.Admission
	lease := attempt.Lease
	if lease == nil {
		return fmt.Errorf("controller assignment lease is required")
	}
	if attempt.State != controllerstore.AttemptStateLeased || attempt.Terminal != nil {
		return fmt.Errorf("controller assignment must capture a newly leased non-terminal attempt")
	}
	if !assignmentAttemptIDPattern.MatchString(attempt.AttemptID) ||
		!assignmentClaimIDPattern.MatchString(lease.ClaimID) ||
		!assignmentRawDigestPattern.MatchString(lease.LeaseID) {
		return fmt.Errorf("controller assignment identity is invalid")
	}
	hasStream := lease.StreamID != "" || lease.ClaimSequence != 0 || lease.AssignmentEpoch != ""
	if sequenced {
		if !assignmentStreamIDPattern.MatchString(lease.StreamID) || lease.ClaimSequence < 1 ||
			lease.AssignmentEpoch != assignment.Controller.EpochID {
			return fmt.Errorf("controller assignment claim stream position is invalid")
		}
	} else if hasStream {
		return fmt.Errorf("legacy controller assignment contains claim stream position")
	}
	if assignment.Proof.AttemptID != attempt.AttemptID ||
		assignment.Proof.ClaimID != lease.ClaimID ||
		assignment.Proof.LeaseID != lease.LeaseID ||
		assignment.Proof.HolderID != lease.HolderID ||
		assignment.Proof.FencingToken != lease.FencingToken {
		return fmt.Errorf("controller assignment lease proof does not match the attempt")
	}
	if attempt.RunID == "" || attempt.RunID != admission.Run.RunID ||
		attempt.SpecDigest != admission.SpecDigest || admission.SpecDigest != admission.Run.SpecDigest {
		return fmt.Errorf("controller assignment does not match its admitted run")
	}
	if !model.IsSHA256Digest(admission.InputDigest) ||
		!model.IsSHA256Digest(admission.PlanDigest) ||
		!model.IsSHA256Digest(admission.SpecDigest) ||
		!model.IsSHA256Digest(admission.PayloadDigest) {
		return fmt.Errorf("controller assignment admission digest is invalid")
	}
	if err := planner.ValidatePlannedRun(admission.InputDigest, admission.Run); err != nil {
		return fmt.Errorf("validate controller assignment run: %w", err)
	}
	runPayload, err := json.Marshal(admission.Run)
	if err != nil {
		return fmt.Errorf("encode controller assignment run: %w", err)
	}
	var canonicalRun any
	if err := jsonutil.DecodeOne(runPayload, &canonicalRun); err != nil {
		return fmt.Errorf("canonicalize controller assignment run: %w", err)
	}
	runPayload, err = json.Marshal(canonicalRun)
	if err != nil {
		return fmt.Errorf("encode canonical controller assignment run: %w", err)
	}
	runDigest := sha256.Sum256(runPayload)
	if admission.PayloadDigest != "sha256:"+hex.EncodeToString(runDigest[:]) {
		return fmt.Errorf("controller assignment admission payload digest does not match the run")
	}
	wantScope, err := mutationScope(admission.Run)
	if err != nil {
		return err
	}
	if attempt.MutationScope != wantScope {
		return fmt.Errorf("controller assignment mutation scope does not match the admitted target")
	}
	if admission.Sequence < 1 || admission.InventoryGeneration < 1 ||
		!assignmentRawDigestPattern.MatchString(admission.EventID) ||
		attempt.AttemptNumber < 1 || attempt.CreatedSequence < 1 ||
		attempt.LastEventSequence <= attempt.CreatedSequence ||
		lease.Generation < 1 || lease.FencingToken < 1 {
		return fmt.Errorf("controller assignment sequence or generation is invalid")
	}
	for _, identity := range []struct {
		name  string
		value string
	}{
		{name: "admission actor_id", value: admission.ActorID},
		{name: "attempt actor_id", value: attempt.ActorID},
		{name: "lease holder_id", value: lease.HolderID},
	} {
		if !assignmentPrincipalPattern.MatchString(identity.value) {
			return fmt.Errorf("controller assignment %s is invalid", identity.name)
		}
	}
	for _, reason := range []struct {
		name  string
		value string
	}{
		{name: "admission reason", value: admission.Reason},
		{name: "attempt reason", value: attempt.Reason},
	} {
		if err := validateAssignmentReason(reason.name, reason.value); err != nil {
			return err
		}
	}
	if admission.AdmittedAt.IsZero() || attempt.CreatedAt.IsZero() ||
		lease.IssuedAt.IsZero() || lease.ExpiresAt.IsZero() ||
		admission.AdmittedAt.Location() != time.UTC || attempt.CreatedAt.Location() != time.UTC ||
		lease.IssuedAt.Location() != time.UTC || lease.ExpiresAt.Location() != time.UTC ||
		attempt.CreatedAt.Before(admission.AdmittedAt) || lease.IssuedAt.Before(attempt.CreatedAt) ||
		!lease.ExpiresAt.After(lease.IssuedAt) || !attempt.UpdatedAt.Equal(lease.IssuedAt) {
		return fmt.Errorf("controller assignment timestamps are inconsistent")
	}
	leaseDuration := lease.ExpiresAt.Sub(lease.IssuedAt)
	if leaseDuration < controllerstore.MinAttemptLeaseDuration ||
		leaseDuration > controllerstore.MaxAttemptLeaseDuration {
		return fmt.Errorf("controller assignment lease duration is invalid")
	}
	return nil
}

func validAssignmentControllerIdentity(identity controllerstore.AssignmentEpochIdentity) bool {
	return identity.Validate() == nil
}

func validateAssignmentReason(name, value string) error {
	if value == "" || strings.TrimSpace(value) != value {
		return fmt.Errorf("controller assignment %s is required without surrounding whitespace", name)
	}
	if !utf8.ValidString(value) {
		return fmt.Errorf("controller assignment %s must be valid UTF-8", name)
	}
	if len(value) > assignmentReasonMaxBytes {
		return fmt.Errorf("controller assignment %s exceeds %d bytes", name, assignmentReasonMaxBytes)
	}
	if strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return fmt.Errorf("controller assignment %s must not contain control characters", name)
	}
	return nil
}
