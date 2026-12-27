package controllerstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
)

const MaxClaimCompactionAssessmentClaims int64 = 1_000

// ClaimCompactionRequest selects accepted positions, including positions not
// yet acknowledged or retired. Legacy, unsequenced claims are outside its scope.
type ClaimCompactionRequest struct {
	StreamID        string `json:"claim_stream_id"`
	AssignmentEpoch string `json:"assignment_epoch"`
	FromSequence    int64  `json:"from_sequence"`
	ThroughSequence int64  `json:"through_sequence"`
}

func (r ClaimCompactionRequest) Validate() error {
	if !validLowerHex(r.StreamID, databaseIdentityLen) || !validRawSHA256(r.AssignmentEpoch) ||
		r.FromSequence < 1 || r.ThroughSequence < r.FromSequence ||
		r.ThroughSequence-r.FromSequence >= MaxClaimCompactionAssessmentClaims {
		return fmt.Errorf("invalid controller claim compaction interval; maximum %d claims", MaxClaimCompactionAssessmentClaims)
	}
	return nil
}

// ClaimCompactionReferences binds an ordered set of content-addressed records
// without copying unbounded event or heartbeat payloads into the assessment.
type ClaimCompactionReferences struct {
	Count  int64  `json:"count"`
	Digest string `json:"digest"`
}

type ClaimCompactionClaim struct {
	Sequence                 int64                     `json:"sequence"`
	ClaimID                  string                    `json:"claim_id"`
	OutcomeKind              ClaimOutcomeKind          `json:"outcome_kind"`
	OutcomeDigest            string                    `json:"outcome_digest"`
	AcknowledgementID        string                    `json:"acknowledgement_id,omitempty"`
	AcknowledgementReceiptID string                    `json:"acknowledgement_receipt_id,omitempty"`
	ResolutionID             string                    `json:"resolution_id,omitempty"`
	AttemptID                string                    `json:"attempt_id,omitempty"`
	RunID                    string                    `json:"run_id,omitempty"`
	AttemptState             AttemptState              `json:"attempt_state,omitempty"`
	LastAttemptEventSequence int64                     `json:"last_attempt_event_sequence,omitempty"`
	AttemptEvents            ClaimCompactionReferences `json:"attempt_events"`
	Heartbeats               ClaimCompactionReferences `json:"heartbeats"`
	RetirementBoundaries     ClaimCompactionReferences `json:"retirement_boundaries"`
	RetainReasons            []string                  `json:"retain_reasons"`
}

// ClaimCompactionAssessment is verified dependency inventory, not a deletion
// plan or authorization. Its digest must not be accepted as an apply token.
// Even a claim with no retain reasons still needs the replacement compaction
// protocol, a verified rollback artifact, and post-mutation verification.
type ClaimCompactionAssessment struct {
	SchemaVersion               string                 `json:"schema_version"`
	Digest                      string                 `json:"digest,omitempty"`
	DatabaseID                  string                 `json:"database_id"`
	ControllerEpoch             string                 `json:"controller_epoch"`
	Request                     ClaimCompactionRequest `json:"request"`
	ExecutorID                  string                 `json:"executor_id"`
	StreamStatus                ClaimStreamStatus      `json:"stream_status"`
	EnrollmentEventID           string                 `json:"enrollment_event_id"`
	RevocationEventID           string                 `json:"revocation_event_id,omitempty"`
	BaselineSequence            int64                  `json:"baseline_sequence"`
	LastAcceptedSequence        int64                  `json:"last_accepted_sequence"`
	AcknowledgedThroughSequence int64                  `json:"acknowledged_through_sequence"`
	RetiredThroughSequence      int64                  `json:"retired_through_sequence"`
	RetirementCheckpointID      string                 `json:"retirement_checkpoint_id,omitempty"`
	ReconciliationGateDigest    string                 `json:"reconciliation_gate_digest"`
	ProtectedClaims             int64                  `json:"protected_claims"`
	Claims                      []ClaimCompactionClaim `json:"claims"`
}

// AssessClaimCompaction verifies the current database and reads dependencies
// from the same transaction snapshot. Output is bounded; full verification
// and reference hashing still read retained history. No row is changed.
func (s *Store) AssessClaimCompaction(ctx context.Context, request ClaimCompactionRequest) (ClaimCompactionAssessment, error) {
	return s.assessClaimCompaction(ctx, request, verifyOptions{})
}

func (s *Store) assessClaimCompaction(ctx context.Context, request ClaimCompactionRequest, options verifyOptions) (ClaimCompactionAssessment, error) {
	if ctx == nil {
		return ClaimCompactionAssessment{}, fmt.Errorf("controller claim compaction context is required")
	}
	if err := ctx.Err(); err != nil {
		return ClaimCompactionAssessment{}, err
	}
	if err := request.Validate(); err != nil {
		return ClaimCompactionAssessment{}, err
	}
	var result ClaimCompactionAssessment
	err := s.withDatabase(func(database *sql.DB) error {
		if _, err := validateConnectionSettings(ctx, database); err != nil {
			return err
		}
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable, ReadOnly: true})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		metadata, err := verifyControllerSnapshot(ctx, tx, options)
		if err != nil {
			return err
		}
		result, err = assessClaimCompaction(ctx, tx, metadata, request)
		if err != nil {
			return err
		}
		return tx.Commit()
	})
	if err != nil {
		return ClaimCompactionAssessment{}, fmt.Errorf("assess controller claim compaction: %w", err)
	}
	return result, nil
}

func assessClaimCompaction(ctx context.Context, queryer schemaQueryer, metadata metadata, request ClaimCompactionRequest) (ClaimCompactionAssessment, error) {
	position, err := loadClaimStreamPosition(ctx, queryer, request.StreamID, request.AssignmentEpoch)
	if err != nil {
		return ClaimCompactionAssessment{}, err
	}
	if !position.found || request.FromSequence < position.baseline || request.ThroughSequence > position.lastSequence {
		return ClaimCompactionAssessment{}, fmt.Errorf("claim compaction interval is outside accepted stream positions")
	}
	retirement, err := loadClaimRetirementPosition(ctx, queryer, request.StreamID, request.AssignmentEpoch)
	if err != nil {
		return ClaimCompactionAssessment{}, err
	}
	executor, _, err := validateClaimRetirementPositionHead(ctx, queryer, metadata, position, retirement)
	if err != nil {
		return ClaimCompactionAssessment{}, err
	}
	enrollment, enrolled, err := loadClaimStreamEnrollment(ctx, queryer, metadata.databaseID,
		ClaimStreamIdentity{StreamID: request.StreamID, ExecutorID: executor, AssignmentEpoch: request.AssignmentEpoch})
	if err != nil {
		return ClaimCompactionAssessment{}, err
	}
	if !enrolled {
		return ClaimCompactionAssessment{}, fmt.Errorf("%w: compaction stream enrollment is absent", ErrClaimStreamCorrupt)
	}
	ack, err := loadClaimAcknowledgementPosition(ctx, queryer, request.StreamID, request.AssignmentEpoch)
	if err != nil {
		return ClaimCompactionAssessment{}, err
	}
	epoch, err := currentAssignmentEpoch(ctx, queryer, metadata)
	if err != nil {
		return ClaimCompactionAssessment{}, err
	}
	gate, found, err := loadCurrentReconciliationGate(ctx, queryer, metadata.databaseID)
	if err != nil {
		return ClaimCompactionAssessment{}, err
	}
	gateDigest, err := claimCompactionDigest(struct {
		Present bool               `json:"present"`
		Gate    ReconciliationGate `json:"gate"`
	}{found, gate})
	if err != nil {
		return ClaimCompactionAssessment{}, err
	}
	result := ClaimCompactionAssessment{
		SchemaVersion: "pgdrill.controller-claim-compaction-assessment/v1",
		DatabaseID:    metadata.databaseID, ControllerEpoch: epoch.EpochID,
		Request: request, ExecutorID: executor, BaselineSequence: position.baseline,
		StreamStatus: enrollment.Status, EnrollmentEventID: enrollment.Enrolled.EventID,
		LastAcceptedSequence: position.lastSequence, AcknowledgedThroughSequence: ack.acknowledgedThrough,
		RetiredThroughSequence: retirement.retiredThrough, RetirementCheckpointID: retirement.lastCheckpoint,
		ReconciliationGateDigest: gateDigest, Claims: []ClaimCompactionClaim{},
	}
	if enrollment.Revoked != nil {
		result.RevocationEventID = enrollment.Revoked.EventID
	}
	claims, err := acceptedClaimsForCompaction(ctx, queryer, request)
	if err != nil {
		return ClaimCompactionAssessment{}, err
	}
	for index, claimID := range claims {
		sequence := request.FromSequence + int64(index)
		claim, err := assessClaimCompactionDependencies(ctx, queryer, metadata, claimID, sequence, ack, retirement)
		if err != nil {
			return ClaimCompactionAssessment{}, err
		}
		if len(claim.RetainReasons) != 0 {
			result.ProtectedClaims++
		}
		result.Claims = append(result.Claims, claim)
	}
	result.Digest, err = claimCompactionDigest(result)
	return result, err
}

func acceptedClaimsForCompaction(ctx context.Context, queryer schemaQueryer, request ClaimCompactionRequest) ([]string, error) {
	rows, err := queryer.QueryContext(ctx, `
SELECT claim_id, claim_sequence FROM (
    SELECT claim_id, claim_sequence FROM controller_attempt_leases
    WHERE claim_stream_id = ? AND claim_epoch = ?
    UNION ALL
    SELECT claim_id, claim_sequence FROM controller_attempt_claim_resolutions
    WHERE claim_stream_id = ? AND claim_epoch = ? AND controller_epoch = claim_epoch
      AND disposition = 'unassigned'
) WHERE claim_sequence BETWEEN ? AND ? ORDER BY claim_sequence LIMIT ?
`, request.StreamID, request.AssignmentEpoch, request.StreamID, request.AssignmentEpoch,
		request.FromSequence, request.ThroughSequence, MaxClaimCompactionAssessmentClaims+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	var result []string
	for rows.Next() {
		var id string
		var sequence int64
		if err := rows.Scan(&id, &sequence); err != nil {
			return nil, err
		}
		if sequence != request.FromSequence+int64(len(result)) || int64(len(result)) == MaxClaimCompactionAssessmentClaims {
			return nil, fmt.Errorf("%w: invalid accepted compaction interval", ErrClaimStreamCorrupt)
		}
		result = append(result, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if int64(len(result)) != request.ThroughSequence-request.FromSequence+1 {
		return nil, fmt.Errorf("%w: incomplete accepted compaction interval", ErrClaimStreamCorrupt)
	}
	return result, nil
}

func assessClaimCompactionDependencies(ctx context.Context, queryer schemaQueryer, metadata metadata, claimID string, sequence int64,
	ack claimAcknowledgementPosition, retirement claimRetirementPosition,
) (ClaimCompactionClaim, error) {
	claim := ClaimCompactionClaim{Sequence: sequence, ClaimID: claimID, RetainReasons: []string{}}
	lease, hasLease, err := loadLeaseByClaim(ctx, queryer, metadata.databaseID, claimID)
	if err != nil {
		return claim, err
	}
	resolution, hasResolution, err := loadAttemptClaimResolutionByClaim(ctx, queryer, metadata, claimID)
	if err != nil {
		return claim, err
	}
	if hasResolution {
		claim.ResolutionID = resolution.ResolutionID
	}
	if hasLease {
		claim.OutcomeKind, claim.OutcomeDigest = ClaimOutcomeAssignment, "sha256:"+lease.LeaseID
		attempt, found, err := loadAttempt(ctx, queryer, metadata.databaseID, lease.AttemptID)
		if err != nil {
			return claim, err
		}
		if !found {
			return claim, fmt.Errorf("%w: compaction lease attempt is absent", ErrAttemptCorrupt)
		}
		claim.AttemptID, claim.RunID, claim.AttemptState = attempt.AttemptID, attempt.RunID, attempt.State
		claim.LastAttemptEventSequence = attempt.LastEventSequence
		claim.RetainReasons = append(claim.RetainReasons, "assignment_lifecycle_retained")
		if attempt.Lease != nil && attempt.Lease.ClaimID == claimID &&
			(attempt.State == AttemptStateLeased || attempt.State == AttemptStateRunning || attempt.State == AttemptStateReconciliationRequired) {
			claim.RetainReasons = append(claim.RetainReasons, "execution_authority_retained")
		}
		var started int64
		if err := queryer.QueryRowContext(ctx, `SELECT count(*) FROM controller_attempt_events WHERE attempt_id = ? AND kind = 'execution_started'`, attempt.AttemptID).Scan(&started); err != nil {
			return claim, err
		}
		if started > 0 {
			claim.RetainReasons = append(claim.RetainReasons, "owned_resource_subject_retained")
		}
		if attempt.Terminal != nil {
			claim.RetainReasons = append(claim.RetainReasons, "terminal_report_subject_retained")
		}
	} else if hasResolution && resolution.Disposition == AttemptClaimUnassigned {
		claim.OutcomeKind, claim.OutcomeDigest = ClaimOutcomeResolution, "sha256:"+resolution.ResolutionID
	} else {
		return claim, fmt.Errorf("%w: compaction claim has no accepted outcome", ErrClaimStreamCorrupt)
	}
	receipt, acknowledged, err := loadClaimOutcomeAcknowledgement(ctx, queryer, metadata.databaseID,
		`WHERE stream_id = ? AND assignment_epoch = ? AND claim_sequence = ?`, ack.streamID, ack.assignmentEpoch, sequence)
	if err != nil {
		return claim, err
	}
	if acknowledged {
		claim.AcknowledgementID = receipt.Acknowledgement.AcknowledgementID
		claim.AcknowledgementReceiptID = receipt.ReceiptID
		if claim.AcknowledgementID == ack.lastAcknowledgementID {
			claim.RetainReasons = append(claim.RetainReasons, "acknowledgement_head_reference")
		}
	} else {
		claim.RetainReasons = append(claim.RetainReasons, "outcome_not_acknowledged")
	}
	if sequence > ack.acknowledgedThrough {
		claim.RetainReasons = append(claim.RetainReasons, "outside_acknowledged_prefix")
	}
	if sequence > retirement.retiredThrough {
		claim.RetainReasons = append(claim.RetainReasons, "claim_not_retired")
	}
	for _, set := range []struct {
		kind, statement, argument string
		target                    *ClaimCompactionReferences
	}{
		{"attempt_events", `SELECT event_id FROM controller_attempt_events WHERE attempt_id = ? ORDER BY sequence`, claim.AttemptID, &claim.AttemptEvents},
		{"heartbeats", `SELECT receipt_id FROM controller_attempt_heartbeats WHERE claim_id = ? ORDER BY heartbeat_sequence`, claimID, &claim.Heartbeats},
		{"retirement_boundaries", `SELECT checkpoint_id FROM controller_claim_retirement_checkpoints WHERE boundary_acknowledgement_id = ? ORDER BY sequence`, claim.AcknowledgementID, &claim.RetirementBoundaries},
	} {
		*set.target, err = claimCompactionReferences(ctx, queryer, set.kind, set.statement, set.argument)
		if err != nil {
			return claim, err
		}
	}
	if claim.RetirementBoundaries.Count > 0 {
		claim.RetainReasons = append(claim.RetainReasons, "retirement_boundary_reference")
	}
	sort.Strings(claim.RetainReasons)
	return claim, nil
}

func claimCompactionReferences(ctx context.Context, queryer schemaQueryer, kind, statement, argument string) (ClaimCompactionReferences, error) {
	rows, err := queryer.QueryContext(ctx, statement, argument)
	if err != nil {
		return ClaimCompactionReferences{}, err
	}
	defer rows.Close() //nolint:errcheck
	hash := sha256.New()
	encoder := json.NewEncoder(hash)
	if err := encoder.Encode("pgdrill.controller-claim-compaction-references/v1:" + kind); err != nil {
		return ClaimCompactionReferences{}, err
	}
	var result ClaimCompactionReferences
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return ClaimCompactionReferences{}, err
		}
		if err := encoder.Encode(id); err != nil {
			return ClaimCompactionReferences{}, err
		}
		result.Count++
	}
	if err := rows.Err(); err != nil {
		return ClaimCompactionReferences{}, err
	}
	result.Digest = "sha256:" + hex.EncodeToString(hash.Sum(nil))
	return result, nil
}

func claimCompactionDigest(value any) (string, error) {
	payload, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(digest[:]), nil
}
