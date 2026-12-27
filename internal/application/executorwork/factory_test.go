package executorwork

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/executorrun"
	"github.com/r314tive/pgdrill/internal/application/executorsupervisor"
	"github.com/r314tive/pgdrill/internal/application/inventory"
	"github.com/r314tive/pgdrill/internal/application/runadmission"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
	"github.com/r314tive/pgdrill/internal/planner"
)

const workerPrincipal = "executor-1"

func TestFactoryRoutesLeasedAndRunningAuthority(t *testing.T) {
	leased := startupAssignmentFixture(t, executor.StartupAuthorityLeased)
	runnerCalls := 0
	runner := assignedExecutorFunc(func(
		_ context.Context,
		principal string,
		snapshot attemptdispatch.AssignmentSnapshot,
	) (executorrun.Result, error) {
		runnerCalls++
		if principal != workerPrincipal ||
			!bytes.Equal(snapshot.CanonicalJSON(), leased.Assignment.Snapshot.CanonicalJSON()) {
			t.Fatalf("assigned execution received a different principal or snapshot")
		}
		return executorrun.Result{TerminalCommitted: true}, errors.New("reported drill failure")
	})
	recovery := &recoveryFactoryStub{worker: workerFunc(func(context.Context) error { return nil })}
	factory, err := New(workerPrincipal, runner, recovery)
	if err != nil {
		t.Fatal(err)
	}

	leasedPlan, err := factory.NewWorker(leased)
	if err != nil {
		t.Fatal(err)
	}
	if leasedPlan.ExitPolicy != executorsupervisor.ExitPolicyCompleting || recovery.calls != 0 {
		t.Fatalf("leased plan = %+v, recovery calls = %d", leasedPlan, recovery.calls)
	}
	if err := leasedPlan.Worker.Run(context.Background()); err != nil {
		t.Fatalf("leased worker Run() error = %v", err)
	}
	if runnerCalls != 1 {
		t.Fatalf("assigned executor calls = %d, want 1", runnerCalls)
	}

	running := leased
	running.Observation.AuthorityState = executor.StartupAuthorityRunning
	runningPlan, err := factory.NewWorker(running)
	if err != nil {
		t.Fatal(err)
	}
	if runningPlan.ExitPolicy != executorsupervisor.ExitPolicyCompleting || recovery.calls != 1 {
		t.Fatalf("running plan = %+v, recovery calls = %d", runningPlan, recovery.calls)
	}
	if runnerCalls != 1 {
		t.Fatalf("running authority invoked assigned executor: calls = %d", runnerCalls)
	}
}

func TestAssignedWorkerRequiresTerminalCommitAndPreservesShutdownTimeout(t *testing.T) {
	want := errors.New("engine failure")
	tests := []struct {
		name   string
		result executorrun.Result
		err    error
		want   error
	}{
		{name: "committed terminal", result: executorrun.Result{TerminalCommitted: true}, err: want},
		{
			name: "heartbeat shutdown timeout", result: executorrun.Result{TerminalCommitted: true},
			err:  errors.Join(want, executorrun.ErrHeartbeatShutdownTimeout),
			want: executorrun.ErrHeartbeatShutdownTimeout,
		},
		{name: "execution error", err: want, want: want},
		{name: "missing terminal commit", want: ErrAssignedExecutionIncomplete},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			worker := &assignedWorker{
				principal: workerPrincipal,
				runner: assignedExecutorFunc(func(
					context.Context,
					string,
					attemptdispatch.AssignmentSnapshot,
				) (executorrun.Result, error) {
					return test.result, test.err
				}),
			}
			err := worker.Run(context.Background())
			if test.want == nil && err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if test.want != nil && !errors.Is(err, test.want) {
				t.Fatalf("Run() error = %v, want %v", err, test.want)
			}
			if errors.Is(test.err, executorrun.ErrHeartbeatShutdownTimeout) && !errors.Is(err, executorsupervisor.ErrWorkerShutdownTimeout) {
				t.Fatalf("heartbeat timeout does not preserve supervisor ownership: %v", err)
			}
		})
	}
	var nilWorker *assignedWorker
	if err := nilWorker.Run(context.Background()); err == nil {
		t.Fatal("nil assigned worker succeeded")
	}
}

func TestFactoryRejectsInvalidConstructionAndStartupState(t *testing.T) {
	runner := assignedExecutorFunc(func(
		context.Context,
		string,
		attemptdispatch.AssignmentSnapshot,
	) (executorrun.Result, error) {
		return executorrun.Result{TerminalCommitted: true}, nil
	})
	recovery := &recoveryFactoryStub{worker: workerFunc(func(context.Context) error { return nil })}
	if _, err := New(workerPrincipal, nil, recovery); err == nil {
		t.Fatal("New(nil runner) succeeded")
	}
	if _, err := New(workerPrincipal, runner, nil); err == nil {
		t.Fatal("New(nil recovery factory) succeeded")
	}
	if _, err := New("invalid principal", runner, recovery); err == nil {
		t.Fatal("New(invalid principal) succeeded")
	}
	var nilFactory *Factory
	if _, err := nilFactory.NewWorker(executor.StartupAssignment{}); err == nil {
		t.Fatal("nil Factory.NewWorker() succeeded")
	}

	valid := startupAssignmentFixture(t, executor.StartupAuthorityLeased)
	tests := []struct {
		name   string
		mutate func(*executor.StartupAssignment)
		want   error
	}{
		{
			name: "inactive disposition",
			mutate: func(value *executor.StartupAssignment) {
				value.Disposition = executor.StartupDispositionInactive
			},
			want: ErrStartupAssignment,
		},
		{
			name: "observation identity mismatch",
			mutate: func(value *executor.StartupAssignment) {
				value.Observation.ClaimID = "claim-000000000000000000000000"
			},
			want: ErrStartupAssignment,
		},
		{
			name: "invalid durable record",
			mutate: func(value *executor.StartupAssignment) {
				value.Assignment.HolderID = "executor-2"
			},
			want: ErrStartupAssignment,
		},
		{
			name: "inactive authority state",
			mutate: func(value *executor.StartupAssignment) {
				value.Observation.AuthorityState = executor.StartupAuthorityTerminal
			},
			want: ErrAuthorityState,
		},
	}
	factory, err := New(workerPrincipal, runner, recovery)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			startup := valid
			test.mutate(&startup)
			if _, err := factory.NewWorker(startup); !errors.Is(err, test.want) {
				t.Fatalf("NewWorker() error = %v, want %v", err, test.want)
			}
		})
	}

	otherPrincipalFactory, err := New("executor-2", runner, recovery)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := otherPrincipalFactory.NewWorker(valid); err == nil {
		t.Fatal("NewWorker() accepted a different executor principal")
	}
}

func TestFactoryRejectsInvalidRunningRecoveryWorker(t *testing.T) {
	running := startupAssignmentFixture(t, executor.StartupAuthorityRunning)
	runner := assignedExecutorFunc(func(
		context.Context,
		string,
		attemptdispatch.AssignmentSnapshot,
	) (executorrun.Result, error) {
		return executorrun.Result{}, nil
	})
	want := errors.New("heartbeat construction failed")
	for _, recovery := range []*recoveryFactoryStub{
		{err: want},
		{},
	} {
		factory, err := New(workerPrincipal, runner, recovery)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := factory.NewWorker(running); err == nil {
			t.Fatal("NewWorker() accepted an invalid recovery worker")
		}
	}
}

type assignedExecutorFunc func(
	context.Context,
	string,
	attemptdispatch.AssignmentSnapshot,
) (executorrun.Result, error)

func (function assignedExecutorFunc) Execute(
	ctx context.Context,
	principal string,
	snapshot attemptdispatch.AssignmentSnapshot,
) (executorrun.Result, error) {
	return function(ctx, principal, snapshot)
}

type heartbeatFactoryStub struct {
	worker executorrun.HeartbeatWorker
	err    error
	calls  int
}

type recoveryFactoryStub struct {
	worker executorsupervisor.Worker
	err    error
	calls  int
}

func (f *recoveryFactoryStub) NewWorker(
	executor.StartupAssignment,
) (executorsupervisor.Worker, error) {
	f.calls++
	return f.worker, f.err
}

func (f *heartbeatFactoryStub) NewWorker(
	executor.AssignmentRecord,
) (executorrun.HeartbeatWorker, error) {
	f.calls++
	return f.worker, f.err
}

type workerFunc func(context.Context) error

func (function workerFunc) Run(ctx context.Context) error { return function(ctx) }

type workerControlFixture struct {
	store      *controllerstore.Store
	dispatch   *attemptdispatch.Service
	assignment attemptdispatch.Assignment
	snapshot   attemptdispatch.AssignmentSnapshot
}

func startupAssignmentFixture(
	t *testing.T,
	authority executor.StartupAuthorityState,
) executor.StartupAssignment {
	t.Helper()
	ctx := context.Background()
	fixture := newWorkerControlFixture(t)
	journal, err := executor.Open(
		ctx,
		filepath.Join(t.TempDir(), "executor"),
		executor.Config{ExecutorID: workerPrincipal},
	)
	if err != nil {
		t.Fatal(err)
	}
	admitted, err := journal.AdmitAssignment(ctx, fixture.snapshot)
	if err != nil {
		_ = journal.Close()
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	record := admitted.Assignment
	return executor.StartupAssignment{
		Assignment:  record,
		Disposition: executor.StartupDispositionActive,
		Observation: executor.StartupObservation{
			ControllerID:        strings.Repeat("a", 32),
			SessionID:           strings.Repeat("b", 64),
			Generation:          1,
			ClaimID:             record.ClaimID,
			AssignmentDigest:    record.AssignmentDigest,
			AttemptID:           record.AttemptID,
			LeaseID:             record.LeaseID,
			HolderID:            record.HolderID,
			LeaseGeneration:     record.LeaseGeneration,
			FencingToken:        record.FencingToken,
			Disposition:         executor.StartupDispositionActive,
			AuthorityState:      authority,
			ObservedAt:          record.AdmittedAt,
			ControllerExpiresAt: record.KnownExpiresAt,
			EventSequence:       fixture.assignment.Attempt.LastEventSequence,
		},
	}
}

func newWorkerControlFixture(t *testing.T) workerControlFixture {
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
	clearWorkerFixtureRevisions(&fleet)
	inventorySnapshot, err := inventoryService.Replace(ctx, inventory.ReplaceRequest{
		ExpectedGeneration: 0,
		ActorID:            "operator-1",
		Reason:             "worker fixture",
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
		Reason:                      "worker fixture",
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
		Reason:    "worker fixture",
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
			StreamID: streamID, ExecutorID: workerPrincipal, AssignmentEpoch: epoch.EpochID,
		},
	); err != nil {
		t.Fatal(err)
	}
	claimed, err := dispatch.ClaimNext(ctx, attemptdispatch.ClaimRequest{
		ClaimID:         "claim-aaaaaaaaaaaaaaaaaaaaaaaa",
		StreamID:        streamID,
		Sequence:        1,
		ExecutorID:      workerPrincipal,
		AssignmentEpoch: epoch.EpochID,
		LeaseDuration:   5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := attemptdispatch.SnapshotAssignment(claimed.Assignment)
	if err != nil {
		t.Fatal(err)
	}
	return workerControlFixture{
		store:      store,
		dispatch:   dispatch,
		assignment: claimed.Assignment,
		snapshot:   snapshot,
	}
}

func clearWorkerFixtureRevisions(fleet *planner.Fleet) {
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
