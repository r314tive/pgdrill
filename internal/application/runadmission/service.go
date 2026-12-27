// Package runadmission binds one planner-proven immutable run to the current
// controller inventory generation before any execution side effect.
package runadmission

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/application/inventory"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/jsonutil"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/planner"
)

var (
	// ErrPlanChanged identifies an admission request whose preview digest no
	// longer matches the plan compiled from the requested inventory generation.
	ErrPlanChanged = errors.New("controller admission plan changed")
	// ErrRunNotPlanned identifies a run identity absent from the exact compiled
	// plan selected by the request.
	ErrRunNotPlanned = errors.New("controller run is not present in the plan")
)

// Service compiles current typed inventory and durably admits one exact run.
// It does not schedule, queue, assign, lease, authorize, or execute work.
type Service struct {
	store     *controllerstore.Store
	inventory *inventory.Service
}

// AdmitRequest binds a previously previewed plan and run to one inventory
// generation. ActorID and Reason become part of the immutable admission event.
type AdmitRequest struct {
	ExpectedInventoryGeneration int64
	ExpectedPlanDigest          string
	RunID                       string
	ActorID                     string
	Reason                      string
}

// Admission is the typed view of one durable pre-mutation record.
type Admission struct {
	Sequence            int64
	EventID             string
	InventoryGeneration int64
	InputDigest         string
	PlanDigest          string
	SpecDigest          string
	ActorID             string
	Reason              string
	AdmittedAt          time.Time
	PayloadDigest       string
	Run                 planner.PlannedRun
}

// AdmitResult distinguishes a new admission from an exact idempotent retry.
type AdmitResult struct {
	Admission Admission
	Created   bool
}

// New returns a run-admission service over one exclusively owned store.
func New(store *controllerstore.Store) (*Service, error) {
	if store == nil {
		return nil, fmt.Errorf("controller run admission store is required")
	}
	inventoryService, err := inventory.New(store)
	if err != nil {
		return nil, err
	}
	return &Service{store: store, inventory: inventoryService}, nil
}

// Admit re-derives the complete plan from the exact current inventory before
// atomically publishing one immutable admission. An already committed exact
// request remains idempotent even after later inventory generations exist.
func (s *Service) Admit(ctx context.Context, request AdmitRequest) (AdmitResult, error) {
	if s == nil || s.store == nil || s.inventory == nil {
		return AdmitResult{}, fmt.Errorf("controller run admission service is not initialized")
	}
	if ctx == nil {
		return AdmitResult{}, fmt.Errorf("controller run admission context is required")
	}
	if request.ExpectedInventoryGeneration < 1 {
		return AdmitResult{}, fmt.Errorf("expected inventory generation must be positive")
	}
	if !model.IsSHA256Digest(request.ExpectedPlanDigest) {
		return AdmitResult{}, fmt.Errorf("expected plan digest must be a sha256 digest")
	}

	existing, found, err := s.store.AdmittedRun(ctx, request.RunID)
	if err != nil {
		return AdmitResult{}, err
	}
	if found {
		if existing.InventoryGeneration != request.ExpectedInventoryGeneration ||
			existing.PlanDigest != request.ExpectedPlanDigest ||
			existing.ActorID != request.ActorID || existing.Reason != request.Reason {
			return AdmitResult{}, fmt.Errorf(
				"%w: run_id %q is already admitted with different input",
				controllerstore.ErrRunAdmissionConflict,
				request.RunID,
			)
		}
		admission, err := decodeAdmission(existing)
		if err != nil {
			return AdmitResult{}, err
		}
		return AdmitResult{Admission: admission}, nil
	}

	snapshot, err := s.inventory.Current(ctx)
	if err != nil {
		return AdmitResult{}, err
	}
	if !snapshot.Configured {
		return AdmitResult{}, fmt.Errorf("controller inventory is not configured")
	}
	if snapshot.Generation != request.ExpectedInventoryGeneration {
		return AdmitResult{}, fmt.Errorf(
			"%w: expected %d, current %d",
			controllerstore.ErrInventoryConflict,
			request.ExpectedInventoryGeneration,
			snapshot.Generation,
		)
	}
	plan, err := planner.Build(snapshot.Fleet)
	if err != nil {
		return AdmitResult{}, fmt.Errorf("compile current controller inventory: %w", err)
	}
	if plan.Digest != request.ExpectedPlanDigest {
		return AdmitResult{}, fmt.Errorf(
			"%w: expected %s, current %s",
			ErrPlanChanged,
			request.ExpectedPlanDigest,
			plan.Digest,
		)
	}
	run, found := findRun(plan, request.RunID)
	if !found {
		return AdmitResult{}, fmt.Errorf("%w: %s", ErrRunNotPlanned, request.RunID)
	}
	payload, err := json.Marshal(run)
	if err != nil {
		return AdmitResult{}, fmt.Errorf("encode planned run: %w", err)
	}
	committed, err := s.store.AdmitRun(
		ctx,
		request.ExpectedInventoryGeneration,
		request.ActorID,
		request.Reason,
		controllerstore.AdmittedRunInput{
			RunID:       run.RunID,
			InputDigest: plan.InputDigest,
			PlanDigest:  plan.Digest,
			SpecDigest:  run.SpecDigest,
			Payload:     payload,
		},
	)
	if err != nil {
		return AdmitResult{}, err
	}
	admission, err := decodeAdmission(committed.Run)
	if err != nil {
		return AdmitResult{}, err
	}
	return AdmitResult{Admission: admission, Created: committed.Created}, nil
}

// Get returns one typed immutable admission by planned run identity.
func (s *Service) Get(ctx context.Context, runID string) (Admission, bool, error) {
	if s == nil || s.store == nil {
		return Admission{}, false, fmt.Errorf("controller run admission service is not initialized")
	}
	record, found, err := s.store.AdmittedRun(ctx, runID)
	if err != nil || !found {
		return Admission{}, found, err
	}
	admission, err := decodeAdmission(record)
	if err != nil {
		return Admission{}, false, err
	}
	return admission, true, nil
}

// List returns typed immutable admissions after one commit sequence.
func (s *Service) List(ctx context.Context, afterSequence int64, limit int) ([]Admission, error) {
	if s == nil || s.store == nil {
		return nil, fmt.Errorf("controller run admission service is not initialized")
	}
	records, err := s.store.AdmittedRuns(ctx, afterSequence, limit)
	if err != nil {
		return nil, err
	}
	result := make([]Admission, 0, len(records))
	for _, record := range records {
		admission, err := decodeAdmission(record)
		if err != nil {
			return nil, err
		}
		result = append(result, admission)
	}
	return result, nil
}

func findRun(plan planner.Plan, runID string) (planner.PlannedRun, bool) {
	for _, run := range plan.Runs {
		if run.RunID == runID {
			return run, true
		}
	}
	return planner.PlannedRun{}, false
}

func decodeAdmission(record controllerstore.AdmittedRun) (Admission, error) {
	var run planner.PlannedRun
	if err := jsonutil.DecodeOneStrict(record.Payload, &run); err != nil {
		return Admission{}, fmt.Errorf("decode admitted planned run: %w", err)
	}
	if err := planner.ValidatePlannedRun(record.InputDigest, run); err != nil {
		return Admission{}, fmt.Errorf("validate admitted planned run: %w", err)
	}
	if run.RunID != record.RunID || run.SpecDigest != record.SpecDigest {
		return Admission{}, fmt.Errorf("admitted planned run identity does not match its record")
	}
	return Admission{
		Sequence:            record.Sequence,
		EventID:             record.EventID,
		InventoryGeneration: record.InventoryGeneration,
		InputDigest:         record.InputDigest,
		PlanDigest:          record.PlanDigest,
		SpecDigest:          record.SpecDigest,
		ActorID:             record.ActorID,
		Reason:              record.Reason,
		AdmittedAt:          record.AdmittedAt,
		PayloadDigest:       "sha256:" + record.PayloadSHA256,
		Run:                 run,
	}, nil
}
