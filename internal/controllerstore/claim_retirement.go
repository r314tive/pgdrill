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
	"strings"
	"time"

	"github.com/r314tive/pgdrill/internal/jsonutil"
)

const (
	claimRetirementPlanSchema       = "pgdrill.controller-claim-retirement-plan/v1"
	claimRetirementCheckpointSchema = "pgdrill.controller-claim-retirement-checkpoint/v1"
	retiredClaimReceiptSchema       = "pgdrill.controller-retired-claim-receipt/v1"
	maxClaimRetirementDocumentBytes = 32 << 10
	// MaxClaimRetirementBatchClaims bounds one reviewed administrative
	// transaction. Larger prefixes must advance through multiple fresh plans.
	MaxClaimRetirementBatchClaims int64 = 1_000
)

var (
	// ErrAttemptClaimRetired identifies a stream position that is permanently
	// rejected before detailed outcome or queue lookup.
	ErrAttemptClaimRetired = errors.New("controller attempt claim is retired")
	// ErrClaimRetirementNotEligible identifies a requested interval that is not
	// fully acknowledged or still has active or uncertain authority.
	ErrClaimRetirementNotEligible = errors.New("controller claim retirement is not eligible")
	// ErrClaimRetirementConflict identifies stale confirmation or immutable
	// checkpoint reuse with different content or attribution.
	ErrClaimRetirementConflict = errors.New("controller claim retirement conflict")
)

// ClaimRetirementRequest selects one explicit contiguous retirement boundary.
type ClaimRetirementRequest struct {
	StreamID        string
	AssignmentEpoch string
	ThroughSequence int64
}

// ClaimRetirementPlan is the immutable controller state reviewed before a
// retirement boundary advances. Planning never mutates the store.
type ClaimRetirementPlan struct {
	SchemaVersion                  string
	PlanDigest                     string
	DatabaseID                     string
	ControllerEpoch                string
	StreamID                       string
	ExecutorID                     string
	AssignmentEpoch                string
	BaselineSequence               int64
	ClaimStreamLastSequence        int64
	PreviousRetiredThroughSequence int64
	ThroughSequence                int64
	AcknowledgedThroughSequence    int64
	BoundaryAcknowledgementID      string
	PreviousCheckpointID           string
	ClaimCount                     int64
}

// ClaimRetirementCheckpoint is immutable evidence that one reviewed plan was
// committed by an attributed administrative operation.
type ClaimRetirementCheckpoint struct {
	Sequence     int64
	CheckpointID string
	Plan         ClaimRetirementPlan
	ActorID      string
	Reason       string
	RetiredAt    time.Time
}

// ClaimRetirementResult distinguishes a new checkpoint from an exact retry.
type ClaimRetirementResult struct {
	Checkpoint ClaimRetirementCheckpoint
	Created    bool
}

// RetiredClaimReceipt rejects one exact request against a durable stream
// prefix. It does not reproduce the request's original controller outcome.
type RetiredClaimReceipt struct {
	ReceiptID              string
	DatabaseID             string
	ClaimEpoch             string
	ControllerEpoch        string
	StreamID               string
	ClaimSequence          int64
	ClaimID                string
	HolderID               string
	LeaseDuration          time.Duration
	RetiredThroughSequence int64
	RetirementCheckpointID string
	RetiredAt              time.Time
}

type claimRetirementPlanDocument struct {
	SchemaVersion                  string `json:"schema_version"`
	PlanDigest                     string `json:"plan_digest"`
	DatabaseID                     string `json:"database_id"`
	ControllerEpoch                string `json:"controller_epoch"`
	StreamID                       string `json:"claim_stream_id"`
	ExecutorID                     string `json:"executor_id"`
	AssignmentEpoch                string `json:"assignment_epoch"`
	BaselineSequence               int64  `json:"baseline_sequence"`
	ClaimStreamLastSequence        int64  `json:"claim_stream_last_sequence"`
	PreviousRetiredThroughSequence int64  `json:"previous_retired_through_sequence"`
	ThroughSequence                int64  `json:"through_sequence"`
	AcknowledgedThroughSequence    int64  `json:"acknowledged_through_sequence"`
	BoundaryAcknowledgementID      string `json:"boundary_acknowledgement_id"`
	PreviousCheckpointID           string `json:"previous_checkpoint_id,omitempty"`
	ClaimCount                     int64  `json:"claim_count"`
}

type claimRetirementPlanEnvelope struct {
	SchemaVersion                  string `json:"schema_version"`
	DatabaseID                     string `json:"database_id"`
	ControllerEpoch                string `json:"controller_epoch"`
	StreamID                       string `json:"claim_stream_id"`
	ExecutorID                     string `json:"executor_id"`
	AssignmentEpoch                string `json:"assignment_epoch"`
	BaselineSequence               int64  `json:"baseline_sequence"`
	ClaimStreamLastSequence        int64  `json:"claim_stream_last_sequence"`
	PreviousRetiredThroughSequence int64  `json:"previous_retired_through_sequence"`
	ThroughSequence                int64  `json:"through_sequence"`
	AcknowledgedThroughSequence    int64  `json:"acknowledged_through_sequence"`
	BoundaryAcknowledgementID      string `json:"boundary_acknowledgement_id"`
	PreviousCheckpointID           string `json:"previous_checkpoint_id,omitempty"`
	ClaimCount                     int64  `json:"claim_count"`
}

type claimRetirementCheckpointDocument struct {
	SchemaVersion string                      `json:"schema_version"`
	Sequence      int64                       `json:"sequence"`
	CheckpointID  string                      `json:"checkpoint_id"`
	Plan          claimRetirementPlanDocument `json:"plan"`
	ActorID       string                      `json:"actor_id"`
	Reason        string                      `json:"reason"`
	RetiredAt     string                      `json:"retired_at"`
}

type claimRetirementCheckpointEnvelope struct {
	SchemaVersion string                      `json:"schema_version"`
	Sequence      int64                       `json:"sequence"`
	Plan          claimRetirementPlanDocument `json:"plan"`
	ActorID       string                      `json:"actor_id"`
	Reason        string                      `json:"reason"`
	RetiredAt     string                      `json:"retired_at"`
}

type retiredClaimReceiptDocument struct {
	SchemaVersion          string `json:"schema_version"`
	ReceiptID              string `json:"receipt_id"`
	DatabaseID             string `json:"database_id"`
	ClaimEpoch             string `json:"claim_epoch"`
	ControllerEpoch        string `json:"controller_epoch"`
	StreamID               string `json:"claim_stream_id"`
	ClaimSequence          int64  `json:"claim_sequence"`
	ClaimID                string `json:"claim_id"`
	HolderID               string `json:"holder_id"`
	LeaseDurationNS        int64  `json:"lease_duration_ns"`
	RetiredThroughSequence int64  `json:"retired_through_sequence"`
	RetirementCheckpointID string `json:"retirement_checkpoint_id"`
	RetiredAt              string `json:"retired_at"`
}

type retiredClaimReceiptEnvelope struct {
	SchemaVersion          string `json:"schema_version"`
	DatabaseID             string `json:"database_id"`
	ClaimEpoch             string `json:"claim_epoch"`
	ControllerEpoch        string `json:"controller_epoch"`
	StreamID               string `json:"claim_stream_id"`
	ClaimSequence          int64  `json:"claim_sequence"`
	ClaimID                string `json:"claim_id"`
	HolderID               string `json:"holder_id"`
	LeaseDurationNS        int64  `json:"lease_duration_ns"`
	RetiredThroughSequence int64  `json:"retired_through_sequence"`
	RetirementCheckpointID string `json:"retirement_checkpoint_id"`
	RetiredAt              string `json:"retired_at"`
}

type claimRetirementPosition struct {
	streamID        string
	assignmentEpoch string
	baseline        int64
	retiredThrough  int64
	lastCheckpoint  string
	advancedAt      time.Time
}

type claimRetirementState struct {
	lastSequence  int64
	lastRetiredAt time.Time
}

type claimRetirementOptions struct {
	now   func() time.Time
	fault func(string)
}

// Validate checks a retirement request before store access.
func (r ClaimRetirementRequest) Validate() error {
	if !validLowerHex(r.StreamID, databaseIdentityLen) ||
		!validRawSHA256(r.AssignmentEpoch) || r.ThroughSequence < 1 {
		return fmt.Errorf("invalid controller claim retirement request")
	}
	return nil
}

// Validate checks a complete content-bound retirement plan.
func (p ClaimRetirementPlan) Validate() error {
	if p.SchemaVersion != claimRetirementPlanSchema ||
		!validRunDigest(p.PlanDigest) ||
		!validLowerHex(p.DatabaseID, databaseIdentityLen) ||
		!validRawSHA256(p.ControllerEpoch) ||
		!validLowerHex(p.StreamID, databaseIdentityLen) ||
		!validRawSHA256(p.AssignmentEpoch) ||
		!validRawSHA256(p.BoundaryAcknowledgementID) {
		return fmt.Errorf("invalid controller claim retirement plan identity")
	}
	if err := validateInventoryID("executor_id", p.ExecutorID); err != nil {
		return err
	}
	if p.BaselineSequence < 1 ||
		p.ClaimStreamLastSequence < p.BaselineSequence ||
		p.PreviousRetiredThroughSequence < p.BaselineSequence-1 ||
		p.ThroughSequence <= p.PreviousRetiredThroughSequence ||
		p.ThroughSequence > p.ClaimStreamLastSequence ||
		p.AcknowledgedThroughSequence < p.ThroughSequence ||
		p.AcknowledgedThroughSequence > p.ClaimStreamLastSequence ||
		p.ClaimCount != p.ThroughSequence-p.PreviousRetiredThroughSequence ||
		p.ClaimCount > MaxClaimRetirementBatchClaims {
		return fmt.Errorf("invalid controller claim retirement plan boundary")
	}
	if p.PreviousRetiredThroughSequence == p.BaselineSequence-1 {
		if p.PreviousCheckpointID != "" {
			return fmt.Errorf("initial controller claim retirement plan has a previous checkpoint")
		}
	} else if !validRawSHA256(p.PreviousCheckpointID) {
		return fmt.Errorf("controller claim retirement plan previous checkpoint is invalid")
	}
	want, err := claimRetirementPlanDigest(p)
	if err != nil {
		return err
	}
	if want != p.PlanDigest {
		return fmt.Errorf("controller claim retirement plan digest mismatch")
	}
	return nil
}

// CanonicalJSON returns the canonical retirement plan representation.
func (p ClaimRetirementPlan) CanonicalJSON() ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(claimRetirementPlanDocumentFor(p))
	if err != nil {
		return nil, fmt.Errorf("encode controller claim retirement plan: %w", err)
	}
	if len(payload) == 0 || len(payload) > maxClaimRetirementDocumentBytes {
		return nil, fmt.Errorf("controller claim retirement plan size is invalid")
	}
	return payload, nil
}

// ParseClaimRetirementPlan parses one canonical plan.
func ParseClaimRetirementPlan(payload []byte) (ClaimRetirementPlan, error) {
	if len(payload) == 0 || len(payload) > maxClaimRetirementDocumentBytes {
		return ClaimRetirementPlan{}, fmt.Errorf("controller claim retirement plan size is invalid")
	}
	var document claimRetirementPlanDocument
	if err := jsonutil.DecodeOneStrict(payload, &document); err != nil {
		return ClaimRetirementPlan{}, fmt.Errorf("parse controller claim retirement plan: %w", err)
	}
	plan := document.plan()
	canonical, err := plan.CanonicalJSON()
	if err != nil {
		return ClaimRetirementPlan{}, err
	}
	if !bytes.Equal(payload, canonical) {
		return ClaimRetirementPlan{}, fmt.Errorf("controller claim retirement plan is not canonical")
	}
	return plan, nil
}

// Validate checks an immutable retirement checkpoint.
func (c ClaimRetirementCheckpoint) Validate() error {
	if c.Sequence < 1 || !validRawSHA256(c.CheckpointID) ||
		c.RetiredAt.IsZero() || c.RetiredAt.Location() != time.UTC {
		return fmt.Errorf("invalid controller claim retirement checkpoint identity")
	}
	if err := c.Plan.Validate(); err != nil {
		return err
	}
	if err := validateInventoryID("actor_id", c.ActorID); err != nil {
		return err
	}
	if c.Reason == "" || strings.TrimSpace(c.Reason) != c.Reason {
		return fmt.Errorf("controller claim retirement reason is required without surrounding whitespace")
	}
	if err := validateInventoryText("reason", c.Reason, maxInventoryReasonBytes); err != nil {
		return err
	}
	want, err := claimRetirementCheckpointIdentity(c)
	if err != nil {
		return err
	}
	if want != c.CheckpointID {
		return fmt.Errorf("controller claim retirement checkpoint identity mismatch")
	}
	return nil
}

// CanonicalJSON returns the canonical retirement checkpoint representation.
func (c ClaimRetirementCheckpoint) CanonicalJSON() ([]byte, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(claimRetirementCheckpointDocumentFor(c))
	if err != nil {
		return nil, fmt.Errorf("encode controller claim retirement checkpoint: %w", err)
	}
	if len(payload) == 0 || len(payload) > maxClaimRetirementDocumentBytes {
		return nil, fmt.Errorf("controller claim retirement checkpoint size is invalid")
	}
	return payload, nil
}

// ParseClaimRetirementCheckpoint parses one canonical checkpoint.
func ParseClaimRetirementCheckpoint(payload []byte) (ClaimRetirementCheckpoint, error) {
	if len(payload) == 0 || len(payload) > maxClaimRetirementDocumentBytes {
		return ClaimRetirementCheckpoint{}, fmt.Errorf("controller claim retirement checkpoint size is invalid")
	}
	var document claimRetirementCheckpointDocument
	if err := jsonutil.DecodeOneStrict(payload, &document); err != nil {
		return ClaimRetirementCheckpoint{}, fmt.Errorf("parse controller claim retirement checkpoint: %w", err)
	}
	checkpoint, err := document.checkpoint()
	if err != nil {
		return ClaimRetirementCheckpoint{}, err
	}
	canonical, err := checkpoint.CanonicalJSON()
	if err != nil {
		return ClaimRetirementCheckpoint{}, err
	}
	if !bytes.Equal(payload, canonical) {
		return ClaimRetirementCheckpoint{}, fmt.Errorf("controller claim retirement checkpoint is not canonical")
	}
	return checkpoint, nil
}

// Validate checks a canonical retired-claim rejection receipt.
func (r RetiredClaimReceipt) Validate() error {
	if !validRawSHA256(r.ReceiptID) ||
		!validLowerHex(r.DatabaseID, databaseIdentityLen) ||
		!validRawSHA256(r.ClaimEpoch) || !validRawSHA256(r.ControllerEpoch) ||
		!validLowerHex(r.StreamID, databaseIdentityLen) || r.ClaimSequence < 1 ||
		!claimIDPattern.MatchString(r.ClaimID) ||
		r.RetiredThroughSequence < r.ClaimSequence ||
		!validRawSHA256(r.RetirementCheckpointID) ||
		r.RetiredAt.IsZero() || r.RetiredAt.Location() != time.UTC {
		return fmt.Errorf("invalid controller retired claim receipt identity")
	}
	if err := validateInventoryID("holder_id", r.HolderID); err != nil {
		return err
	}
	if err := validateLeaseDuration(r.LeaseDuration); err != nil {
		return err
	}
	want, err := retiredClaimReceiptIdentity(r)
	if err != nil {
		return err
	}
	if want != r.ReceiptID {
		return fmt.Errorf("controller retired claim receipt identity mismatch")
	}
	return nil
}

// CanonicalJSON returns the canonical retired-claim receipt representation.
func (r RetiredClaimReceipt) CanonicalJSON() ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(retiredClaimReceiptDocumentFor(r))
	if err != nil {
		return nil, fmt.Errorf("encode controller retired claim receipt: %w", err)
	}
	if len(payload) == 0 || len(payload) > maxClaimRetirementDocumentBytes {
		return nil, fmt.Errorf("controller retired claim receipt size is invalid")
	}
	return payload, nil
}

// ParseRetiredClaimReceipt parses one canonical retired-claim receipt.
func ParseRetiredClaimReceipt(payload []byte) (RetiredClaimReceipt, error) {
	if len(payload) == 0 || len(payload) > maxClaimRetirementDocumentBytes {
		return RetiredClaimReceipt{}, fmt.Errorf("controller retired claim receipt size is invalid")
	}
	var document retiredClaimReceiptDocument
	if err := jsonutil.DecodeOneStrict(payload, &document); err != nil {
		return RetiredClaimReceipt{}, fmt.Errorf("parse controller retired claim receipt: %w", err)
	}
	receipt, err := document.receipt()
	if err != nil {
		return RetiredClaimReceipt{}, err
	}
	canonical, err := receipt.CanonicalJSON()
	if err != nil {
		return RetiredClaimReceipt{}, err
	}
	if !bytes.Equal(payload, canonical) {
		return RetiredClaimReceipt{}, fmt.Errorf("controller retired claim receipt is not canonical")
	}
	return receipt, nil
}

// PlanClaimRetirement produces an immutable dry-run plan from one transaction
// snapshot. It does not advance the rejection boundary.
func (s *Store) PlanClaimRetirement(
	ctx context.Context,
	request ClaimRetirementRequest,
) (ClaimRetirementPlan, error) {
	if ctx == nil {
		return ClaimRetirementPlan{}, fmt.Errorf("controller claim retirement context is required")
	}
	if err := ctx.Err(); err != nil {
		return ClaimRetirementPlan{}, err
	}
	if err := request.Validate(); err != nil {
		return ClaimRetirementPlan{}, err
	}
	var result ClaimRetirementPlan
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
		result, err = buildClaimRetirementPlan(ctx, tx, metadata, request)
		if err != nil {
			return err
		}
		return tx.Commit()
	})
	if err != nil {
		return ClaimRetirementPlan{}, fmt.Errorf("plan controller claim retirement: %w", err)
	}
	return result, nil
}

// ApplyClaimRetirement rebuilds and commits only the exact confirmed plan.
func (s *Store) ApplyClaimRetirement(
	ctx context.Context,
	actorID string,
	reason string,
	request ClaimRetirementRequest,
	confirmation string,
) (ClaimRetirementResult, error) {
	return s.applyClaimRetirement(
		ctx, actorID, reason, request, confirmation,
		claimRetirementOptions{now: time.Now},
	)
}

func (s *Store) applyClaimRetirement(
	ctx context.Context,
	actorID string,
	reason string,
	request ClaimRetirementRequest,
	confirmation string,
	options claimRetirementOptions,
) (ClaimRetirementResult, error) {
	if ctx == nil {
		return ClaimRetirementResult{}, fmt.Errorf("controller claim retirement context is required")
	}
	if err := ctx.Err(); err != nil {
		return ClaimRetirementResult{}, err
	}
	if err := request.Validate(); err != nil {
		return ClaimRetirementResult{}, err
	}
	if err := validateInventoryID("actor_id", actorID); err != nil {
		return ClaimRetirementResult{}, err
	}
	if reason == "" || strings.TrimSpace(reason) != reason {
		return ClaimRetirementResult{}, fmt.Errorf("controller claim retirement reason is required without surrounding whitespace")
	}
	if err := validateInventoryText("reason", reason, maxInventoryReasonBytes); err != nil {
		return ClaimRetirementResult{}, err
	}
	if !validRunDigest(confirmation) {
		return ClaimRetirementResult{}, fmt.Errorf("controller claim retirement confirmation must be a canonical sha256 digest")
	}
	if options.now == nil {
		return ClaimRetirementResult{}, fmt.Errorf("controller claim retirement clock is required")
	}

	var result ClaimRetirementResult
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
		existing, found, err := loadClaimRetirementCheckpointByPlan(
			ctx, tx, metadata.databaseID, confirmation,
		)
		if err != nil {
			return err
		}
		if found {
			if existing.ActorID != actorID || existing.Reason != reason ||
				existing.Plan.StreamID != request.StreamID ||
				existing.Plan.AssignmentEpoch != request.AssignmentEpoch ||
				existing.Plan.ThroughSequence != request.ThroughSequence {
				return ErrClaimRetirementConflict
			}
			result.Checkpoint = existing
			return tx.Commit()
		}

		plan, err := buildClaimRetirementPlan(ctx, tx, metadata, request)
		if err != nil {
			return err
		}
		if plan.PlanDigest != confirmation {
			return fmt.Errorf(
				"%w: confirmation %s is stale; current plan digest is %s",
				ErrClaimRetirementConflict,
				confirmation,
				plan.PlanDigest,
			)
		}
		state, err := loadClaimRetirementState(ctx, tx)
		if err != nil {
			return err
		}
		if state.lastSequence == math.MaxInt64 {
			return fmt.Errorf("controller claim retirement sequence is exhausted")
		}
		epoch, err := currentAssignmentEpoch(ctx, tx, metadata)
		if err != nil {
			return err
		}
		retiredAt := options.now().UTC()
		if retiredAt.IsZero() || retiredAt.Before(metadata.createdAt) ||
			(!state.lastRetiredAt.IsZero() && retiredAt.Before(state.lastRetiredAt)) {
			return fmt.Errorf("controller claim retirement time precedes durable state")
		}
		if retiredAt.Before(epoch.ActivatedAt) {
			return fmt.Errorf("%w: retirement time precedes controller epoch activation", ErrClaimRetirementConflict)
		}
		latestCausalTime, err := verifyRetiredClaimInterval(
			ctx, tx, metadata, plan,
		)
		if err != nil {
			return fmt.Errorf("%w: acknowledged interval changed: %v", ErrClaimRetirementConflict, err)
		}
		if retiredAt.Before(latestCausalTime) {
			return fmt.Errorf("%w: retirement time precedes eligible interval", ErrClaimRetirementConflict)
		}
		checkpoint := ClaimRetirementCheckpoint{
			Sequence:  state.lastSequence + 1,
			Plan:      plan,
			ActorID:   actorID,
			Reason:    reason,
			RetiredAt: retiredAt,
		}
		checkpoint.CheckpointID, err = claimRetirementCheckpointIdentity(checkpoint)
		if err != nil {
			return err
		}
		if err := insertClaimRetirementCheckpoint(ctx, tx, checkpoint); err != nil {
			return err
		}
		if err := advanceClaimRetirementPosition(ctx, tx, plan, checkpoint); err != nil {
			return err
		}
		if err := advanceClaimRetirementState(ctx, tx, state, checkpoint); err != nil {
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
		result = ClaimRetirementResult{Checkpoint: checkpoint, Created: true}
		return nil
	})
	if err != nil {
		return ClaimRetirementResult{}, fmt.Errorf("apply controller claim retirement: %w", err)
	}
	return result, nil
}

func buildClaimRetirementPlan(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
	request ClaimRetirementRequest,
) (ClaimRetirementPlan, error) {
	position, err := loadClaimStreamPosition(ctx, queryer, request.StreamID, request.AssignmentEpoch)
	if err != nil {
		return ClaimRetirementPlan{}, err
	}
	if !position.found {
		return ClaimRetirementPlan{}, fmt.Errorf(
			"%w: claim stream position is absent",
			ErrClaimRetirementNotEligible,
		)
	}
	retirement, err := loadClaimRetirementPosition(ctx, queryer, request.StreamID, request.AssignmentEpoch)
	if errors.Is(err, sql.ErrNoRows) {
		return ClaimRetirementPlan{}, fmt.Errorf(
			"%w: accepted claim stream lacks retirement position",
			ErrClaimStreamCorrupt,
		)
	}
	if err != nil {
		return ClaimRetirementPlan{}, err
	}
	executorID, _, err := validateClaimRetirementPositionHead(
		ctx, queryer, metadata, position, retirement,
	)
	if err != nil {
		return ClaimRetirementPlan{}, err
	}
	if request.ThroughSequence <= retirement.retiredThrough ||
		request.ThroughSequence > position.lastSequence {
		return ClaimRetirementPlan{}, fmt.Errorf(
			"%w: target %d is outside unretired accepted interval %d-%d",
			ErrClaimRetirementNotEligible,
			request.ThroughSequence,
			retirement.retiredThrough+1,
			position.lastSequence,
		)
	}
	claimCount := request.ThroughSequence - retirement.retiredThrough
	if claimCount > MaxClaimRetirementBatchClaims {
		return ClaimRetirementPlan{}, fmt.Errorf(
			"%w: requested batch has %d claims; maximum is %d",
			ErrClaimRetirementNotEligible,
			claimCount,
			MaxClaimRetirementBatchClaims,
		)
	}
	acknowledgement, err := loadClaimAcknowledgementPosition(
		ctx, queryer, request.StreamID, request.AssignmentEpoch,
	)
	if err != nil {
		return ClaimRetirementPlan{}, err
	}
	if acknowledgement.baseline != position.baseline ||
		request.ThroughSequence > acknowledgement.acknowledgedThrough {
		return ClaimRetirementPlan{}, fmt.Errorf(
			"%w: target %d exceeds acknowledged prefix %d",
			ErrClaimRetirementNotEligible,
			request.ThroughSequence,
			acknowledgement.acknowledgedThrough,
		)
	}
	for sequence := retirement.retiredThrough + 1; ; sequence++ {
		receipt, found, err := loadClaimOutcomeAcknowledgement(
			ctx, queryer, metadata.databaseID,
			`WHERE stream_id = ? AND assignment_epoch = ? AND claim_sequence = ?`,
			request.StreamID, request.AssignmentEpoch, sequence,
		)
		if err != nil {
			return ClaimRetirementPlan{}, err
		}
		if !found {
			return ClaimRetirementPlan{}, fmt.Errorf(
				"%w: acknowledgement at sequence %d is absent",
				ErrClaimRetirementNotEligible,
				sequence,
			)
		}
		if _, err := requireClaimRetirementOutcomeEligible(ctx, queryer, metadata, receipt); err != nil {
			return ClaimRetirementPlan{}, err
		}
		if sequence == request.ThroughSequence {
			break
		}
	}
	boundary, found, err := loadClaimOutcomeAcknowledgement(
		ctx, queryer, metadata.databaseID,
		`WHERE stream_id = ? AND assignment_epoch = ? AND claim_sequence = ?`,
		request.StreamID, request.AssignmentEpoch, request.ThroughSequence,
	)
	if err != nil {
		return ClaimRetirementPlan{}, err
	}
	if !found {
		return ClaimRetirementPlan{}, fmt.Errorf("%w: boundary acknowledgement is absent", ErrClaimRetirementNotEligible)
	}
	epoch, err := currentAssignmentEpoch(ctx, queryer, metadata)
	if err != nil {
		return ClaimRetirementPlan{}, err
	}
	plan := ClaimRetirementPlan{
		SchemaVersion:                  claimRetirementPlanSchema,
		DatabaseID:                     metadata.databaseID,
		ControllerEpoch:                epoch.EpochID,
		StreamID:                       request.StreamID,
		ExecutorID:                     executorID,
		AssignmentEpoch:                request.AssignmentEpoch,
		BaselineSequence:               position.baseline,
		ClaimStreamLastSequence:        position.lastSequence,
		PreviousRetiredThroughSequence: retirement.retiredThrough,
		ThroughSequence:                request.ThroughSequence,
		AcknowledgedThroughSequence:    acknowledgement.acknowledgedThrough,
		BoundaryAcknowledgementID:      boundary.Acknowledgement.AcknowledgementID,
		PreviousCheckpointID:           retirement.lastCheckpoint,
		ClaimCount:                     claimCount,
	}
	plan.PlanDigest, err = claimRetirementPlanDigest(plan)
	if err != nil {
		return ClaimRetirementPlan{}, err
	}
	if err := plan.Validate(); err != nil {
		return ClaimRetirementPlan{}, err
	}
	return plan, nil
}

func requireClaimRetirementOutcomeEligible(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
	receipt ClaimOutcomeAcknowledgementReceipt,
) (time.Time, error) {
	if _, err := validateAcknowledgedClaimOutcome(ctx, queryer, metadata, receipt.Acknowledgement); err != nil {
		return time.Time{}, err
	}
	if receipt.Acknowledgement.OutcomeKind == ClaimOutcomeResolution {
		return time.Time{}, nil
	}
	lease, found, err := loadLeaseByClaim(
		ctx, queryer, metadata.databaseID, receipt.Acknowledgement.ClaimID,
	)
	if err != nil {
		return time.Time{}, err
	}
	if !found {
		return time.Time{}, fmt.Errorf("%w: acknowledged assignment lease is absent", ErrClaimRetirementNotEligible)
	}
	attempt, found, err := loadAttempt(ctx, queryer, metadata.databaseID, lease.AttemptID)
	if err != nil {
		return time.Time{}, err
	}
	if !found {
		return time.Time{}, fmt.Errorf("%w: acknowledged assignment attempt is absent", ErrClaimRetirementNotEligible)
	}
	if attempt.Lease != nil && attempt.Lease.ClaimID == lease.ClaimID &&
		(attempt.State == AttemptStateLeased || attempt.State == AttemptStateRunning ||
			attempt.State == AttemptStateReconciliationRequired) {
		return time.Time{}, fmt.Errorf(
			"%w: claim %s retains %s authority",
			ErrClaimRetirementNotEligible,
			receipt.Acknowledgement.ClaimID,
			attempt.State,
		)
	}
	event, err := loadAttemptClaimDeactivationEvent(ctx, queryer, metadata.databaseID, lease)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %v", ErrClaimRetirementNotEligible, err)
	}
	return event.OccurredAt, nil
}

func claimStreamExecutor(
	ctx context.Context,
	queryer schemaQueryer,
	streamID string,
	assignmentEpoch string,
) (string, error) {
	var executorID string
	err := queryer.QueryRowContext(ctx, `
SELECT executor_id
FROM controller_claim_streams
WHERE stream_id = ? AND assignment_epoch = ?
`, streamID, assignmentEpoch).Scan(&executorID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrClaimStreamNotEnrolled
	}
	if err != nil {
		return "", err
	}
	if err := validateInventoryID("executor_id", executorID); err != nil {
		return "", fmt.Errorf("%w: invalid retirement stream owner", ErrClaimStreamCorrupt)
	}
	return executorID, nil
}

func loadClaimRetirementPosition(
	ctx context.Context,
	queryer schemaQueryer,
	streamID string,
	assignmentEpoch string,
) (claimRetirementPosition, error) {
	var result claimRetirementPosition
	var checkpoint, advancedAt sql.NullString
	err := queryer.QueryRowContext(ctx, `
SELECT stream_id, assignment_epoch, baseline_sequence,
       retired_through_sequence, last_checkpoint_id, advanced_at
FROM controller_claim_retirement_positions
WHERE stream_id = ? AND assignment_epoch = ?
`, streamID, assignmentEpoch).Scan(
		&result.streamID, &result.assignmentEpoch, &result.baseline,
		&result.retiredThrough, &checkpoint, &advancedAt,
	)
	if err != nil {
		return claimRetirementPosition{}, err
	}
	if checkpoint.Valid {
		result.lastCheckpoint = checkpoint.String
	}
	if advancedAt.Valid {
		result.advancedAt, err = parseCanonicalTime(advancedAt.String)
		if err != nil {
			return claimRetirementPosition{}, fmt.Errorf("%w: invalid claim retirement time", ErrClaimStreamCorrupt)
		}
	}
	return result, nil
}

func validateClaimRetirementPositionHead(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
	accepted claimStreamPosition,
	retirement claimRetirementPosition,
) (string, ClaimRetirementCheckpoint, error) {
	if !accepted.found || retirement.streamID != accepted.streamID ||
		retirement.assignmentEpoch != accepted.assignmentEpoch ||
		retirement.baseline != accepted.baseline ||
		retirement.retiredThrough < accepted.baseline-1 ||
		retirement.retiredThrough > accepted.lastSequence {
		return "", ClaimRetirementCheckpoint{}, fmt.Errorf(
			"%w: invalid retirement position",
			ErrClaimStreamCorrupt,
		)
	}
	executorID, err := claimStreamExecutor(
		ctx, queryer, accepted.streamID, accepted.assignmentEpoch,
	)
	if err != nil {
		return "", ClaimRetirementCheckpoint{}, err
	}
	if retirement.retiredThrough == retirement.baseline-1 {
		if retirement.lastCheckpoint != "" || !retirement.advancedAt.IsZero() {
			return "", ClaimRetirementCheckpoint{}, fmt.Errorf(
				"%w: initial retirement position has checkpoint state",
				ErrClaimStreamCorrupt,
			)
		}
		return executorID, ClaimRetirementCheckpoint{}, nil
	}
	checkpoint, found, err := loadClaimRetirementCheckpointByID(
		ctx, queryer, metadata.databaseID, retirement.lastCheckpoint,
	)
	if err != nil {
		return "", ClaimRetirementCheckpoint{}, err
	}
	if !found || checkpoint.Plan.StreamID != accepted.streamID ||
		checkpoint.Plan.AssignmentEpoch != accepted.assignmentEpoch ||
		checkpoint.Plan.ExecutorID != executorID ||
		checkpoint.Plan.BaselineSequence != accepted.baseline ||
		checkpoint.Plan.ClaimStreamLastSequence > accepted.lastSequence ||
		checkpoint.Plan.ThroughSequence != retirement.retiredThrough ||
		!checkpoint.RetiredAt.Equal(retirement.advancedAt) {
		return "", ClaimRetirementCheckpoint{}, fmt.Errorf(
			"%w: retirement position checkpoint mismatch",
			ErrClaimStreamCorrupt,
		)
	}
	return executorID, checkpoint, nil
}

func loadClaimRetirementState(
	ctx context.Context,
	queryer schemaQueryer,
) (claimRetirementState, error) {
	var result claimRetirementState
	var retiredAt sql.NullString
	err := queryer.QueryRowContext(ctx, `
SELECT last_sequence, last_retired_at
FROM controller_claim_retirement_state
WHERE singleton = 1
`).Scan(&result.lastSequence, &retiredAt)
	if err != nil {
		return claimRetirementState{}, err
	}
	if retiredAt.Valid {
		result.lastRetiredAt, err = parseCanonicalTime(retiredAt.String)
		if err != nil {
			return claimRetirementState{}, fmt.Errorf("%w: invalid claim retirement state time", ErrClaimStreamCorrupt)
		}
	}
	return result, nil
}

func loadClaimRetirementCheckpointByPlan(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	planDigest string,
) (ClaimRetirementCheckpoint, bool, error) {
	return loadClaimRetirementCheckpoint(
		ctx, queryer, databaseID, `WHERE plan_digest = ?`, planDigest,
	)
}

func loadClaimRetirementCheckpointByID(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	checkpointID string,
) (ClaimRetirementCheckpoint, bool, error) {
	return loadClaimRetirementCheckpoint(
		ctx, queryer, databaseID, `WHERE checkpoint_id = ?`, checkpointID,
	)
}

func loadClaimRetirementCheckpoint(
	ctx context.Context,
	queryer schemaQueryer,
	databaseID string,
	predicate string,
	arguments ...any,
) (ClaimRetirementCheckpoint, bool, error) {
	var result ClaimRetirementCheckpoint
	var retiredAt string
	var previousCheckpoint sql.NullString
	err := queryer.QueryRowContext(ctx, `
SELECT sequence, checkpoint_id, plan_digest, database_id,
       stream_id, assignment_epoch, executor_id, controller_epoch,
       baseline_sequence, claim_stream_last_sequence,
       previous_retired_through_sequence, retired_through_sequence,
       acknowledged_through_sequence, boundary_acknowledgement_id,
       previous_checkpoint_id, claim_count, actor_id, reason, retired_at
FROM controller_claim_retirement_checkpoints
`+predicate, arguments...).Scan(
		&result.Sequence, &result.CheckpointID, &result.Plan.PlanDigest,
		&result.Plan.DatabaseID, &result.Plan.StreamID, &result.Plan.AssignmentEpoch,
		&result.Plan.ExecutorID, &result.Plan.ControllerEpoch,
		&result.Plan.BaselineSequence, &result.Plan.ClaimStreamLastSequence,
		&result.Plan.PreviousRetiredThroughSequence, &result.Plan.ThroughSequence,
		&result.Plan.AcknowledgedThroughSequence, &result.Plan.BoundaryAcknowledgementID,
		&previousCheckpoint, &result.Plan.ClaimCount,
		&result.ActorID, &result.Reason, &retiredAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ClaimRetirementCheckpoint{}, false, nil
	}
	if err != nil {
		return ClaimRetirementCheckpoint{}, false, err
	}
	result.Plan.SchemaVersion = claimRetirementPlanSchema
	if previousCheckpoint.Valid {
		result.Plan.PreviousCheckpointID = previousCheckpoint.String
	}
	if result.Plan.DatabaseID != databaseID {
		return ClaimRetirementCheckpoint{}, false, fmt.Errorf("%w: claim retirement database identity mismatch", ErrClaimStreamCorrupt)
	}
	result.RetiredAt, err = parseCanonicalTime(retiredAt)
	if err != nil {
		return ClaimRetirementCheckpoint{}, false, fmt.Errorf("%w: invalid claim retirement checkpoint time", ErrClaimStreamCorrupt)
	}
	if err := result.Validate(); err != nil {
		return ClaimRetirementCheckpoint{}, false, fmt.Errorf("%w: %v", ErrClaimStreamCorrupt, err)
	}
	return result, true, nil
}

func insertClaimRetirementCheckpoint(
	ctx context.Context,
	queryer interface {
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	},
	checkpoint ClaimRetirementCheckpoint,
) error {
	if err := checkpoint.Validate(); err != nil {
		return err
	}
	p := checkpoint.Plan
	_, err := queryer.ExecContext(ctx, `
INSERT INTO controller_claim_retirement_checkpoints (
    sequence, checkpoint_id, plan_digest, database_id,
    stream_id, assignment_epoch, executor_id, controller_epoch,
    baseline_sequence, claim_stream_last_sequence,
    previous_retired_through_sequence, retired_through_sequence,
    acknowledged_through_sequence, boundary_acknowledgement_id,
    previous_checkpoint_id, claim_count, actor_id, reason, retired_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, checkpoint.Sequence, checkpoint.CheckpointID, p.PlanDigest, p.DatabaseID,
		p.StreamID, p.AssignmentEpoch, p.ExecutorID, p.ControllerEpoch,
		p.BaselineSequence, p.ClaimStreamLastSequence,
		p.PreviousRetiredThroughSequence, p.ThroughSequence,
		p.AcknowledgedThroughSequence, p.BoundaryAcknowledgementID,
		nullable(p.PreviousCheckpointID), p.ClaimCount,
		checkpoint.ActorID, checkpoint.Reason,
		checkpoint.RetiredAt.UTC().Format(time.RFC3339Nano))
	return err
}

func advanceClaimRetirementPosition(
	ctx context.Context,
	queryer interface {
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	},
	plan ClaimRetirementPlan,
	checkpoint ClaimRetirementCheckpoint,
) error {
	updated, err := queryer.ExecContext(ctx, `
UPDATE controller_claim_retirement_positions
SET retired_through_sequence = ?, last_checkpoint_id = ?, advanced_at = ?
WHERE stream_id = ? AND assignment_epoch = ? AND
      baseline_sequence = ? AND retired_through_sequence = ? AND
      last_checkpoint_id IS ?
`, plan.ThroughSequence, checkpoint.CheckpointID,
		checkpoint.RetiredAt.UTC().Format(time.RFC3339Nano),
		plan.StreamID, plan.AssignmentEpoch, plan.BaselineSequence,
		plan.PreviousRetiredThroughSequence, nullable(plan.PreviousCheckpointID))
	if err != nil {
		return err
	}
	changed, err := updated.RowsAffected()
	if err != nil || changed != 1 {
		return ErrClaimRetirementConflict
	}
	return nil
}

func advanceClaimRetirementState(
	ctx context.Context,
	queryer interface {
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	},
	state claimRetirementState,
	checkpoint ClaimRetirementCheckpoint,
) error {
	var previousTime any
	if !state.lastRetiredAt.IsZero() {
		previousTime = state.lastRetiredAt.UTC().Format(time.RFC3339Nano)
	}
	updated, err := queryer.ExecContext(ctx, `
UPDATE controller_claim_retirement_state
SET last_sequence = ?, last_retired_at = ?
WHERE singleton = 1 AND last_sequence = ? AND last_retired_at IS ?
`, checkpoint.Sequence, checkpoint.RetiredAt.UTC().Format(time.RFC3339Nano),
		state.lastSequence, previousTime)
	if err != nil {
		return err
	}
	changed, err := updated.RowsAffected()
	if err != nil || changed != 1 {
		return ErrClaimRetirementConflict
	}
	return nil
}

func retiredClaimReceiptForRequest(
	ctx context.Context,
	queryer schemaQueryer,
	metadata metadata,
	controllerEpoch string,
	request ClaimRequest,
) (RetiredClaimReceipt, bool, error) {
	if !claimRequestHasStream(request) {
		return RetiredClaimReceipt{}, false, nil
	}
	checkpoint, err := retiredClaimCheckpointForSequence(
		ctx, queryer, metadata, request.StreamID, request.AssignmentEpoch,
		request.Sequence, request.HolderID,
	)
	if err != nil || checkpoint == nil {
		return RetiredClaimReceipt{}, false, err
	}
	receipt := RetiredClaimReceipt{
		DatabaseID:             metadata.databaseID,
		ClaimEpoch:             request.AssignmentEpoch,
		ControllerEpoch:        controllerEpoch,
		StreamID:               request.StreamID,
		ClaimSequence:          request.Sequence,
		ClaimID:                request.ClaimID,
		HolderID:               request.HolderID,
		LeaseDuration:          request.LeaseDuration,
		RetiredThroughSequence: checkpoint.Plan.ThroughSequence,
		RetirementCheckpointID: checkpoint.CheckpointID,
		RetiredAt:              checkpoint.RetiredAt,
	}
	receipt.ReceiptID, err = retiredClaimReceiptIdentity(receipt)
	if err != nil {
		return RetiredClaimReceipt{}, false, err
	}
	if err := receipt.Validate(); err != nil {
		return RetiredClaimReceipt{}, false, err
	}
	return receipt, true, nil
}

func retiredClaimCheckpointForSequence(
	ctx context.Context, queryer schemaQueryer, metadata metadata,
	streamID, assignmentEpoch string, sequence int64, holderID string,
) (*ClaimRetirementCheckpoint, error) {
	position, err := loadClaimRetirementPosition(
		ctx, queryer, streamID, assignmentEpoch,
	)
	if errors.Is(err, sql.ErrNoRows) {
		accepted, positionErr := loadClaimStreamPosition(
			ctx, queryer, streamID, assignmentEpoch,
		)
		if positionErr != nil {
			return nil, positionErr
		}
		if accepted.found {
			return nil, fmt.Errorf(
				"%w: accepted claim stream lacks retirement position",
				ErrClaimStreamCorrupt,
			)
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	accepted, err := loadClaimStreamPosition(
		ctx, queryer, streamID, assignmentEpoch,
	)
	if err != nil {
		return nil, err
	}
	executorID, checkpoint, err := validateClaimRetirementPositionHead(
		ctx, queryer, metadata, accepted, position,
	)
	if err != nil {
		return nil, err
	}
	if sequence < position.baseline || sequence > position.retiredThrough {
		return nil, nil
	}
	if executorID != holderID {
		return nil, ErrClaimStreamConflict
	}
	return &checkpoint, nil
}

func claimRetirementPlanDigest(plan ClaimRetirementPlan) (string, error) {
	payload, err := json.Marshal(claimRetirementPlanEnvelopeFor(plan))
	if err != nil {
		return "", fmt.Errorf("encode controller claim retirement plan identity: %w", err)
	}
	digest := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(digest[:]), nil
}

func claimRetirementCheckpointIdentity(checkpoint ClaimRetirementCheckpoint) (string, error) {
	payload, err := json.Marshal(claimRetirementCheckpointEnvelopeFor(checkpoint))
	if err != nil {
		return "", fmt.Errorf("encode controller claim retirement checkpoint identity: %w", err)
	}
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:]), nil
}

func retiredClaimReceiptIdentity(receipt RetiredClaimReceipt) (string, error) {
	payload, err := json.Marshal(retiredClaimReceiptEnvelopeFor(receipt))
	if err != nil {
		return "", fmt.Errorf("encode controller retired claim receipt identity: %w", err)
	}
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:]), nil
}

func claimRetirementPlanDocumentFor(plan ClaimRetirementPlan) claimRetirementPlanDocument {
	e := claimRetirementPlanEnvelopeFor(plan)
	return claimRetirementPlanDocument{
		SchemaVersion: e.SchemaVersion, PlanDigest: plan.PlanDigest,
		DatabaseID: e.DatabaseID, ControllerEpoch: e.ControllerEpoch,
		StreamID: e.StreamID, ExecutorID: e.ExecutorID,
		AssignmentEpoch:                e.AssignmentEpoch,
		BaselineSequence:               e.BaselineSequence,
		ClaimStreamLastSequence:        e.ClaimStreamLastSequence,
		PreviousRetiredThroughSequence: e.PreviousRetiredThroughSequence,
		ThroughSequence:                e.ThroughSequence,
		AcknowledgedThroughSequence:    e.AcknowledgedThroughSequence,
		BoundaryAcknowledgementID:      e.BoundaryAcknowledgementID,
		PreviousCheckpointID:           e.PreviousCheckpointID,
		ClaimCount:                     e.ClaimCount,
	}
}

func claimRetirementPlanEnvelopeFor(plan ClaimRetirementPlan) claimRetirementPlanEnvelope {
	return claimRetirementPlanEnvelope{
		SchemaVersion: claimRetirementPlanSchema,
		DatabaseID:    plan.DatabaseID, ControllerEpoch: plan.ControllerEpoch,
		StreamID: plan.StreamID, ExecutorID: plan.ExecutorID,
		AssignmentEpoch:                plan.AssignmentEpoch,
		BaselineSequence:               plan.BaselineSequence,
		ClaimStreamLastSequence:        plan.ClaimStreamLastSequence,
		PreviousRetiredThroughSequence: plan.PreviousRetiredThroughSequence,
		ThroughSequence:                plan.ThroughSequence,
		AcknowledgedThroughSequence:    plan.AcknowledgedThroughSequence,
		BoundaryAcknowledgementID:      plan.BoundaryAcknowledgementID,
		PreviousCheckpointID:           plan.PreviousCheckpointID,
		ClaimCount:                     plan.ClaimCount,
	}
}

func claimRetirementCheckpointDocumentFor(
	checkpoint ClaimRetirementCheckpoint,
) claimRetirementCheckpointDocument {
	return claimRetirementCheckpointDocument{
		SchemaVersion: claimRetirementCheckpointSchema,
		Sequence:      checkpoint.Sequence, CheckpointID: checkpoint.CheckpointID,
		Plan:    claimRetirementPlanDocumentFor(checkpoint.Plan),
		ActorID: checkpoint.ActorID, Reason: checkpoint.Reason,
		RetiredAt: checkpoint.RetiredAt.UTC().Format(time.RFC3339Nano),
	}
}

func claimRetirementCheckpointEnvelopeFor(
	checkpoint ClaimRetirementCheckpoint,
) claimRetirementCheckpointEnvelope {
	return claimRetirementCheckpointEnvelope{
		SchemaVersion: claimRetirementCheckpointSchema,
		Sequence:      checkpoint.Sequence,
		Plan:          claimRetirementPlanDocumentFor(checkpoint.Plan),
		ActorID:       checkpoint.ActorID, Reason: checkpoint.Reason,
		RetiredAt: checkpoint.RetiredAt.UTC().Format(time.RFC3339Nano),
	}
}

func retiredClaimReceiptDocumentFor(receipt RetiredClaimReceipt) retiredClaimReceiptDocument {
	e := retiredClaimReceiptEnvelopeFor(receipt)
	return retiredClaimReceiptDocument{
		SchemaVersion: e.SchemaVersion, ReceiptID: receipt.ReceiptID,
		DatabaseID: e.DatabaseID, ClaimEpoch: e.ClaimEpoch,
		ControllerEpoch: e.ControllerEpoch, StreamID: e.StreamID,
		ClaimSequence: e.ClaimSequence, ClaimID: e.ClaimID,
		HolderID: e.HolderID, LeaseDurationNS: e.LeaseDurationNS,
		RetiredThroughSequence: e.RetiredThroughSequence,
		RetirementCheckpointID: e.RetirementCheckpointID,
		RetiredAt:              e.RetiredAt,
	}
}

func retiredClaimReceiptEnvelopeFor(receipt RetiredClaimReceipt) retiredClaimReceiptEnvelope {
	return retiredClaimReceiptEnvelope{
		SchemaVersion: retiredClaimReceiptSchema,
		DatabaseID:    receipt.DatabaseID, ClaimEpoch: receipt.ClaimEpoch,
		ControllerEpoch: receipt.ControllerEpoch, StreamID: receipt.StreamID,
		ClaimSequence: receipt.ClaimSequence, ClaimID: receipt.ClaimID,
		HolderID: receipt.HolderID, LeaseDurationNS: int64(receipt.LeaseDuration),
		RetiredThroughSequence: receipt.RetiredThroughSequence,
		RetirementCheckpointID: receipt.RetirementCheckpointID,
		RetiredAt:              receipt.RetiredAt.UTC().Format(time.RFC3339Nano),
	}
}

func (d claimRetirementPlanDocument) plan() ClaimRetirementPlan {
	return ClaimRetirementPlan(d)
}

func (d claimRetirementCheckpointDocument) checkpoint() (ClaimRetirementCheckpoint, error) {
	if d.SchemaVersion != claimRetirementCheckpointSchema {
		return ClaimRetirementCheckpoint{}, fmt.Errorf(
			"unsupported controller claim retirement checkpoint schema %q",
			d.SchemaVersion,
		)
	}
	retiredAt, err := parseCanonicalTime(d.RetiredAt)
	if err != nil {
		return ClaimRetirementCheckpoint{}, fmt.Errorf("invalid controller claim retirement checkpoint time")
	}
	return ClaimRetirementCheckpoint{
		Sequence: d.Sequence, CheckpointID: d.CheckpointID,
		Plan: d.Plan.plan(), ActorID: d.ActorID, Reason: d.Reason,
		RetiredAt: retiredAt,
	}, nil
}

func (d retiredClaimReceiptDocument) receipt() (RetiredClaimReceipt, error) {
	if d.SchemaVersion != retiredClaimReceiptSchema {
		return RetiredClaimReceipt{}, fmt.Errorf(
			"unsupported controller retired claim receipt schema %q",
			d.SchemaVersion,
		)
	}
	retiredAt, err := parseCanonicalTime(d.RetiredAt)
	if err != nil {
		return RetiredClaimReceipt{}, fmt.Errorf("invalid controller retired claim receipt time")
	}
	return RetiredClaimReceipt{
		ReceiptID: d.ReceiptID, DatabaseID: d.DatabaseID,
		ClaimEpoch: d.ClaimEpoch, ControllerEpoch: d.ControllerEpoch,
		StreamID: d.StreamID, ClaimSequence: d.ClaimSequence,
		ClaimID: d.ClaimID, HolderID: d.HolderID,
		LeaseDuration:          time.Duration(d.LeaseDurationNS),
		RetiredThroughSequence: d.RetiredThroughSequence,
		RetirementCheckpointID: d.RetirementCheckpointID,
		RetiredAt:              retiredAt,
	}, nil
}
