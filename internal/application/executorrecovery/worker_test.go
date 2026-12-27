package executorrecovery

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

func TestWorkerCompletesOnlyForDurableFinalActions(t *testing.T) {
	fixture := newRecoveryFixture(t)
	for _, result := range []Result{
		terminalCycleResult(t, fixture),
		{Action: ActionReconciliationRequired, Attempt: reconciliationAttempt(fixture.running)},
		{Action: ActionAuthorityChanged, Attempt: queuedAttempt(fixture.running)},
	} {
		t.Run(string(result.Action), func(t *testing.T) {
			cycle := &cycleStub{steps: []cycleStep{{result: result}}}
			worker := mustRecoveryWorker(t, fixture.startup, cycle, func(error) bool { return false })
			if err := worker.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			if cycle.calls != 1 {
				t.Fatalf("cycle calls = %d, want 1", cycle.calls)
			}
		})
	}
}

func TestWorkerPollsAwaitingExpiryThenCompletes(t *testing.T) {
	fixture := newRecoveryFixture(t)
	cycle := &cycleStub{steps: []cycleStep{
		{result: Result{Action: ActionAwaitingExpiry, Attempt: fixture.running}},
		{result: Result{Action: ActionReconciliationRequired, Attempt: reconciliationAttempt(fixture.running)}},
	}}
	waits := []time.Duration{}
	worker, err := newWorker(
		recoveryPrincipal,
		fixture.startup,
		cycle,
		func(error) bool { return false },
		validWorkerConfig(),
		func(_ context.Context, delay time.Duration) error {
			waits = append(waits, delay)
			return nil
		},
		func(time.Duration) time.Duration { return 0 },
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(waits) != 1 || waits[0] != validWorkerConfig().PollInterval {
		t.Fatalf("waits = %v", waits)
	}
}

func TestWorkerKeepsDurableFinalOutcomeWhenContextIsCanceled(t *testing.T) {
	fixture := newRecoveryFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cycle := cycleFunc(func(
		context.Context,
		string,
		executor.StartupAssignment,
	) (Result, error) {
		cancel()
		return terminalCycleResult(t, fixture), nil
	})
	worker := mustRecoveryWorker(t, fixture.startup, cycle, func(error) bool { return false })

	if err := worker.Run(ctx); err != nil {
		t.Fatalf("Run() error = %v after durable terminal outcome", err)
	}
}

func TestWorkerRetriesExplicitlyClassifiedFailuresWithBoundedBackoff(t *testing.T) {
	fixture := newRecoveryFixture(t)
	want := errors.New("temporary controller failure")
	cycle := &cycleStub{steps: []cycleStep{
		{err: want},
		{err: want},
		{result: terminalCycleResult(t, fixture)},
	}}
	waits := []time.Duration{}
	worker, err := newWorker(
		recoveryPrincipal,
		fixture.startup,
		cycle,
		func(err error) bool { return errors.Is(err, want) },
		validWorkerConfig(),
		func(_ context.Context, delay time.Duration) error {
			waits = append(waits, delay)
			return nil
		},
		func(time.Duration) time.Duration { return 0 },
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(waits) != 2 || waits[0] != 50*time.Millisecond || waits[1] != 100*time.Millisecond {
		t.Fatalf("retry waits = %v", waits)
	}
}

func TestWorkerReportsNonRetryableAndPersistentFailures(t *testing.T) {
	fixture := newRecoveryFixture(t)
	want := errors.New("controller unavailable")
	tests := []struct {
		name   string
		retry  RetryClassifier
		config WorkerConfig
		kind   error
		calls  int
	}{
		{
			name: "non-retryable", retry: func(error) bool { return false },
			config: validWorkerConfig(), kind: ErrWorkerNonRetryable, calls: 1,
		},
		{
			name: "persistent", retry: func(error) bool { return true },
			config: WorkerConfig{
				PollInterval: 100 * time.Millisecond, InitialRetryDelay: 100 * time.Millisecond,
				MaxRetryDelay: 200 * time.Millisecond, MaxConsecutiveFailures: 2,
			},
			kind: ErrWorkerPersistent, calls: 2,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cycle := &cycleStub{steps: []cycleStep{{err: want}}}
			worker, err := newWorker(
				recoveryPrincipal, fixture.startup, cycle, test.retry, test.config,
				func(context.Context, time.Duration) error { return nil },
				func(time.Duration) time.Duration { return 0 },
			)
			if err != nil {
				t.Fatal(err)
			}
			err = worker.Run(context.Background())
			if !errors.Is(err, test.kind) || !errors.Is(err, want) {
				t.Fatalf("Run() error = %v, want %v and cause", err, test.kind)
			}
			var failure *WorkerFailure
			if !errors.As(err, &failure) || failure.ClaimID != recoveryClaimID ||
				failure.ConsecutiveFailures != test.calls || failure.Error() == "" {
				t.Fatalf("worker failure = %+v", failure)
			}
			if cycle.calls != test.calls {
				t.Fatalf("cycle calls = %d, want %d", cycle.calls, test.calls)
			}
		})
	}
}

func TestWorkerRejectsCycleAndTimingContractViolations(t *testing.T) {
	fixture := newRecoveryFixture(t)
	waitErr := errors.New("wait failed")
	tests := []struct {
		name   string
		steps  []cycleStep
		retry  RetryClassifier
		wait   waitFunc
		jitter jitterFunc
		want   error
	}{
		{
			name: "unknown action", steps: []cycleStep{{result: Result{Action: "unknown"}}},
			retry:  func(error) bool { return false },
			wait:   func(context.Context, time.Duration) error { return nil },
			jitter: func(time.Duration) time.Duration { return 0 }, want: ErrWorkerCycleContract,
		},
		{
			name: "invalid jitter", steps: []cycleStep{{err: errors.New("retry")}},
			retry:  func(error) bool { return true },
			wait:   func(context.Context, time.Duration) error { return nil },
			jitter: func(upper time.Duration) time.Duration { return upper },
		},
		{
			name: "poll wait failure", steps: []cycleStep{{
				result: Result{Action: ActionAwaitingExpiry, Attempt: fixture.running},
			}},
			retry:  func(error) bool { return false },
			wait:   func(context.Context, time.Duration) error { return waitErr },
			jitter: func(time.Duration) time.Duration { return 0 }, want: waitErr,
		},
		{
			name: "retry wait failure", steps: []cycleStep{{err: errors.New("retry")}},
			retry:  func(error) bool { return true },
			wait:   func(context.Context, time.Duration) error { return waitErr },
			jitter: func(time.Duration) time.Duration { return 0 }, want: waitErr,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			worker, err := newWorker(
				recoveryPrincipal, fixture.startup, &cycleStub{steps: test.steps},
				test.retry, validWorkerConfig(), test.wait, test.jitter,
			)
			if err != nil {
				t.Fatal(err)
			}
			err = worker.Run(context.Background())
			if err == nil {
				t.Fatal("Run() succeeded")
			}
			if test.want != nil && !errors.Is(err, test.want) {
				t.Fatalf("Run() error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestWorkerCancellationAndSingleRunOwnership(t *testing.T) {
	fixture := newRecoveryFixture(t)
	started := make(chan struct{})
	var once sync.Once
	cycle := cycleFunc(func(ctx context.Context, _ string, _ executor.StartupAssignment) (Result, error) {
		once.Do(func() { close(started) })
		<-ctx.Done()
		return Result{}, ctx.Err()
	})
	worker := mustRecoveryWorker(t, fixture.startup, cycle, func(error) bool { return true })
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- worker.Run(ctx) }()
	<-started
	if err := worker.Run(context.Background()); !errors.Is(err, ErrWorkerAlreadyRunning) {
		t.Fatalf("concurrent Run() error = %v", err)
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Run() error = %v", err)
	}
}

func TestWorkerFactoryAndInputValidation(t *testing.T) {
	fixture := newRecoveryFixture(t)
	cycle := &cycleStub{steps: []cycleStep{{result: terminalCycleResult(t, fixture)}}}
	retry := func(error) bool { return false }
	config := validWorkerConfig()
	if _, err := NewWorkerFactory("invalid principal", cycle, retry, config); err == nil {
		t.Fatal("NewWorkerFactory(invalid principal) succeeded")
	}
	if _, err := NewWorkerFactory(recoveryPrincipal, nil, retry, config); err == nil {
		t.Fatal("NewWorkerFactory(nil cycle) succeeded")
	}
	if _, err := NewWorkerFactory(recoveryPrincipal, cycle, nil, config); err == nil {
		t.Fatal("NewWorkerFactory(nil retry) succeeded")
	}
	invalidConfig := config
	invalidConfig.PollInterval = 0
	if _, err := NewWorkerFactory(recoveryPrincipal, cycle, retry, invalidConfig); err == nil {
		t.Fatal("NewWorkerFactory(invalid config) succeeded")
	}
	factory, err := NewWorkerFactory(recoveryPrincipal, cycle, retry, config)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := factory.NewWorker(fixture.startup)
	if err != nil || worker == nil {
		t.Fatalf("NewWorker() = %v, err=%v", worker, err)
	}
	invalidStartup := fixture.startup
	invalidStartup.Observation.AuthorityState = executor.StartupAuthorityLeased
	if _, err := factory.NewWorker(invalidStartup); !errors.Is(err, ErrAssignment) {
		t.Fatalf("NewWorker(invalid startup) error = %v", err)
	}
	var nilFactory *WorkerFactory
	if _, err := nilFactory.NewWorker(fixture.startup); err == nil {
		t.Fatal("nil WorkerFactory.NewWorker() succeeded")
	}
}

func TestWorkerRejectsInvalidContextAndDependencies(t *testing.T) {
	fixture := newRecoveryFixture(t)
	worker := mustRecoveryWorker(
		t,
		fixture.startup,
		&cycleStub{steps: []cycleStep{{result: terminalCycleResult(t, fixture)}}},
		func(error) bool { return false },
	)
	var nilContext context.Context
	if err := worker.Run(nilContext); err == nil {
		t.Fatal("Run(nil context) succeeded")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := worker.Run(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run(canceled) error = %v", err)
	}
	var nilWorker *Worker
	if err := nilWorker.Run(context.Background()); err == nil {
		t.Fatal("nil Worker.Run() succeeded")
	}
	if _, err := newWorker(
		recoveryPrincipal, fixture.startup, nil, func(error) bool { return false },
		validWorkerConfig(), func(context.Context, time.Duration) error { return nil },
		func(time.Duration) time.Duration { return 0 },
	); err == nil {
		t.Fatal("newWorker(nil cycle) succeeded")
	}
}

func TestWorkerPolicyHelpers(t *testing.T) {
	valid := validWorkerConfig()
	invalid := []WorkerConfig{
		{PollInterval: 99 * time.Millisecond, InitialRetryDelay: valid.InitialRetryDelay, MaxRetryDelay: valid.MaxRetryDelay, MaxConsecutiveFailures: 1},
		{PollInterval: valid.PollInterval, InitialRetryDelay: 99 * time.Millisecond, MaxRetryDelay: valid.MaxRetryDelay, MaxConsecutiveFailures: 1},
		{PollInterval: valid.PollInterval, InitialRetryDelay: valid.InitialRetryDelay, MaxRetryDelay: 99 * time.Millisecond, MaxConsecutiveFailures: 1},
		{PollInterval: valid.PollInterval, InitialRetryDelay: valid.InitialRetryDelay, MaxRetryDelay: valid.MaxRetryDelay},
	}
	for index, config := range invalid {
		if err := validateWorkerConfig(config); err == nil {
			t.Fatalf("invalid config %d succeeded", index)
		}
	}
	if delay, err := equalJitterDelay(100*time.Millisecond, func(time.Duration) time.Duration { return 1 }); err != nil || delay != 50*time.Millisecond+1 {
		t.Fatalf("equalJitterDelay() = %s, err=%v", delay, err)
	}
	if _, err := equalJitterDelay(0, func(time.Duration) time.Duration { return 0 }); err == nil {
		t.Fatal("equalJitterDelay(0) succeeded")
	}
	if nextRetryCeiling(100*time.Millisecond, time.Second) != 200*time.Millisecond ||
		nextRetryCeiling(600*time.Millisecond, time.Second) != time.Second || workerJitter(1) != 0 {
		t.Fatal("retry helper result is invalid")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitForWorker(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("waitForWorker() error = %v", err)
	}
	if err := workerWaitError(ctx, "poll", errors.New("wait")); !errors.Is(err, context.Canceled) {
		t.Fatalf("workerWaitError() error = %v", err)
	}
	var failure *WorkerFailure
	if failure.Error() == "" || failure.Unwrap() != nil || failure.Is(ErrWorkerPersistent) {
		t.Fatal("nil WorkerFailure methods are inconsistent")
	}
}

func TestValidateCycleResultRejectsContradictions(t *testing.T) {
	fixture := newRecoveryFixture(t)
	terminal := terminalCycleResult(t, fixture)
	nonterminal := terminal
	nonterminal.Attempt = cloneAttempt(terminal.Attempt)
	nonterminal.Attempt.Terminal.Status = string(model.DrillStatusUnknown)
	replacementRunning := replacementRunningAttempt(fixture.running)
	validAuthorityChange := Result{Action: ActionAuthorityChanged, Attempt: replacementRunning}
	if err := validateCycleResult(fixture.startup, validAuthorityChange); err != nil {
		t.Fatalf("replacement running authority error = %v", err)
	}
	tests := []struct {
		name   string
		result Result
	}{
		{
			name:   "awaiting with report",
			result: Result{Action: ActionAwaitingExpiry, Attempt: fixture.running, ReportFound: true},
		},
		{
			name: "found report without identity",
			result: Result{
				Action: ActionReconciliationRequired, Attempt: reconciliationAttempt(fixture.running),
				ReportFound: true,
			},
		},
		{
			name: "identity without report",
			result: Result{
				Action: ActionReconciliationRequired, Attempt: reconciliationAttempt(fixture.running),
				ReportIdentity: terminal.ReportIdentity,
			},
		},
		{
			name:   "terminal without report identity",
			result: Result{Action: ActionTerminalCommitted, Attempt: terminal.Attempt},
		},
		{name: "terminal with nonterminal status", result: nonterminal},
		{
			name:   "reconciliation action with running state",
			result: Result{Action: ActionReconciliationRequired, Attempt: fixture.running},
		},
		{
			name:   "authority change with current lease",
			result: Result{Action: ActionAuthorityChanged, Attempt: fixture.running},
		},
		{
			name:   "authority change with terminal state",
			result: Result{Action: ActionAuthorityChanged, Attempt: terminal.Attempt},
		},
		{
			name: "authority change with malformed queue",
			result: Result{
				Action: ActionAuthorityChanged,
				Attempt: func() controllerstore.Attempt {
					attempt := queuedAttempt(fixture.running)
					attempt.Terminal = terminal.Attempt.Terminal
					return attempt
				}(),
			},
		},
		{
			name:   "unknown action",
			result: Result{Action: "unknown", Attempt: fixture.running},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := validateCycleResult(fixture.startup, test.result); err == nil {
				t.Fatal("validateCycleResult() succeeded")
			}
		})
	}
}

type cycleStep struct {
	result Result
	err    error
}

type cycleStub struct {
	steps []cycleStep
	calls int
}

func (c *cycleStub) RunOnce(
	context.Context,
	string,
	executor.StartupAssignment,
) (Result, error) {
	index := c.calls
	c.calls++
	if index >= len(c.steps) {
		index = len(c.steps) - 1
	}
	return c.steps[index].result, c.steps[index].err
}

type cycleFunc func(context.Context, string, executor.StartupAssignment) (Result, error)

func (function cycleFunc) RunOnce(
	ctx context.Context,
	principal string,
	startup executor.StartupAssignment,
) (Result, error) {
	return function(ctx, principal, startup)
}

func mustRecoveryWorker(
	t *testing.T,
	startup executor.StartupAssignment,
	cycle Cycle,
	retry RetryClassifier,
) *Worker {
	t.Helper()
	worker, err := newWorker(
		recoveryPrincipal,
		startup,
		cycle,
		retry,
		validWorkerConfig(),
		func(context.Context, time.Duration) error { return nil },
		func(time.Duration) time.Duration { return 0 },
	)
	if err != nil {
		t.Fatal(err)
	}
	return worker
}

func validWorkerConfig() WorkerConfig {
	return WorkerConfig{
		PollInterval: 100 * time.Millisecond, InitialRetryDelay: 100 * time.Millisecond,
		MaxRetryDelay: time.Second, MaxConsecutiveFailures: 3,
	}
}

func terminalCycleResult(t *testing.T, fixture recoveryFixture) Result {
	t.Helper()
	identity, err := report.IdentifyProduced(fixture.report)
	if err != nil {
		t.Fatal(err)
	}
	return Result{
		Action:         ActionTerminalCommitted,
		Attempt:        completedAttempt(fixture.running, fixture.report, identity),
		ReportIdentity: identity,
		ReportFound:    true,
	}
}
