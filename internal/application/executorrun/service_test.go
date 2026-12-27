package executorrun

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/inventory"
	"github.com/r314tive/pgdrill/internal/application/runadmission"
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

const (
	executionAttemptID = "attempt-aaaaaaaaaaaaaaaaaaaaaaaa"
	executionClaimID   = "claim-aaaaaaaaaaaaaaaaaaaaaaaa"
	executionPrincipal = "executor-1"
)

func TestExecuteIntegratesJournalControllerEngineAndTerminalHistory(t *testing.T) {
	fixture := newExecutionFixture(t)
	journal, err := executor.Open(
		context.Background(),
		filepath.Join(t.TempDir(), "executor"),
		executor.Config{ExecutorID: executionPrincipal},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })

	historyStore := history.DirectoryStore{Path: filepath.Join(t.TempDir(), "history")}
	terminal, err := terminalintake.New(fixture.store, historyStore)
	if err != nil {
		t.Fatal(err)
	}
	workerStarted := make(chan struct{})
	workerStopped := make(chan struct{})
	service, err := New(
		journal,
		preparerFunc(func(context.Context, attemptdispatch.Assignment) (PreparedExecution, error) {
			return preparedFunc{
				spec: fixture.spec,
				run: func(context.Context) (model.DrillResult, error) {
					return fixture.report, nil
				},
			}, nil
		}),
		fixture.dispatch,
		heartbeatFactoryFunc(func(executor.AssignmentRecord) (HeartbeatWorker, error) {
			return heartbeatWorkerFunc(func(ctx context.Context) error {
				close(workerStarted)
				<-ctx.Done()
				close(workerStopped)
				return ctx.Err()
			}), nil
		}),
		terminal,
		testServiceConfig(),
	)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.Execute(context.Background(), executionPrincipal, fixture.snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Admission.Created || result.Started.State != controllerstore.AttemptStateRunning ||
		result.Report.AttemptID != executionAttemptID || !result.Terminal.Created ||
		!result.TerminalCommitted {
		t.Fatalf("Execute() = %+v", result)
	}
	select {
	case <-workerStarted:
	default:
		t.Fatal("heartbeat worker did not start")
	}
	select {
	case <-workerStopped:
	default:
		t.Fatal("heartbeat worker did not stop")
	}

	retained, found, err := journal.Assignment(context.Background(), executionClaimID)
	if err != nil || !found || retained.AssignmentDigest != fixture.snapshot.Digest() {
		t.Fatalf("retained assignment = %+v, found=%v, err=%v", retained, found, err)
	}
	attempt, found, err := fixture.store.Attempt(context.Background(), executionAttemptID)
	if err != nil || !found || attempt.State != controllerstore.AttemptStateTerminal ||
		attempt.Terminal == nil || attempt.Terminal.ReportDigest != result.Terminal.ReportIdentity.Digest {
		t.Fatalf("terminal attempt = %+v, found=%v, err=%v", attempt, found, err)
	}
	verified, err := historyStore.Verify(context.Background())
	if err != nil || verified.Runs != 1 || verified.Attempts != 1 || verified.TerminalReports != 1 {
		t.Fatalf("history verification = %+v, err=%v", verified, err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestExecuteOrdersDurableAdmissionBeforePreparationAndStartBeforeEngine(t *testing.T) {
	rig := newExecutionRig(t)
	service := rig.service(t)

	if _, err := service.Execute(context.Background(), executionPrincipal, rig.fixture.snapshot); err != nil {
		t.Fatal(err)
	}
	want := []string{"journal", "prepare", "worker_factory", "start", "engine", "terminal"}
	if strings.Join(rig.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("call order = %v, want %v", rig.calls, want)
	}
}

func TestExecuteFailsClosedAtEachBoundary(t *testing.T) {
	tests := []struct {
		name          string
		configure     func(*executionRig)
		wantError     error
		wantText      string
		wantAlsoText  string
		wantCalls     string
		wantAdmission bool
	}{
		{
			name:      "journal failure",
			configure: func(r *executionRig) { r.journalErr = errors.New("journal unavailable") },
			wantText:  "admit executor assignment",
			wantCalls: "journal",
		},
		{
			name: "journal response mismatch",
			configure: func(r *executionRig) {
				r.admission.Assignment.InitialExpiresAt = r.admission.Assignment.InitialExpiresAt.Add(time.Second)
			},
			wantText:      "does not match admission",
			wantCalls:     "journal",
			wantAdmission: true,
		},
		{
			name: "new journal response has advanced deadline",
			configure: func(r *executionRig) {
				r.admission.Assignment.KnownExpiresAt = r.admission.Assignment.KnownExpiresAt.Add(time.Second)
			},
			wantText:      "does not match admission",
			wantCalls:     "journal",
			wantAdmission: true,
		},
		{
			name:          "preparation failure",
			configure:     func(r *executionRig) { r.prepareErr = errors.New("configuration unavailable") },
			wantText:      "prepare assigned recovery engine",
			wantCalls:     "journal,prepare",
			wantAdmission: true,
		},
		{
			name:          "nil prepared engine",
			configure:     func(r *executionRig) { r.prepared = nil },
			wantError:     ErrPreparedIntent,
			wantCalls:     "journal,prepare",
			wantAdmission: true,
		},
		{
			name: "prepared intent mismatch",
			configure: func(r *executionRig) {
				document := r.fixture.spec.Document()
				document.Cluster = "different-cluster"
				spec, err := runspec.New(document)
				if err != nil {
					t.Fatal(err)
				}
				r.prepared = preparedFunc{spec: spec, run: r.runEngine}
			},
			wantError:     ErrPreparedIntent,
			wantCalls:     "journal,prepare",
			wantAdmission: true,
		},
		{
			name:          "worker construction failure",
			configure:     func(r *executionRig) { r.workerErr = errors.New("worker unavailable") },
			wantText:      "construct assignment heartbeat worker",
			wantCalls:     "journal,prepare,worker_factory",
			wantAdmission: true,
		},
		{
			name:          "nil worker",
			configure:     func(r *executionRig) { r.worker = nil },
			wantText:      "worker is nil",
			wantCalls:     "journal,prepare,worker_factory",
			wantAdmission: true,
		},
		{
			name:          "start failure",
			configure:     func(r *executionRig) { r.startErr = errors.New("start unavailable") },
			wantText:      "commit assigned execution start",
			wantCalls:     "journal,prepare,worker_factory,start",
			wantAdmission: true,
		},
		{
			name: "start response mismatch",
			configure: func(r *executionRig) {
				r.started.State = controllerstore.AttemptStateLeased
			},
			wantText:      "controller start returned",
			wantCalls:     "journal,prepare,worker_factory,start",
			wantAdmission: true,
		},
		{
			name: "start immutable identity mismatch",
			configure: func(r *executionRig) {
				r.started.AttemptNumber++
			},
			wantText:      "controller start returned",
			wantCalls:     "journal,prepare,worker_factory,start",
			wantAdmission: true,
		},
		{
			name: "invalid engine report",
			configure: func(r *executionRig) {
				r.engineReport = model.DrillResult{}
			},
			wantError:     ErrEngineReport,
			wantCalls:     "journal,prepare,worker_factory,start,engine",
			wantAdmission: true,
		},
		{
			name: "passed engine report with engine error",
			configure: func(r *executionRig) {
				r.engineReport.Status = model.DrillStatusPassed
				r.engineErr = errors.New("engine failed after producing result")
			},
			wantError:     ErrEngineReport,
			wantText:      "engine returned an error with a passed report",
			wantAlsoText:  "run assigned recovery engine: engine failed after producing result",
			wantCalls:     "journal,prepare,worker_factory,start,engine",
			wantAdmission: true,
		},
		{
			name:          "terminal publication failure",
			configure:     func(r *executionRig) { r.terminalErr = errors.New("terminal unavailable") },
			wantText:      "publish assigned terminal report",
			wantCalls:     "journal,prepare,worker_factory,start,engine,terminal",
			wantAdmission: true,
		},
		{
			name: "terminal response mismatch",
			configure: func(r *executionRig) {
				r.terminalResult.Attempt.MutationScope = "target:sha256:" + strings.Repeat("f", 64)
			},
			wantText:      "validate assigned terminal response",
			wantCalls:     "journal,prepare,worker_factory,start,engine,terminal",
			wantAdmission: true,
		},
		{
			name: "terminal immutable identity mismatch",
			configure: func(r *executionRig) {
				r.terminalResult.Attempt.CreatedSequence++
			},
			wantText:      "validate assigned terminal response",
			wantCalls:     "journal,prepare,worker_factory,start,engine,terminal",
			wantAdmission: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			rig := newExecutionRig(t)
			test.configure(rig)
			result, err := rig.service(t).Execute(
				context.Background(), executionPrincipal, rig.fixture.snapshot,
			)
			if err == nil {
				t.Fatal("Execute() error = nil")
			}
			if test.wantError != nil && !errors.Is(err, test.wantError) {
				t.Fatalf("Execute() error = %v, want %v", err, test.wantError)
			}
			if test.wantText != "" && !strings.Contains(err.Error(), test.wantText) {
				t.Fatalf("Execute() error = %v, want text %q", err, test.wantText)
			}
			if test.wantAlsoText != "" && !strings.Contains(err.Error(), test.wantAlsoText) {
				t.Fatalf("Execute() error = %v, want additional text %q", err, test.wantAlsoText)
			}
			if got := strings.Join(rig.calls, ","); got != test.wantCalls {
				t.Fatalf("calls = %q, want %q", got, test.wantCalls)
			}
			if (result.Admission.Assignment.ClaimID != "") != test.wantAdmission {
				t.Fatalf("admission retained = %v, want %v", result.Admission.Assignment.ClaimID != "", test.wantAdmission)
			}
			if result.TerminalCommitted {
				t.Fatal("failed boundary reported a committed terminal result")
			}
		})
	}
}

func TestExecuteUnexpectedHeartbeatExitCancelsEngineAndStillPublishesReport(t *testing.T) {
	rig := newExecutionRig(t)
	heartbeatFailure := errors.New("heartbeat transport failed")
	engineFailure := errors.New("engine canceled after heartbeat failure")
	releaseWorker := make(chan struct{})
	rig.worker = heartbeatWorkerFunc(func(context.Context) error {
		<-releaseWorker
		return heartbeatFailure
	})
	rig.startHook = func() { close(releaseWorker) }
	rig.prepared = preparedFunc{spec: rig.fixture.spec, run: func(ctx context.Context) (model.DrillResult, error) {
		rig.calls = append(rig.calls, "engine")
		<-ctx.Done()
		return rig.fixture.report, engineFailure
	}}

	result, err := rig.service(t).Execute(context.Background(), executionPrincipal, rig.fixture.snapshot)
	if !errors.Is(err, ErrHeartbeatWorkerExited) || !errors.Is(err, heartbeatFailure) ||
		!errors.Is(err, engineFailure) {
		t.Fatalf("Execute() error = %v", err)
	}
	if result.Terminal.Attempt.State != controllerstore.AttemptStateTerminal ||
		!result.TerminalCommitted ||
		strings.Join(rig.calls, ",") != "journal,prepare,worker_factory,start,engine,terminal" {
		t.Fatalf("Execute() = %+v, calls=%v", result, rig.calls)
	}
}

func TestExecuteAcceptsHeartbeatExitAfterEngineWhenTerminalCommitSucceeds(t *testing.T) {
	rig := newExecutionRig(t)
	releaseWorker := make(chan struct{})
	workerExited := make(chan struct{})
	rig.worker = heartbeatWorkerFunc(func(context.Context) error {
		<-releaseWorker
		close(workerExited)
		return controllerstore.ErrAttemptState
	})
	rig.terminalHook = func(context.Context) {
		close(releaseWorker)
		<-workerExited
	}

	result, err := rig.service(t).Execute(context.Background(), executionPrincipal, rig.fixture.snapshot)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if result.Terminal.Attempt.State != controllerstore.AttemptStateTerminal ||
		!result.TerminalCommitted {
		t.Fatalf("terminal result = %+v", result.Terminal)
	}
}

func TestExecuteStopsAfterCancellationDuringPreparation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	rig := newExecutionRig(t)
	rig.prepared = preparedFunc{spec: rig.fixture.spec, run: rig.runEngine}
	rig.prepareHook = cancel

	_, err := rig.service(t).Execute(ctx, executionPrincipal, rig.fixture.snapshot)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute() error = %v, want context cancellation", err)
	}
	if got := strings.Join(rig.calls, ","); got != "journal,prepare" {
		t.Fatalf("calls = %q, want journal,prepare", got)
	}
}

func TestExecutePublishesTerminalReportWithDetachedBoundedContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	rig := newExecutionRig(t)
	rig.prepared = preparedFunc{spec: rig.fixture.spec, run: func(context.Context) (model.DrillResult, error) {
		cancel()
		return rig.fixture.report, context.Canceled
	}}
	rig.terminalHook = func(ctx context.Context) {
		if err := ctx.Err(); err != nil {
			t.Fatalf("terminal context error = %v", err)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("terminal context has no deadline")
		}
	}

	result, err := rig.service(t).Execute(ctx, executionPrincipal, rig.fixture.snapshot)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute() error = %v, want context cancellation", err)
	}
	if result.Terminal.Attempt.State != controllerstore.AttemptStateTerminal ||
		!result.TerminalCommitted {
		t.Fatalf("terminal result = %+v", result.Terminal)
	}
}

func TestExecuteReportsHeartbeatShutdownTimeout(t *testing.T) {
	rig := newExecutionRig(t)
	release := make(chan struct{})
	stopped := make(chan struct{})
	rig.worker = heartbeatWorkerFunc(func(context.Context) error {
		<-release
		close(stopped)
		return nil
	})
	service, err := New(rig, rig, rig, rig, rig, Config{
		HeartbeatShutdownTimeout: 10 * time.Millisecond,
		TerminalTimeout:          time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	result, executeErr := service.Execute(context.Background(), executionPrincipal, rig.fixture.snapshot)
	if !errors.Is(executeErr, ErrHeartbeatShutdownTimeout) {
		t.Fatalf("Execute() error = %v", executeErr)
	}
	if !result.TerminalCommitted {
		t.Fatal("terminal commit was not retained across heartbeat shutdown timeout")
	}
	close(release)
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("test heartbeat worker did not stop")
	}
}

func TestExecuteValidatesServiceInputsBeforeAdmission(t *testing.T) {
	fixture := newExecutionFixture(t)
	rig := newExecutionRigFromFixture(t, fixture)
	service := rig.service(t)

	var nilService *Service
	if _, err := nilService.Execute(context.Background(), executionPrincipal, fixture.snapshot); err == nil {
		t.Fatal("nil Service.Execute() succeeded")
	}
	var nilContext context.Context
	if _, err := service.Execute(nilContext, executionPrincipal, fixture.snapshot); err == nil {
		t.Fatal("Execute(nil context) succeeded")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.Execute(canceled, executionPrincipal, fixture.snapshot); !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute(canceled) error = %v", err)
	}
	if _, err := service.Execute(context.Background(), executionPrincipal, attemptdispatch.AssignmentSnapshot{}); err == nil {
		t.Fatal("Execute(empty snapshot) succeeded")
	}
	if _, err := service.Execute(context.Background(), "executor-2", fixture.snapshot); err == nil {
		t.Fatal("Execute(wrong principal) succeeded")
	}
	if len(rig.calls) != 0 {
		t.Fatalf("invalid input reached dependencies: %v", rig.calls)
	}
}

func TestNewValidatesDependenciesAndTimeouts(t *testing.T) {
	fixture := newExecutionFixture(t)
	rig := newExecutionRigFromFixture(t, fixture)
	valid := testServiceConfig()
	tests := []struct {
		name       string
		journal    Journal
		preparer   Preparer
		controller Controller
		heartbeats HeartbeatFactory
		terminal   Terminal
		config     Config
	}{
		{name: "journal", preparer: rig, controller: rig, heartbeats: rig, terminal: rig, config: valid},
		{name: "preparer", journal: rig, controller: rig, heartbeats: rig, terminal: rig, config: valid},
		{name: "controller", journal: rig, preparer: rig, heartbeats: rig, terminal: rig, config: valid},
		{name: "heartbeats", journal: rig, preparer: rig, controller: rig, terminal: rig, config: valid},
		{name: "terminal", journal: rig, preparer: rig, controller: rig, heartbeats: rig, config: valid},
		{name: "short shutdown", journal: rig, preparer: rig, controller: rig, heartbeats: rig, terminal: rig, config: Config{HeartbeatShutdownTimeout: time.Millisecond, TerminalTimeout: time.Second}},
		{name: "long terminal", journal: rig, preparer: rig, controller: rig, heartbeats: rig, terminal: rig, config: Config{HeartbeatShutdownTimeout: time.Second, TerminalTimeout: 6 * time.Minute}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := New(test.journal, test.preparer, test.controller, test.heartbeats, test.terminal, test.config); err == nil {
				t.Fatal("New() error = nil")
			}
		})
	}
}

type executionRig struct {
	fixture        executionFixture
	admission      executor.AdmissionResult
	prepared       PreparedExecution
	worker         HeartbeatWorker
	started        controllerstore.Attempt
	engineReport   model.DrillResult
	terminalResult terminalintake.CompleteResult

	journalErr   error
	prepareErr   error
	workerErr    error
	startErr     error
	engineErr    error
	terminalErr  error
	prepareHook  func()
	startHook    func()
	terminalHook func(context.Context)
	calls        []string
}

func newExecutionRig(t *testing.T) *executionRig {
	t.Helper()
	return newExecutionRigFromFixture(t, newExecutionFixture(t))
}

func newExecutionRigFromFixture(t *testing.T, fixture executionFixture) *executionRig {
	t.Helper()
	rig := &executionRig{fixture: fixture, engineReport: fixture.report}
	rig.admission = expectedAdmission(fixture.snapshot, fixture.assignment)
	rig.started = fixture.assignment.Attempt
	rig.started.State = controllerstore.AttemptStateRunning
	rig.started.LastEventSequence++
	rig.started.UpdatedAt = rig.started.UpdatedAt.Add(time.Nanosecond)
	rig.prepared = preparedFunc{spec: fixture.spec, run: rig.runEngine}
	rig.worker = heartbeatWorkerFunc(func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	rig.terminalResult = expectedTerminalResult(t, fixture.report, fixture.assignment)
	return rig
}

func (r *executionRig) service(t *testing.T) *Service {
	t.Helper()
	service, err := New(r, r, r, r, r, testServiceConfig())
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func (r *executionRig) AdmitAssignment(
	_ context.Context,
	_ attemptdispatch.AssignmentSnapshot,
) (executor.AdmissionResult, error) {
	r.calls = append(r.calls, "journal")
	return r.admission, r.journalErr
}

func (r *executionRig) Prepare(
	_ context.Context,
	_ attemptdispatch.Assignment,
) (PreparedExecution, error) {
	r.calls = append(r.calls, "prepare")
	if r.prepareHook != nil {
		r.prepareHook()
	}
	return r.prepared, r.prepareErr
}

func (r *executionRig) NewWorker(executor.AssignmentRecord) (HeartbeatWorker, error) {
	r.calls = append(r.calls, "worker_factory")
	return r.worker, r.workerErr
}

func (r *executionRig) Start(
	_ context.Context,
	_ string,
	_ controllerstore.LeaseProof,
) (controllerstore.Attempt, error) {
	r.calls = append(r.calls, "start")
	if r.startHook != nil {
		r.startHook()
	}
	return r.started, r.startErr
}

func (r *executionRig) runEngine(ctx context.Context) (model.DrillResult, error) {
	r.calls = append(r.calls, "engine")
	return r.engineReport, r.engineErr
}

func (r *executionRig) Complete(
	ctx context.Context,
	_ string,
	_ terminalintake.CompleteRequest,
) (terminalintake.CompleteResult, error) {
	r.calls = append(r.calls, "terminal")
	if r.terminalHook != nil {
		r.terminalHook(ctx)
	}
	return r.terminalResult, r.terminalErr
}

type preparedFunc struct {
	spec runspec.Spec
	run  func(context.Context) (model.DrillResult, error)
}

func (p preparedFunc) Spec() runspec.Spec { return p.spec }

func (p preparedFunc) Run(ctx context.Context) (model.DrillResult, error) {
	return p.run(ctx)
}

type preparerFunc func(context.Context, attemptdispatch.Assignment) (PreparedExecution, error)

func (f preparerFunc) Prepare(ctx context.Context, assignment attemptdispatch.Assignment) (PreparedExecution, error) {
	return f(ctx, assignment)
}

type heartbeatFactoryFunc func(executor.AssignmentRecord) (HeartbeatWorker, error)

func (f heartbeatFactoryFunc) NewWorker(assignment executor.AssignmentRecord) (HeartbeatWorker, error) {
	return f(assignment)
}

type heartbeatWorkerFunc func(context.Context) error

func (f heartbeatWorkerFunc) Run(ctx context.Context) error { return f(ctx) }

type executionFixture struct {
	store      *controllerstore.Store
	dispatch   *attemptdispatch.Service
	assignment attemptdispatch.Assignment
	snapshot   attemptdispatch.AssignmentSnapshot
	spec       runspec.Spec
	report     model.DrillResult
}

func newExecutionFixture(t *testing.T) executionFixture {
	t.Helper()
	fleet, err := planner.LoadFile(filepath.Join("..", "..", "planner", "testdata", "fleet.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	clearExecutionFleetRevisions(&fleet)
	return newExecutionFixtureFromFleet(t, fleet)
}

func newExecutionFixtureFromFleet(t *testing.T, fleet planner.Fleet) executionFixture {
	t.Helper()
	store, err := controllerstore.Open(context.Background(), filepath.Join(t.TempDir(), "controller"))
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
		Fleet:              fleet,
	})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planner.Build(snapshot.Fleet)
	if err != nil {
		t.Fatal(err)
	}
	admissions, err := runadmission.New(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admissions.Admit(context.Background(), runadmission.AdmitRequest{
		ExpectedInventoryGeneration: snapshot.Generation,
		ExpectedPlanDigest:          plan.Digest,
		RunID:                       plan.Runs[0].RunID,
		ActorID:                     "operator-1",
		Reason:                      "test execution",
	}); err != nil {
		t.Fatal(err)
	}
	dispatch, err := attemptdispatch.New(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dispatch.Create(context.Background(), attemptdispatch.CreateRequest{
		RunID: plan.Runs[0].RunID, AttemptID: executionAttemptID,
		ActorID: "operator-1", Reason: "test execution",
	}); err != nil {
		t.Fatal(err)
	}
	epoch, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	const streamID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if _, err := store.EnrollClaimStream(
		context.Background(), "test-operator", "test executor enrollment",
		controllerstore.ClaimStreamIdentity{
			StreamID: streamID, ExecutorID: executionPrincipal, AssignmentEpoch: epoch.EpochID,
		},
	); err != nil {
		t.Fatal(err)
	}
	claimed, err := dispatch.ClaimNext(context.Background(), attemptdispatch.ClaimRequest{
		ClaimID: executionClaimID, StreamID: streamID, Sequence: 1, ExecutorID: executionPrincipal,
		AssignmentEpoch: epoch.EpochID, LeaseDuration: 5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	assignmentSnapshot, err := attemptdispatch.SnapshotAssignment(claimed.Assignment)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := runspec.New(claimed.Assignment.Admission.Run.Spec)
	if err != nil {
		t.Fatal(err)
	}
	return executionFixture{
		store: store, dispatch: dispatch, assignment: claimed.Assignment,
		snapshot: assignmentSnapshot, spec: spec,
		report: executionReport(t, claimed.Assignment.Admission.Run, executionAttemptID),
	}
}

func expectedAdmission(
	snapshot attemptdispatch.AssignmentSnapshot,
	assignment attemptdispatch.Assignment,
) executor.AdmissionResult {
	lease := assignment.Attempt.Lease
	return executor.AdmissionResult{Created: true, Assignment: executor.AssignmentRecord{
		AssignmentDigest: snapshot.Digest(),
		ClaimID:          lease.ClaimID, AttemptID: assignment.Attempt.AttemptID,
		RunID: assignment.Attempt.RunID, SpecDigest: assignment.Attempt.SpecDigest,
		MutationScope: assignment.Attempt.MutationScope, LeaseID: lease.LeaseID,
		HolderID: lease.HolderID, LeaseGeneration: lease.Generation,
		FencingToken: lease.FencingToken, IssuedAt: lease.IssuedAt,
		InitialExpiresAt: lease.ExpiresAt, KnownExpiresAt: lease.ExpiresAt,
		AdmittedAt: lease.IssuedAt, Snapshot: snapshot,
	}}
}

func expectedTerminalResult(
	t *testing.T,
	produced model.DrillResult,
	assignment attemptdispatch.Assignment,
) terminalintake.CompleteResult {
	t.Helper()
	identity, err := report.IdentifyProduced(produced)
	if err != nil {
		t.Fatal(err)
	}
	attempt := assignment.Attempt
	attempt.State = controllerstore.AttemptStateTerminal
	attempt.LastEventSequence += 2
	attempt.UpdatedAt = assignment.Attempt.UpdatedAt.Add(2 * time.Nanosecond)
	attempt.Lease = nil
	attempt.Terminal = &controllerstore.AttemptTerminalRecord{
		Status: string(produced.Status), ReportDigest: identity.Digest,
		OccurredAt: attempt.UpdatedAt,
	}
	return terminalintake.CompleteResult{Attempt: attempt, ReportIdentity: identity, Created: true}
}

func executionReport(t *testing.T, run planner.PlannedRun, attemptID string) model.DrillResult {
	t.Helper()
	spec, err := runspec.New(run.Spec)
	if err != nil {
		t.Fatal(err)
	}
	canonical := spec.Document()
	startedAt := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	finishedAt := startedAt.Add(time.Minute)
	evaluation, err := policy.Evaluate(canonical.Policy, canonical.RecoveryTarget, policy.Facts{
		StartedAt: startedAt, EvaluatedAt: finishedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := model.NewArtifactMetadata(
		"application/json", model.ArtifactRetentionHistory, model.ArtifactRedactionRedacted,
	)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := model.NewArtifactRef(
		"sha256:"+strings.Repeat("a", 64), "artifacts/preflight.json", 128, metadata,
	)
	if err != nil {
		t.Fatal(err)
	}
	evidence := []model.EvidenceRecord{{
		ID: "preflight:environment", Kind: model.EvidenceFile, Source: "preflight",
		CollectedAt: startedAt.Add(10 * time.Second), ArtifactIDs: []string{artifact.ID},
	}}
	result := model.DrillResult{
		SchemaVersion: model.CurrentReportSchemaVersion, PGDrillVersion: "v0.3.0-test",
		ID: run.RunID, AttemptID: attemptID, SpecDigest: run.SpecDigest, Spec: &canonical,
		Cluster: canonical.Cluster, Provider: canonical.Source.Provider,
		Target: canonical.Target.Spec, RecoveryTarget: canonical.RecoveryTarget,
		StartedAt: startedAt, FinishedAt: finishedAt, Status: model.DrillStatusFailed,
		Failure:  model.NewDrillFailure(model.DrillStagePreflight, errors.New("preflight failed"), evidence),
		Evidence: evidence, Artifacts: []model.ArtifactRef{artifact}, PolicyEvaluation: &evaluation,
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("executionReport() error = %v", err)
	}
	return result
}

func clearExecutionFleetRevisions(fleet *planner.Fleet) {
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

func testServiceConfig() Config {
	return Config{HeartbeatShutdownTimeout: time.Second, TerminalTimeout: time.Second}
}
