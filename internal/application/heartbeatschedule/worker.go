package heartbeatschedule

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
)

const (
	minHeartbeatWorkerInterval            = 100 * time.Millisecond
	maxHeartbeatWorkerInterval            = time.Hour
	maxHeartbeatWorkerConsecutiveFailures = 1000
)

var (
	// ErrHeartbeatWorkerAlreadyRunning reports concurrent use of one worker.
	ErrHeartbeatWorkerAlreadyRunning = errors.New("executor heartbeat worker is already running")
	// ErrHeartbeatWorkerNonRetryable reports a cycle failure rejected by the
	// caller-supplied retry classifier.
	ErrHeartbeatWorkerNonRetryable = errors.New("executor heartbeat worker encountered a non-retryable failure")
	// ErrHeartbeatWorkerPersistent reports exhaustion of the configured
	// consecutive-failure budget.
	ErrHeartbeatWorkerPersistent = errors.New("executor heartbeat worker persistent failure")
	// ErrHeartbeatWorkerCycleContract reports an invalid successful cycle
	// result. It is an internal composition failure, not a transport retry.
	ErrHeartbeatWorkerCycleContract = errors.New("executor heartbeat worker cycle contract violation")
)

// Cycle is one bounded heartbeat scheduling operation.
type Cycle interface {
	RunOnce(context.Context, string) (Result, error)
}

// RetryClassifier explicitly decides whether one cycle error may be retried.
// The worker has no permissive default.
type RetryClassifier func(error) bool

// WorkerConfig defines policy for one blocking per-claim heartbeat worker.
// Retry delays use equal jitter in [ceiling/2, ceiling), and the ceiling doubles
// after each failed attempt up to MaxRetryDelay.
type WorkerConfig struct {
	PollInterval           time.Duration
	InitialRetryDelay      time.Duration
	MaxRetryDelay          time.Duration
	MaxConsecutiveFailures int
}

// WorkerFailure preserves the final cause and bounded consecutive-failure
// count without turning local timing into a lease or liveness verdict.
type WorkerFailure struct {
	Kind                error
	ClaimID             string
	ConsecutiveFailures int
	Cause               error
}

func (e *WorkerFailure) Error() string {
	if e == nil {
		return "executor heartbeat worker failure"
	}
	return fmt.Sprintf(
		"%v for claim_id %q after %d consecutive failure(s): %v",
		e.Kind,
		e.ClaimID,
		e.ConsecutiveFailures,
		e.Cause,
	)
}

// Unwrap preserves the cycle failure for errors.Is and errors.As.
func (e *WorkerFailure) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// Is exposes the worker failure class as a stable sentinel.
func (e *WorkerFailure) Is(target error) bool {
	return e != nil && target == e.Kind
}

type heartbeatWorkerWaitFunc func(context.Context, time.Duration) error
type heartbeatWorkerJitterFunc func(time.Duration) time.Duration

// Worker repeatedly invokes one bounded cycle. It owns no goroutine, process
// restart, assignment discovery, transport, or liveness inference.
type Worker struct {
	claimID   string
	cycle     Cycle
	retry     RetryClassifier
	config    WorkerConfig
	wait      heartbeatWorkerWaitFunc
	jitter    heartbeatWorkerJitterFunc
	runningMu sync.Mutex
	running   bool
}

// NewWorker binds one claim, validates policy, and returns a blocking worker.
func NewWorker(
	claimID string,
	cycle Cycle,
	retry RetryClassifier,
	config WorkerConfig,
) (*Worker, error) {
	return newWorker(claimID, cycle, retry, config, waitHeartbeatWorker, heartbeatWorkerJitter)
}

func newWorker(
	claimID string,
	cycle Cycle,
	retry RetryClassifier,
	config WorkerConfig,
	wait heartbeatWorkerWaitFunc,
	jitter heartbeatWorkerJitterFunc,
) (*Worker, error) {
	if strings.TrimSpace(claimID) == "" {
		return nil, fmt.Errorf("executor heartbeat worker claim_id is required")
	}
	if cycle == nil {
		return nil, fmt.Errorf("executor heartbeat worker cycle is required")
	}
	if retry == nil {
		return nil, fmt.Errorf("executor heartbeat worker retry classifier is required")
	}
	if wait == nil || jitter == nil {
		return nil, fmt.Errorf("executor heartbeat worker timing dependencies are required")
	}
	if err := validateWorkerConfig(config); err != nil {
		return nil, err
	}
	return &Worker{
		claimID: claimID,
		cycle:   cycle,
		retry:   retry,
		config:  config,
		wait:    wait,
		jitter:  jitter,
	}, nil
}

// Run executes immediately, then polls successful state or retries explicitly
// classified failures until cancellation or a terminal worker error. It never
// starts a goroutine and never changes heartbeat identity itself.
func (w *Worker) Run(ctx context.Context) error {
	if w == nil || w.cycle == nil || w.retry == nil || w.wait == nil || w.jitter == nil {
		return fmt.Errorf("executor heartbeat worker is not initialized")
	}
	if ctx == nil {
		return fmt.Errorf("executor heartbeat worker context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !w.begin() {
		return ErrHeartbeatWorkerAlreadyRunning
	}
	defer w.end()

	consecutiveFailures := 0
	retryCeiling := w.config.InitialRetryDelay
	for {
		result, err := w.cycle.RunOnce(ctx, w.claimID)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			consecutiveFailures++
			retryable := w.retry(err)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if !retryable {
				return &WorkerFailure{
					Kind: ErrHeartbeatWorkerNonRetryable, ClaimID: w.claimID,
					ConsecutiveFailures: consecutiveFailures, Cause: err,
				}
			}
			if consecutiveFailures >= w.config.MaxConsecutiveFailures {
				return &WorkerFailure{
					Kind: ErrHeartbeatWorkerPersistent, ClaimID: w.claimID,
					ConsecutiveFailures: consecutiveFailures, Cause: err,
				}
			}
			delay, delayErr := equalJitterDelay(retryCeiling, w.jitter)
			if delayErr != nil {
				return fmt.Errorf("calculate executor heartbeat retry delay: %w", delayErr)
			}
			if waitErr := w.wait(ctx, delay); waitErr != nil {
				return heartbeatWorkerWaitError(ctx, "retry delay", waitErr)
			}
			retryCeiling = nextRetryCeiling(retryCeiling, w.config.MaxRetryDelay)
			continue
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}

		consecutiveFailures = 0
		retryCeiling = w.config.InitialRetryDelay
		delay, delayErr := successfulCycleDelay(result, w.config.PollInterval)
		if delayErr != nil {
			return fmt.Errorf("%w: %v", ErrHeartbeatWorkerCycleContract, delayErr)
		}
		if waitErr := w.wait(ctx, delay); waitErr != nil {
			return heartbeatWorkerWaitError(ctx, "poll interval", waitErr)
		}
	}
}

func (w *Worker) begin() bool {
	w.runningMu.Lock()
	defer w.runningMu.Unlock()
	if w.running {
		return false
	}
	w.running = true
	return true
}

func (w *Worker) end() {
	w.runningMu.Lock()
	w.running = false
	w.runningMu.Unlock()
}

func validateWorkerConfig(config WorkerConfig) error {
	if config.PollInterval < minHeartbeatWorkerInterval ||
		config.PollInterval > maxHeartbeatWorkerInterval {
		return fmt.Errorf(
			"executor heartbeat poll interval must be between %s and %s",
			minHeartbeatWorkerInterval,
			maxHeartbeatWorkerInterval,
		)
	}
	if config.InitialRetryDelay < minHeartbeatWorkerInterval ||
		config.InitialRetryDelay > maxHeartbeatWorkerInterval {
		return fmt.Errorf(
			"executor heartbeat initial retry delay must be between %s and %s",
			minHeartbeatWorkerInterval,
			maxHeartbeatWorkerInterval,
		)
	}
	if config.MaxRetryDelay < config.InitialRetryDelay ||
		config.MaxRetryDelay > maxHeartbeatWorkerInterval {
		return fmt.Errorf(
			"executor heartbeat maximum retry delay must be between initial retry delay and %s",
			maxHeartbeatWorkerInterval,
		)
	}
	if config.MaxConsecutiveFailures < 1 ||
		config.MaxConsecutiveFailures > maxHeartbeatWorkerConsecutiveFailures {
		return fmt.Errorf(
			"executor heartbeat consecutive-failure limit must be between 1 and %d",
			maxHeartbeatWorkerConsecutiveFailures,
		)
	}
	return nil
}

func successfulCycleDelay(result Result, pollInterval time.Duration) (time.Duration, error) {
	switch result.Action {
	case ActionWait:
		if result.Timing.ObservedAt.IsZero() || result.Timing.ObservedAt.Location() != time.UTC ||
			result.Timing.DueAt.IsZero() || result.Timing.DueAt.Location() != time.UTC ||
			!result.Timing.DueAt.After(result.Timing.ObservedAt) {
			return 0, fmt.Errorf("wait action has invalid observed_at or due_at")
		}
		untilDue := result.Timing.DueAt.Sub(result.Timing.ObservedAt)
		if untilDue < pollInterval {
			return untilDue, nil
		}
		return pollInterval, nil
	case ActionDeliveredPending, ActionPreparedAndDelivered, ActionStateChanged:
		return pollInterval, nil
	default:
		return 0, fmt.Errorf("unknown cycle action %q", result.Action)
	}
}

func equalJitterDelay(
	ceiling time.Duration,
	jitter heartbeatWorkerJitterFunc,
) (time.Duration, error) {
	if ceiling <= 0 || jitter == nil {
		return 0, fmt.Errorf("retry ceiling and jitter source are required")
	}
	floor := ceiling / 2
	span := ceiling - floor
	offset := jitter(span)
	if offset < 0 || offset >= span {
		return 0, fmt.Errorf("retry jitter offset %s is outside [0,%s)", offset, span)
	}
	return floor + offset, nil
}

func nextRetryCeiling(current time.Duration, maximum time.Duration) time.Duration {
	if current >= maximum/2 {
		return maximum
	}
	return current * 2
}

func heartbeatWorkerJitter(upperExclusive time.Duration) time.Duration {
	if upperExclusive <= 1 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(upperExclusive)))
}

func waitHeartbeatWorker(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func heartbeatWorkerWaitError(ctx context.Context, phase string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return fmt.Errorf("wait for executor heartbeat %s: %w", phase, err)
}
