package heartbeatschedule

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHeartbeatWorkerWaitsForDueTimeWithoutExceedingPollInterval(t *testing.T) {
	observedAt := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	tests := map[string]struct {
		result Result
		want   time.Duration
	}{
		"near due": {
			result: Result{Action: ActionWait, Timing: Timing{
				ObservedAt: observedAt, DueAt: observedAt.Add(250 * time.Millisecond),
			}},
			want: 250 * time.Millisecond,
		},
		"poll cap": {
			result: Result{Action: ActionWait, Timing: Timing{
				ObservedAt: observedAt, DueAt: observedAt.Add(time.Hour),
			}},
			want: time.Second,
		},
		"delivered": {
			result: Result{Action: ActionDeliveredPending},
			want:   time.Second,
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			stop := errors.New("stop after first wait")
			var waited time.Duration
			worker := newTestHeartbeatWorker(
				t,
				&scriptedHeartbeatCycle{results: []Result{test.result}},
				testWorkerConfig(),
				func(_ context.Context, delay time.Duration) error {
					waited = delay
					return stop
				},
				zeroHeartbeatJitter,
			)
			if err := worker.Run(context.Background()); !errors.Is(err, stop) {
				t.Fatalf("Run() error = %v, want wait error", err)
			}
			if waited != test.want {
				t.Fatalf("waited %s, want %s", waited, test.want)
			}
		})
	}
}

func TestHeartbeatWorkerBindsClaimAtConstruction(t *testing.T) {
	stop := errors.New("stop after first wait")
	cycle := &scriptedHeartbeatCycle{results: []Result{{Action: ActionStateChanged}}}
	worker := newTestHeartbeatWorker(
		t,
		cycle,
		testWorkerConfig(),
		func(context.Context, time.Duration) error { return stop },
		zeroHeartbeatJitter,
	)
	if err := worker.Run(context.Background()); !errors.Is(err, stop) {
		t.Fatalf("Run() error = %v", err)
	}
	if len(cycle.claimIDs) != 1 || cycle.claimIDs[0] != testClaimID {
		t.Fatalf("cycle claim_ids = %v", cycle.claimIDs)
	}
}

func TestHeartbeatWorkerRetriesWithBoundedEqualJitter(t *testing.T) {
	retryErr := errors.New("controller unavailable")
	config := testWorkerConfig()
	config.InitialRetryDelay = 200 * time.Millisecond
	config.MaxRetryDelay = 500 * time.Millisecond
	config.MaxConsecutiveFailures = 4
	cycle := &scriptedHeartbeatCycle{errors: []error{retryErr, retryErr, retryErr, retryErr}}
	var waits []time.Duration
	worker := newTestHeartbeatWorker(
		t,
		cycle,
		config,
		func(_ context.Context, delay time.Duration) error {
			waits = append(waits, delay)
			return nil
		},
		zeroHeartbeatJitter,
	)

	err := worker.Run(context.Background())
	if !errors.Is(err, ErrHeartbeatWorkerPersistent) || !errors.Is(err, retryErr) {
		t.Fatalf("Run() error = %v", err)
	}
	var failure *WorkerFailure
	if !errors.As(err, &failure) || failure.ClaimID != testClaimID ||
		failure.ConsecutiveFailures != config.MaxConsecutiveFailures {
		t.Fatalf("worker failure = %+v", failure)
	}
	if !strings.Contains(err.Error(), testClaimID) || !strings.Contains(err.Error(), retryErr.Error()) {
		t.Fatalf("worker failure text = %q", err.Error())
	}
	want := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 250 * time.Millisecond}
	if len(waits) != len(want) {
		t.Fatalf("retry waits = %v, want %v", waits, want)
	}
	for index := range want {
		if waits[index] != want[index] {
			t.Fatalf("retry waits = %v, want %v", waits, want)
		}
	}
}

func TestHeartbeatWorkerResetsRetryStateAfterSuccess(t *testing.T) {
	retryErr := errors.New("temporary")
	fatalErr := errors.New("fatal")
	cycle := &scriptedHeartbeatCycle{
		results: []Result{{}, {Action: ActionStateChanged}, {}, {}},
		errors:  []error{retryErr, nil, retryErr, fatalErr},
	}
	var waits []time.Duration
	worker := newTestHeartbeatWorker(
		t,
		cycle,
		testWorkerConfig(),
		func(_ context.Context, delay time.Duration) error {
			waits = append(waits, delay)
			return nil
		},
		zeroHeartbeatJitter,
	)
	worker.retry = func(err error) bool { return errors.Is(err, retryErr) }

	err := worker.Run(context.Background())
	if !errors.Is(err, ErrHeartbeatWorkerNonRetryable) || !errors.Is(err, fatalErr) {
		t.Fatalf("Run() error = %v", err)
	}
	want := []time.Duration{50 * time.Millisecond, time.Second, 50 * time.Millisecond}
	if len(waits) != len(want) {
		t.Fatalf("worker waits = %v, want %v", waits, want)
	}
	for index := range want {
		if waits[index] != want[index] {
			t.Fatalf("worker waits = %v, want %v", waits, want)
		}
	}
}

func TestHeartbeatWorkerStopsImmediatelyOnNonRetryableFailure(t *testing.T) {
	fatalErr := errors.New("invalid receipt")
	waited := false
	worker := newTestHeartbeatWorker(
		t,
		&scriptedHeartbeatCycle{errors: []error{fatalErr}},
		testWorkerConfig(),
		func(context.Context, time.Duration) error {
			waited = true
			return nil
		},
		zeroHeartbeatJitter,
	)
	worker.retry = func(error) bool { return false }

	err := worker.Run(context.Background())
	if !errors.Is(err, ErrHeartbeatWorkerNonRetryable) || !errors.Is(err, fatalErr) || waited {
		t.Fatalf("Run() error=%v waited=%v", err, waited)
	}
}

func TestHeartbeatWorkerReturnsCancellationFromCycleAndWait(t *testing.T) {
	t.Run("cycle", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cycle := &scriptedHeartbeatCycle{onCall: cancel, errors: []error{errors.New("interrupted")}}
		worker := newTestHeartbeatWorker(t, cycle, testWorkerConfig(), noHeartbeatWait, zeroHeartbeatJitter)
		if err := worker.Run(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("Run() error = %v", err)
		}
	})

	t.Run("wait", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		worker := newTestHeartbeatWorker(
			t,
			&scriptedHeartbeatCycle{results: []Result{{Action: ActionStateChanged}}},
			testWorkerConfig(),
			func(context.Context, time.Duration) error {
				cancel()
				return errors.New("interrupted")
			},
			zeroHeartbeatJitter,
		)
		if err := worker.Run(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("Run() error = %v", err)
		}
	})

	t.Run("successful cycle", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cycle := &scriptedHeartbeatCycle{
			onCall:  cancel,
			results: []Result{{Action: ActionStateChanged}},
		}
		worker := newTestHeartbeatWorker(t, cycle, testWorkerConfig(), noHeartbeatWait, zeroHeartbeatJitter)
		if err := worker.Run(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("Run() error = %v", err)
		}
	})

	t.Run("retry classifier", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		worker := newTestHeartbeatWorker(
			t,
			&scriptedHeartbeatCycle{errors: []error{errors.New("temporary")}},
			testWorkerConfig(),
			noHeartbeatWait,
			zeroHeartbeatJitter,
		)
		worker.retry = func(error) bool {
			cancel()
			return false
		}
		if err := worker.Run(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("Run() error = %v", err)
		}
	})
}

func TestHeartbeatWorkerRejectsConcurrentRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	cycle := &blockingHeartbeatCycle{started: started}
	worker := newTestHeartbeatWorker(t, cycle, testWorkerConfig(), noHeartbeatWait, zeroHeartbeatJitter)
	completed := make(chan error, 1)
	go func() {
		completed <- worker.Run(ctx)
	}()
	<-started
	if err := worker.Run(context.Background()); !errors.Is(err, ErrHeartbeatWorkerAlreadyRunning) {
		t.Fatalf("concurrent Run() error = %v", err)
	}
	cancel()
	if err := <-completed; !errors.Is(err, context.Canceled) {
		t.Fatalf("first Run() error = %v", err)
	}
}

func TestHeartbeatWorkerValidatesCycleResultsAndTimingDependencies(t *testing.T) {
	tests := map[string]Result{
		"unknown action":   {Action: Action("unknown")},
		"zero wait timing": {Action: ActionWait},
		"non advancing wait timing": {
			Action: ActionWait,
			Timing: Timing{ObservedAt: testDeadline, DueAt: testDeadline},
		},
	}
	for name, result := range tests {
		t.Run(name, func(t *testing.T) {
			worker := newTestHeartbeatWorker(
				t,
				&scriptedHeartbeatCycle{results: []Result{result}},
				testWorkerConfig(),
				noHeartbeatWait,
				zeroHeartbeatJitter,
			)
			if err := worker.Run(context.Background()); !errors.Is(err, ErrHeartbeatWorkerCycleContract) {
				t.Fatalf("Run() error = %v", err)
			}
		})
	}

	retryErr := errors.New("temporary")
	worker := newTestHeartbeatWorker(
		t,
		&scriptedHeartbeatCycle{errors: []error{retryErr}},
		testWorkerConfig(),
		noHeartbeatWait,
		func(upper time.Duration) time.Duration { return upper },
	)
	if err := worker.Run(context.Background()); err == nil ||
		errors.Is(err, ErrHeartbeatWorkerPersistent) {
		t.Fatalf("Run() invalid jitter error = %v", err)
	}
	if _, err := equalJitterDelay(0, zeroHeartbeatJitter); err == nil {
		t.Fatal("equalJitterDelay(zero ceiling) succeeded")
	}
	if _, err := equalJitterDelay(time.Second, nil); err == nil {
		t.Fatal("equalJitterDelay(nil jitter) succeeded")
	}
}

func TestNewHeartbeatWorkerValidatesDependenciesAndConfiguration(t *testing.T) {
	valid := testWorkerConfig()
	cycle := &scriptedHeartbeatCycle{}
	retry := RetryClassifier(func(error) bool { return true })
	if _, err := NewWorker(testClaimID, cycle, retry, valid); err != nil {
		t.Fatal(err)
	}

	invalid := []WorkerConfig{
		withWorkerPoll(valid, minHeartbeatWorkerInterval-time.Nanosecond),
		withWorkerPoll(valid, maxHeartbeatWorkerInterval+time.Nanosecond),
		withWorkerInitialRetry(valid, minHeartbeatWorkerInterval-time.Nanosecond),
		withWorkerInitialRetry(valid, maxHeartbeatWorkerInterval+time.Nanosecond),
		withWorkerMaxRetry(valid, valid.InitialRetryDelay-time.Nanosecond),
		withWorkerMaxRetry(valid, maxHeartbeatWorkerInterval+time.Nanosecond),
		withWorkerFailures(valid, 0),
		withWorkerFailures(valid, maxHeartbeatWorkerConsecutiveFailures+1),
	}
	for index, config := range invalid {
		if _, err := newWorker(testClaimID, cycle, retry, config, noHeartbeatWait, zeroHeartbeatJitter); err == nil {
			t.Fatalf("newWorker(invalid config %d) succeeded", index)
		}
	}
	if _, err := newWorker(" ", cycle, retry, valid, noHeartbeatWait, zeroHeartbeatJitter); err == nil {
		t.Fatal("newWorker(blank claim_id) succeeded")
	}
	if _, err := newWorker(testClaimID, nil, retry, valid, noHeartbeatWait, zeroHeartbeatJitter); err == nil {
		t.Fatal("newWorker(nil cycle) succeeded")
	}
	if _, err := newWorker(testClaimID, cycle, nil, valid, noHeartbeatWait, zeroHeartbeatJitter); err == nil {
		t.Fatal("newWorker(nil retry) succeeded")
	}
	if _, err := newWorker(testClaimID, cycle, retry, valid, nil, zeroHeartbeatJitter); err == nil {
		t.Fatal("newWorker(nil wait) succeeded")
	}
	if _, err := newWorker(testClaimID, cycle, retry, valid, noHeartbeatWait, nil); err == nil {
		t.Fatal("newWorker(nil jitter) succeeded")
	}
}

func TestHeartbeatWorkerValidatesRunInputsAndWaitFailures(t *testing.T) {
	waitErr := errors.New("timer failed")
	worker := newTestHeartbeatWorker(
		t,
		&scriptedHeartbeatCycle{results: []Result{{Action: ActionStateChanged}}},
		testWorkerConfig(),
		func(context.Context, time.Duration) error { return waitErr },
		zeroHeartbeatJitter,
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
	if err := worker.Run(context.Background()); !errors.Is(err, waitErr) {
		t.Fatalf("Run(wait failure) error = %v", err)
	}

	var nilWorker *Worker
	if err := nilWorker.Run(context.Background()); err == nil {
		t.Fatal("nil Worker.Run() succeeded")
	}
}

func TestHeartbeatWorkerSurfacesRetryWaitFailure(t *testing.T) {
	retryErr := errors.New("temporary")
	waitErr := errors.New("retry timer failed")
	worker := newTestHeartbeatWorker(
		t,
		&scriptedHeartbeatCycle{errors: []error{retryErr}},
		testWorkerConfig(),
		func(context.Context, time.Duration) error { return waitErr },
		zeroHeartbeatJitter,
	)
	if err := worker.Run(context.Background()); !errors.Is(err, waitErr) {
		t.Fatalf("Run() error = %v", err)
	}
}

func TestWaitHeartbeatWorkerCompletesAndCancels(t *testing.T) {
	if err := waitHeartbeatWorker(context.Background(), time.Millisecond); err != nil {
		t.Fatalf("waitHeartbeatWorker() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitHeartbeatWorker(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("waitHeartbeatWorker(canceled) error = %v", err)
	}
}

func TestHeartbeatWorkerDefaultJitterBounds(t *testing.T) {
	if got := heartbeatWorkerJitter(1); got != 0 {
		t.Fatalf("heartbeatWorkerJitter(1) = %s", got)
	}
	for range 100 {
		if got := heartbeatWorkerJitter(time.Second); got < 0 || got >= time.Second {
			t.Fatalf("heartbeatWorkerJitter() = %s", got)
		}
	}
}

func TestHeartbeatWorkerFailureNilMethods(t *testing.T) {
	var failure *WorkerFailure
	if failure.Error() == "" || failure.Unwrap() != nil || failure.Is(ErrHeartbeatWorkerPersistent) {
		t.Fatalf("nil WorkerFailure methods are inconsistent")
	}
}

func newTestHeartbeatWorker(
	t *testing.T,
	cycle Cycle,
	config WorkerConfig,
	wait heartbeatWorkerWaitFunc,
	jitter heartbeatWorkerJitterFunc,
) *Worker {
	t.Helper()
	worker, err := newWorker(
		testClaimID,
		cycle,
		func(error) bool { return true },
		config,
		wait,
		jitter,
	)
	if err != nil {
		t.Fatal(err)
	}
	return worker
}

func testWorkerConfig() WorkerConfig {
	return WorkerConfig{
		PollInterval:           time.Second,
		InitialRetryDelay:      100 * time.Millisecond,
		MaxRetryDelay:          time.Second,
		MaxConsecutiveFailures: 4,
	}
}

func noHeartbeatWait(context.Context, time.Duration) error { return nil }

func zeroHeartbeatJitter(time.Duration) time.Duration { return 0 }

func withWorkerPoll(config WorkerConfig, value time.Duration) WorkerConfig {
	config.PollInterval = value
	return config
}

func withWorkerInitialRetry(config WorkerConfig, value time.Duration) WorkerConfig {
	config.InitialRetryDelay = value
	return config
}

func withWorkerMaxRetry(config WorkerConfig, value time.Duration) WorkerConfig {
	config.MaxRetryDelay = value
	return config
}

func withWorkerFailures(config WorkerConfig, value int) WorkerConfig {
	config.MaxConsecutiveFailures = value
	return config
}

type scriptedHeartbeatCycle struct {
	mu       sync.Mutex
	results  []Result
	errors   []error
	claimIDs []string
	calls    int
	onCall   func()
}

func (c *scriptedHeartbeatCycle) RunOnce(_ context.Context, claimID string) (Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.claimIDs = append(c.claimIDs, claimID)
	index := c.calls
	c.calls++
	if c.onCall != nil {
		callback := c.onCall
		c.onCall = nil
		callback()
	}
	var result Result
	if index < len(c.results) {
		result = c.results[index]
	}
	var err error
	if index < len(c.errors) {
		err = c.errors[index]
	}
	return result, err
}

type blockingHeartbeatCycle struct {
	started chan struct{}
}

func (c *blockingHeartbeatCycle) RunOnce(ctx context.Context, _ string) (Result, error) {
	close(c.started)
	<-ctx.Done()
	return Result{}, ctx.Err()
}
