// Package executorsupervisor owns the bounded process lifecycle of per-claim
// workers for one durably reconciled executor startup session.
package executorsupervisor

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/r314tive/pgdrill/internal/executor"
)

const (
	maxSupervisorWorkers = 10_000
	minSupervisorTimeout = 10 * time.Millisecond
	maxSupervisorTimeout = 5 * time.Minute
)

var (
	// ErrAlreadyRunning reports concurrent use of one supervisor instance.
	ErrAlreadyRunning = errors.New("executor worker supervisor is already running")
	// ErrWorkerCapacity reports more active claims than the configured bound.
	ErrWorkerCapacity = errors.New("executor worker supervisor capacity exceeded")
	// ErrWorkerExited reports a continuous worker that returned before
	// supervisor cancellation.
	ErrWorkerExited = errors.New("continuous executor worker exited unexpectedly")
	// ErrWorkerShutdownTimeout reports workers or their owned components that
	// did not stop after cancellation. Workers must preserve this sentinel when
	// returning before one of their components has stopped. The
	// durable session remains supervising; the caller must terminate the process
	// without closing and reopening the journal in that process.
	ErrWorkerShutdownTimeout = errors.New("executor workers did not stop before timeout")
	// ErrSessionRelease reports failure to durably invalidate worker ownership.
	ErrSessionRelease = errors.New("executor worker session release failed")
)

// Journal is the durable startup ownership boundary required by Supervisor.
type Journal interface {
	StartupAssignments(
		context.Context,
		executor.StartupSession,
		executor.StartupDisposition,
		executor.StartupCursor,
		int,
	) (executor.StartupPage, error)
	ActivateStartupSession(context.Context, executor.StartupSession) (executor.StartupSession, error)
	ReleaseStartupSession(context.Context, executor.StartupSession) error
}

// Worker is one blocking, context-aware per-claim lifecycle.
type Worker interface {
	Run(context.Context) error
}

// ExitPolicy defines whether a nil worker return is a lifecycle violation or
// an expected completion.
type ExitPolicy string

const (
	// ExitPolicyContinuous requires the worker to run until supervisor
	// cancellation. A spontaneous return is fail-closed.
	ExitPolicyContinuous ExitPolicy = "continuous"
	// ExitPolicyCompleting permits one successful nil return after the worker
	// durably completes its assigned lifecycle.
	ExitPolicyCompleting ExitPolicy = "completing"
)

// WorkerPlan binds one constructed worker to its process lifecycle policy.
type WorkerPlan struct {
	Worker     Worker
	ExitPolicy ExitPolicy
}

// Factory constructs a worker plan without starting a goroutine or performing
// external mutation. Construction is completed for every claim before the
// durable session is activated.
type Factory interface {
	NewWorker(executor.StartupAssignment) (WorkerPlan, error)
}

// Config bounds discovery, process fan-out, shutdown, and durable release.
type Config struct {
	PageLimit       int
	MaxWorkers      int
	ShutdownTimeout time.Duration
	ReleaseTimeout  time.Duration
}

// WorkerFailure identifies one claim whose worker terminated unexpectedly.
type WorkerFailure struct {
	ClaimID string
	Cause   error
}

func (f *WorkerFailure) Error() string {
	if f == nil {
		return "executor worker failure"
	}
	return fmt.Sprintf("executor worker %s failed: %v", f.ClaimID, f.Cause)
}

func (f *WorkerFailure) Unwrap() error {
	if f == nil {
		return nil
	}
	return f.Cause
}

// Supervisor validates all workers before atomically activating one session.
type Supervisor struct {
	journal Journal
	factory Factory
	config  Config

	mu      sync.Mutex
	running bool
}

// New validates dependencies and lifecycle bounds.
func New(journal Journal, factory Factory, config Config) (*Supervisor, error) {
	if journal == nil {
		return nil, fmt.Errorf("executor worker supervisor journal is required")
	}
	if factory == nil {
		return nil, fmt.Errorf("executor worker factory is required")
	}
	if config.PageLimit < 1 || config.PageLimit > executor.MaxStartupPageLimit {
		return nil, fmt.Errorf(
			"executor worker page limit must be between 1 and %d",
			executor.MaxStartupPageLimit,
		)
	}
	if config.MaxWorkers < 1 || config.MaxWorkers > maxSupervisorWorkers {
		return nil, fmt.Errorf(
			"executor worker limit must be between 1 and %d",
			maxSupervisorWorkers,
		)
	}
	if err := validateTimeout("shutdown", config.ShutdownTimeout); err != nil {
		return nil, err
	}
	if err := validateTimeout("release", config.ReleaseTimeout); err != nil {
		return nil, err
	}
	return &Supervisor{journal: journal, factory: factory, config: config}, nil
}

// Run starts exactly one worker for every active disposition in the supplied
// ready session. It returns only after all started workers stop, except that a
// shutdown timeout returns with the durable session still supervising and
// requires the caller to terminate the process.
func (s *Supervisor) Run(ctx context.Context, session executor.StartupSession) (returnErr error) {
	if s == nil || s.journal == nil || s.factory == nil {
		return fmt.Errorf("executor worker supervisor is not initialized")
	}
	if ctx == nil {
		return fmt.Errorf("executor worker supervisor context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if session.Phase != executor.StartupPhaseReady {
		return fmt.Errorf("executor worker supervisor requires a ready startup session")
	}
	if !s.beginRun() {
		return ErrAlreadyRunning
	}
	defer s.endRun()

	workers, err := s.buildWorkers(ctx, session)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	activeSession, err := s.journal.ActivateStartupSession(ctx, session)
	if err != nil {
		return err
	}
	release := true
	defer func() {
		if !release {
			return
		}
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.config.ReleaseTimeout)
		defer cancel()
		if err := s.journal.ReleaseStartupSession(releaseCtx, activeSession); err != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("%w: %w", ErrSessionRelease, err))
		}
	}()
	if len(workers) == 0 {
		return nil
	}

	workerCtx, cancelWorkers := context.WithCancel(ctx)
	defer cancelWorkers()
	results := make(chan workerResult, len(workers))
	for _, owned := range workers {
		go func(owned ownedWorker) {
			results <- workerResult{
				claimID:    owned.claimID,
				exitPolicy: owned.exitPolicy,
				err:        owned.worker.Run(workerCtx),
			}
		}(owned)
	}

	remaining := len(workers)
	parentDone := ctx.Done()
	shuttingDown := false
	var shutdownTimer *time.Timer
	var shutdownDeadline <-chan time.Time
	failures := make([]*WorkerFailure, 0)
	startShutdown := func() {
		shuttingDown = true
		cancelWorkers()
		shutdownTimer = time.NewTimer(s.config.ShutdownTimeout)
		shutdownDeadline = shutdownTimer.C
	}
	defer func() {
		if shutdownTimer != nil {
			shutdownTimer.Stop()
		}
	}()

	for remaining > 0 {
		select {
		case <-parentDone:
			parentDone = nil
			if !shuttingDown {
				startShutdown()
			}
		case result := <-results:
			remaining--
			if errors.Is(result.err, ErrWorkerShutdownTimeout) {
				release = false
			}
			if shuttingDown {
				if result.err != nil && !isWorkerCancellation(result.err) {
					failures = append(failures, &WorkerFailure{
						ClaimID: result.claimID,
						Cause:   result.err,
					})
				}
				continue
			}
			switch result.exitPolicy {
			case ExitPolicyCompleting:
				if result.err == nil {
					continue
				}
				failures = append(failures, &WorkerFailure{
					ClaimID: result.claimID,
					Cause:   result.err,
				})
				startShutdown()
			case ExitPolicyContinuous:
				cause := result.err
				if cause == nil || isWorkerCancellation(cause) {
					cause = ErrWorkerExited
				}
				failures = append(failures, &WorkerFailure{
					ClaimID: result.claimID,
					Cause:   cause,
				})
				startShutdown()
			}
		case <-shutdownDeadline:
			release = false
			return errors.Join(ErrWorkerShutdownTimeout, joinWorkerFailures(failures))
		}
	}
	failureErr := joinWorkerFailures(failures)
	if contextErr := ctx.Err(); contextErr != nil {
		return errors.Join(contextErr, failureErr)
	}
	return failureErr
}

type ownedWorker struct {
	claimID    string
	worker     Worker
	exitPolicy ExitPolicy
}

type workerResult struct {
	claimID    string
	exitPolicy ExitPolicy
	err        error
}

func (s *Supervisor) buildWorkers(
	ctx context.Context,
	session executor.StartupSession,
) ([]ownedWorker, error) {
	result := make([]ownedWorker, 0)
	seen := make(map[string]struct{})
	var cursor executor.StartupCursor
	for {
		page, err := s.journal.StartupAssignments(
			ctx,
			session,
			executor.StartupDispositionActive,
			cursor,
			s.config.PageLimit,
		)
		if err != nil {
			return nil, err
		}
		if len(page.Assignments) > s.config.PageLimit {
			return nil, fmt.Errorf(
				"executor worker discovery returned %d assignments, page limit is %d",
				len(page.Assignments),
				s.config.PageLimit,
			)
		}
		if !page.Complete && len(page.Assignments) == 0 {
			return nil, fmt.Errorf("executor worker discovery page made no progress")
		}
		for _, assignment := range page.Assignments {
			claimID := assignment.Assignment.ClaimID
			if claimID == "" || assignment.Disposition != executor.StartupDispositionActive {
				return nil, fmt.Errorf("executor worker discovery returned an invalid active assignment")
			}
			if _, exists := seen[claimID]; exists {
				return nil, fmt.Errorf("executor worker discovery returned duplicate claim_id %q", claimID)
			}
			if len(result) == s.config.MaxWorkers {
				return nil, fmt.Errorf("%w: limit is %d", ErrWorkerCapacity, s.config.MaxWorkers)
			}
			plan, err := s.factory.NewWorker(assignment)
			if err != nil {
				return nil, fmt.Errorf(
					"construct executor worker for claim_id %q: %w",
					claimID,
					err,
				)
			}
			if plan.Worker == nil {
				return nil, fmt.Errorf(
					"construct executor worker for claim_id %q: worker is nil",
					claimID,
				)
			}
			if plan.ExitPolicy != ExitPolicyContinuous &&
				plan.ExitPolicy != ExitPolicyCompleting {
				return nil, fmt.Errorf(
					"construct executor worker for claim_id %q: exit policy %q is invalid",
					claimID,
					plan.ExitPolicy,
				)
			}
			seen[claimID] = struct{}{}
			result = append(result, ownedWorker{
				claimID: claimID, worker: plan.Worker, exitPolicy: plan.ExitPolicy,
			})
		}
		if page.Complete {
			return result, nil
		}
		cursor = page.Next
	}
}

func isWorkerCancellation(err error) bool {
	if err == context.Canceled || err == context.DeadlineExceeded {
		return true
	}
	// Cancellation may accompany an independent shutdown failure. Every leaf
	// must be cancellation before the supervisor may suppress the error.
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		causes := wrapped.Unwrap()
		if len(causes) == 0 {
			return false
		}
		for _, cause := range causes {
			if !isWorkerCancellation(cause) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		return isWorkerCancellation(wrapped.Unwrap())
	default:
		return false
	}
}

func joinWorkerFailures(failures []*WorkerFailure) error {
	sort.Slice(failures, func(left, right int) bool {
		return failures[left].ClaimID < failures[right].ClaimID
	})
	joined := make([]error, len(failures))
	for index, failure := range failures {
		joined[index] = failure
	}
	return errors.Join(joined...)
}

func validateTimeout(name string, value time.Duration) error {
	if value < minSupervisorTimeout || value > maxSupervisorTimeout {
		return fmt.Errorf(
			"executor worker %s timeout must be between %s and %s",
			name,
			minSupervisorTimeout,
			maxSupervisorTimeout,
		)
	}
	return nil
}

func (s *Supervisor) beginRun() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return false
	}
	s.running = true
	return true
}

func (s *Supervisor) endRun() {
	s.mu.Lock()
	s.running = false
	s.mu.Unlock()
}
