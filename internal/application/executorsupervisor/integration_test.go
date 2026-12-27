package executorsupervisor

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/executorstartup"
	"github.com/r314tive/pgdrill/internal/application/heartbeatdelivery"
	"github.com/r314tive/pgdrill/internal/application/heartbeatintake"
	"github.com/r314tive/pgdrill/internal/application/heartbeatschedule"
	"github.com/r314tive/pgdrill/internal/application/inventory"
	"github.com/r314tive/pgdrill/internal/application/runadmission"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
	"github.com/r314tive/pgdrill/internal/planner"
)

func TestStartupSupervisorDeliversRetainedHeartbeatAcrossBothDurabilityDomains(t *testing.T) {
	ctx := context.Background()
	controller, assignment := integrationAssignment(t)
	journal, err := executor.Open(
		ctx,
		filepath.Join(t.TempDir(), "executor"),
		executor.Config{ExecutorID: assignment.Proof.HolderID},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	snapshot, err := attemptdispatch.SnapshotAssignment(assignment)
	if err != nil {
		t.Fatal(err)
	}
	admitted, err := journal.AdmitAssignment(ctx, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := journal.PrepareHeartbeat(ctx, admitted.Assignment.ClaimID)
	if err != nil || !pending.Created {
		t.Fatalf("PrepareHeartbeat() = %+v, err=%v", pending, err)
	}

	diagnostics, err := controller.Diagnostics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	observer, err := executorstartup.NewLocalObserver(controller)
	if err != nil {
		t.Fatal(err)
	}
	reconciler, err := executorstartup.New(journal, observer, executorstartup.Config{
		ControllerID: diagnostics.DatabaseID,
		PageLimit:    8,
	})
	if err != nil {
		t.Fatal(err)
	}
	reconciled, err := reconciler.Reconcile(ctx)
	if err != nil || reconciled.Active != 1 || reconciled.Inactive != 0 {
		t.Fatalf("Reconcile() = %+v, err=%v", reconciled, err)
	}

	intake, err := heartbeatintake.New(controller)
	if err != nil {
		t.Fatal(err)
	}
	client := &integrationHeartbeatClient{
		service: intake, principal: assignment.Proof.HolderID,
	}
	delivery, err := heartbeatdelivery.New(journal, client)
	if err != nil {
		t.Fatal(err)
	}
	cycle, err := heartbeatschedule.New(journal, delivery, heartbeatschedule.Config{
		RenewalLeadTime: time.Minute,
		MaxClockSkew:    time.Second,
		DeliveryBudget:  time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	acknowledged := make(chan struct{}, 1)
	factory := &integrationWorkerFactory{
		cycle: &integrationHeartbeatCycle{cycle: cycle, acknowledged: acknowledged},
	}
	supervisor, err := New(journal, factory, Config{
		PageLimit: 8, MaxWorkers: 1,
		ShutdownTimeout: time.Second,
		ReleaseTimeout:  time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	runResult := make(chan error, 1)
	go func() { runResult <- supervisor.Run(runCtx, reconciled.Session) }()
	select {
	case <-acknowledged:
	case <-time.After(5 * time.Second):
		t.Fatal("retained heartbeat was not acknowledged")
	}
	cancel()
	if err := <-runResult; !errors.Is(err, context.Canceled) {
		t.Fatalf("Supervisor.Run() error = %v, want context.Canceled", err)
	}
	retained, found, err := journal.Assignment(ctx, admitted.Assignment.ClaimID)
	if err != nil || !found || !retained.KnownExpiresAt.After(admitted.Assignment.KnownExpiresAt) {
		t.Fatalf("executor assignment after heartbeat = %+v, found=%v, err=%v", retained, found, err)
	}
	controllerAttempt, found, err := controller.Attempt(ctx, admitted.Assignment.AttemptID)
	if err != nil || !found || controllerAttempt.Lease == nil ||
		!controllerAttempt.Lease.ExpiresAt.Equal(retained.KnownExpiresAt) {
		t.Fatalf("controller attempt after heartbeat = %+v, found=%v, err=%v", controllerAttempt, found, err)
	}
	if _, found, err := journal.PendingHeartbeat(ctx, admitted.Assignment.ClaimID); err != nil || found {
		t.Fatalf("PendingHeartbeat() found=%v, err=%v", found, err)
	}
	if _, err := journal.StartupAssignments(
		ctx,
		reconciled.Session,
		executor.StartupDispositionActive,
		executor.StartupCursor{},
		1,
	); !errors.Is(err, executor.ErrStartupSessionChanged) {
		t.Fatalf("released StartupAssignments() error = %v", err)
	}
}

type integrationHeartbeatClient struct {
	service   *heartbeatintake.Service
	principal string
}

func (c *integrationHeartbeatClient) AcceptHeartbeat(
	ctx context.Context,
	request heartbeatintake.Request,
) (controllerstore.AttemptHeartbeatResult, error) {
	return c.service.Accept(ctx, c.principal, request)
}

type integrationWorkerFactory struct {
	cycle heartbeatschedule.Cycle
}

func (f *integrationWorkerFactory) NewWorker(
	assignment executor.StartupAssignment,
) (WorkerPlan, error) {
	worker, err := heartbeatschedule.NewWorker(
		assignment.Assignment.ClaimID,
		f.cycle,
		func(error) bool { return false },
		heartbeatschedule.WorkerConfig{
			PollInterval:           time.Second,
			InitialRetryDelay:      time.Second,
			MaxRetryDelay:          time.Second,
			MaxConsecutiveFailures: 1,
		},
	)
	if err != nil {
		return WorkerPlan{}, err
	}
	return WorkerPlan{Worker: worker, ExitPolicy: ExitPolicyContinuous}, nil
}

type integrationHeartbeatCycle struct {
	cycle        heartbeatschedule.Cycle
	acknowledged chan<- struct{}
}

func (c *integrationHeartbeatCycle) RunOnce(
	ctx context.Context,
	claimID string,
) (heartbeatschedule.Result, error) {
	result, err := c.cycle.RunOnce(ctx, claimID)
	if err == nil && result.Delivery != nil && result.Delivery.AcknowledgementCreated {
		select {
		case c.acknowledged <- struct{}{}:
		default:
		}
	}
	return result, err
}

func integrationAssignment(t *testing.T) (*controllerstore.Store, attemptdispatch.Assignment) {
	t.Helper()
	ctx := context.Background()
	store, err := controllerstore.Open(ctx, filepath.Join(t.TempDir(), "controller"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	inventoryService, err := inventory.New(store)
	if err != nil {
		t.Fatal(err)
	}
	fleet, err := planner.LoadFile(filepath.Join("..", "..", "planner", "testdata", "fleet.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	clearIntegrationRevisions(&fleet)
	inventorySnapshot, err := inventoryService.Replace(ctx, inventory.ReplaceRequest{
		ExpectedGeneration: 0,
		ActorID:            "operator-1",
		Reason:             "integration fixture",
		Fleet:              fleet,
	})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planner.Build(inventorySnapshot.Fleet)
	if err != nil {
		t.Fatal(err)
	}
	admissions, err := runadmission.New(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admissions.Admit(ctx, runadmission.AdmitRequest{
		ExpectedInventoryGeneration: inventorySnapshot.Generation,
		ExpectedPlanDigest:          plan.Digest,
		RunID:                       plan.Runs[0].RunID,
		ActorID:                     "operator-1",
		Reason:                      "integration fixture",
	}); err != nil {
		t.Fatal(err)
	}
	dispatch, err := attemptdispatch.New(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dispatch.Create(ctx, attemptdispatch.CreateRequest{
		RunID:     plan.Runs[0].RunID,
		AttemptID: "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		ActorID:   "operator-1",
		Reason:    "integration fixture",
	}); err != nil {
		t.Fatal(err)
	}
	epoch, err := store.CurrentAssignmentEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const streamID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if _, err := store.EnrollClaimStream(
		ctx, "test-operator", "test executor enrollment",
		controllerstore.ClaimStreamIdentity{
			StreamID: streamID, ExecutorID: "executor-1", AssignmentEpoch: epoch.EpochID,
		},
	); err != nil {
		t.Fatal(err)
	}
	claimed, err := dispatch.ClaimNext(ctx, attemptdispatch.ClaimRequest{
		ClaimID:         "claim-aaaaaaaaaaaaaaaaaaaaaaaa",
		StreamID:        streamID,
		Sequence:        1,
		ExecutorID:      "executor-1",
		AssignmentEpoch: epoch.EpochID,
		LeaseDuration:   5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, claimed.Assignment
}

func clearIntegrationRevisions(fleet *planner.Fleet) {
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
}
