package executorsupervisor

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/executor"
)

func TestSupervisorStartsEveryWorkerAfterActivationAndReleasesOnCancellation(t *testing.T) {
	journal := newFakeJournal(testAssignments("a", "b"))
	started := make(chan string, 2)
	factory := &fakeFactory{build: func(assignment executor.StartupAssignment) (Worker, error) {
		claimID := assignment.Assignment.ClaimID
		return workerFunc(func(ctx context.Context) error {
			if !journal.isActivated() {
				t.Errorf("worker %s started before durable activation", claimID)
			}
			started <- claimID
			<-ctx.Done()
			return ctx.Err()
		}), nil
	}}
	supervisor := newTestSupervisor(t, journal, factory, 4)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- supervisor.Run(ctx, testReadySession()) }()
	for range 2 {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("worker did not start")
		}
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
	if !journal.wasReleased() || factory.calls() != 2 {
		t.Fatalf("released=%v factory_calls=%d", journal.wasReleased(), factory.calls())
	}
}

func TestSupervisorCancelsPeersAndReturnsTypedWorkerFailures(t *testing.T) {
	journal := newFakeJournal(testAssignments("b", "a"))
	wantA := errors.New("failure-a")
	wantB := errors.New("failure-b")
	factory := &fakeFactory{build: func(assignment executor.StartupAssignment) (Worker, error) {
		switch assignment.Assignment.ClaimID {
		case testClaimID("a"):
			return workerFunc(func(context.Context) error { return wantA }), nil
		default:
			return workerFunc(func(ctx context.Context) error {
				<-ctx.Done()
				return wantB
			}), nil
		}
	}}
	err := newTestSupervisor(t, journal, factory, 4).Run(context.Background(), testReadySession())
	if !errors.Is(err, wantA) || !errors.Is(err, wantB) {
		t.Fatalf("Run() error = %v, want both worker failures", err)
	}
	var failure *WorkerFailure
	if !errors.As(err, &failure) || failure.ClaimID != testClaimID("a") || failure.Unwrap() == nil {
		t.Fatalf("Run() typed failure = %+v", failure)
	}
	if !journal.wasReleased() {
		t.Fatal("worker failure did not release session")
	}
}

func TestSupervisorDoesNotReportGracefulPeerShutdownAsFailure(t *testing.T) {
	journal := newFakeJournal(testAssignments("a", "b"))
	want := errors.New("worker failure")
	factory := &fakeFactory{build: func(assignment executor.StartupAssignment) (Worker, error) {
		if assignment.Assignment.ClaimID == testClaimID("a") {
			return workerFunc(func(context.Context) error { return want }), nil
		}
		return workerFunc(func(ctx context.Context) error {
			<-ctx.Done()
			return nil
		}), nil
	}}
	err := newTestSupervisor(t, journal, factory, 2).Run(context.Background(), testReadySession())
	if !errors.Is(err, want) {
		t.Fatalf("Run() error = %v, want worker failure", err)
	}
	if errors.Is(err, ErrWorkerExited) {
		t.Fatalf("Run() reported graceful peer shutdown as failure: %v", err)
	}
	if !journal.wasReleased() {
		t.Fatal("worker failure did not release session")
	}
}

func TestSupervisorTreatsNilWorkerReturnAsFailure(t *testing.T) {
	journal := newFakeJournal(testAssignments("a"))
	factory := &fakeFactory{build: func(executor.StartupAssignment) (Worker, error) {
		return workerFunc(func(context.Context) error { return nil }), nil
	}}
	err := newTestSupervisor(t, journal, factory, 1).Run(context.Background(), testReadySession())
	if !errors.Is(err, ErrWorkerExited) || !journal.wasReleased() {
		t.Fatalf("Run() error = %v, released=%v", err, journal.wasReleased())
	}
	var nilFailure *WorkerFailure
	if nilFailure.Error() == "" || nilFailure.Unwrap() != nil {
		t.Fatalf("nil WorkerFailure methods are invalid")
	}
	if (&WorkerFailure{ClaimID: testClaimID("a"), Cause: ErrWorkerExited}).Error() == "" {
		t.Fatal("WorkerFailure.Error() is empty")
	}
}

func TestSupervisorAllowsCompletingWorkerAndKeepsContinuousPeerRunning(t *testing.T) {
	journal := newFakeJournal(testAssignments("a", "b"))
	completed := make(chan struct{})
	continuousStarted := make(chan struct{})
	continuousCanceled := make(chan struct{})
	factory := &fakeFactory{
		exitPolicy: func(assignment executor.StartupAssignment) ExitPolicy {
			if assignment.Assignment.ClaimID == testClaimID("a") {
				return ExitPolicyCompleting
			}
			return ExitPolicyContinuous
		},
		build: func(assignment executor.StartupAssignment) (Worker, error) {
			if assignment.Assignment.ClaimID == testClaimID("a") {
				return workerFunc(func(context.Context) error {
					close(completed)
					return nil
				}), nil
			}
			return workerFunc(func(ctx context.Context) error {
				close(continuousStarted)
				<-ctx.Done()
				close(continuousCanceled)
				return ctx.Err()
			}), nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	supervisor := newTestSupervisor(t, journal, factory, 2)
	result := make(chan error, 1)
	go func() {
		result <- supervisor.Run(ctx, testReadySession())
	}()
	for name, signal := range map[string]<-chan struct{}{
		"completing worker": completed,
		"continuous worker": continuousStarted,
	} {
		select {
		case <-signal:
		case <-time.After(time.Second):
			t.Fatalf("%s did not run", name)
		}
	}
	select {
	case err := <-result:
		t.Fatalf("supervisor returned after expected completion: %v", err)
	case <-continuousCanceled:
		t.Fatal("expected completion canceled continuous peer")
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
	if !journal.wasReleased() {
		t.Fatal("canceled mixed worker session was not released")
	}
}

func TestSupervisorReturnsAfterAllCompletingWorkersFinish(t *testing.T) {
	journal := newFakeJournal(testAssignments("a", "b"))
	factory := &fakeFactory{
		exitPolicy: func(executor.StartupAssignment) ExitPolicy { return ExitPolicyCompleting },
		build: func(executor.StartupAssignment) (Worker, error) {
			return workerFunc(func(context.Context) error { return nil }), nil
		},
	}
	if err := newTestSupervisor(t, journal, factory, 2).Run(
		context.Background(), testReadySession(),
	); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if !journal.isActivated() || !journal.wasReleased() {
		t.Fatalf("activated=%v released=%v", journal.isActivated(), journal.wasReleased())
	}
}

func TestSupervisorCompletingWorkerFailureCancelsPeers(t *testing.T) {
	journal := newFakeJournal(testAssignments("a", "b"))
	want := errors.New("assigned execution failed")
	factory := &fakeFactory{
		exitPolicy: func(assignment executor.StartupAssignment) ExitPolicy {
			if assignment.Assignment.ClaimID == testClaimID("a") {
				return ExitPolicyCompleting
			}
			return ExitPolicyContinuous
		},
		build: func(assignment executor.StartupAssignment) (Worker, error) {
			if assignment.Assignment.ClaimID == testClaimID("a") {
				return workerFunc(func(context.Context) error { return want }), nil
			}
			return workerFunc(func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			}), nil
		},
	}
	err := newTestSupervisor(t, journal, factory, 2).Run(context.Background(), testReadySession())
	if !errors.Is(err, want) || errors.Is(err, ErrWorkerExited) {
		t.Fatalf("Run() error = %v", err)
	}
	if !journal.wasReleased() {
		t.Fatal("completing worker failure did not release session")
	}
}

func TestSupervisorRetainsIndependentWorkerFailureDuringParentCancellation(t *testing.T) {
	journal := newFakeJournal(testAssignments("a"))
	started := make(chan struct{})
	want := errors.New("shutdown failure")
	factory := &fakeFactory{build: func(executor.StartupAssignment) (Worker, error) {
		return workerFunc(func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return fmt.Errorf("worker shutdown: %w", errors.Join(ctx.Err(), want))
		}), nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	supervisor := newTestSupervisor(t, journal, factory, 1)
	result := make(chan error, 1)
	go func() {
		result <- supervisor.Run(ctx, testReadySession())
	}()
	<-started
	cancel()
	err := <-result
	if !errors.Is(err, context.Canceled) || !errors.Is(err, want) {
		t.Fatalf("Run() error = %v, want cancellation and worker failure", err)
	}
	if !journal.wasReleased() {
		t.Fatal("canceled worker session was not released")
	}
}

func TestSupervisorRetainsOwnershipWhenWorkerReportsUnstoppedChild(t *testing.T) {
	for _, parentCanceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("parentCanceled=%v", parentCanceled), func(t *testing.T) {
			journal := newFakeJournal(testAssignments("a", "b"))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			peerStopped := make(chan struct{})
			factory := &fakeFactory{
				exitPolicy: func(executor.StartupAssignment) ExitPolicy { return ExitPolicyCompleting },
				build: func(assignment executor.StartupAssignment) (Worker, error) {
					return workerFunc(func(workerCtx context.Context) error {
						if assignment.Assignment.ClaimID == testClaimID("a") {
							if parentCanceled {
								cancel()
							}
							return errors.Join(workerCtx.Err(), ErrWorkerShutdownTimeout)
						}
						<-workerCtx.Done()
						close(peerStopped)
						return workerCtx.Err()
					}), nil
				},
			}
			err := newTestSupervisor(t, journal, factory, 2).Run(ctx, testReadySession())
			if !errors.Is(err, ErrWorkerShutdownTimeout) || journal.wasReleased() {
				t.Fatalf("unproven shutdown: err=%v released=%v", err, journal.wasReleased())
			}
			select {
			case <-peerStopped:
			default:
				t.Fatal("supervisor did not wait for the cooperative peer")
			}
		})
	}
}

func TestWorkerCancellationRequiresEveryCauseToBeCancellation(t *testing.T) {
	failure := errors.New("storage failed")
	for _, test := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"canceled", context.Canceled, true},
		{"deadline", context.DeadlineExceeded, true},
		{"wrapped canceled", fmt.Errorf("stop: %w", context.Canceled), true},
		{"joined cancellation", errors.Join(context.Canceled, context.DeadlineExceeded), true},
		{"failure", failure, false},
		{"mixed", errors.Join(context.Canceled, failure), false},
		{"nested mixed", fmt.Errorf("stop: %w", errors.Join(context.DeadlineExceeded, fmt.Errorf("flush: %w", failure))), false},
		{"timeout with cancellation", errors.Join(context.Canceled, ErrWorkerShutdownTimeout), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := isWorkerCancellation(test.err); got != test.want {
				t.Fatalf("isWorkerCancellation() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestSupervisorActivatesAndReleasesEmptySession(t *testing.T) {
	journal := newFakeJournal(nil)
	factory := &fakeFactory{build: func(executor.StartupAssignment) (Worker, error) {
		t.Fatal("factory called for empty session")
		return nil, nil
	}}
	if err := newTestSupervisor(t, journal, factory, 1).Run(context.Background(), testReadySession()); err != nil {
		t.Fatal(err)
	}
	if !journal.isActivated() || !journal.wasReleased() {
		t.Fatalf("activated=%v released=%v", journal.isActivated(), journal.wasReleased())
	}
}

func TestSupervisorFailsBeforeActivationOnDiscoveryOrConstructionError(t *testing.T) {
	want := errors.New("injected failure")
	tests := []struct {
		name    string
		journal *fakeJournal
		factory *fakeFactory
		limit   int
		wantErr error
	}{
		{
			name: "discovery",
			journal: func() *fakeJournal {
				value := newFakeJournal(nil)
				value.pageErr = want
				return value
			}(),
			factory: successfulFactory(), limit: 1, wantErr: want,
		},
		{
			name:    "capacity",
			journal: newFakeJournal(testAssignments("a", "b")),
			factory: successfulFactory(), limit: 1, wantErr: ErrWorkerCapacity,
		},
		{
			name:    "duplicate",
			journal: newFakeJournal(testAssignments("a", "a")),
			factory: successfulFactory(), limit: 2,
		},
		{
			name: "invalid",
			journal: func() *fakeJournal {
				assignments := testAssignments("a")
				assignments[0].Disposition = executor.StartupDispositionInactive
				return newFakeJournal(assignments)
			}(),
			factory: successfulFactory(), limit: 1,
		},
		{
			name: "no progress",
			journal: func() *fakeJournal {
				value := newFakeJournal(nil)
				value.complete = false
				return value
			}(),
			factory: successfulFactory(), limit: 1,
		},
		{
			name: "oversized page",
			journal: func() *fakeJournal {
				value := newFakeJournal(nil)
				value.pages = []executor.StartupPage{{
					Assignments: testAssignments("a", "b", "c"),
					Complete:    true,
				}}
				return value
			}(),
			factory: successfulFactory(), limit: 3,
		},
		{
			name:    "factory error",
			journal: newFakeJournal(testAssignments("a")),
			factory: &fakeFactory{build: func(executor.StartupAssignment) (Worker, error) {
				return nil, want
			}},
			limit: 1, wantErr: want,
		},
		{
			name:    "nil worker",
			journal: newFakeJournal(testAssignments("a")),
			factory: &fakeFactory{build: func(executor.StartupAssignment) (Worker, error) {
				return nil, nil
			}},
			limit: 1,
		},
		{
			name:    "invalid exit policy",
			journal: newFakeJournal(testAssignments("a")),
			factory: &fakeFactory{
				exitPolicy: func(executor.StartupAssignment) ExitPolicy { return ExitPolicy("invalid") },
				build: func(executor.StartupAssignment) (Worker, error) {
					return workerFunc(func(context.Context) error { return nil }), nil
				},
			},
			limit: 1,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := newTestSupervisor(t, test.journal, test.factory, test.limit).
				Run(context.Background(), testReadySession())
			if test.wantErr != nil && !errors.Is(err, test.wantErr) {
				t.Fatalf("Run() error = %v, want %v", err, test.wantErr)
			}
			if test.wantErr == nil && err == nil {
				t.Fatal("Run() unexpectedly succeeded")
			}
			if test.journal.isActivated() {
				t.Fatal("failure before activation activated session")
			}
		})
	}
}

func TestSupervisorPropagatesActivationAndReleaseFailures(t *testing.T) {
	wantActivate := errors.New("activation failure")
	activationJournal := newFakeJournal(testAssignments("a"))
	activationJournal.activateErr = wantActivate
	started := false
	factory := &fakeFactory{build: func(executor.StartupAssignment) (Worker, error) {
		return workerFunc(func(context.Context) error { started = true; return nil }), nil
	}}
	if err := newTestSupervisor(t, activationJournal, factory, 1).
		Run(context.Background(), testReadySession()); !errors.Is(err, wantActivate) {
		t.Fatalf("activation Run() error = %v", err)
	}
	if started || activationJournal.wasReleased() {
		t.Fatalf("started=%v released=%v", started, activationJournal.wasReleased())
	}

	wantRelease := errors.New("release failure")
	releaseJournal := newFakeJournal(nil)
	releaseJournal.releaseErr = wantRelease
	err := newTestSupervisor(t, releaseJournal, successfulFactory(), 1).
		Run(context.Background(), testReadySession())
	if !errors.Is(err, ErrSessionRelease) || !errors.Is(err, wantRelease) {
		t.Fatalf("release Run() error = %v", err)
	}
}

func TestSupervisorLeavesSessionActiveWhenWorkerIgnoresCancellation(t *testing.T) {
	journal := newFakeJournal(testAssignments("a"))
	started := make(chan struct{})
	unblock := make(chan struct{})
	factory := &fakeFactory{build: func(executor.StartupAssignment) (Worker, error) {
		return workerFunc(func(ctx context.Context) error {
			close(started)
			<-unblock
			return ctx.Err()
		}), nil
	}}
	supervisor, err := New(journal, factory, Config{
		PageLimit: 1, MaxWorkers: 1,
		ShutdownTimeout: minSupervisorTimeout,
		ReleaseTimeout:  minSupervisorTimeout,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- supervisor.Run(ctx, testReadySession()) }()
	<-started
	cancel()
	if err := <-result; !errors.Is(err, ErrWorkerShutdownTimeout) {
		t.Fatalf("Run() error = %v, want ErrWorkerShutdownTimeout", err)
	}
	if journal.wasReleased() {
		t.Fatal("shutdown timeout released active session")
	}
	close(unblock)
}

func TestSupervisorRejectsConcurrentRun(t *testing.T) {
	journal := newFakeJournal(testAssignments("a"))
	started := make(chan struct{})
	factory := &fakeFactory{build: func(executor.StartupAssignment) (Worker, error) {
		return workerFunc(func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		}), nil
	}}
	supervisor := newTestSupervisor(t, journal, factory, 1)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- supervisor.Run(ctx, testReadySession()) }()
	<-started
	if err := supervisor.Run(context.Background(), testReadySession()); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("concurrent Run() error = %v, want ErrAlreadyRunning", err)
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("first Run() error = %v", err)
	}
}

func TestSupervisorPaginatesAndRechecksCancellationBeforeActivation(t *testing.T) {
	journal := newFakeJournal(nil)
	journal.pages = []executor.StartupPage{
		{Assignments: testAssignments("a")},
		{Assignments: testAssignments("b"), Complete: true},
	}
	factory := &fakeFactory{build: func(executor.StartupAssignment) (Worker, error) {
		return workerFunc(func(context.Context) error { return nil }), nil
	}}
	err := newTestSupervisor(t, journal, factory, 2).Run(context.Background(), testReadySession())
	if !errors.Is(err, ErrWorkerExited) || factory.calls() != 2 || !journal.wasReleased() {
		t.Fatalf("paginated Run() error=%v factory=%d released=%v", err, factory.calls(), journal.wasReleased())
	}

	canceledJournal := newFakeJournal(testAssignments("a"))
	ctx, cancel := context.WithCancel(context.Background())
	cancelingFactory := &fakeFactory{build: func(executor.StartupAssignment) (Worker, error) {
		cancel()
		return workerFunc(func(context.Context) error { return nil }), nil
	}}
	err = newTestSupervisor(t, canceledJournal, cancelingFactory, 1).Run(ctx, testReadySession())
	if !errors.Is(err, context.Canceled) || canceledJournal.isActivated() {
		t.Fatalf("canceled-before-activation Run() error=%v activated=%v", err, canceledJournal.isActivated())
	}
}

func TestSupervisorRejectsSpontaneousContextCancellationAsWorkerExit(t *testing.T) {
	journal := newFakeJournal(testAssignments("a"))
	factory := &fakeFactory{build: func(executor.StartupAssignment) (Worker, error) {
		return workerFunc(func(context.Context) error { return context.Canceled }), nil
	}}
	err := newTestSupervisor(t, journal, factory, 1).Run(context.Background(), testReadySession())
	if !errors.Is(err, ErrWorkerExited) || !journal.wasReleased() {
		t.Fatalf("Run() error=%v released=%v", err, journal.wasReleased())
	}
	var failure *WorkerFailure
	if !errors.As(err, &failure) || failure.ClaimID != testClaimID("a") {
		t.Fatalf("Run() typed failure = %+v", failure)
	}
}

func TestSupervisorValidatesConstructionAndRunInputs(t *testing.T) {
	journal := newFakeJournal(nil)
	factory := successfulFactory()
	valid := testConfig(1)
	if _, err := New(nil, factory, valid); err == nil {
		t.Fatal("New(nil journal) succeeded")
	}
	if _, err := New(journal, nil, valid); err == nil {
		t.Fatal("New(nil factory) succeeded")
	}
	invalid := []Config{
		{PageLimit: 0, MaxWorkers: 1, ShutdownTimeout: minSupervisorTimeout, ReleaseTimeout: minSupervisorTimeout},
		{PageLimit: executor.MaxStartupPageLimit + 1, MaxWorkers: 1, ShutdownTimeout: minSupervisorTimeout, ReleaseTimeout: minSupervisorTimeout},
		{PageLimit: 1, MaxWorkers: 0, ShutdownTimeout: minSupervisorTimeout, ReleaseTimeout: minSupervisorTimeout},
		{PageLimit: 1, MaxWorkers: maxSupervisorWorkers + 1, ShutdownTimeout: minSupervisorTimeout, ReleaseTimeout: minSupervisorTimeout},
		{PageLimit: 1, MaxWorkers: 1, ShutdownTimeout: 0, ReleaseTimeout: minSupervisorTimeout},
		{PageLimit: 1, MaxWorkers: 1, ShutdownTimeout: maxSupervisorTimeout + time.Second, ReleaseTimeout: minSupervisorTimeout},
		{PageLimit: 1, MaxWorkers: 1, ShutdownTimeout: minSupervisorTimeout, ReleaseTimeout: 0},
		{PageLimit: 1, MaxWorkers: 1, ShutdownTimeout: minSupervisorTimeout, ReleaseTimeout: maxSupervisorTimeout + time.Second},
	}
	for _, config := range invalid {
		if _, err := New(journal, factory, config); err == nil {
			t.Fatalf("New(%+v) succeeded", config)
		}
	}
	supervisor := newTestSupervisor(t, journal, factory, 1)
	var nilContext context.Context
	if err := supervisor.Run(nilContext, testReadySession()); err == nil {
		t.Fatal("Run(nil) succeeded")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := supervisor.Run(ctx, testReadySession()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run(canceled) error = %v", err)
	}
	invalidSession := testReadySession()
	invalidSession.Phase = executor.StartupPhaseReconciling
	if err := supervisor.Run(context.Background(), invalidSession); err == nil {
		t.Fatal("Run(non-ready) succeeded")
	}
	var nilSupervisor *Supervisor
	if err := nilSupervisor.Run(context.Background(), testReadySession()); err == nil {
		t.Fatal("nil Supervisor.Run() succeeded")
	}
}

type workerFunc func(context.Context) error

func (function workerFunc) Run(ctx context.Context) error { return function(ctx) }

type fakeFactory struct {
	mu         sync.Mutex
	build      func(executor.StartupAssignment) (Worker, error)
	exitPolicy func(executor.StartupAssignment) ExitPolicy
	count      int
}

func (f *fakeFactory) NewWorker(assignment executor.StartupAssignment) (WorkerPlan, error) {
	f.mu.Lock()
	f.count++
	f.mu.Unlock()
	worker, err := f.build(assignment)
	if err != nil {
		return WorkerPlan{}, err
	}
	policy := ExitPolicyContinuous
	if f.exitPolicy != nil {
		policy = f.exitPolicy(assignment)
	}
	return WorkerPlan{Worker: worker, ExitPolicy: policy}, nil
}

func (f *fakeFactory) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.count
}

type fakeJournal struct {
	mu          sync.Mutex
	assignments []executor.StartupAssignment
	pages       []executor.StartupPage
	pageIndex   int
	complete    bool
	pageErr     error
	activateErr error
	releaseErr  error
	activated   bool
	released    bool
}

func newFakeJournal(assignments []executor.StartupAssignment) *fakeJournal {
	return &fakeJournal{assignments: assignments, complete: true}
}

func (j *fakeJournal) StartupAssignments(
	context.Context,
	executor.StartupSession,
	executor.StartupDisposition,
	executor.StartupCursor,
	int,
) (executor.StartupPage, error) {
	if j.pageErr != nil {
		return executor.StartupPage{}, j.pageErr
	}
	if j.pageIndex < len(j.pages) {
		page := j.pages[j.pageIndex]
		j.pageIndex++
		return page, nil
	}
	return executor.StartupPage{Assignments: j.assignments, Complete: j.complete}, nil
}

func (j *fakeJournal) ActivateStartupSession(
	_ context.Context,
	session executor.StartupSession,
) (executor.StartupSession, error) {
	if j.activateErr != nil {
		return executor.StartupSession{}, j.activateErr
	}
	j.mu.Lock()
	j.activated = true
	j.mu.Unlock()
	session.Phase = executor.StartupPhaseSupervising
	return session, nil
}

func (j *fakeJournal) ReleaseStartupSession(
	context.Context,
	executor.StartupSession,
) error {
	if j.releaseErr != nil {
		return j.releaseErr
	}
	j.mu.Lock()
	j.released = true
	j.mu.Unlock()
	return nil
}

func (j *fakeJournal) isActivated() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.activated
}

func (j *fakeJournal) wasReleased() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.released
}

func successfulFactory() *fakeFactory {
	return &fakeFactory{build: func(executor.StartupAssignment) (Worker, error) {
		return workerFunc(func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}), nil
	}}
}

func newTestSupervisor(
	t *testing.T,
	journal Journal,
	factory Factory,
	maxWorkers int,
) *Supervisor {
	t.Helper()
	supervisor, err := New(journal, factory, testConfig(maxWorkers))
	if err != nil {
		t.Fatal(err)
	}
	return supervisor
}

func testConfig(maxWorkers int) Config {
	return Config{
		PageLimit: 2, MaxWorkers: maxWorkers,
		ShutdownTimeout: time.Second, ReleaseTimeout: time.Second,
	}
}

func testReadySession() executor.StartupSession {
	return executor.StartupSession{Phase: executor.StartupPhaseReady}
}

func testAssignments(identities ...string) []executor.StartupAssignment {
	result := make([]executor.StartupAssignment, 0, len(identities))
	for _, identity := range identities {
		result = append(result, executor.StartupAssignment{
			Assignment:  executor.AssignmentRecord{ClaimID: testClaimID(identity)},
			Disposition: executor.StartupDispositionActive,
		})
	}
	return result
}

func testClaimID(identity string) string {
	value := ""
	for range 24 {
		value += identity
	}
	return "claim-" + value
}
