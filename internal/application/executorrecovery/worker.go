package executorrecovery

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/application/executorsupervisor"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
	"github.com/r314tive/pgdrill/internal/model"
)

const (
	minWorkerInterval            = 100 * time.Millisecond
	maxWorkerInterval            = time.Hour
	maxWorkerConsecutiveFailures = 1000
)

var (
	// ErrWorkerAlreadyRunning reports concurrent use of one bound worker.
	ErrWorkerAlreadyRunning = errors.New("executor running recovery worker is already running")
	// ErrWorkerNonRetryable reports rejection by the explicit retry classifier.
	ErrWorkerNonRetryable = errors.New("executor running recovery worker encountered a non-retryable failure")
	// ErrWorkerPersistent reports exhaustion of the bounded retry budget.
	ErrWorkerPersistent = errors.New("executor running recovery worker persistent failure")
	// ErrWorkerCycleContract reports a successful cycle whose action and durable
	// state do not form a valid recovery outcome.
	ErrWorkerCycleContract = errors.New("executor running recovery worker cycle contract violation")
)

// Cycle performs one bounded recovery observation or transition.
type Cycle interface {
	RunOnce(context.Context, string, executor.StartupAssignment) (Result, error)
}

// RetryClassifier explicitly decides whether one cycle error may be retried.
// No failure is assumed transient by default.
type RetryClassifier func(error) bool

// WorkerConfig bounds polling and retry behavior. Retry waits use equal jitter
// in [ceiling/2, ceiling), with an exponentially increasing ceiling.
type WorkerConfig struct {
	PollInterval           time.Duration
	InitialRetryDelay      time.Duration
	MaxRetryDelay          time.Duration
	MaxConsecutiveFailures int
}

// WorkerFailure preserves the claim and final bounded failure count.
type WorkerFailure struct {
	Kind                error
	ClaimID             string
	ConsecutiveFailures int
	Cause               error
}

func (e *WorkerFailure) Error() string {
	if e == nil {
		return "executor running recovery worker failure"
	}
	return fmt.Sprintf(
		"%v for claim_id %q after %d consecutive failure(s): %v",
		e.Kind,
		e.ClaimID,
		e.ConsecutiveFailures,
		e.Cause,
	)
}

func (e *WorkerFailure) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func (e *WorkerFailure) Is(target error) bool {
	return e != nil && target == e.Kind
}

type waitFunc func(context.Context, time.Duration) error
type jitterFunc func(time.Duration) time.Duration

// WorkerFactory binds process identity and retry policy to retained running
// assignments selected by the startup supervisor.
type WorkerFactory struct {
	principal string
	cycle     Cycle
	retry     RetryClassifier
	config    WorkerConfig
}

// NewWorkerFactory validates process-wide recovery dependencies and policy.
func NewWorkerFactory(
	principal string,
	cycle Cycle,
	retry RetryClassifier,
	config WorkerConfig,
) (*WorkerFactory, error) {
	if err := executorprincipal.Validate(principal); err != nil {
		return nil, err
	}
	if cycle == nil {
		return nil, fmt.Errorf("executor running recovery cycle is required")
	}
	if retry == nil {
		return nil, fmt.Errorf("executor running recovery retry classifier is required")
	}
	if err := validateWorkerConfig(config); err != nil {
		return nil, err
	}
	return &WorkerFactory{
		principal: principal,
		cycle:     cycle,
		retry:     retry,
		config:    config,
	}, nil
}

// NewWorker validates and binds one exact startup assignment without starting
// a goroutine or performing controller, history, engine, or target I/O.
func (f *WorkerFactory) NewWorker(
	startup executor.StartupAssignment,
) (executorsupervisor.Worker, error) {
	if f == nil || f.cycle == nil || f.retry == nil {
		return nil, fmt.Errorf("executor running recovery worker factory is not initialized")
	}
	return newWorker(
		f.principal,
		startup,
		f.cycle,
		f.retry,
		f.config,
		waitForWorker,
		workerJitter,
	)
}

// Worker repeatedly checks one retained running assignment until its outcome
// is terminal, quarantined for reconciliation, or owned by newer authority.
type Worker struct {
	principal string
	startup   executor.StartupAssignment
	cycle     Cycle
	retry     RetryClassifier
	config    WorkerConfig
	wait      waitFunc
	jitter    jitterFunc

	mu      sync.Mutex
	running bool
}

func newWorker(
	principal string,
	startup executor.StartupAssignment,
	cycle Cycle,
	retry RetryClassifier,
	config WorkerConfig,
	wait waitFunc,
	jitter jitterFunc,
) (*Worker, error) {
	if _, err := validateStartupAssignment(principal, startup); err != nil {
		return nil, err
	}
	if cycle == nil || retry == nil || wait == nil || jitter == nil {
		return nil, fmt.Errorf("executor running recovery worker dependencies are required")
	}
	if err := validateWorkerConfig(config); err != nil {
		return nil, err
	}
	return &Worker{
		principal: principal,
		startup:   startup,
		cycle:     cycle,
		retry:     retry,
		config:    config,
		wait:      wait,
		jitter:    jitter,
	}, nil
}

// Run executes immediately and returns nil only after a durable final action.
func (w *Worker) Run(ctx context.Context) error {
	if w == nil || w.cycle == nil || w.retry == nil || w.wait == nil || w.jitter == nil {
		return fmt.Errorf("executor running recovery worker is not initialized")
	}
	if ctx == nil {
		return fmt.Errorf("executor running recovery worker context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !w.begin() {
		return ErrWorkerAlreadyRunning
	}
	defer w.end()

	consecutiveFailures := 0
	retryCeiling := w.config.InitialRetryDelay
	for {
		result, err := w.cycle.RunOnce(ctx, w.principal, w.startup)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			consecutiveFailures++
			if !w.retry(err) {
				return &WorkerFailure{
					Kind: ErrWorkerNonRetryable, ClaimID: w.startup.Assignment.ClaimID,
					ConsecutiveFailures: consecutiveFailures, Cause: err,
				}
			}
			if consecutiveFailures >= w.config.MaxConsecutiveFailures {
				return &WorkerFailure{
					Kind: ErrWorkerPersistent, ClaimID: w.startup.Assignment.ClaimID,
					ConsecutiveFailures: consecutiveFailures, Cause: err,
				}
			}
			delay, delayErr := equalJitterDelay(retryCeiling, w.jitter)
			if delayErr != nil {
				return fmt.Errorf("calculate executor running recovery retry delay: %w", delayErr)
			}
			if waitErr := w.wait(ctx, delay); waitErr != nil {
				return workerWaitError(ctx, "retry delay", waitErr)
			}
			retryCeiling = nextRetryCeiling(retryCeiling, w.config.MaxRetryDelay)
			continue
		}
		if err := validateCycleResult(w.startup, result); err != nil {
			return fmt.Errorf("%w: %v", ErrWorkerCycleContract, err)
		}
		consecutiveFailures = 0
		retryCeiling = w.config.InitialRetryDelay
		switch result.Action {
		case ActionAwaitingExpiry:
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if waitErr := w.wait(ctx, w.config.PollInterval); waitErr != nil {
				return workerWaitError(ctx, "poll interval", waitErr)
			}
		case ActionTerminalCommitted, ActionReconciliationRequired, ActionAuthorityChanged:
			return nil
		}
	}
}

func validateCycleResult(startup executor.StartupAssignment, result Result) error {
	expected, err := startup.Assignment.Assignment()
	if err != nil {
		return err
	}
	if err := validateAttempt(startup, expected.Attempt, result.Attempt); err != nil {
		return err
	}
	if result.ReportFound {
		if !model.IsSHA256Digest(result.ReportIdentity.Digest) ||
			result.ReportIdentity.SizeBytes < 1 {
			return fmt.Errorf("found report has invalid content identity")
		}
	} else if result.ReportIdentity.Digest != "" || result.ReportIdentity.SizeBytes != 0 {
		return fmt.Errorf("missing report has a content identity")
	}
	switch result.Action {
	case ActionAwaitingExpiry:
		exact, err := currentLeaseDisposition(startup, result.Attempt.Lease)
		if err != nil || !exact || result.Attempt.State != controllerstore.AttemptStateRunning ||
			result.ReportFound {
			return fmt.Errorf("awaiting-expiry result is inconsistent")
		}
	case ActionTerminalCommitted:
		if result.Attempt.State != controllerstore.AttemptStateTerminal ||
			result.Attempt.Lease != nil || result.Attempt.Terminal == nil ||
			!result.ReportFound ||
			!model.DrillStatus(result.Attempt.Terminal.Status).IsTerminal() ||
			result.Attempt.Terminal.ReportDigest != result.ReportIdentity.Digest {
			return fmt.Errorf("terminal result is inconsistent")
		}
	case ActionReconciliationRequired:
		exact, err := currentLeaseDisposition(startup, result.Attempt.Lease)
		if err != nil || !exact ||
			result.Attempt.State != controllerstore.AttemptStateReconciliationRequired {
			return fmt.Errorf("reconciliation-required result is inconsistent")
		}
	case ActionAuthorityChanged:
		switch result.Attempt.State {
		case controllerstore.AttemptStateQueued:
			if result.Attempt.Lease != nil || result.Attempt.Terminal != nil {
				return fmt.Errorf("authority-changed queued result is inconsistent")
			}
		case controllerstore.AttemptStateLeased, controllerstore.AttemptStateRunning:
			exact, err := currentLeaseDisposition(startup, result.Attempt.Lease)
			if err != nil || exact {
				return fmt.Errorf("authority-changed lease result is inconsistent")
			}
		default:
			return fmt.Errorf("authority-changed result has state %q", result.Attempt.State)
		}
	default:
		return fmt.Errorf("unknown action %q", result.Action)
	}
	return nil
}

func (w *Worker) begin() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running {
		return false
	}
	w.running = true
	return true
}

func (w *Worker) end() {
	w.mu.Lock()
	w.running = false
	w.mu.Unlock()
}

func validateWorkerConfig(config WorkerConfig) error {
	if config.PollInterval < minWorkerInterval || config.PollInterval > maxWorkerInterval {
		return fmt.Errorf(
			"executor running recovery poll interval must be between %s and %s",
			minWorkerInterval,
			maxWorkerInterval,
		)
	}
	if config.InitialRetryDelay < minWorkerInterval || config.InitialRetryDelay > maxWorkerInterval {
		return fmt.Errorf(
			"executor running recovery initial retry delay must be between %s and %s",
			minWorkerInterval,
			maxWorkerInterval,
		)
	}
	if config.MaxRetryDelay < config.InitialRetryDelay || config.MaxRetryDelay > maxWorkerInterval {
		return fmt.Errorf(
			"executor running recovery maximum retry delay must be between initial retry delay and %s",
			maxWorkerInterval,
		)
	}
	if config.MaxConsecutiveFailures < 1 ||
		config.MaxConsecutiveFailures > maxWorkerConsecutiveFailures {
		return fmt.Errorf(
			"executor running recovery consecutive-failure limit must be between 1 and %d",
			maxWorkerConsecutiveFailures,
		)
	}
	return nil
}

func equalJitterDelay(ceiling time.Duration, jitter jitterFunc) (time.Duration, error) {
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

func workerJitter(upperExclusive time.Duration) time.Duration {
	if upperExclusive <= 1 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(upperExclusive)))
}

func waitForWorker(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func workerWaitError(ctx context.Context, phase string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return fmt.Errorf("wait for executor running recovery %s: %w", phase, err)
}
