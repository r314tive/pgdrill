package runadmission

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/application/inventory"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/planner"
)

func TestServiceAdmitsCurrentPlannerRunAndReadsItBack(t *testing.T) {
	store, service, snapshot, plan := configuredService(t)
	run := plan.Runs[0]
	request := AdmitRequest{
		ExpectedInventoryGeneration: snapshot.Generation,
		ExpectedPlanDigest:          plan.Digest,
		RunID:                       run.RunID,
		ActorID:                     "operator-1",
		Reason:                      "manual evaluation",
	}

	created, err := service.Admit(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if !created.Created || created.Admission.Sequence != 1 {
		t.Fatalf("created admission = %+v", created)
	}
	assertAdmissionMatchesPlan(t, created.Admission, snapshot.Generation, plan, run)

	retry, err := service.Admit(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if retry.Created || retry.Admission.EventID != created.Admission.EventID {
		t.Fatalf("idempotent retry = %+v, want original event %q", retry, created.Admission.EventID)
	}

	got, found, err := service.Get(context.Background(), run.RunID)
	if err != nil || !found || got.EventID != created.Admission.EventID {
		t.Fatalf("Get() = %+v, found=%v, err=%v", got, found, err)
	}
	if _, found, err := service.Get(context.Background(), "plan-ffffffffffffffffffffffff"); err != nil || found {
		t.Fatalf("missing Get() found=%v, err=%v", found, err)
	}
	listed, err := service.List(context.Background(), 0, 10)
	if err != nil || len(listed) != 1 || listed[0].EventID != created.Admission.EventID {
		t.Fatalf("List() = %+v, err=%v", listed, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestServiceExactRetrySurvivesInventoryReplacement(t *testing.T) {
	_, service, snapshot, plan := configuredService(t)
	request := AdmitRequest{
		ExpectedInventoryGeneration: snapshot.Generation,
		ExpectedPlanDigest:          plan.Digest,
		RunID:                       plan.Runs[0].RunID,
		ActorID:                     "operator-1",
		Reason:                      "manual evaluation",
	}
	first, err := service.Admit(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}

	fleet := testFleet(t)
	fleet.RecoveryPolicies[0].Assertions.MaximumRTO = "5m"
	if _, err := service.inventory.Replace(context.Background(), inventory.ReplaceRequest{
		ExpectedGeneration: snapshot.Generation,
		ActorID:            "operator-2",
		Reason:             "tighten recovery policy",
		Fleet:              fleet,
	}); err != nil {
		t.Fatal(err)
	}

	retry, err := service.Admit(context.Background(), request)
	if err != nil || retry.Created || retry.Admission.EventID != first.Admission.EventID {
		t.Fatalf("retry after inventory replacement = %+v, err=%v", retry, err)
	}
}

func TestServiceRejectsUnprovenAdmissionWithoutMutation(t *testing.T) {
	_, service, snapshot, plan := configuredService(t)
	otherDigest := "sha256:" + strings.Repeat("f", 64)
	tests := []struct {
		name    string
		request AdmitRequest
		want    error
	}{
		{
			name: "plan changed",
			request: AdmitRequest{
				ExpectedInventoryGeneration: snapshot.Generation,
				ExpectedPlanDigest:          otherDigest,
				RunID:                       plan.Runs[0].RunID,
				ActorID:                     "operator-1",
				Reason:                      "manual evaluation",
			},
			want: ErrPlanChanged,
		},
		{
			name: "run absent",
			request: AdmitRequest{
				ExpectedInventoryGeneration: snapshot.Generation,
				ExpectedPlanDigest:          plan.Digest,
				RunID:                       "plan-ffffffffffffffffffffffff",
				ActorID:                     "operator-1",
				Reason:                      "manual evaluation",
			},
			want: ErrRunNotPlanned,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := service.Admit(context.Background(), test.request); !errors.Is(err, test.want) {
				t.Fatalf("Admit() error = %v, want %v", err, test.want)
			}
		})
	}
	listed, err := service.List(context.Background(), 0, 10)
	if err != nil || len(listed) != 0 {
		t.Fatalf("rejected requests mutated admission ledger: %+v, err=%v", listed, err)
	}
}

func TestServiceRejectsStaleGenerationAndConflictingRetry(t *testing.T) {
	_, service, snapshot, plan := configuredService(t)
	request := AdmitRequest{
		ExpectedInventoryGeneration: snapshot.Generation,
		ExpectedPlanDigest:          plan.Digest,
		RunID:                       plan.Runs[0].RunID,
		ActorID:                     "operator-1",
		Reason:                      "manual evaluation",
	}
	if _, err := service.Admit(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	request.Reason = "scheduled evaluation"
	if _, err := service.Admit(context.Background(), request); !errors.Is(err, controllerstore.ErrRunAdmissionConflict) {
		t.Fatalf("conflicting retry error = %v, want ErrRunAdmissionConflict", err)
	}

	_, staleService, staleSnapshot, stalePlan := configuredService(t)
	fleet := testFleet(t)
	fleet.RecoveryPolicies[0].Assertions.MaximumRTO = "5m"
	if _, err := staleService.inventory.Replace(context.Background(), inventory.ReplaceRequest{
		ExpectedGeneration: staleSnapshot.Generation,
		ActorID:            "operator-2",
		Fleet:              fleet,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := staleService.Admit(context.Background(), AdmitRequest{
		ExpectedInventoryGeneration: staleSnapshot.Generation,
		ExpectedPlanDigest:          stalePlan.Digest,
		RunID:                       stalePlan.Runs[0].RunID,
		ActorID:                     "operator-1",
		Reason:                      "manual evaluation",
	}); !errors.Is(err, controllerstore.ErrInventoryConflict) {
		t.Fatalf("stale admission error = %v, want ErrInventoryConflict", err)
	}
}

func TestServiceRejectsInvalidRequestsAndClosedStore(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("New(nil) succeeded")
	}
	var nilService *Service
	if _, err := nilService.Admit(context.Background(), AdmitRequest{}); err == nil {
		t.Fatal("nil Service.Admit() succeeded")
	}
	if _, _, err := nilService.Get(context.Background(), "run"); err == nil {
		t.Fatal("nil Service.Get() succeeded")
	}
	if _, err := nilService.List(context.Background(), 0, 1); err == nil {
		t.Fatal("nil Service.List() succeeded")
	}

	store, service, snapshot, plan := configuredService(t)
	valid := AdmitRequest{
		ExpectedInventoryGeneration: snapshot.Generation,
		ExpectedPlanDigest:          plan.Digest,
		RunID:                       plan.Runs[0].RunID,
		ActorID:                     "operator-1",
		Reason:                      "manual evaluation",
	}
	invalid := []struct {
		name    string
		ctx     context.Context
		request AdmitRequest
		want    string
	}{
		{name: "nil context", request: valid, want: "context is required"},
		{name: "zero generation", ctx: context.Background(), request: changedRequest(valid, func(value *AdmitRequest) { value.ExpectedInventoryGeneration = 0 }), want: "must be positive"},
		{name: "invalid digest", ctx: context.Background(), request: changedRequest(valid, func(value *AdmitRequest) { value.ExpectedPlanDigest = "bad" }), want: "sha256 digest"},
	}
	for _, test := range invalid {
		t.Run(test.name, func(t *testing.T) {
			if _, err := service.Admit(test.ctx, test.request); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Admit() error = %v, want %q", err, test.want)
			}
		})
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Admit(context.Background(), valid); !errors.Is(err, controllerstore.ErrClosed) {
		t.Fatalf("Admit() on closed store error = %v, want ErrClosed", err)
	}
}

func TestDecodeAdmissionRejectsMalformedTypedPayload(t *testing.T) {
	run := planner.PlannedRun{}
	payload, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	tests := []controllerstore.AdmittedRun{
		{InputDigest: "bad", Payload: payload},
		{InputDigest: "sha256:" + strings.Repeat("a", 64), Payload: json.RawMessage(`{"unknown":true}`)},
	}
	for _, record := range tests {
		if _, err := decodeAdmission(record); err == nil {
			t.Fatalf("decodeAdmission(%s) succeeded", record.Payload)
		}
	}
}

func configuredService(t *testing.T) (*controllerstore.Store, *Service, inventory.Snapshot, planner.Plan) {
	t.Helper()
	store, err := controllerstore.Open(context.Background(), filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	inventoryService, err := inventory.New(store)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := inventoryService.Replace(context.Background(), inventory.ReplaceRequest{
		ExpectedGeneration: 0,
		ActorID:            "operator-1",
		Reason:             "initial fleet",
		Fleet:              testFleet(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planner.Build(snapshot.Fleet)
	if err != nil {
		t.Fatal(err)
	}
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	return store, service, snapshot, plan
}

func testFleet(t *testing.T) planner.Fleet {
	t.Helper()
	fleet, err := planner.LoadFile(filepath.Join("..", "..", "planner", "testdata", "fleet.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for index := range fleet.Sources {
		fleet.Sources[index].Revision = ""
	}
	for poolIndex := range fleet.TargetPools {
		fleet.TargetPools[poolIndex].Revision = ""
		for targetIndex := range fleet.TargetPools[poolIndex].Targets {
			fleet.TargetPools[poolIndex].Targets[targetIndex].Revision = ""
		}
	}
	for index := range fleet.ProbeProfiles {
		fleet.ProbeProfiles[index].Revision = ""
	}
	for index := range fleet.RecoveryPolicies {
		fleet.RecoveryPolicies[index].Revision = ""
	}
	for index := range fleet.DrillSets {
		fleet.DrillSets[index].Revision = ""
	}
	return fleet
}

func assertAdmissionMatchesPlan(
	t *testing.T,
	admission Admission,
	generation int64,
	plan planner.Plan,
	run planner.PlannedRun,
) {
	t.Helper()
	if admission.InventoryGeneration != generation || admission.InputDigest != plan.InputDigest ||
		admission.PlanDigest != plan.Digest || admission.SpecDigest != run.SpecDigest ||
		!model.IsSHA256Digest(admission.PayloadDigest) || admission.Run.RunID != run.RunID {
		t.Fatalf("admission = %+v, plan = %+v, run = %+v", admission, plan, run)
	}
}

func changedRequest(request AdmitRequest, change func(*AdmitRequest)) AdmitRequest {
	change(&request)
	return request
}
