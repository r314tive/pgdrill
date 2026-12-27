// Package resourcereconcile verifies attempt-owned external state before a
// restored controller may resume assignment.
package resourcereconcile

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

	"github.com/r314tive/pgdrill/internal/application/runadmission"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/model"
)

const (
	maxObservations          = 20_000
	maxResourcesPerOwner     = 1_000_000
	maxObservationAge        = 5 * time.Minute
	maxObservationFutureSkew = 5 * time.Minute
)

var (
	identifierPattern    = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._:/-]{0,126}[A-Za-z0-9])?$`)
	attemptIDPattern     = regexp.MustCompile(`^attempt-[0-9a-f]{24}$`)
	plannedRunIDPattern  = regexp.MustCompile(`^plan-[0-9a-f]{24}$`)
	ownershipIDPattern   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	mutationScopePattern = regexp.MustCompile(`^target:sha256:[0-9a-f]{64}$`)

	// ErrObserverRequired reports a missing trusted owned-resource observer.
	ErrObserverRequired = errors.New("owned resource observer is required")
	// ErrObservationInvalid reports malformed, stale, or replayed observer data.
	ErrObservationInvalid = errors.New("owned resource observation is invalid")
	// ErrResourcesUnsafe reports external state that is mutable, conflicting,
	// unknown, missing from evidence, or outside complete observer coverage.
	ErrResourcesUnsafe = errors.New("owned resources are not safe for assignment")
)

// Disposition is the observer's conclusion for all resources carrying one
// exact attempt ownership identity.
type Disposition string

const (
	// DispositionAbsent proves that no resource remains for the owner.
	DispositionAbsent Disposition = "absent"
	// DispositionIsolated proves that retained resources are quarantined from
	// both pre-restore authority and the mutation scope used by new assignments.
	DispositionIsolated Disposition = "isolated"
	DispositionMutable  Disposition = "mutable"
	DispositionConflict Disposition = "conflict"
	DispositionUnknown  Disposition = "unknown"
)

// Owner is one restored attempt that crossed the controller mutation boundary.
type Owner struct {
	CreatedSequence          int64                        `json:"created_sequence"`
	ExecutionStartedSequence int64                        `json:"execution_started_sequence"`
	LastEventSequence        int64                        `json:"last_event_sequence"`
	AttemptID                string                       `json:"attempt_id"`
	RunID                    string                       `json:"run_id"`
	SpecDigest               string                       `json:"spec_digest"`
	OwnershipID              string                       `json:"ownership_id"`
	MutationScope            string                       `json:"mutation_scope"`
	ControllerState          controllerstore.AttemptState `json:"controller_state"`
	TargetPoolID             string                       `json:"target_pool_id"`
	TargetID                 string                       `json:"target_id"`
	TargetType               model.RestoreTargetType      `json:"target_type"`
	WorkDir                  string                       `json:"work_dir,omitempty"`
}

// Observation binds one retained inventory and its evidence to an exact
// attempt owner. Observations absent from the restored snapshot are allowed
// because the controller may have issued them after its backup was created.
type Observation struct {
	AttemptID       string                  `json:"attempt_id"`
	RunID           string                  `json:"run_id"`
	SpecDigest      string                  `json:"spec_digest"`
	OwnershipID     string                  `json:"ownership_id"`
	MutationScope   string                  `json:"mutation_scope"`
	TargetID        string                  `json:"target_id"`
	TargetType      model.RestoreTargetType `json:"target_type"`
	Disposition     Disposition             `json:"disposition"`
	ResourceCount   int                     `json:"resource_count"`
	InventoryDigest string                  `json:"inventory_digest"`
	EvidenceDigest  string                  `json:"evidence_digest"`
}

// ObservationRequest identifies the restored ownership subject. KnownOwners
// is incomplete if target mutations occurred after the controller backup.
type ObservationRequest struct {
	Gate          controllerstore.ReconciliationGateIdentity
	GateCreatedAt time.Time
	SourceSHA256  string
	SubjectDigest string
	KnownOwners   []Owner
}

// ObservationSnapshot is one independently current, complete view of target
// ownership for the controller database.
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

// Observer obtains target ownership from an external source. A production
// adapter must authenticate the source and define complete scope enumeration.
type Observer interface {
	ObserveOwnedResources(context.Context, ObservationRequest) (ObservationSnapshot, error)
}

// FindingCode classifies an unresolved ownership condition.
type FindingCode string

const (
	FindingCoverageIncomplete FindingCode = "coverage_incomplete"
	FindingMissing            FindingCode = "missing"
	FindingIdentityMismatch   FindingCode = "identity_mismatch"
	FindingMutable            FindingCode = "mutable"
	FindingConflict           FindingCode = "conflict"
	FindingUnknown            FindingCode = "unknown"
)

// Finding identifies one reason assignment cannot resume.
type Finding struct {
	AttemptID   string
	OwnershipID string
	Code        FindingCode
	Detail      string
}

// Result is one bounded ownership audit of the current restore gate.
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

// Service owns only the owned_resources restore-gate condition. It does not
// delete resources, stop executors, resolve secrets, or produce engine verdicts.
type Service struct {
	controller *controllerstore.Store
	admissions *runadmission.Service
	observer   Observer
	now        func() time.Time
}

// New returns an owned-resource reconciliation service.
func New(controller *controllerstore.Store, observer Observer) (*Service, error) {
	if controller == nil {
		return nil, fmt.Errorf("controller store is required")
	}
	if observer == nil {
		return nil, ErrObserverRequired
	}
	admissions, err := runadmission.New(controller)
	if err != nil {
		return nil, err
	}
	return &Service{
		controller: controller,
		admissions: admissions,
		observer:   observer,
		now:        time.Now,
	}, nil
}

// Reconcile verifies complete post-restore ownership coverage and completes
// only the owned_resources condition for the exact current restore gate.
func (s *Service) Reconcile(ctx context.Context, actorID, reason string) (Result, error) {
	if s == nil || s.controller == nil || s.admissions == nil || s.observer == nil || s.now == nil {
		return Result{}, fmt.Errorf("owned resource reconciliation service is not initialized")
	}
	if ctx == nil {
		return Result{}, fmt.Errorf("owned resource reconciliation context is required")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if !identifierPattern.MatchString(actorID) || reason == "" || strings.TrimSpace(reason) != reason ||
		len(reason) > 1024 || !utf8.ValidString(reason) || strings.IndexFunc(reason, unicode.IsControl) >= 0 {
		return Result{}, fmt.Errorf("owned resource reconciliation attribution is invalid")
	}
	gate, found, err := s.controller.CurrentReconciliationGate(ctx)
	if err != nil {
		return Result{}, err
	}
	if !found {
		return Result{}, controllerstore.ErrReconciliationNotFound
	}
	state, err := ownedResourceRequirement(gate)
	if err != nil {
		return Result{Gate: gate}, err
	}
	if state.CompletedAt != nil {
		if state.ActorID != actorID || state.Reason != reason {
			return Result{Gate: gate}, fmt.Errorf(
				"%w: owned resources are already bound to different attribution",
				controllerstore.ErrReconciliationConflict,
			)
		}
		return Result{
			Gate: gate, SubjectDigest: state.SubjectDigest,
			EvidenceDigest: state.EvidenceDigest, Completed: true,
		}, nil
	}
	if err := requireExecutionCompletion(gate); err != nil {
		return Result{Gate: gate}, err
	}

	subject, err := s.controller.OwnedResourceSnapshot(ctx)
	if err != nil {
		return Result{Gate: gate}, err
	}
	owners, err := s.owners(ctx, subject)
	if err != nil {
		return Result{Gate: gate, SubjectDigest: subject.Digest}, err
	}
	result := Result{
		Gate:          gate,
		SubjectDigest: subject.Digest,
		Known:         len(owners),
		Findings:      []Finding{},
	}
	observation, err := s.observer.ObserveOwnedResources(ctx, ObservationRequest{
		Gate:          gate.Identity(),
		GateCreatedAt: gate.CreatedAt,
		SourceSHA256:  gate.SourceSHA256,
		SubjectDigest: subject.Digest,
		KnownOwners:   append([]Owner(nil), owners...),
	})
	if err != nil {
		return result, fmt.Errorf("observe owned resources: %w", err)
	}
	result.Observed = len(observation.Observations)
	observations, findings, err := validateObservation(gate, subject.Digest, owners, observation, s.now().UTC())
	if err != nil {
		return result, err
	}
	result.Findings = findings
	if len(findings) > 0 {
		return result, fmt.Errorf("%w: %d unresolved finding(s)", ErrResourcesUnsafe, len(findings))
	}
	result.EvidenceDigest, err = reconciliationEvidenceDigest(gate, subject.Digest, observation, observations)
	if err != nil {
		return result, err
	}
	completed, err := s.controller.CompleteReconciliationRequirement(
		ctx,
		gate.Identity(),
		controllerstore.ReconciliationOwnedResources,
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

func (s *Service) owners(ctx context.Context, subject controllerstore.OwnedResourceSnapshot) ([]Owner, error) {
	owners := make([]Owner, 0, len(subject.References))
	for _, reference := range subject.References {
		admission, found, err := s.admissions.Get(ctx, reference.RunID)
		if err != nil {
			return nil, err
		}
		if !found || admission.SpecDigest != reference.SpecDigest ||
			admission.PayloadDigest != reference.RunPayloadDigest {
			return nil, fmt.Errorf("%w: owned resource admission does not match its subject",
				controllerstore.ErrRunAdmissionCorrupt)
		}
		identity := model.AttemptIdentity{
			RunID:      reference.RunID,
			AttemptID:  reference.AttemptID,
			SpecDigest: reference.SpecDigest,
		}
		ownershipID, err := identity.OwnershipID()
		if err != nil {
			return nil, fmt.Errorf("derive owned resource identity: %w", err)
		}
		owners = append(owners, Owner{
			CreatedSequence:          reference.CreatedSequence,
			ExecutionStartedSequence: reference.ExecutionStartedSequence,
			LastEventSequence:        reference.LastEventSequence,
			AttemptID:                reference.AttemptID,
			RunID:                    reference.RunID,
			SpecDigest:               reference.SpecDigest,
			OwnershipID:              ownershipID,
			MutationScope:            reference.MutationScope,
			ControllerState:          reference.State,
			TargetPoolID:             admission.Run.TargetPoolRef.ID,
			TargetID:                 admission.Run.TargetRef.ID,
			TargetType:               admission.Run.Spec.Target.Spec.Type,
			WorkDir:                  admission.Run.Spec.Target.Spec.WorkDir,
		})
	}
	return owners, nil
}

func ownedResourceRequirement(
	gate controllerstore.ReconciliationGate,
) (controllerstore.ReconciliationRequirementState, error) {
	for _, state := range gate.Requirements {
		if state.Requirement == controllerstore.ReconciliationOwnedResources {
			return state, nil
		}
	}
	return controllerstore.ReconciliationRequirementState{}, fmt.Errorf(
		"%w: owned_resources requirement is absent",
		controllerstore.ErrReconciliationCorrupt,
	)
}

func requireExecutionCompletion(gate controllerstore.ReconciliationGate) error {
	for _, state := range gate.Requirements {
		if state.Requirement == controllerstore.ReconciliationExecutionState {
			if state.CompletedAt == nil {
				return fmt.Errorf("%w: execution_state", controllerstore.ErrReconciliationPrerequisite)
			}
			return nil
		}
	}
	return fmt.Errorf("%w: execution_state requirement is absent", controllerstore.ErrReconciliationCorrupt)
}

func validateObservation(
	gate controllerstore.ReconciliationGate,
	subjectDigest string,
	owners []Owner,
	snapshot ObservationSnapshot,
	now time.Time,
) ([]Observation, []Finding, error) {
	if snapshot.DatabaseID != gate.DatabaseID || snapshot.GateGeneration != gate.Generation ||
		snapshot.RestoreID != gate.RestoreID || snapshot.SubjectDigest != subjectDigest {
		return nil, nil, fmt.Errorf("%w: observation does not identify the current subject", ErrObservationInvalid)
	}
	if now.IsZero() || !identifierPattern.MatchString(snapshot.ObserverID) || snapshot.ObservedAt.IsZero() ||
		snapshot.ObservedAt.Before(gate.CreatedAt) || snapshot.ObservedAt.Before(now.Add(-maxObservationAge)) ||
		snapshot.ObservedAt.After(now.Add(maxObservationFutureSkew)) ||
		!model.IsSHA256Digest(snapshot.CoverageDigest) {
		return nil, nil, fmt.Errorf("%w: observation metadata is malformed or stale", ErrObservationInvalid)
	}
	if len(snapshot.Observations) > maxObservations {
		return nil, nil, fmt.Errorf("%w: observation count exceeds maximum %d",
			ErrObservationInvalid, maxObservations)
	}

	knownByOwner := make(map[string]Owner, len(owners))
	for _, owner := range owners {
		knownByOwner[owner.OwnershipID] = owner
	}
	observations := append([]Observation(nil), snapshot.Observations...)
	sort.Slice(observations, func(i, j int) bool {
		if observations[i].MutationScope != observations[j].MutationScope {
			return observations[i].MutationScope < observations[j].MutationScope
		}
		return observations[i].OwnershipID < observations[j].OwnershipID
	})
	findings := []Finding{}
	if !snapshot.CoverageComplete {
		findings = append(findings, Finding{
			Code:   FindingCoverageIncomplete,
			Detail: "observer did not prove complete controller-database target coverage",
		})
	}
	seenOwners := make(map[string]struct{}, len(observations))
	seenAttempts := make(map[string]struct{}, len(observations))
	matched := make(map[string]struct{}, len(knownByOwner))
	for _, observation := range observations {
		if err := validateOwnerObservation(observation); err != nil {
			return nil, nil, err
		}
		if _, duplicate := seenOwners[observation.OwnershipID]; duplicate {
			return nil, nil, fmt.Errorf("%w: duplicate ownership observation", ErrObservationInvalid)
		}
		seenOwners[observation.OwnershipID] = struct{}{}
		if _, duplicate := seenAttempts[observation.AttemptID]; duplicate {
			return nil, nil, fmt.Errorf("%w: duplicate attempt observation", ErrObservationInvalid)
		}
		seenAttempts[observation.AttemptID] = struct{}{}
		if known, exists := knownByOwner[observation.OwnershipID]; exists {
			if !observationMatches(known, observation) {
				findings = append(findings, Finding{
					AttemptID: observation.AttemptID, OwnershipID: observation.OwnershipID,
					Code:   FindingIdentityMismatch,
					Detail: "observer identity does not match the restored attempt owner",
				})
			} else {
				matched[observation.OwnershipID] = struct{}{}
			}
		}
		switch observation.Disposition {
		case DispositionMutable:
			findings = append(findings, Finding{
				AttemptID: observation.AttemptID, OwnershipID: observation.OwnershipID,
				Code: FindingMutable, Detail: "attempt-owned resources remain mutable",
			})
		case DispositionConflict:
			findings = append(findings, Finding{
				AttemptID: observation.AttemptID, OwnershipID: observation.OwnershipID,
				Code: FindingConflict, Detail: "resource ownership conflicts with the observed attempt",
			})
		case DispositionUnknown:
			findings = append(findings, Finding{
				AttemptID: observation.AttemptID, OwnershipID: observation.OwnershipID,
				Code: FindingUnknown, Detail: "resource ownership safety is unknown",
			})
		}
	}
	for _, owner := range owners {
		if _, exists := matched[owner.OwnershipID]; !exists {
			findings = append(findings, Finding{
				AttemptID: owner.AttemptID, OwnershipID: owner.OwnershipID,
				Code: FindingMissing, Detail: "restored attempt owner is absent from observer evidence",
			})
		}
	}
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].OwnershipID != findings[j].OwnershipID {
			return findings[i].OwnershipID < findings[j].OwnershipID
		}
		return findings[i].Code < findings[j].Code
	})
	return observations, findings, nil
}

func validateOwnerObservation(observation Observation) error {
	identity := model.AttemptIdentity{
		RunID: observation.RunID, AttemptID: observation.AttemptID, SpecDigest: observation.SpecDigest,
	}
	wantOwnershipID, err := identity.OwnershipID()
	if err != nil || !attemptIDPattern.MatchString(observation.AttemptID) ||
		!plannedRunIDPattern.MatchString(observation.RunID) || !ownershipIDPattern.MatchString(observation.OwnershipID) ||
		observation.OwnershipID != wantOwnershipID || !mutationScopePattern.MatchString(observation.MutationScope) ||
		!identifierPattern.MatchString(observation.TargetID) || !observation.TargetType.IsKnown() ||
		observation.ResourceCount < 0 || observation.ResourceCount > maxResourcesPerOwner ||
		!model.IsSHA256Digest(observation.InventoryDigest) || !model.IsSHA256Digest(observation.EvidenceDigest) {
		return fmt.Errorf("%w: ownership observation is malformed", ErrObservationInvalid)
	}
	switch observation.Disposition {
	case DispositionAbsent:
		if observation.ResourceCount != 0 {
			return fmt.Errorf("%w: absent ownership observation has resources", ErrObservationInvalid)
		}
	case DispositionIsolated:
		if observation.ResourceCount == 0 {
			return fmt.Errorf("%w: isolated ownership observation has no resources", ErrObservationInvalid)
		}
	case DispositionMutable, DispositionConflict, DispositionUnknown:
	default:
		return fmt.Errorf("%w: ownership disposition is unsupported", ErrObservationInvalid)
	}
	return nil
}

func observationMatches(owner Owner, observation Observation) bool {
	return owner.AttemptID == observation.AttemptID && owner.RunID == observation.RunID &&
		owner.SpecDigest == observation.SpecDigest && owner.OwnershipID == observation.OwnershipID &&
		owner.MutationScope == observation.MutationScope && owner.TargetID == observation.TargetID &&
		owner.TargetType == observation.TargetType
}

func reconciliationEvidenceDigest(
	gate controllerstore.ReconciliationGate,
	subjectDigest string,
	snapshot ObservationSnapshot,
	observations []Observation,
) (string, error) {
	payload, err := json.Marshal(struct {
		Schema           string                                     `json:"schema"`
		Gate             controllerstore.ReconciliationGateIdentity `json:"gate"`
		SourceSHA256     string                                     `json:"source_sha256"`
		SubjectDigest    string                                     `json:"subject_digest"`
		ObserverID       string                                     `json:"observer_id"`
		ObservedAt       string                                     `json:"observed_at"`
		CoverageComplete bool                                       `json:"coverage_complete"`
		CoverageDigest   string                                     `json:"coverage_digest"`
		Observations     []Observation                              `json:"observations"`
	}{
		Schema: "pgdrill.controller-owned-resource-evidence/v1", Gate: gate.Identity(),
		SourceSHA256: gate.SourceSHA256, SubjectDigest: subjectDigest,
		ObserverID: snapshot.ObserverID, ObservedAt: snapshot.ObservedAt.UTC().Format(time.RFC3339Nano),
		CoverageComplete: snapshot.CoverageComplete, CoverageDigest: snapshot.CoverageDigest,
		Observations: observations,
	})
	if err != nil {
		return "", fmt.Errorf("encode owned resource reconciliation evidence: %w", err)
	}
	digest := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(digest[:]), nil
}
