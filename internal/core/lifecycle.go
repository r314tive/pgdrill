package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/finalize"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

type runLifecycle struct {
	journal             Journal
	cursor              model.Execution
	cursorErr           error
	publication         model.Publication
	candidate           report.Candidate
	result              *model.DrillResult
	reportSink          EvidenceSink
	events              *eventEmitter
	clock               func() time.Time
	finalizationTimeout time.Duration
	activeStage         model.DrillStage
	started             bool
	eventStreamStarted  bool
	terminal            bool
}

func newRunLifecycle(
	result *model.DrillResult,
	attemptID string,
	reportSink EvidenceSink,
	eventSink EventSink,
	clock func() time.Time,
	finalizationTimeout time.Duration,
) (*runLifecycle, error) {
	if result == nil {
		return nil, fmt.Errorf("lifecycle result is required")
	}
	if err := model.ValidateIdentity("lifecycle result id", result.ID); err != nil {
		return nil, err
	}
	if result.StartedAt.IsZero() {
		return nil, fmt.Errorf("lifecycle result started_at is required")
	}
	if result.Status != model.DrillStatusUnknown {
		return nil, fmt.Errorf("lifecycle result must start with status %q", model.DrillStatusUnknown)
	}
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
	if attemptID == "" {
		attemptID = derivedAttemptID(result.ID, result.StartedAt)
	}
	if err := model.ValidateIdentity("lifecycle attempt id", attemptID); err != nil {
		return nil, err
	}
	result.AttemptID = attemptID
	emitter, err := newEventEmitter(eventSink, result.ID, attemptID, result.SpecDigest, clock)
	if err != nil {
		return nil, err
	}
	return &runLifecycle{
		result:              result,
		reportSink:          reportSink,
		events:              emitter,
		clock:               clock,
		finalizationTimeout: finalizationTimeout,
	}, nil
}

func (l *runLifecycle) Start(ctx context.Context) error {
	if l == nil {
		return fmt.Errorf("lifecycle is required")
	}
	if l.started {
		return fmt.Errorf("lifecycle already started")
	}
	if l.terminal {
		return fmt.Errorf("lifecycle already finished")
	}
	l.started = true
	attributes := map[string]string{
		"report_schema":   l.result.SchemaVersion,
		"pgdrill_version": l.result.PGDrillVersion,
	}
	if l.result.Spec != nil {
		attributes["drill_spec_schema"] = l.result.Spec.SchemaVersion
	}
	if l.result.SpecDigest != "" {
		attributes["spec_digest"] = l.result.SpecDigest
	}
	err := l.writeEvent(ctx, func(eventCtx context.Context) error {
		return l.events.runStarted(eventCtx, attributes)
	})
	if err == nil || l.events.hasPending() {
		l.eventStreamStarted = true
	}
	return err
}

func (l *runLifecycle) RunStage(ctx context.Context, stage model.DrillStage, operation func() error) error {
	return l.runStage(ctx, stage, operation, false)
}

// RunFinalizationStage always executes the operation even when the configured
// event sink cannot accept the stage_started event. Cleanup must not be skipped
// merely because its journal is temporarily unavailable.
func (l *runLifecycle) RunFinalizationStage(ctx context.Context, stage model.DrillStage, operation func() error) error {
	return l.runStage(ctx, stage, operation, true)
}

func (l *runLifecycle) runStage(ctx context.Context, stage model.DrillStage, operation func() error, alwaysRun bool) error {
	if l == nil {
		return fmt.Errorf("lifecycle is required")
	}
	if !l.started {
		return fmt.Errorf("lifecycle is not started")
	}
	if l.terminal {
		return fmt.Errorf("lifecycle already finished")
	}
	if !stage.IsKnown() {
		return fmt.Errorf("unsupported lifecycle stage %q", stage)
	}
	if l.activeStage != "" {
		return fmt.Errorf("lifecycle stage %q is already active", l.activeStage)
	}
	if operation == nil {
		return fmt.Errorf("lifecycle stage %q operation is required", stage)
	}

	if err := l.advance(ctx, model.ExecutionRunning, stage, false, ""); err != nil {
		if alwaysRun && stage == model.DrillStageTargetCleanup {
			return errors.Join(err, operation())
		}
		return err
	}
	err := l.executeStage(ctx, stage, operation, alwaysRun)
	return errors.Join(err, l.advance(ctx, model.ExecutionCompleted, stage, err != nil, ""))
}

func (l *runLifecycle) executeStage(ctx context.Context, stage model.DrillStage, operation func() error, alwaysRun bool) error {
	l.activeStage = stage
	startEventErr := l.writeEvent(ctx, func(eventCtx context.Context) error {
		return l.events.stageStarted(eventCtx, stage)
	})
	if startEventErr != nil && !alwaysRun {
		l.activeStage = ""
		return startEventErr
	}
	if startEventErr == nil && !alwaysRun && contextTerminated(ctx) {
		operationErr := ctx.Err()
		l.activeStage = ""
		eventErr := l.writeEvent(ctx, func(eventCtx context.Context) error {
			return l.events.stageCompleted(
				eventCtx,
				stage,
				model.StageOutcomeAborted,
				operationErr.Error(),
			)
		})
		return errors.Join(operationErr, eventErr)
	}

	operationErr := operation()
	if operationErr == nil && contextTerminated(ctx) {
		operationErr = ctx.Err()
	}
	if startEventErr != nil {
		l.activeStage = ""
		return errors.Join(startEventErr, operationErr)
	}
	outcome := model.StageOutcomeSucceeded
	message := ""
	if operationErr != nil {
		outcome = model.StageOutcomeFailed
		message = operationErr.Error()
		if contextTerminated(ctx) {
			outcome = model.StageOutcomeAborted
		}
	}
	l.activeStage = ""
	eventErr := l.writeEvent(ctx, func(eventCtx context.Context) error {
		return l.events.stageCompleted(eventCtx, stage, outcome, message)
	})
	// The event sink is user-controlled and may cancel the parent context after
	// accepting stage_completed. Do not turn that late cancellation into a
	// successful terminal result.
	if operationErr == nil && eventErr == nil && contextTerminated(ctx) {
		operationErr = ctx.Err()
	}
	return errors.Join(startEventErr, operationErr, eventErr)
}

func (l *runLifecycle) Finish(ctx context.Context, status model.DrillStatus, runErr error) (model.DrillResult, error) {
	return l.finish(ctx, status, runErr, nil)
}

func (l *runLifecycle) FinishValidated(
	ctx context.Context,
	status model.DrillStatus,
	runErr error,
	validate func(model.DrillResult) error,
) (model.DrillResult, error) {
	if validate == nil {
		return model.DrillResult{}, fmt.Errorf("terminal result validator is required")
	}
	return l.finish(ctx, status, runErr, validate)
}

func (l *runLifecycle) finish(
	ctx context.Context,
	status model.DrillStatus,
	runErr error,
	validate func(model.DrillResult) error,
) (model.DrillResult, error) {
	if l == nil {
		return model.DrillResult{}, fmt.Errorf("lifecycle is required")
	}
	if !l.started {
		return *l.result, fmt.Errorf("lifecycle is not started")
	}
	if l.terminal {
		return *l.result, fmt.Errorf("lifecycle already finished")
	}
	if l.activeStage != "" {
		return *l.result, fmt.Errorf("cannot finish lifecycle while stage %q is active", l.activeStage)
	}
	if !status.IsTerminal() {
		return *l.result, fmt.Errorf("lifecycle requires a terminal status, got %q", status)
	}
	if status == model.DrillStatusPassed && contextTerminated(ctx) {
		commitErr := fmt.Errorf("commit passed drill: %w", ctx.Err())
		status = model.DrillStatusAborted
		runErr = errors.Join(runErr, commitErr)
		if l.result.Failure == nil {
			// policy_evaluation is the final success-commit boundary. The
			// context gate runs after all stages and before Passed is made
			// visible in either the report or terminal event.
			l.result.Failure = model.NewDrillFailure(
				model.DrillStagePolicyEvaluation,
				commitErr,
				l.result.Evidence,
			)
		}
	}

	l.result.FinishedAt = l.clock().UTC()
	l.result.Status = status
	if validate != nil {
		if err := validate(*l.result); err != nil {
			validationErr := fmt.Errorf("validate produced report before terminal publication: %w", err)
			runErr = errors.Join(runErr, validationErr)
			if fallbackErr := l.quarantineTerminalFailure(validationErr, validate); fallbackErr != nil {
				l.result.FinishedAt = time.Time{}
				l.result.Status = model.DrillStatusUnknown
				return model.DrillResult{}, errors.Join(runErr, fallbackErr)
			}
		}
	}
	l.terminal = true
	if l.journal != nil && l.result.Status == model.DrillStatusPassed && (runErr != nil || l.cursor.Failed) {
		return model.DrillResult{}, errors.Join(runErr, fmt.Errorf("cannot publish passed verdict after execution failure"))
	}
	if l.events.sink != nil && !l.eventStreamStarted {
		return model.DrillResult{}, errors.Join(runErr, fmt.Errorf("event stream not admitted"))
	}
	if l.events.pending != nil {
		flush, cancel := finalize.Context(ctx, l.finalizationTimeout)
		err := l.events.emit(flush, *l.events.pending)
		cancel()
		if err != nil && l.journal != nil && l.reportSink != nil {
			return model.DrillResult{}, errors.Join(runErr, err)
		}
		if err != nil {
			return *l.result, errors.Join(runErr, err)
		}
	}
	if err := l.advance(ctx, model.ExecutionPublishing, l.cursor.Stage, l.result.Status != model.DrillStatusPassed, ""); err != nil {
		return model.DrillResult{}, errors.Join(runErr, err)
	}
	for l.journal != nil {
		if err := l.stageDecision(ctx, runErr); err != nil {
			return model.DrillResult{}, errors.Join(runErr, err)
		}
		// Last cancellation sample. Once the detached CAS starts, even an
		// ambiguous acknowledgement must never trigger a different decision.
		if l.result.Status != model.DrillStatusPassed || !contextTerminated(ctx) {
			break
		}
		commitErr := fmt.Errorf("commit passed drill: %w", ctx.Err())
		runErr = errors.Join(runErr, commitErr)
		l.result.Status = model.DrillStatusAborted
		l.result.Failure = model.NewDrillFailure(model.DrillStagePolicyEvaluation, commitErr, l.result.Evidence)
	}
	if err := l.advance(ctx, model.ExecutionDecided, l.cursor.Stage, l.result.Status != model.DrillStatusPassed, l.result.Status); err != nil {
		return model.DrillResult{}, errors.Join(runErr, err)
	}
	if l.reportSink != nil {
		if err := l.writeReport(ctx); err != nil {
			return *l.result, errors.Join(runErr, fmt.Errorf("write evidence: %w", err))
		}
	}
	if err := l.advance(ctx, model.ExecutionReported, l.cursor.Stage, false, l.result.Status); err != nil {
		return *l.result, errors.Join(runErr, err)
	}
	if l.eventStreamStarted {
		message := ""
		if runErr != nil {
			message = runErr.Error()
		}
		if l.journal != nil {
			message = l.publication.TerminalMessage
		}
		if err := l.finishEvent(ctx, message); err != nil {
			return *l.result, errors.Join(runErr, err)
		}
	}
	return *l.result, errors.Join(runErr, l.advance(ctx, model.ExecutionFinished, l.cursor.Stage, false, l.result.Status))
}

func (l *runLifecycle) stageDecision(ctx context.Context, runErr error) error {
	candidate, err := report.PrepareCandidate(*l.result)
	if err != nil {
		return err
	}
	write, cancel := finalize.Context(ctx, l.finalizationTimeout)
	defer cancel()
	if err := l.journal.StageReport(write, candidate); err != nil {
		return fmt.Errorf("stage report: %w", err)
	}
	l.candidate = candidate
	identity := candidate.Identity()
	l.publication = model.Publication{ReportDigest: identity.Digest, ReportSizeBytes: identity.SizeBytes}
	if l.result.Status != model.DrillStatusPassed {
		ops, err := l.journal.List(write, l.cursor.Identity)
		if err != nil {
			return fmt.Errorf("snapshot failure journal: %w", err)
		}
		l.publication.FailureJournalDigest, err = model.FailureJournalDigest(ops)
		if err != nil {
			return err
		}
	}
	if l.events.sink != nil {
		l.events.reportDigest = identity.Digest
		l.events.terminalTime = l.clock().UTC()
		l.publication.PrefixDigest = l.events.prefix
		l.publication.TerminalSequence = l.events.sequence + 1
		l.publication.TerminalTime = l.events.terminalTime.Format(time.RFC3339Nano)
		if runErr != nil {
			l.publication.TerminalMessage = boundedEventMessage(runErr.Error())
		}
	}
	return nil
}

func (l *runLifecycle) quarantineTerminalFailure(
	cause error,
	validate func(model.DrillResult) error,
) error {
	if l.result.Spec == nil {
		return fmt.Errorf("build canonical report_write fallback: drill spec is required")
	}
	provider := l.result.Provider
	if l.result.Spec.Mode == model.DrillModeNative || l.result.Spec.Source.Provider != "" {
		provider = l.result.Spec.Source.Provider
	}
	fallback := initialDrillResult(
		l.result.PGDrillVersion,
		l.result.ID,
		l.result.SpecDigest,
		*l.result.Spec,
		provider,
		model.Backup{},
		l.result.StartedAt,
	)
	fallback.AttemptID = l.result.AttemptID
	fallback.FinishedAt = l.result.FinishedAt
	fallback.Status = model.DrillStatusFailed
	if err := recordRecoveryPolicyEvaluation(
		&fallback,
		fallback.Spec.Policy,
		fallback.RecoveryTarget,
		recoveryProofTime{},
		func() time.Time { return fallback.FinishedAt },
	); err != nil {
		return fmt.Errorf("build canonical report_write fallback policy evaluation: %w", err)
	}
	fallback.Failure = model.NewDrillFailure(
		model.DrillStageReportWrite,
		cause,
		fallback.Evidence,
	)
	if err := validate(fallback); err != nil {
		return fmt.Errorf("validate canonical report_write fallback: %w", err)
	}
	*l.result = fallback
	return nil
}

func (l *runLifecycle) finishEvent(ctx context.Context, message string) error {
	writeTerminal := func(eventCtx context.Context) error {
		return l.events.runFinished(eventCtx, l.result.Status, message)
	}
	err := l.writeEvent(ctx, writeTerminal)
	if err == nil {
		return nil
	}

	// Preserve the exact immutable terminal payload while reconciling an
	// uncertain acceptance. EventSink cannot distinguish a rejected write from
	// a published write whose durability acknowledgement failed, so neither
	// case may rewrite the already-materialized result/report to another status.
	retryErr := l.writeEvent(ctx, writeTerminal)
	if retryErr == nil {
		return nil
	}
	return fmt.Errorf(
		"finalize terminal run event: %w",
		errors.Join(err, fmt.Errorf("retry exact terminal run event: %w", retryErr)),
	)
}

func (l *runLifecycle) writeReport(ctx context.Context) error {
	writeCtx, cancel := finalize.Context(ctx, l.finalizationTimeout)
	defer cancel()
	var payload model.DrillResult
	var err error
	if l.journal != nil {
		if sink, ok := l.reportSink.(candidateSink); ok {
			return sink.WriteCandidate(writeCtx, l.candidate)
		}
		// A structured sink may retain or mutate its input.
		payload, err = l.candidate.Result()
	} else {
		payload, err = cloneDrillResult(*l.result)
	}
	if err != nil {
		return fmt.Errorf("clone evidence payload: %w", err)
	}
	return l.reportSink.Write(writeCtx, payload)
}

func cloneDrillResult(result model.DrillResult) (model.DrillResult, error) {
	payload, err := json.Marshal(result)
	if err != nil {
		return model.DrillResult{}, err
	}
	var clone model.DrillResult
	if err := json.Unmarshal(payload, &clone); err != nil {
		return model.DrillResult{}, err
	}
	return clone, nil
}

func (l *runLifecycle) writeEvent(ctx context.Context, write func(context.Context) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() == nil {
		return write(ctx)
	}
	eventCtx, cancel := finalize.Context(ctx, l.finalizationTimeout)
	err := write(eventCtx)
	cancel()
	return err
}

func contextTerminated(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	return errors.Is(ctx.Err(), context.Canceled) || errors.Is(ctx.Err(), context.DeadlineExceeded)
}
