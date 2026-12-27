// Package executorrecovery resolves retained running assignments after an
// executor process restart without repeating engine mutation.
package executorrecovery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/application/terminalintake"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

var (
	// ErrAssignment reports retained startup state that is not an exact active
	// running assignment.
	ErrAssignment = errors.New("executor running recovery assignment is invalid")
	// ErrControllerAttemptMissing reports loss of the durable controller record.
	ErrControllerAttemptMissing = errors.New("executor running recovery controller attempt is missing")
	// ErrControllerAttemptMismatch reports controller state that contradicts the
	// retained assignment or its startup authority floor.
	ErrControllerAttemptMismatch = errors.New("executor running recovery controller attempt does not match assignment")
	// ErrTerminalReportMissing reports terminal controller state without its
	// required local immutable report.
	ErrTerminalReportMissing = errors.New("executor running recovery terminal report is missing")
	// ErrTerminalReportMismatch reports a local report that does not prove the
	// exact retained assignment or controller terminal reference.
	ErrTerminalReportMismatch = errors.New("executor running recovery terminal report does not match assignment")
)

const expiryReason = "executor restart cannot prove resumable engine ownership"

// Controller exposes only the attempt operations needed to resolve retained
// running authority. Its clock remains authoritative for expiry.
type Controller interface {
	Get(context.Context, string) (controllerstore.Attempt, bool, error)
	Expire(
		context.Context,
		controllerstore.LeaseProof,
		string,
		string,
	) (controllerstore.Attempt, error)
}

// ReportReader loads one fully validated local engine report by identity.
type ReportReader interface {
	LoadReport(context.Context, string, string) (model.DrillResult, bool, error)
}

// TerminalCompleter publishes one already produced report through the normal
// report-first terminal intake boundary.
type TerminalCompleter interface {
	Complete(
		context.Context,
		string,
		terminalintake.CompleteRequest,
	) (terminalintake.CompleteResult, error)
}

// Action is the durable outcome of one bounded recovery cycle.
type Action string

const (
	// ActionAwaitingExpiry means the controller rejected expiry because its
	// authoritative deadline has not arrived.
	ActionAwaitingExpiry Action = "awaiting_expiry"
	// ActionTerminalCommitted means a local report and controller terminal
	// reference were proved to be exact.
	ActionTerminalCommitted Action = "terminal_committed"
	// ActionReconciliationRequired means the unknown running outcome remains
	// fenced for explicit target reconciliation.
	ActionReconciliationRequired Action = "reconciliation_required"
	// ActionAuthorityChanged means the retained claim no longer owns the
	// attempt. No mutation is performed for the replacement authority.
	ActionAuthorityChanged Action = "authority_changed"
)

// Result records one bounded recovery observation or transition.
type Result struct {
	Action         Action
	Attempt        controllerstore.Attempt
	ReportIdentity report.ProducedReportIdentity
	ReportFound    bool
}

// Service reconstructs a terminal result when possible and otherwise lets the
// controller quarantine an expired unknown outcome. It never renews a lease,
// invokes the engine, changes a target, releases, requeues, or cleans up.
type Service struct {
	controller Controller
	reports    ReportReader
	terminal   TerminalCompleter
}

// New validates the three independent durability boundaries used by recovery.
func New(
	controller Controller,
	reports ReportReader,
	terminal TerminalCompleter,
) (*Service, error) {
	if controller == nil {
		return nil, fmt.Errorf("executor running recovery controller is required")
	}
	if reports == nil {
		return nil, fmt.Errorf("executor running recovery report reader is required")
	}
	if terminal == nil {
		return nil, fmt.Errorf("executor running recovery terminal completer is required")
	}
	return &Service{controller: controller, reports: reports, terminal: terminal}, nil
}

// RunOnce performs one bounded resolution attempt. An early expiry request is
// an ordinary wait outcome; every other error remains explicit for the worker's
// caller-supplied retry policy.
func (s *Service) RunOnce(
	ctx context.Context,
	executorPrincipal string,
	startup executor.StartupAssignment,
) (Result, error) {
	if s == nil || s.controller == nil || s.reports == nil || s.terminal == nil {
		return Result{}, fmt.Errorf("executor running recovery service is not initialized")
	}
	if ctx == nil {
		return Result{}, fmt.Errorf("executor running recovery context is required")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	assignment, err := validateStartupAssignment(executorPrincipal, startup)
	if err != nil {
		return Result{}, err
	}
	current, err := s.loadCurrent(ctx, startup, assignment.Attempt)
	if err != nil {
		return Result{}, err
	}
	return s.resolveCurrent(ctx, executorPrincipal, startup, assignment.Proof, current)
}

func (s *Service) resolveCurrent(
	ctx context.Context,
	principal string,
	startup executor.StartupAssignment,
	proof controllerstore.LeaseProof,
	current controllerstore.Attempt,
) (Result, error) {
	switch current.State {
	case controllerstore.AttemptStateRunning:
		matches, err := currentLeaseDisposition(startup, current.Lease)
		if err != nil {
			return Result{}, err
		}
		if !matches {
			return Result{Action: ActionAuthorityChanged, Attempt: current}, nil
		}
		value, identity, found, err := s.loadReport(ctx, current)
		if err != nil {
			return Result{}, err
		}
		if found {
			completed, completeErr := s.terminal.Complete(
				ctx,
				principal,
				terminalintake.CompleteRequest{Proof: proof, Report: value},
			)
			if completeErr == nil {
				if err := validateCompleted(startup, current, completed, identity, string(value.Status)); err != nil {
					return Result{}, err
				}
				return Result{
					Action: ActionTerminalCommitted, Attempt: completed.Attempt,
					ReportIdentity: identity, ReportFound: true,
				}, nil
			}
			return s.resolveTransitionError(
				ctx, principal, startup, proof, current, identity, true, completeErr,
			)
		}

		expired, expireErr := s.controller.Expire(
			ctx,
			proof,
			principal,
			expiryReason,
		)
		if errors.Is(expireErr, controllerstore.ErrAttemptLeaseNotExpired) {
			return Result{Action: ActionAwaitingExpiry, Attempt: current}, nil
		}
		if expireErr != nil {
			return s.resolveTransitionError(
				ctx, principal, startup, proof, current,
				report.ProducedReportIdentity{}, false, expireErr,
			)
		}
		if err := validateAttempt(startup, current, expired); err != nil {
			return Result{}, err
		}
		if expired.State != controllerstore.AttemptStateReconciliationRequired {
			return Result{}, fmt.Errorf(
				"%w: expiry returned state %q",
				ErrControllerAttemptMismatch,
				expired.State,
			)
		}
		if exact, err := currentLeaseDisposition(startup, expired.Lease); err != nil || !exact {
			if err != nil {
				return Result{}, err
			}
			return Result{}, fmt.Errorf(
				"%w: reconciliation state lost the retained lease",
				ErrControllerAttemptMismatch,
			)
		}
		return Result{Action: ActionReconciliationRequired, Attempt: expired}, nil

	case controllerstore.AttemptStateTerminal:
		return s.terminalResult(ctx, principal, startup, proof, current)

	case controllerstore.AttemptStateReconciliationRequired:
		exact, err := currentLeaseDisposition(startup, current.Lease)
		if err != nil {
			return Result{}, err
		}
		if !exact {
			return Result{}, fmt.Errorf(
				"%w: reconciliation state is bound to another lease",
				ErrControllerAttemptMismatch,
			)
		}
		return Result{Action: ActionReconciliationRequired, Attempt: current}, nil

	case controllerstore.AttemptStateQueued:
		return Result{Action: ActionAuthorityChanged, Attempt: current}, nil

	case controllerstore.AttemptStateLeased:
		exact, err := currentLeaseDisposition(startup, current.Lease)
		if err != nil {
			return Result{}, err
		}
		if exact {
			return Result{}, fmt.Errorf(
				"%w: running authority regressed to the retained lease",
				ErrControllerAttemptMismatch,
			)
		}
		return Result{Action: ActionAuthorityChanged, Attempt: current}, nil

	default:
		return Result{}, fmt.Errorf(
			"%w: unsupported state %q",
			ErrControllerAttemptMismatch,
			current.State,
		)
	}
}

func (s *Service) resolveTransitionError(
	ctx context.Context,
	principal string,
	startup executor.StartupAssignment,
	proof controllerstore.LeaseProof,
	before controllerstore.Attempt,
	knownIdentity report.ProducedReportIdentity,
	reportKnown bool,
	transitionErr error,
) (Result, error) {
	current, err := s.loadCurrent(ctx, startup, before)
	if err != nil {
		return Result{}, errors.Join(transitionErr, err)
	}
	switch current.State {
	case controllerstore.AttemptStateTerminal:
		result, terminalErr := s.terminalResult(ctx, principal, startup, proof, current)
		if terminalErr != nil {
			return Result{}, errors.Join(transitionErr, terminalErr)
		}
		if reportKnown && result.ReportIdentity != knownIdentity {
			return Result{}, errors.Join(
				transitionErr,
				fmt.Errorf("%w: terminal transition resolved to different content", ErrTerminalReportMismatch),
			)
		}
		return result, nil
	case controllerstore.AttemptStateReconciliationRequired:
		exact, leaseErr := currentLeaseDisposition(startup, current.Lease)
		if leaseErr != nil {
			return Result{}, errors.Join(transitionErr, leaseErr)
		}
		if !exact {
			return Result{}, errors.Join(
				transitionErr,
				fmt.Errorf("%w: reconciliation state is bound to another lease", ErrControllerAttemptMismatch),
			)
		}
		return Result{
			Action: ActionReconciliationRequired, Attempt: current,
			ReportIdentity: knownIdentity, ReportFound: reportKnown,
		}, nil
	case controllerstore.AttemptStateQueued:
		if current.Lease == nil && current.Terminal == nil {
			return Result{
				Action: ActionAuthorityChanged, Attempt: current,
				ReportIdentity: knownIdentity, ReportFound: reportKnown,
			}, nil
		}
	case controllerstore.AttemptStateLeased:
		exact, leaseErr := currentLeaseDisposition(startup, current.Lease)
		if leaseErr != nil {
			return Result{}, errors.Join(transitionErr, leaseErr)
		}
		if !exact {
			return Result{
				Action: ActionAuthorityChanged, Attempt: current,
				ReportIdentity: knownIdentity, ReportFound: reportKnown,
			}, nil
		}
	case controllerstore.AttemptStateRunning:
		exact, leaseErr := currentLeaseDisposition(startup, current.Lease)
		if leaseErr != nil {
			return Result{}, errors.Join(transitionErr, leaseErr)
		}
		if !exact {
			return Result{
				Action: ActionAuthorityChanged, Attempt: current,
				ReportIdentity: knownIdentity, ReportFound: reportKnown,
			}, nil
		}
		return Result{}, transitionErr
	}
	return Result{}, errors.Join(
		transitionErr,
		fmt.Errorf("%w: transition retry observed state %q", ErrControllerAttemptMismatch, current.State),
	)
}

func (s *Service) terminalResult(
	ctx context.Context,
	principal string,
	startup executor.StartupAssignment,
	proof controllerstore.LeaseProof,
	current controllerstore.Attempt,
) (Result, error) {
	value, identity, found, err := s.loadReport(ctx, current)
	if err != nil {
		return Result{}, err
	}
	if !found {
		return Result{}, ErrTerminalReportMissing
	}
	if current.Terminal.Status != string(value.Status) || current.Terminal.ReportDigest != identity.Digest {
		return Result{}, fmt.Errorf(
			"%w: controller terminal reference differs from local report",
			ErrTerminalReportMismatch,
		)
	}
	completed, err := s.terminal.Complete(
		ctx,
		principal,
		terminalintake.CompleteRequest{Proof: proof, Report: value},
	)
	if err != nil {
		return Result{}, fmt.Errorf("verify executor running recovery terminal ownership: %w", err)
	}
	if err := validateCompleted(startup, current, completed, identity, string(value.Status)); err != nil {
		return Result{}, err
	}
	return Result{
		Action: ActionTerminalCommitted, Attempt: completed.Attempt,
		ReportIdentity: identity, ReportFound: true,
	}, nil
}

func (s *Service) loadCurrent(
	ctx context.Context,
	startup executor.StartupAssignment,
	previous controllerstore.Attempt,
) (controllerstore.Attempt, error) {
	current, found, err := s.controller.Get(ctx, startup.Assignment.AttemptID)
	if err != nil {
		return controllerstore.Attempt{}, fmt.Errorf("read executor running recovery controller attempt: %w", err)
	}
	if !found {
		return controllerstore.Attempt{}, ErrControllerAttemptMissing
	}
	if err := validateAttempt(startup, previous, current); err != nil {
		return controllerstore.Attempt{}, err
	}
	return current, nil
}

func (s *Service) loadReport(
	ctx context.Context,
	current controllerstore.Attempt,
) (model.DrillResult, report.ProducedReportIdentity, bool, error) {
	value, found, err := s.reports.LoadReport(ctx, current.RunID, current.AttemptID)
	if err != nil {
		return model.DrillResult{}, report.ProducedReportIdentity{}, false,
			fmt.Errorf("load executor running recovery report: %w", err)
	}
	if !found {
		return model.DrillResult{}, report.ProducedReportIdentity{}, false, nil
	}
	identity, err := report.IdentifyProduced(value)
	if err != nil {
		return model.DrillResult{}, report.ProducedReportIdentity{}, false,
			fmt.Errorf("%w: %v", ErrTerminalReportMismatch, err)
	}
	if value.ID != current.RunID || value.AttemptID != current.AttemptID ||
		value.SpecDigest != current.SpecDigest {
		return model.DrillResult{}, report.ProducedReportIdentity{}, false,
			fmt.Errorf("%w: report run, attempt, or spec differs", ErrTerminalReportMismatch)
	}
	return value, identity, true, nil
}

func validateStartupAssignment(
	principal string,
	startup executor.StartupAssignment,
) (attemptdispatch.Assignment, error) {
	assignment, err := startup.Assignment.Assignment()
	if err != nil {
		return attemptdispatch.Assignment{}, fmt.Errorf("%w: %v", ErrAssignment, err)
	}
	observation := startup.Observation
	record := startup.Assignment
	if startup.Disposition != executor.StartupDispositionActive ||
		observation.Disposition != executor.StartupDispositionActive ||
		observation.AuthorityState != executor.StartupAuthorityRunning ||
		observation.ControllerID == "" || observation.SessionID == "" ||
		observation.Generation < 1 ||
		observation.ClaimID != record.ClaimID ||
		observation.AssignmentDigest != record.AssignmentDigest ||
		observation.AttemptID != record.AttemptID ||
		observation.LeaseID != record.LeaseID ||
		observation.HolderID != record.HolderID ||
		observation.LeaseGeneration != record.LeaseGeneration ||
		observation.FencingToken != record.FencingToken ||
		observation.ObservedAt.IsZero() || observation.ObservedAt.Location() != time.UTC ||
		observation.ObservedAt.Before(record.AdmittedAt) ||
		observation.ControllerExpiresAt.IsZero() ||
		observation.ControllerExpiresAt.Location() != time.UTC ||
		!observation.ControllerExpiresAt.After(observation.ObservedAt) ||
		observation.ControllerExpiresAt.Before(record.KnownExpiresAt) ||
		observation.EventSequence < assignment.Attempt.LastEventSequence {
		return attemptdispatch.Assignment{}, ErrAssignment
	}
	if err := executorprincipal.RequireLeaseHolder(principal, assignment.Proof); err != nil {
		return attemptdispatch.Assignment{}, err
	}
	return assignment, nil
}

func validateAttempt(
	startup executor.StartupAssignment,
	previous controllerstore.Attempt,
	current controllerstore.Attempt,
) error {
	expected, err := startup.Assignment.Assignment()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrAssignment, err)
	}
	want := expected.Attempt
	if current.AttemptID != want.AttemptID || current.RunID != want.RunID ||
		current.SpecDigest != want.SpecDigest || current.AttemptNumber != want.AttemptNumber ||
		current.MutationScope != want.MutationScope || current.ActorID != want.ActorID ||
		current.Reason != want.Reason || !current.CreatedAt.Equal(want.CreatedAt) ||
		current.CreatedSequence != want.CreatedSequence ||
		current.LastEventSequence < startup.Observation.EventSequence ||
		(current.LastEventSequence == startup.Observation.EventSequence &&
			(current.State != controllerstore.AttemptStateRunning || current.Lease == nil ||
				current.Lease.ClaimID != startup.Assignment.ClaimID ||
				!current.Lease.ExpiresAt.Equal(startup.Observation.ControllerExpiresAt))) ||
		current.LastEventSequence < previous.LastEventSequence ||
		current.UpdatedAt.IsZero() || current.UpdatedAt.Location() != time.UTC ||
		current.UpdatedAt.Before(previous.UpdatedAt) ||
		(current.LastEventSequence == previous.LastEventSequence &&
			!sameAttemptVersion(previous, current)) {
		return ErrControllerAttemptMismatch
	}
	if err := validateAttemptShape(current); err != nil {
		return err
	}
	return validateTransitionDistance(startup, current)
}

func validateAttemptShape(current controllerstore.Attempt) error {
	valid := false
	switch current.State {
	case controllerstore.AttemptStateQueued:
		valid = current.Lease == nil && current.Terminal == nil
	case controllerstore.AttemptStateLeased,
		controllerstore.AttemptStateRunning,
		controllerstore.AttemptStateReconciliationRequired:
		valid = current.Lease != nil && current.Terminal == nil &&
			current.Lease.ClaimID != "" && current.Lease.LeaseID != "" &&
			current.Lease.HolderID != "" && current.Lease.Generation > 0 &&
			current.Lease.FencingToken > 0 && !current.Lease.IssuedAt.IsZero() &&
			current.Lease.IssuedAt.Location() == time.UTC &&
			current.Lease.ExpiresAt.Location() == time.UTC &&
			current.Lease.ExpiresAt.After(current.Lease.IssuedAt) &&
			!current.UpdatedAt.Before(current.Lease.IssuedAt)
	case controllerstore.AttemptStateTerminal:
		valid = current.Lease == nil && current.Terminal != nil &&
			model.DrillStatus(current.Terminal.Status).IsTerminal() &&
			model.IsSHA256Digest(current.Terminal.ReportDigest) &&
			!current.Terminal.OccurredAt.IsZero() &&
			current.Terminal.OccurredAt.Location() == time.UTC &&
			current.Terminal.OccurredAt.Equal(current.UpdatedAt)
	}
	if !valid {
		return fmt.Errorf(
			"%w: state %q has inconsistent durable fields",
			ErrControllerAttemptMismatch,
			current.State,
		)
	}
	return nil
}

func sameAttemptVersion(left controllerstore.Attempt, right controllerstore.Attempt) bool {
	return left.State == right.State && left.UpdatedAt.Equal(right.UpdatedAt) &&
		sameLease(left.Lease, right.Lease) && sameTerminal(left.Terminal, right.Terminal)
}

func sameLease(left *controllerstore.AttemptLease, right *controllerstore.AttemptLease) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return left.ClaimID == right.ClaimID && left.LeaseID == right.LeaseID &&
		left.Generation == right.Generation && left.FencingToken == right.FencingToken &&
		left.HolderID == right.HolderID && left.IssuedAt.Equal(right.IssuedAt) &&
		left.ExpiresAt.Equal(right.ExpiresAt)
}

func sameTerminal(
	left *controllerstore.AttemptTerminalRecord,
	right *controllerstore.AttemptTerminalRecord,
) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return left.Status == right.Status && left.ReportDigest == right.ReportDigest &&
		left.OccurredAt.Equal(right.OccurredAt)
}

func validateTransitionDistance(
	startup executor.StartupAssignment,
	current controllerstore.Attempt,
) error {
	minimumEvents := int64(0)
	switch current.State {
	case controllerstore.AttemptStateTerminal,
		controllerstore.AttemptStateReconciliationRequired:
		minimumEvents = 1
	case controllerstore.AttemptStateQueued:
		minimumEvents = 2
	case controllerstore.AttemptStateLeased:
		if current.Lease != nil && current.Lease.ClaimID != startup.Assignment.ClaimID {
			minimumEvents = 3
		}
	case controllerstore.AttemptStateRunning:
		if current.Lease != nil && current.Lease.ClaimID != startup.Assignment.ClaimID {
			minimumEvents = 4
		}
	}
	if current.LastEventSequence-startup.Observation.EventSequence < minimumEvents {
		return fmt.Errorf(
			"%w: state %q cannot follow retained running authority in %d event(s)",
			ErrControllerAttemptMismatch,
			current.State,
			current.LastEventSequence-startup.Observation.EventSequence,
		)
	}
	if (current.State == controllerstore.AttemptStateReconciliationRequired &&
		current.UpdatedAt.Before(current.Lease.ExpiresAt)) ||
		(current.State == controllerstore.AttemptStateQueued &&
			current.UpdatedAt.Before(startup.Observation.ControllerExpiresAt)) ||
		((current.State == controllerstore.AttemptStateLeased ||
			current.State == controllerstore.AttemptStateRunning) &&
			current.Lease.ClaimID != startup.Assignment.ClaimID &&
			current.Lease.IssuedAt.Before(startup.Observation.ControllerExpiresAt)) {
		return fmt.Errorf(
			"%w: state %q precedes the retained authority deadline",
			ErrControllerAttemptMismatch,
			current.State,
		)
	}
	return nil
}

func currentLeaseDisposition(
	startup executor.StartupAssignment,
	lease *controllerstore.AttemptLease,
) (bool, error) {
	record := startup.Assignment
	if lease == nil {
		return false, fmt.Errorf("%w: active state has no lease", ErrControllerAttemptMismatch)
	}
	if lease.ClaimID != record.ClaimID {
		if lease.ClaimID == "" || lease.LeaseID == "" || lease.HolderID == "" ||
			lease.Generation <= record.LeaseGeneration || lease.FencingToken <= record.FencingToken ||
			lease.IssuedAt.IsZero() || lease.IssuedAt.Location() != time.UTC ||
			lease.IssuedAt.Before(startup.Observation.ControllerExpiresAt) ||
			lease.ExpiresAt.Location() != time.UTC || !lease.ExpiresAt.After(lease.IssuedAt) {
			return false, fmt.Errorf(
				"%w: replacement lease is invalid",
				ErrControllerAttemptMismatch,
			)
		}
		return false, nil
	}
	if lease.LeaseID != record.LeaseID || lease.HolderID != record.HolderID ||
		lease.Generation != record.LeaseGeneration || lease.FencingToken != record.FencingToken ||
		!lease.IssuedAt.Equal(record.IssuedAt) || lease.ExpiresAt.Location() != time.UTC ||
		lease.ExpiresAt.Before(startup.Observation.ControllerExpiresAt) {
		return false, ErrControllerAttemptMismatch
	}
	return true, nil
}

func validateCompleted(
	startup executor.StartupAssignment,
	before controllerstore.Attempt,
	completed terminalintake.CompleteResult,
	identity report.ProducedReportIdentity,
	status string,
) error {
	if err := validateAttempt(startup, before, completed.Attempt); err != nil {
		return err
	}
	switch before.State {
	case controllerstore.AttemptStateRunning:
		if completed.Attempt.LastEventSequence <= before.LastEventSequence {
			return fmt.Errorf(
				"%w: terminal transition did not advance the attempt event sequence",
				ErrControllerAttemptMismatch,
			)
		}
	case controllerstore.AttemptStateTerminal:
		if before.Terminal == nil || completed.Attempt.LastEventSequence != before.LastEventSequence ||
			!completed.Attempt.UpdatedAt.Equal(before.UpdatedAt) ||
			completed.Attempt.Terminal == nil ||
			completed.Attempt.Terminal.Status != before.Terminal.Status ||
			completed.Attempt.Terminal.ReportDigest != before.Terminal.ReportDigest ||
			!completed.Attempt.Terminal.OccurredAt.Equal(before.Terminal.OccurredAt) {
			return fmt.Errorf(
				"%w: terminal retry changed the committed attempt",
				ErrControllerAttemptMismatch,
			)
		}
	default:
		return fmt.Errorf(
			"%w: terminal intake started from state %q",
			ErrControllerAttemptMismatch,
			before.State,
		)
	}
	if completed.Attempt.State != controllerstore.AttemptStateTerminal ||
		completed.Attempt.Lease != nil || completed.Attempt.Terminal == nil ||
		completed.Attempt.Terminal.Status != status ||
		completed.Attempt.Terminal.OccurredAt.Location() != time.UTC ||
		!completed.Attempt.Terminal.OccurredAt.Equal(completed.Attempt.UpdatedAt) ||
		completed.Attempt.Terminal.ReportDigest != identity.Digest ||
		completed.ReportIdentity != identity {
		return fmt.Errorf("%w: terminal intake returned inconsistent state", ErrControllerAttemptMismatch)
	}
	return nil
}
