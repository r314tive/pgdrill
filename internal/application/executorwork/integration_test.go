package executorwork

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/executorrecovery"
	"github.com/r314tive/pgdrill/internal/application/executorrun"
	"github.com/r314tive/pgdrill/internal/application/executorstartup"
	"github.com/r314tive/pgdrill/internal/application/executorsupervisor"
	"github.com/r314tive/pgdrill/internal/application/terminalintake"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
	"github.com/r314tive/pgdrill/internal/history"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/planner"
	"github.com/r314tive/pgdrill/internal/policy"
	"github.com/r314tive/pgdrill/internal/report"
	"github.com/r314tive/pgdrill/internal/runspec"
)

func TestReconciledLeasedAssignmentExecutesOnceAfterJournalReopen(t *testing.T) {
	ctx := context.Background()
	fixture := newWorkerControlFixture(t)
	journalRoot := filepath.Join(t.TempDir(), "executor")
	journal, err := executor.Open(ctx, journalRoot, executor.Config{ExecutorID: workerPrincipal})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AdmitAssignment(ctx, fixture.snapshot); err != nil {
		_ = journal.Close()
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	journal, err = executor.Open(ctx, journalRoot, executor.Config{ExecutorID: workerPrincipal})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })

	diagnostics, err := fixture.store.Diagnostics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	observer, err := executorstartup.NewLocalObserver(fixture.store)
	if err != nil {
		t.Fatal(err)
	}
	startup, err := executorstartup.New(journal, observer, executorstartup.Config{
		ControllerID: diagnostics.DatabaseID,
		PageLimit:    8,
	})
	if err != nil {
		t.Fatal(err)
	}
	reconciled, err := startup.Reconcile(ctx)
	if err != nil || reconciled.Active != 1 || reconciled.Inactive != 0 {
		t.Fatalf("Reconcile() = %+v, err=%v", reconciled, err)
	}

	spec, err := runspec.New(fixture.assignment.Admission.Run.Spec)
	if err != nil {
		t.Fatal(err)
	}
	produced := workerIntegrationReport(t, fixture.assignment.Admission.Run)
	engineCalls := 0
	preparer := workerPreparerFunc(func(
		context.Context,
		attemptdispatch.Assignment,
	) (executorrun.PreparedExecution, error) {
		return workerPreparedExecution{
			spec: spec,
			run: func(runCtx context.Context) (model.DrillResult, error) {
				engineCalls++
				attempt, found, err := fixture.store.Attempt(runCtx, fixture.assignment.Attempt.AttemptID)
				if err != nil || !found || attempt.State != controllerstore.AttemptStateRunning {
					return model.DrillResult{}, errors.New("engine started before controller running commit")
				}
				if _, err := journal.StartupAssignments(
					runCtx,
					reconciled.Session,
					executor.StartupDispositionActive,
					executor.StartupCursor{},
					1,
				); !errors.Is(err, executor.ErrStartupSessionChanged) {
					return model.DrillResult{}, errors.New("engine started before durable supervisor activation")
				}
				return produced, errors.New("recovery drill reported failure")
			},
		}, nil
	})
	historyStore := history.DirectoryStore{Path: filepath.Join(t.TempDir(), "history")}
	terminal, err := terminalintake.New(fixture.store, historyStore)
	if err != nil {
		t.Fatal(err)
	}
	heartbeats := &heartbeatFactoryStub{worker: workerFunc(func(workerCtx context.Context) error {
		<-workerCtx.Done()
		return workerCtx.Err()
	})}
	runner, err := executorrun.New(
		journal,
		preparer,
		fixture.dispatch,
		heartbeats,
		terminal,
		executorrun.Config{
			HeartbeatShutdownTimeout: time.Second,
			// This test checks exactly-once execution. Allow for real
			// history fsyncs under concurrent test load.
			TerminalTimeout: 10 * time.Second,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	recovery := &recoveryFactoryStub{worker: workerFunc(func(context.Context) error {
		return errors.New("leased authority must not enter running recovery")
	})}
	factory, err := New(workerPrincipal, runner, recovery)
	if err != nil {
		t.Fatal(err)
	}
	supervisor, err := executorsupervisor.New(journal, factory, executorsupervisor.Config{
		PageLimit:       8,
		MaxWorkers:      1,
		ShutdownTimeout: time.Second,
		ReleaseTimeout:  time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := supervisor.Run(ctx, reconciled.Session); err != nil {
		t.Fatalf("Supervisor.Run() error = %v", err)
	}
	if engineCalls != 1 || heartbeats.calls != 1 || recovery.calls != 0 {
		t.Fatalf(
			"engine calls = %d, heartbeat workers = %d, recovery workers = %d",
			engineCalls,
			heartbeats.calls,
			recovery.calls,
		)
	}
	attempt, found, err := fixture.store.Attempt(ctx, fixture.assignment.Attempt.AttemptID)
	if err != nil || !found || attempt.State != controllerstore.AttemptStateTerminal ||
		attempt.Terminal == nil || attempt.Terminal.Status != string(produced.Status) {
		t.Fatalf("terminal attempt = %+v, found=%v, err=%v", attempt, found, err)
	}
	verified, err := historyStore.Verify(ctx)
	if err != nil || verified.Runs != 1 || verified.Attempts != 1 || verified.TerminalReports != 1 {
		t.Fatalf("history verification = %+v, err=%v", verified, err)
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
	if err := journal.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestHeartbeatShutdownTimeoutKeepsDurableSupervisorOwnership(t *testing.T) {
	ctx := context.Background()
	fixture := newWorkerControlFixture(t)
	journal, err := executor.Open(ctx, filepath.Join(t.TempDir(), "executor"), executor.Config{ExecutorID: workerPrincipal})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	if _, err := journal.AdmitAssignment(ctx, fixture.snapshot); err != nil {
		t.Fatal(err)
	}
	diagnostics, err := fixture.store.Diagnostics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	observer, err := executorstartup.NewLocalObserver(fixture.store)
	if err != nil {
		t.Fatal(err)
	}
	startup, err := executorstartup.New(journal, observer, executorstartup.Config{ControllerID: diagnostics.DatabaseID, PageLimit: 8})
	if err != nil {
		t.Fatal(err)
	}
	reconciled, err := startup.Reconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := runspec.New(fixture.assignment.Admission.Run.Spec)
	if err != nil {
		t.Fatal(err)
	}
	heartbeatStarted := make(chan struct{})
	heartbeatStopped := make(chan struct{})
	stopHeartbeat := make(chan struct{})
	t.Cleanup(func() {
		close(stopHeartbeat)
		select {
		case <-heartbeatStopped:
		case <-time.After(time.Second):
			t.Error("test heartbeat did not stop")
		}
	})
	produced := workerIntegrationReport(t, fixture.assignment.Admission.Run)
	preparer := workerPreparerFunc(func(context.Context, attemptdispatch.Assignment) (executorrun.PreparedExecution, error) {
		return workerPreparedExecution{spec: spec, run: func(context.Context) (model.DrillResult, error) {
			<-heartbeatStarted
			return produced, context.Canceled
		}}, nil
	})
	historyStore := history.DirectoryStore{Path: filepath.Join(t.TempDir(), "history")}
	terminal, err := terminalintake.New(fixture.store, historyStore)
	if err != nil {
		t.Fatal(err)
	}
	heartbeats := &heartbeatFactoryStub{worker: workerFunc(func(context.Context) error {
		close(heartbeatStarted)
		<-stopHeartbeat
		close(heartbeatStopped)
		return context.Canceled
	})}
	runner, err := executorrun.New(journal, preparer, fixture.dispatch, heartbeats, terminal, executorrun.Config{
		HeartbeatShutdownTimeout: 10 * time.Millisecond, TerminalTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	factory, err := New(workerPrincipal, runner, &recoveryFactoryStub{})
	if err != nil {
		t.Fatal(err)
	}
	supervisor, err := executorsupervisor.New(journal, factory, executorsupervisor.Config{
		PageLimit: 8, MaxWorkers: 1, ShutdownTimeout: time.Second, ReleaseTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = supervisor.Run(ctx, reconciled.Session)
	if !errors.Is(err, executorsupervisor.ErrWorkerShutdownTimeout) || !errors.Is(err, executorrun.ErrHeartbeatShutdownTimeout) {
		t.Fatalf("lost shutdown requirement: %v", err)
	}
	retained, found, err := fixture.store.Attempt(ctx, fixture.assignment.Attempt.AttemptID)
	if err != nil || !found || retained.State != controllerstore.AttemptStateTerminal {
		t.Fatalf("terminal evidence not committed: found=%v state=%s err=%v", found, retained.State, err)
	}
	if _, err := startup.Reconcile(ctx); !errors.Is(err, executor.ErrStartupSessionActive) {
		t.Fatalf("unproven shutdown allowed a replacement session: %v", err)
	}
	if err := journal.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-heartbeatStopped:
		t.Fatal("test did not retain a live heartbeat across supervisor return")
	default:
	}
}

func TestReconciledRunningAssignmentPublishesRetainedReportWithoutRerunningEngine(t *testing.T) {
	ctx := context.Background()
	fixture := newWorkerControlFixture(t)
	journalRoot := filepath.Join(t.TempDir(), "executor")
	journal, err := executor.Open(ctx, journalRoot, executor.Config{ExecutorID: workerPrincipal})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AdmitAssignment(ctx, fixture.snapshot); err != nil {
		_ = journal.Close()
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.dispatch.Start(
		ctx,
		workerPrincipal,
		fixture.assignment.Proof,
	); err != nil {
		t.Fatal(err)
	}
	journal, err = executor.Open(ctx, journalRoot, executor.Config{ExecutorID: workerPrincipal})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })

	diagnostics, err := fixture.store.Diagnostics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	observer, err := executorstartup.NewLocalObserver(fixture.store)
	if err != nil {
		t.Fatal(err)
	}
	startup, err := executorstartup.New(journal, observer, executorstartup.Config{
		ControllerID: diagnostics.DatabaseID,
		PageLimit:    8,
	})
	if err != nil {
		t.Fatal(err)
	}
	reconciled, err := startup.Reconcile(ctx)
	if err != nil || reconciled.Active != 1 || reconciled.Inactive != 0 {
		t.Fatalf("Reconcile() = %+v, err=%v", reconciled, err)
	}
	page, err := journal.StartupAssignments(
		ctx,
		reconciled.Session,
		executor.StartupDispositionActive,
		executor.StartupCursor{},
		1,
	)
	if err != nil || len(page.Assignments) != 1 ||
		page.Assignments[0].Observation.AuthorityState != executor.StartupAuthorityRunning {
		t.Fatalf("running startup page = %+v, err=%v", page, err)
	}

	engineCalls := 0
	runner := assignedExecutorFunc(func(
		context.Context,
		string,
		attemptdispatch.AssignmentSnapshot,
	) (executorrun.Result, error) {
		engineCalls++
		return executorrun.Result{}, errors.New("running assignment must not rerun")
	})
	produced := workerIntegrationReport(t, fixture.assignment.Admission.Run)
	historyStore := history.DirectoryStore{Path: filepath.Join(t.TempDir(), "history")}
	if err := historyStore.SaveReport(ctx, produced); err != nil {
		t.Fatal(err)
	}
	terminal, err := terminalintake.New(fixture.store, historyStore)
	if err != nil {
		t.Fatal(err)
	}
	recoveryService, err := executorrecovery.New(fixture.dispatch, historyStore, terminal)
	if err != nil {
		t.Fatal(err)
	}
	recovery, err := executorrecovery.NewWorkerFactory(
		workerPrincipal,
		recoveryService,
		func(error) bool { return false },
		executorrecovery.WorkerConfig{
			PollInterval:           100 * time.Millisecond,
			InitialRetryDelay:      100 * time.Millisecond,
			MaxRetryDelay:          time.Second,
			MaxConsecutiveFailures: 3,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	factory, err := New(workerPrincipal, runner, recovery)
	if err != nil {
		t.Fatal(err)
	}
	supervisor, err := executorsupervisor.New(journal, factory, executorsupervisor.Config{
		PageLimit:       8,
		MaxWorkers:      1,
		ShutdownTimeout: time.Second,
		ReleaseTimeout:  time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := supervisor.Run(ctx, reconciled.Session); err != nil {
		t.Fatalf("Supervisor.Run() error = %v", err)
	}
	if engineCalls != 0 {
		t.Fatalf("engine calls = %d, want 0", engineCalls)
	}
	attempt, found, err := fixture.store.Attempt(ctx, fixture.assignment.Attempt.AttemptID)
	if err != nil || !found || attempt.State != controllerstore.AttemptStateTerminal ||
		attempt.Terminal == nil || attempt.Lease != nil ||
		attempt.Terminal.Status != string(produced.Status) {
		t.Fatalf("terminal attempt = %+v, found=%v, err=%v", attempt, found, err)
	}
	if err := journal.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}

type workerPreparerFunc func(
	context.Context,
	attemptdispatch.Assignment,
) (executorrun.PreparedExecution, error)

func (function workerPreparerFunc) Prepare(
	ctx context.Context,
	assignment attemptdispatch.Assignment,
) (executorrun.PreparedExecution, error) {
	return function(ctx, assignment)
}

type workerPreparedExecution struct {
	spec runspec.Spec
	run  func(context.Context) (model.DrillResult, error)
}

func (execution workerPreparedExecution) Spec() runspec.Spec { return execution.spec }

func (execution workerPreparedExecution) Run(ctx context.Context) (model.DrillResult, error) {
	return execution.run(ctx)
}

func workerIntegrationReport(t *testing.T, run planner.PlannedRun) model.DrillResult {
	t.Helper()
	spec, err := runspec.New(run.Spec)
	if err != nil {
		t.Fatal(err)
	}
	document := spec.Document()
	startedAt := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	finishedAt := startedAt.Add(time.Minute)
	evaluation, err := policy.Evaluate(document.Policy, document.RecoveryTarget, policy.Facts{
		StartedAt:   startedAt,
		EvaluatedAt: finishedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := model.NewArtifactMetadata(
		"application/json",
		model.ArtifactRetentionHistory,
		model.ArtifactRedactionRedacted,
	)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := model.NewArtifactRef(
		"sha256:"+strings.Repeat("a", 64),
		"artifacts/preflight.json",
		128,
		metadata,
	)
	if err != nil {
		t.Fatal(err)
	}
	evidence := []model.EvidenceRecord{{
		ID:          "preflight:environment",
		Kind:        model.EvidenceFile,
		Source:      "preflight",
		CollectedAt: startedAt.Add(10 * time.Second),
		ArtifactIDs: []string{artifact.ID},
	}}
	result := model.DrillResult{
		SchemaVersion:    model.CurrentReportSchemaVersion,
		PGDrillVersion:   "v0.3.0-test",
		ID:               run.RunID,
		AttemptID:        fixtureAttemptID,
		SpecDigest:       run.SpecDigest,
		Spec:             &document,
		Cluster:          document.Cluster,
		Provider:         document.Source.Provider,
		Target:           document.Target.Spec,
		RecoveryTarget:   document.RecoveryTarget,
		StartedAt:        startedAt,
		FinishedAt:       finishedAt,
		Status:           model.DrillStatusFailed,
		Failure:          model.NewDrillFailure(model.DrillStagePreflight, errors.New("preflight failed"), evidence),
		Evidence:         evidence,
		Artifacts:        []model.ArtifactRef{artifact},
		PolicyEvaluation: &evaluation,
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("workerIntegrationReport() error = %v", err)
	}
	return result
}

const fixtureAttemptID = "attempt-aaaaaaaaaaaaaaaaaaaaaaaa"
