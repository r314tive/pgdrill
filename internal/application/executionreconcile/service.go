// Package executionreconcile verifies that no pre-restore execution authority
// can still mutate a recovery target before controller assignment resumes.
package executionreconcile

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/model"
)

const (
	maxObservations          = 20_000
	maxObservationAge        = 5 * time.Minute
	maxObservationFutureSkew = 5 * time.Minute
)

var (
	identifierPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._:/-]{0,126}[A-Za-z0-9])?$`)
	attemptIDPattern  = regexp.MustCompile(`^attempt-[0-9a-f]{24}$`)
	claimIDPattern    = regexp.MustCompile(`^claim-[0-9a-f]{24}$`)
	rawSHA256Pattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)

	// ErrObserverRequired reports a missing trusted execution-state observer.
	ErrObserverRequired = errors.New("execution state observer is required")
	// ErrObservationInvalid reports malformed, stale, or replayed observer data.
	ErrObservationInvalid = errors.New("execution state observation is invalid")
	// ErrExecutionUnsafe reports active controller state or authority that is
	// active, unknown, mismatched, or outside complete observer coverage.
	ErrExecutionUnsafe = errors.New("execution state is not safe for assignment")
)

// Disposition is the observer's conclusion for one exact execution authority.
// Stopped means the exact executor instance cannot resume. Revoked means an
// external enforcement boundary rejects the authority. Heartbeat absence alone
// is not either conclusion.
type Disposition string

const (
	DispositionStopped Disposition = "stopped"
	DispositionRevoked Disposition = "revoked"
	DispositionActive  Disposition = "active"
	DispositionUnknown Disposition = "unknown"
)

// Observation binds one disposition and its retained evidence to an exact
// controller lease. Observations absent from the restored snapshot are allowed
// because they may describe authority issued after that snapshot was created.
type Observation struct {
	AttemptID       string      `json:"attempt_id"`
	ClaimID         string      `json:"claim_id"`
	LeaseID         string      `json:"lease_id"`
	LeaseGeneration int64       `json:"lease_generation"`
	FencingToken    int64       `json:"fencing_token"`
	HolderID        string      `json:"holder_id"`
	MutationScope   string      `json:"mutation_scope"`
	Disposition     Disposition `json:"disposition"`
	EvidenceDigest  string      `json:"evidence_digest"`
}

// ObservationRequest identifies the restored controller subject. Authorities
// is incomplete by construction when work was issued after the backup; the
// observer must enumerate the complete controller-database scope independently.
type ObservationRequest struct {
	Gate             controllerstore.ReconciliationGateIdentity
	GateCreatedAt    time.Time
	SourceSHA256     string
	SubjectDigest    string
	KnownAuthorities []controllerstore.ExecutionAuthorityReference
}

// ObservationSnapshot is one point-in-time view from a trusted observer.
// CoverageComplete asserts that every executor authority for DatabaseID was
// enumerated, including authority absent from the restored controller snapshot.
type ObservationSnapshot struct {
	DatabaseID       string
	GateGeneration   int64
	RestoreID        string
	SubjectDigest    string
	ObserverID       string
	ObservedAt       time.Time
	CoverageComplete bool
	CoverageDigest   string
	Observations     []Observation
}

// Observer obtains execution authority state from an external, independently
// current source. A production implementation must authenticate that source
// and define how complete coverage is established.
type Observer interface {
	ObserveExecutionState(context.Context, ObservationRequest) (ObservationSnapshot, error)
}

// FindingCode classifies an unresolved execution authority.
type FindingCode string

const (
	FindingCoverageIncomplete    FindingCode = "coverage_incomplete"
	FindingMissing               FindingCode = "missing"
	FindingIdentityMismatch      FindingCode = "identity_mismatch"
	FindingControllerStateActive FindingCode = "controller_state_active"
	FindingActive                FindingCode = "active"
	FindingUnknown               FindingCode = "unknown"
)

// Finding identifies one reason assignment cannot resume.
type Finding struct {
	AttemptID string
	ClaimID   string
	Code      FindingCode
	Detail    string
}

// Result is one bounded execution-state audit of the current restore gate.
type Result struct {
	Gate           controllerstore.ReconciliationGate
	SubjectDigest  string
	EvidenceDigest string
	Known          int
	Observed       int
	Findings       []Finding
	Completed      bool
	Created        bool
}

// Service owns only the execution_state restore-gate condition. It does not
// stop executors, revoke authority, inspect targets, or produce engine verdicts.
type Service struct {
	controller *controllerstore.Store
	observer   Observer
	now        func() time.Time
}

// New returns an execution-state reconciliation service.
func New(controller *controllerstore.Store, observer Observer) (*Service, error) {
	if controller == nil {
		return nil, fmt.Errorf("controller store is required")
	}
	if observer == nil {
		return nil, ErrObserverRequired
	}
	return &Service{controller: controller, observer: observer, now: time.Now}, nil
}

// Reconcile verifies complete post-restore execution coverage and completes
// only the execution_state condition for the exact current restore gate.
func (s *Service) Reconcile(ctx context.Context, actorID, reason string) (Result, error) {
	if s == nil || s.controller == nil || s.observer == nil || s.now == nil {
		return Result{}, fmt.Errorf("execution state reconciliation service is not initialized")
	}
	if ctx == nil {
		return Result{}, fmt.Errorf("execution state reconciliation context is required")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if !identifierPattern.MatchString(actorID) || reason == "" || strings.TrimSpace(reason) != reason ||
		len(reason) > 1024 || !utf8.ValidString(reason) || strings.IndexFunc(reason, unicode.IsControl) >= 0 {
		return Result{}, fmt.Errorf("execution state reconciliation attribution is invalid")
	}
	gate, found, err := s.controller.CurrentReconciliationGate(ctx)
	if err != nil {
		return Result{}, err
	}
	if !found {
		return Result{}, controllerstore.ErrReconciliationNotFound
	}
	state, err := executionRequirement(gate)
	if err != nil {
		return Result{Gate: gate}, err
	}
	if state.CompletedAt != nil {
		if state.ActorID != actorID || state.Reason != reason {
			return Result{Gate: gate}, fmt.Errorf(
				"%w: execution state is already bound to different attribution",
				controllerstore.ErrReconciliationConflict,
			)
		}
		return Result{
			Gate: gate, SubjectDigest: state.SubjectDigest,
			EvidenceDigest: state.EvidenceDigest, Completed: true,
		}, nil
	}

	subject, err := s.controller.ExecutionStateSnapshot(ctx)
	if err != nil {
		return Result{Gate: gate}, err
	}
	result := Result{
		Gate:          gate,
		SubjectDigest: subject.Digest,
		Known:         len(subject.Authorities),
		Findings:      []Finding{},
	}
	observation, err := s.observer.ObserveExecutionState(ctx, ObservationRequest{
		Gate:             gate.Identity(),
		GateCreatedAt:    gate.CreatedAt,
		SourceSHA256:     gate.SourceSHA256,
		SubjectDigest:    subject.Digest,
		KnownAuthorities: append([]controllerstore.ExecutionAuthorityReference(nil), subject.Authorities...),
	})
	if err != nil {
		return result, fmt.Errorf("observe execution state: %w", err)
	}
	result.Observed = len(observation.Observations)
	observations, findings, err := validateObservation(gate, subject, observation, s.now().UTC())
	if err != nil {
		return result, err
	}
	result.Findings = findings
	if len(findings) > 0 {
		return result, fmt.Errorf(
			"%w: %d unresolved finding(s)",
			ErrExecutionUnsafe,
			len(findings),
		)
	}
	result.EvidenceDigest = reconciliationEvidenceDigest(
		gate,
		subject.Digest,
		observation,
		observations,
	)
	completed, err := s.controller.CompleteReconciliationRequirement(
		ctx,
		gate.Identity(),
		controllerstore.ReconciliationExecutionState,
		subject.Digest,
		result.EvidenceDigest,
		actorID,
		reason,
	)
	if err != nil {
		return result, err
	}
	result.Gate = completed.Gate
	result.Completed = true
	result.Created = completed.Created
	return result, nil
}

func executionRequirement(
	gate controllerstore.ReconciliationGate,
) (controllerstore.ReconciliationRequirementState, error) {
	for _, state := range gate.Requirements {
		if state.Requirement == controllerstore.ReconciliationExecutionState {
			return state, nil
		}
	}
	return controllerstore.ReconciliationRequirementState{}, fmt.Errorf(
		"%w: execution_state requirement is absent",
		controllerstore.ErrReconciliationCorrupt,
	)
}

func validateObservation(
	gate controllerstore.ReconciliationGate,
	subject controllerstore.ExecutionStateSnapshot,
	snapshot ObservationSnapshot,
	now time.Time,
) ([]Observation, []Finding, error) {
	if snapshot.DatabaseID != gate.DatabaseID || snapshot.GateGeneration != gate.Generation ||
		snapshot.RestoreID != gate.RestoreID || snapshot.SubjectDigest != subject.Digest {
		return nil, nil, fmt.Errorf("%w: observation does not identify the current subject", ErrObservationInvalid)
	}
	if now.IsZero() || !identifierPattern.MatchString(snapshot.ObserverID) || snapshot.ObservedAt.IsZero() ||
		snapshot.ObservedAt.Before(gate.CreatedAt) || snapshot.ObservedAt.Before(now.Add(-maxObservationAge)) ||
		snapshot.ObservedAt.After(now.Add(maxObservationFutureSkew)) ||
		!model.IsSHA256Digest(snapshot.CoverageDigest) {
		return nil, nil, fmt.Errorf("%w: observation metadata is malformed or stale", ErrObservationInvalid)
	}
	if len(snapshot.Observations) > maxObservations {
		return nil, nil, fmt.Errorf(
			"%w: observation count exceeds maximum %d",
			ErrObservationInvalid,
			maxObservations,
		)
	}

	knownByLease := make(map[string]controllerstore.ExecutionAuthorityReference, len(subject.Authorities))
	for _, authority := range subject.Authorities {
		knownByLease[authority.LeaseID] = authority
	}
	observations := append([]Observation(nil), snapshot.Observations...)
	sort.Slice(observations, func(i, j int) bool {
		if observations[i].FencingToken != observations[j].FencingToken {
			return observations[i].FencingToken < observations[j].FencingToken
		}
		return observations[i].LeaseID < observations[j].LeaseID
	})
	findings := []Finding{}
	if !snapshot.CoverageComplete {
		findings = append(findings, Finding{
			Code:   FindingCoverageIncomplete,
			Detail: "observer did not prove complete controller-database coverage",
		})
	}
	for _, authority := range subject.Authorities {
		if authority.State == controllerstore.AttemptStateLeased ||
			authority.State == controllerstore.AttemptStateRunning {
			findings = append(findings, Finding{
				AttemptID: authority.AttemptID,
				ClaimID:   authority.ClaimID,
				Code:      FindingControllerStateActive,
				Detail:    "controller authority requires a durable release, expiry, or terminal transition",
			})
		}
	}
	seen := make(map[string]struct{}, len(observations))
	seenClaims := make(map[string]struct{}, len(observations))
	seenFencingTokens := make(map[int64]struct{}, len(observations))
	matched := make(map[string]struct{}, len(knownByLease))
	for _, observation := range observations {
		if err := validateAuthorityObservation(observation); err != nil {
			return nil, nil, err
		}
		if _, duplicate := seen[observation.LeaseID]; duplicate {
			return nil, nil, fmt.Errorf("%w: duplicate lease observation", ErrObservationInvalid)
		}
		seen[observation.LeaseID] = struct{}{}
		if _, duplicate := seenClaims[observation.ClaimID]; duplicate {
			return nil, nil, fmt.Errorf("%w: duplicate claim observation", ErrObservationInvalid)
		}
		seenClaims[observation.ClaimID] = struct{}{}
		if _, duplicate := seenFencingTokens[observation.FencingToken]; duplicate {
			return nil, nil, fmt.Errorf("%w: duplicate fencing token observation", ErrObservationInvalid)
		}
		seenFencingTokens[observation.FencingToken] = struct{}{}
		if known, exists := knownByLease[observation.LeaseID]; exists {
			if !observationMatches(known, observation) {
				findings = append(findings, Finding{
					AttemptID: observation.AttemptID,
					ClaimID:   observation.ClaimID,
					Code:      FindingIdentityMismatch,
					Detail:    "observer identity does not match the restored lease",
				})
			} else {
				matched[observation.LeaseID] = struct{}{}
			}
		}
		switch observation.Disposition {
		case DispositionActive:
			findings = append(findings, Finding{
				AttemptID: observation.AttemptID, ClaimID: observation.ClaimID,
				Code: FindingActive, Detail: "execution authority is still active",
			})
		case DispositionUnknown:
			findings = append(findings, Finding{
				AttemptID: observation.AttemptID, ClaimID: observation.ClaimID,
				Code: FindingUnknown, Detail: "execution authority disposition is unknown",
			})
		}
	}
	for _, authority := range subject.Authorities {
		if _, exists := matched[authority.LeaseID]; exists {
			continue
		}
		findings = append(findings, Finding{
			AttemptID: authority.AttemptID,
			ClaimID:   authority.ClaimID,
			Code:      FindingMissing,
			Detail:    "restored execution authority has no exact observer evidence",
		})
	}
	return observations, findings, nil
}

func validateAuthorityObservation(value Observation) error {
	if !attemptIDPattern.MatchString(value.AttemptID) ||
		!claimIDPattern.MatchString(value.ClaimID) ||
		!rawSHA256Pattern.MatchString(value.LeaseID) ||
		value.LeaseGeneration < 1 || value.FencingToken < 1 ||
		!identifierPattern.MatchString(value.HolderID) ||
		value.MutationScope == "" || strings.TrimSpace(value.MutationScope) != value.MutationScope ||
		len(value.MutationScope) > 512 || !utf8.ValidString(value.MutationScope) ||
		strings.IndexFunc(value.MutationScope, unicode.IsControl) >= 0 ||
		!model.IsSHA256Digest(value.EvidenceDigest) {
		return fmt.Errorf("%w: authority observation is malformed", ErrObservationInvalid)
	}
	switch value.Disposition {
	case DispositionStopped, DispositionRevoked, DispositionActive, DispositionUnknown:
		return nil
	default:
		return fmt.Errorf("%w: unsupported authority disposition %q", ErrObservationInvalid, value.Disposition)
	}
}

func observationMatches(
	authority controllerstore.ExecutionAuthorityReference,
	observation Observation,
) bool {
	return authority.AttemptID == observation.AttemptID &&
		authority.ClaimID == observation.ClaimID &&
		authority.LeaseID == observation.LeaseID &&
		authority.LeaseGeneration == observation.LeaseGeneration &&
		authority.FencingToken == observation.FencingToken &&
		authority.HolderID == observation.HolderID &&
		authority.MutationScope == observation.MutationScope
}

func reconciliationEvidenceDigest(
	gate controllerstore.ReconciliationGate,
	subjectDigest string,
	snapshot ObservationSnapshot,
	observations []Observation,
) string {
	payload, _ := json.Marshal(struct {
		Schema           string        `json:"schema"`
		DatabaseID       string        `json:"database_id"`
		GateGeneration   int64         `json:"gate_generation"`
		RestoreID        string        `json:"restore_id"`
		SourceSHA256     string        `json:"source_sha256"`
		SubjectDigest    string        `json:"subject_digest"`
		ObserverID       string        `json:"observer_id"`
		ObservedAt       string        `json:"observed_at"`
		CoverageComplete bool          `json:"coverage_complete"`
		CoverageDigest   string        `json:"coverage_digest"`
		Observations     []Observation `json:"observations"`
	}{
		Schema:           "pgdrill.controller-execution-state-reconciliation/v1",
		DatabaseID:       gate.DatabaseID,
		GateGeneration:   gate.Generation,
		RestoreID:        gate.RestoreID,
		SourceSHA256:     gate.SourceSHA256,
		SubjectDigest:    subjectDigest,
		ObserverID:       snapshot.ObserverID,
		ObservedAt:       snapshot.ObservedAt.UTC().Format(time.RFC3339Nano),
		CoverageComplete: snapshot.CoverageComplete,
		CoverageDigest:   snapshot.CoverageDigest,
		Observations:     observations,
	})
	digest := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(digest[:])
}
