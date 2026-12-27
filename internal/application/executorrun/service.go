package executorrun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/application/terminalintake"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
	"github.com/r314tive/pgdrill/internal/runspec"
)

const (
	minLifecycleTimeout = 10 * time.Millisecond
	maxLifecycleTimeout = 5 * time.Minute
)

var (
	// ErrHeartbeatWorkerExited reports loss of lease-maintenance supervision
	// before the engine lifecycle completed.
	ErrHeartbeatWorkerExited = errors.New("executor heartbeat worker exited during assigned execution")
	// ErrHeartbeatShutdownTimeout reports a worker that ignored cancellation.
	// The owning process must terminate before its journal can be reopened.
	ErrHeartbeatShutdownTimeout = errors.New("executor heartbeat worker did not stop before timeout")
	// ErrPreparedIntent reports a preparer result not bound to the assignment.
	ErrPreparedIntent = errors.New("prepared engine intent does not match assignment")
	// ErrEngineReport reports an absent, malformed, or differently bound terminal
	// result returned after controller Start.
	ErrEngineReport = errors.New("assigned engine returned no valid terminal report")
)

// Journal durably admits one immutable assignment before external mutation.
type Journal interface {
	AdmitAssignment(context.Context, attemptdispatch.AssignmentSnapshot) (executor.AdmissionResult, error)
}

// Controller commits the pre-mutation execution boundary. Implementations must
// make an exact retry idempotent while the lease remains current.
type Controller interface {
	Start(context.Context, string, controllerstore.LeaseProof) (controllerstore.Attempt, error)
}

// HeartbeatWorker maintains one assignment lease until cancellation.
type HeartbeatWorker interface {
	Run(context.Context) error
}

// HeartbeatFactory constructs a worker without starting a goroutine or
// performing external mutation.
type HeartbeatFactory interface {
	NewWorker(executor.AssignmentRecord) (HeartbeatWorker, error)
}

// Terminal publishes an engine-produced report through the controller intake
// ordering boundary.
type Terminal interface {
	Complete(
		context.Context,
		string,
		terminalintake.CompleteRequest,
	) (terminalintake.CompleteResult, error)
}

// Config bounds local worker shutdown and terminal publication after engine
// cancellation.
type Config struct {
	HeartbeatShutdownTimeout time.Duration
	TerminalTimeout          time.Duration
}

// Result retains every durable boundary crossed by one Execute call.
type Result struct {
	Admission         executor.AdmissionResult
	Started           controllerstore.Attempt
	Report            model.DrillResult
	Terminal          terminalintake.CompleteResult
	TerminalCommitted bool
}

// Service coordinates one exact assignment with the existing engine.
type Service struct {
	journal    Journal
	preparer   Preparer
	controller Controller
	heartbeats HeartbeatFactory
	terminal   Terminal
	config     Config
}

// New validates all execution dependencies and lifecycle bounds.
func New(
	journal Journal,
	preparer Preparer,
	controller Controller,
	heartbeats HeartbeatFactory,
	terminal Terminal,
	config Config,
) (*Service, error) {
	if journal == nil {
		return nil, fmt.Errorf("executor assignment journal is required")
	}
	if preparer == nil {
		return nil, fmt.Errorf("executor engine preparer is required")
	}
	if controller == nil {
		return nil, fmt.Errorf("executor controller client is required")
	}
	if heartbeats == nil {
		return nil, fmt.Errorf("executor heartbeat worker factory is required")
	}
	if terminal == nil {
		return nil, fmt.Errorf("executor terminal client is required")
	}
	if err := validateLifecycleTimeout("heartbeat shutdown", config.HeartbeatShutdownTimeout); err != nil {
		return nil, err
	}
	if err := validateLifecycleTimeout("terminal publication", config.TerminalTimeout); err != nil {
		return nil, err
	}
	return &Service{
		journal: journal, preparer: preparer, controller: controller,
		heartbeats: heartbeats, terminal: terminal, config: config,
	}, nil
}

// Execute durably admits, prepares, starts, supervises, and publishes one exact
// assignment. It never derives a recovery verdict outside the engine.
func (s *Service) Execute(
	ctx context.Context,
	executorPrincipal string,
	snapshot attemptdispatch.AssignmentSnapshot,
) (Result, error) {
	if s == nil || s.journal == nil || s.preparer == nil || s.controller == nil ||
		s.heartbeats == nil || s.terminal == nil {
		return Result{}, fmt.Errorf("executor run service is not initialized")
	}
	if ctx == nil {
		return Result{}, fmt.Errorf("executor run context is required")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := snapshot.Validate(); err != nil {
		return Result{}, fmt.Errorf("validate executor assignment snapshot: %w", err)
	}
	assignment, err := snapshot.Assignment()
	if err != nil {
		return Result{}, fmt.Errorf("read executor assignment snapshot: %w", err)
	}
	if err := executorprincipal.RequireLeaseHolder(executorPrincipal, assignment.Proof); err != nil {
		return Result{}, err
	}

	admission, err := s.journal.AdmitAssignment(ctx, snapshot)
	if err != nil {
		return Result{}, fmt.Errorf("admit executor assignment: %w", err)
	}
	result := Result{Admission: admission}
	if err := validateLocalAdmission(admission, snapshot); err != nil {
		return result, err
	}
	prepared, err := s.preparer.Prepare(ctx, assignment)
	if err != nil {
		return result, fmt.Errorf("prepare assigned recovery engine: %w", err)
	}
	if err := validatePreparedIntent(prepared, assignment); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	worker, err := s.heartbeats.NewWorker(admission.Assignment)
	if err != nil {
		return result, fmt.Errorf("construct assignment heartbeat worker: %w", err)
	}
	if worker == nil {
		return result, fmt.Errorf("construct assignment heartbeat worker: worker is nil")
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	heartbeatDone := make(chan heartbeatOutcome, 1)
	var engineReturned atomic.Bool
	go func() {
		workerErr := worker.Run(runCtx)
		unexpected := runCtx.Err() == nil
		if unexpected {
			cancel()
		}
		heartbeatDone <- heartbeatOutcome{
			err: workerErr, unexpected: unexpected, afterEngine: engineReturned.Load(),
		}
	}()

	started, err := s.controller.Start(runCtx, executorPrincipal, assignment.Proof)
	if err != nil {
		cancel()
		heartbeatErr := s.waitHeartbeat(heartbeatDone, false)
		return result, errors.Join(fmt.Errorf("commit assigned execution start: %w", err), heartbeatErr)
	}
	result.Started = started
	if err := validateStartedAttempt(started, assignment); err != nil {
		cancel()
		heartbeatErr := s.waitHeartbeat(heartbeatDone, false)
		return result, errors.Join(err, heartbeatErr)
	}

	produced, engineErr := prepared.Run(runCtx)
	engineReturned.Store(true)
	result.Report = produced
	reportErr := validateEngineReport(produced, assignment)
	if engineErr != nil && produced.Status == model.DrillStatusPassed {
		// Delivery can fail after the engine commits a pass. Preserve the
		// decision and error, but withhold this report from controller intake.
		reportErr = errors.Join(
			reportErr,
			fmt.Errorf("%w: engine returned an error with a passed report", ErrEngineReport),
		)
	}
	terminalCommitted := false
	if reportErr == nil {
		terminalCtx, terminalCancel := context.WithTimeout(
			context.WithoutCancel(ctx),
			s.config.TerminalTimeout,
		)
		completed, completeErr := s.terminal.Complete(
			terminalCtx,
			executorPrincipal,
			terminalintake.CompleteRequest{Proof: assignment.Proof, Report: produced},
		)
		terminalCancel()
		result.Terminal = completed
		if completeErr != nil {
			reportErr = fmt.Errorf("publish assigned terminal report: %w", completeErr)
		} else if err := validateTerminalCompletion(completed, produced, assignment, started); err != nil {
			reportErr = err
		} else {
			terminalCommitted = true
			result.TerminalCommitted = true
		}
	}

	cancel()
	heartbeatErr := s.waitHeartbeat(heartbeatDone, terminalCommitted)
	if engineErr != nil {
		engineErr = fmt.Errorf("run assigned recovery engine: %w", engineErr)
	}
	return result, errors.Join(engineErr, reportErr, heartbeatErr)
}

type heartbeatOutcome struct {
	err         error
	unexpected  bool
	afterEngine bool
}

func (s *Service) waitHeartbeat(done <-chan heartbeatOutcome, terminalCommitted bool) error {
	timer := time.NewTimer(s.config.HeartbeatShutdownTimeout)
	defer timer.Stop()
	select {
	case outcome := <-done:
		// A heartbeat can race the controller's terminal transition. Only
		// the expected state rejection is benign after a confirmed commit.
		if outcome.unexpected && outcome.afterEngine && terminalCommitted && errors.Is(outcome.err, controllerstore.ErrAttemptState) {
			return nil
		}
		if outcome.unexpected {
			if outcome.err == nil || errors.Is(outcome.err, context.Canceled) ||
				errors.Is(outcome.err, context.DeadlineExceeded) {
				return ErrHeartbeatWorkerExited
			}
			return errors.Join(ErrHeartbeatWorkerExited, outcome.err)
		}
		if outcome.err == nil || errors.Is(outcome.err, context.Canceled) ||
			errors.Is(outcome.err, context.DeadlineExceeded) {
			return nil
		}
		return fmt.Errorf("stop assignment heartbeat worker: %w", outcome.err)
	case <-timer.C:
		return ErrHeartbeatShutdownTimeout
	}
}

func validatePreparedIntent(prepared PreparedExecution, assignment attemptdispatch.Assignment) error {
	if prepared == nil {
		return fmt.Errorf("%w: preparer returned nil", ErrPreparedIntent)
	}
	expected, err := runspec.New(assignment.Admission.Run.Spec)
	if err != nil {
		return fmt.Errorf("%w: invalid assignment spec: %v", ErrPreparedIntent, err)
	}
	actual := prepared.Spec()
	if err := actual.Validate(); err != nil {
		return fmt.Errorf("%w: invalid prepared spec: %v", ErrPreparedIntent, err)
	}
	if actual.Digest() != assignment.Attempt.SpecDigest ||
		!bytes.Equal(actual.CanonicalJSON(), expected.CanonicalJSON()) {
		return ErrPreparedIntent
	}
	return nil
}

func validateLocalAdmission(
	admission executor.AdmissionResult,
	snapshot attemptdispatch.AssignmentSnapshot,
) error {
	record := admission.Assignment
	if err := record.Validate(); err != nil {
		return fmt.Errorf("executor journal returned an assignment that does not match admission: %w", err)
	}
	if record.AssignmentDigest != snapshot.Digest() ||
		(admission.Created && !record.KnownExpiresAt.Equal(record.InitialExpiresAt)) ||
		!bytes.Equal(record.Snapshot.CanonicalJSON(), snapshot.CanonicalJSON()) {
		return fmt.Errorf("executor journal returned an assignment that does not match admission")
	}
	return nil
}

func validateStartedAttempt(started controllerstore.Attempt, assignment attemptdispatch.Assignment) error {
	expectedLease := assignment.Attempt.Lease
	lease := started.Lease
	if expectedLease == nil || lease == nil || started.State != controllerstore.AttemptStateRunning ||
		started.Terminal != nil || !sameAttemptIdentity(started, assignment.Attempt) ||
		started.LastEventSequence <= assignment.Attempt.LastEventSequence ||
		started.UpdatedAt.Before(assignment.Attempt.UpdatedAt) ||
		lease.ClaimID != assignment.Proof.ClaimID || lease.LeaseID != assignment.Proof.LeaseID ||
		lease.HolderID != assignment.Proof.HolderID || lease.Generation != expectedLease.Generation ||
		lease.FencingToken != assignment.Proof.FencingToken ||
		!lease.IssuedAt.Equal(expectedLease.IssuedAt) ||
		lease.ExpiresAt.Before(expectedLease.ExpiresAt) {
		return fmt.Errorf("controller start returned an attempt that does not match assignment")
	}
	return nil
}

func validateEngineReport(result model.DrillResult, assignment attemptdispatch.Assignment) error {
	if err := report.ValidateProduced(result); err != nil {
		return fmt.Errorf("%w: %v", ErrEngineReport, err)
	}
	if result.ID != assignment.Attempt.RunID ||
		result.AttemptID != assignment.Attempt.AttemptID ||
		result.SpecDigest != assignment.Attempt.SpecDigest {
		return fmt.Errorf("%w: report identity differs from assignment", ErrEngineReport)
	}
	return nil
}

func validateTerminalCompletion(
	completed terminalintake.CompleteResult,
	produced model.DrillResult,
	assignment attemptdispatch.Assignment,
	started controllerstore.Attempt,
) error {
	identity, err := report.IdentifyProduced(produced)
	if err != nil {
		return fmt.Errorf("validate assigned terminal response: identify engine report: %w", err)
	}
	attempt := completed.Attempt
	if completed.ReportIdentity != identity || attempt.State != controllerstore.AttemptStateTerminal ||
		attempt.Lease != nil || attempt.Terminal == nil ||
		!sameAttemptIdentity(attempt, assignment.Attempt) ||
		attempt.LastEventSequence <= started.LastEventSequence ||
		attempt.UpdatedAt.Before(started.UpdatedAt) ||
		attempt.Terminal.Status != string(produced.Status) ||
		attempt.Terminal.ReportDigest != identity.Digest ||
		!attempt.Terminal.OccurredAt.Equal(attempt.UpdatedAt) {
		return fmt.Errorf("validate assigned terminal response: terminal attempt does not match engine report")
	}
	return nil
}

func sameAttemptIdentity(actual, expected controllerstore.Attempt) bool {
	return actual.AttemptID == expected.AttemptID && actual.RunID == expected.RunID &&
		actual.SpecDigest == expected.SpecDigest && actual.AttemptNumber == expected.AttemptNumber &&
		actual.MutationScope == expected.MutationScope && actual.ActorID == expected.ActorID &&
		actual.Reason == expected.Reason && actual.CreatedAt.Equal(expected.CreatedAt) &&
		actual.CreatedSequence == expected.CreatedSequence
}

func validateLifecycleTimeout(name string, value time.Duration) error {
	if value < minLifecycleTimeout || value > maxLifecycleTimeout {
		return fmt.Errorf(
			"executor %s timeout must be between %s and %s",
			name,
			minLifecycleTimeout,
			maxLifecycleTimeout,
		)
	}
	return nil
}
