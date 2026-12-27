package core

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

func TestRunLifecycleRecordsStagesAndTerminalResult(t *testing.T) {
	startedAt := time.Date(2026, 7, 21, 1, 0, 0, 0, time.UTC)
	now := startedAt
	clock := func() time.Time {
		now = now.Add(time.Second)
		return now
	}
	result := baseLifecycleResult(startedAt)
	events := []model.RunEvent{}
	reports := []model.DrillResult{}
	lifecycle, err := newRunLifecycle(
		&result,
		"attempt-1",
		evidenceSinkFunc(func(_ context.Context, result model.DrillResult) error {
			reports = append(reports, result)
			return nil
		}),
		EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
			events = append(events, event)
			return nil
		}),
		clock,
		0,
	)
	if err != nil {
		t.Fatalf("newRunLifecycle() error = %v", err)
	}
	if err := lifecycle.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if err := lifecycle.RunStage(context.Background(), model.DrillStageRequestValidation, func() error { return nil }); err != nil {
		t.Fatalf("RunStage() error = %v", err)
	}
	got, err := lifecycle.Finish(context.Background(), model.DrillStatusPassed, nil)
	if err != nil {
		t.Fatalf("Finish() error = %v", err)
	}

	if got.Status != model.DrillStatusPassed || got.FinishedAt.IsZero() {
		t.Fatalf("unexpected result %#v", got)
	}
	if len(reports) != 1 || reports[0].Status != model.DrillStatusPassed {
		t.Fatalf("unexpected reports %#v", reports)
	}
	if len(events) != 4 {
		t.Fatalf("got %d events, want 4: %#v", len(events), events)
	}
	if events[0].Type != model.RunEventStarted || events[1].Type != model.RunEventStageStarted ||
		events[2].Type != model.RunEventStageCompleted || events[2].Outcome != model.StageOutcomeSucceeded ||
		events[3].Type != model.RunEventFinished || events[3].Status != model.DrillStatusPassed {
		t.Fatalf("unexpected events %#v", events)
	}
}

func TestRunLifecycleFinishConvertsTerminatedPassedCommitToAborted(t *testing.T) {
	tests := []struct {
		name    string
		context func(*testing.T) context.Context
		wantErr error
	}{
		{
			name: "canceled",
			context: func(t *testing.T) context.Context {
				t.Helper()
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx
			},
			wantErr: context.Canceled,
		},
		{
			name: "deadline exceeded",
			context: func(t *testing.T) context.Context {
				t.Helper()
				ctx, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
				t.Cleanup(cancel)
				return ctx
			},
			wantErr: context.DeadlineExceeded,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := baseLifecycleResult(time.Now().UTC())
			reports := []model.DrillResult{}
			events := []model.RunEvent{}
			reportUsedDetachedContext := false
			terminalUsedDetachedContext := false
			lifecycle, err := newRunLifecycle(
				&result,
				"attempt-1",
				evidenceSinkFunc(func(writeCtx context.Context, result model.DrillResult) error {
					reportUsedDetachedContext = writeCtx.Err() == nil
					reports = append(reports, result)
					return nil
				}),
				EventSinkFunc(func(writeCtx context.Context, event model.RunEvent) error {
					if event.Type == model.RunEventFinished {
						terminalUsedDetachedContext = writeCtx.Err() == nil
					}
					events = append(events, event)
					return nil
				}),
				nil,
				0,
			)
			if err != nil {
				t.Fatalf("newRunLifecycle() error = %v", err)
			}
			if err := lifecycle.Start(context.Background()); err != nil {
				t.Fatalf("Start() error = %v", err)
			}

			got, err := lifecycle.Finish(tt.context(t), model.DrillStatusPassed, nil)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Finish() error = %v, want %v", err, tt.wantErr)
			}
			if got.Status != model.DrillStatusAborted || got.Failure == nil ||
				got.Failure.Stage != model.DrillStagePolicyEvaluation ||
				!strings.Contains(got.Failure.Message, tt.wantErr.Error()) {
				t.Fatalf("Finish() result = %#v, want aborted policy boundary failure", got)
			}
			if len(reports) != 1 || reports[0].Status != model.DrillStatusAborted ||
				reports[0].Failure == nil || reports[0].Failure.Stage != model.DrillStagePolicyEvaluation {
				t.Fatalf("persisted reports = %#v, want one aborted report", reports)
			}
			terminal := events[len(events)-1]
			if terminal.Type != model.RunEventFinished || terminal.Status != model.DrillStatusAborted ||
				!strings.Contains(terminal.Message, tt.wantErr.Error()) {
				t.Fatalf("terminal event = %#v, want aborted with context error", terminal)
			}
			if !reportUsedDetachedContext || !terminalUsedDetachedContext {
				t.Fatalf(
					"finalization contexts: report_detached=%t terminal_detached=%t",
					reportUsedDetachedContext,
					terminalUsedDetachedContext,
				)
			}
		})
	}
}

func TestRunLifecycleValidatedFinishRejectsInvalidTerminalBeforePublication(t *testing.T) {
	startedAt := time.Date(2026, 7, 21, 1, 0, 0, 0, time.UTC)
	request := nativeRequest(
		model.ProviderWALG,
		model.TargetSpec{Type: model.RestoreTargetLocal},
		model.RecoveryTarget{Type: model.RecoveryTargetLatest},
	)
	spec := request.Spec.Document()
	result := initialDrillResult(
		coreTestPGDrillBuildIdentity,
		"invalid-terminal",
		request.Spec.Digest(),
		spec,
		model.ProviderWALG,
		model.Backup{},
		startedAt,
	)
	wantErr := errors.New("drill failed before policy evaluation")
	result.Failure = model.NewDrillFailure(model.DrillStageRequestValidation, wantErr, result.Evidence)
	sinkCalls := 0
	events := []model.RunEvent{}
	lifecycle, err := newRunLifecycle(
		&result,
		"attempt-invalid-terminal",
		evidenceSinkFunc(func(context.Context, model.DrillResult) error {
			sinkCalls++
			return nil
		}),
		EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
			events = append(events, event)
			return nil
		}),
		func() time.Time { return startedAt },
		0,
	)
	if err != nil {
		t.Fatalf("newRunLifecycle() error = %v", err)
	}
	if err := lifecycle.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}

	got, err := lifecycle.FinishValidated(
		context.Background(),
		model.DrillStatusFailed,
		wantErr,
		report.ValidateProduced,
	)
	if err == nil || !strings.Contains(err.Error(), "policy_evaluation is required") {
		t.Fatalf("FinishValidated() error = %v, want missing policy evaluation", err)
	}
	if got.Status != model.DrillStatusFailed || got.Failure == nil || got.Failure.Stage != model.DrillStageReportWrite {
		t.Fatalf("FinishValidated() result = %#v, want quarantined report_write failure", got)
	}
	if sinkCalls != 1 {
		t.Fatalf("canonical fallback reached sink %d times, want once", sinkCalls)
	}
	foundTerminal := false
	for _, event := range events {
		if event.Type == model.RunEventFinished {
			foundTerminal = true
			if event.Status != model.DrillStatusFailed {
				t.Fatalf("terminal event = %#v, want failed", event)
			}
		}
	}
	if !foundTerminal {
		t.Fatalf("canonical fallback emitted no terminal event: %#v", events)
	}
	if err := report.ValidateProduced(got); err != nil {
		t.Fatalf("ValidateProduced(quarantine fallback) error = %v", err)
	}
}

func TestRunLifecycleValidatedFinishQuarantinesInvalidRetainedOutput(t *testing.T) {
	startedAt := time.Date(2026, 7, 21, 1, 0, 0, 0, time.UTC)
	request := nativeRequest(
		model.ProviderWALG,
		model.TargetSpec{Type: model.RestoreTargetLocal},
		model.RecoveryTarget{Type: model.RecoveryTargetLatest},
	)
	spec := request.Spec.Document()
	result := initialDrillResult(
		coreTestPGDrillBuildIdentity,
		"invalid-retained-output",
		request.Spec.Digest(),
		spec,
		model.ProviderWALG,
		model.Backup{},
		startedAt,
	)
	if err := recordRecoveryPolicyEvaluation(
		&result,
		spec.Policy,
		spec.RecoveryTarget,
		recoveryProofTime{},
		func() time.Time { return startedAt },
	); err != nil {
		t.Fatalf("recordRecoveryPolicyEvaluation() error = %v", err)
	}
	invalid := testRuntimeEvidenceAt(
		"future-retained-output",
		"external-component",
		"diagnostic",
		startedAt.Add(time.Hour),
	)
	result.Evidence = append(result.Evidence, invalid)
	wantErr := errors.New("external component failed")
	result.Failure = model.NewDrillFailure(model.DrillStageProbeExecution, wantErr, result.Evidence)
	reports := []model.DrillResult{}
	events := []model.RunEvent{}
	lifecycle, err := newRunLifecycle(
		&result,
		"attempt-invalid-retained-output",
		evidenceSinkFunc(func(_ context.Context, result model.DrillResult) error {
			reports = append(reports, result)
			return nil
		}),
		EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
			events = append(events, event)
			return nil
		}),
		func() time.Time { return startedAt },
		0,
	)
	if err != nil {
		t.Fatalf("newRunLifecycle() error = %v", err)
	}
	if err := lifecycle.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}

	got, err := lifecycle.FinishValidated(
		context.Background(),
		model.DrillStatusFailed,
		wantErr,
		report.ValidateProduced,
	)
	if err == nil || !strings.Contains(err.Error(), "later than report finished_at") {
		t.Fatalf("FinishValidated() error = %v, want retained chronology failure", err)
	}
	if got.Status != model.DrillStatusFailed || got.Failure == nil || got.Failure.Stage != model.DrillStageReportWrite {
		t.Fatalf("FinishValidated() result = %#v, want quarantined report_write failure", got)
	}
	if hasEvidence(got.Evidence, invalid.ID) || len(got.Checks) != 0 || len(got.Artifacts) != 0 || len(got.Operations) != 0 {
		t.Fatalf("quarantine retained untrusted output: %#v", got)
	}
	if len(reports) != 1 || !reflect.DeepEqual(reports[0], got) {
		t.Fatalf("persisted reports = %#v, want exact fallback", reports)
	}
	terminal := events[len(events)-1]
	if terminal.Type != model.RunEventFinished || terminal.Status != model.DrillStatusFailed {
		t.Fatalf("terminal event = %#v, want failed fallback", terminal)
	}
	if err := report.ValidateProduced(got); err != nil {
		t.Fatalf("ValidateProduced(quarantine fallback) error = %v", err)
	}
	if err := report.ValidateReaderContract(got); err != nil {
		t.Fatalf("ValidateReaderContract(quarantine fallback) error = %v", err)
	}
}

func TestRunLifecycleRecordsFailedAndAbortedStageOutcomes(t *testing.T) {
	for _, tt := range []struct {
		name    string
		outcome model.StageOutcome
	}{
		{name: "failed", outcome: model.StageOutcomeFailed},
		{name: "aborted", outcome: model.StageOutcomeAborted},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result := baseLifecycleResult(time.Now().UTC())
			events := []model.RunEvent{}
			lifecycle, err := newRunLifecycle(&result, "attempt-1", nil, EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
				events = append(events, event)
				return nil
			}), nil, 0)
			if err != nil {
				t.Fatalf("newRunLifecycle() error = %v", err)
			}
			ctx := context.Background()
			operation := func() error { return errors.New("operation failed") }
			if tt.outcome == model.StageOutcomeAborted {
				cancelCtx, cancel := context.WithCancel(context.Background())
				ctx = cancelCtx
				operation = func() error {
					cancel()
					return errors.New("operation failed")
				}
			}
			if err := lifecycle.Start(ctx); err != nil {
				t.Fatalf("Start() error = %v", err)
			}
			wantErr := errors.New("operation failed")
			err = lifecycle.RunStage(ctx, model.DrillStageProbeExecution, operation)
			if err == nil || !strings.Contains(err.Error(), wantErr.Error()) {
				t.Fatalf("RunStage() error = %v, want operation failure", err)
			}
			if got := events[len(events)-1].Outcome; got != tt.outcome {
				t.Fatalf("stage outcome = %q, want %q", got, tt.outcome)
			}
		})
	}
}

func TestRunLifecycleRejectsInvalidTransitions(t *testing.T) {
	result := baseLifecycleResult(time.Now().UTC())
	lifecycle, err := newRunLifecycle(&result, "attempt-1", nil, nil, nil, 0)
	if err != nil {
		t.Fatalf("newRunLifecycle() error = %v", err)
	}
	if err := lifecycle.RunStage(context.Background(), model.DrillStagePreflight, func() error { return nil }); err == nil || !strings.Contains(err.Error(), "not started") {
		t.Fatalf("RunStage() before Start error = %v", err)
	}
	if err := lifecycle.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if err := lifecycle.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "already started") {
		t.Fatalf("second Start() error = %v", err)
	}
	if err := lifecycle.RunStage(context.Background(), "future", func() error { return nil }); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("unknown stage error = %v", err)
	}
	if err := lifecycle.RunStage(context.Background(), model.DrillStagePreflight, nil); err == nil || !strings.Contains(err.Error(), "operation") {
		t.Fatalf("nil operation error = %v", err)
	}
	if _, err := lifecycle.Finish(context.Background(), model.DrillStatusUnknown, nil); err == nil || !strings.Contains(err.Error(), "terminal status") {
		t.Fatalf("non-terminal Finish() error = %v", err)
	}
	if _, err := lifecycle.Finish(context.Background(), model.DrillStatusPassed, nil); err != nil {
		t.Fatalf("Finish() error = %v", err)
	}
	if _, err := lifecycle.Finish(context.Background(), model.DrillStatusPassed, nil); err == nil || !strings.Contains(err.Error(), "already finished") {
		t.Fatalf("second Finish() error = %v", err)
	}
}

func TestRunLifecycleReturnsUnresolvedTerminalErrorWithoutChangingStatus(t *testing.T) {
	result := baseLifecycleResult(time.Now().UTC())
	reports := []model.DrillResult{}
	wantErr := errors.New("event store unavailable")
	terminalCalls := 0
	lifecycle, err := newRunLifecycle(
		&result,
		"attempt-1",
		evidenceSinkFunc(func(_ context.Context, result model.DrillResult) error {
			reports = append(reports, result)
			return nil
		}),
		EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
			if event.Type == model.RunEventFinished {
				terminalCalls++
				return wantErr
			}
			return nil
		}),
		nil,
		0,
	)
	if err != nil {
		t.Fatalf("newRunLifecycle() error = %v", err)
	}
	if err := lifecycle.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	got, err := lifecycle.Finish(context.Background(), model.DrillStatusPassed, nil)
	if !errors.Is(err, wantErr) || !strings.Contains(err.Error(), "finalize terminal run event") {
		t.Fatalf("Finish() error = %v, want event error", err)
	}
	if got.Status != model.DrillStatusPassed || got.Failure != nil {
		t.Fatalf("unexpected final result %#v", got)
	}
	if len(reports) != 1 || reports[0].Status != model.DrillStatusPassed {
		t.Fatalf("terminal delivery error changed persisted report: %#v", reports)
	}
	if terminalCalls != 3 {
		t.Fatalf("terminal calls = %d, want three exact attempts", terminalCalls)
	}
}

func TestRunLifecyclePreservesPassedStatusWhenVisibleTerminalWriteRemainsUnconfirmed(t *testing.T) {
	result := baseLifecycleResult(time.Now().UTC())
	wantErr := errors.New("directory sync outcome uncertain")
	attempts := []model.RunEvent{}
	reports := []model.DrillResult{}
	var visibleTerminal *model.RunEvent
	lifecycle, err := newRunLifecycle(
		&result,
		"attempt-1",
		evidenceSinkFunc(func(_ context.Context, result model.DrillResult) error {
			reports = append(reports, result)
			return nil
		}),
		EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
			attempts = append(attempts, event)
			if event.Type != model.RunEventFinished {
				return nil
			}
			// Model writeImmutable's hard-link-visible boundary: the final
			// pathname contains the event before its parent-directory sync can
			// confirm durability. Every exact retry sees the same visible file,
			// but this sink deliberately keeps returning the uncertain outcome.
			if visibleTerminal == nil {
				copy := event
				visibleTerminal = &copy
			} else if !reflect.DeepEqual(*visibleTerminal, event) {
				return errors.New("immutable event collision")
			}
			return wantErr
		}),
		nil,
		0,
	)
	if err != nil {
		t.Fatalf("newRunLifecycle() error = %v", err)
	}
	if err := lifecycle.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	got, err := lifecycle.Finish(context.Background(), model.DrillStatusPassed, nil)
	if !errors.Is(err, wantErr) || !strings.Contains(err.Error(), "finalize terminal run event") {
		t.Fatalf("Finish() error = %v, want terminal event failure", err)
	}
	if got.Status != model.DrillStatusPassed || got.Failure != nil ||
		len(reports) != 1 || reports[0].Status != model.DrillStatusPassed {
		t.Fatalf("unexpected finalization result=%#v reports=%#v", got, reports)
	}
	if visibleTerminal == nil || visibleTerminal.Type != model.RunEventFinished ||
		visibleTerminal.Status != model.DrillStatusPassed {
		t.Fatalf("visible terminal event = %#v, want passed", visibleTerminal)
	}
	if len(attempts) != 4 {
		t.Fatalf("terminal attempts = %#v, want run_started plus three exact terminal attempts", attempts)
	}
	first := attempts[1]
	if first.Type != model.RunEventFinished || first.Status != model.DrillStatusPassed ||
		!reflect.DeepEqual(attempts[2], first) || !reflect.DeepEqual(attempts[3], first) {
		t.Fatalf("terminal attempts are not exact immutable retries: %#v", attempts[1:])
	}
}

func TestRunLifecycleReconcilesUncertainAcceptedTerminalEvent(t *testing.T) {
	result := baseLifecycleResult(time.Now().UTC())
	wantErr := errors.New("directory sync outcome uncertain")
	var accepted *model.RunEvent
	attempts := []model.RunEvent{}
	reports := []model.DrillResult{}
	lifecycle, err := newRunLifecycle(
		&result,
		"attempt-1",
		evidenceSinkFunc(func(_ context.Context, result model.DrillResult) error {
			reports = append(reports, result)
			return nil
		}),
		EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
			attempts = append(attempts, event)
			if event.Type != model.RunEventFinished {
				return nil
			}
			if accepted == nil {
				copy := event
				accepted = &copy
				return wantErr
			}
			if !reflect.DeepEqual(event, *accepted) {
				return errors.New("immutable collision")
			}
			return nil
		}),
		nil,
		0,
	)
	if err != nil {
		t.Fatalf("newRunLifecycle() error = %v", err)
	}
	if err := lifecycle.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	got, err := lifecycle.Finish(context.Background(), model.DrillStatusPassed, nil)
	if err != nil {
		t.Fatalf("Finish() error = %v", err)
	}
	if got.Status != model.DrillStatusPassed || len(reports) != 1 || reports[0].Status != model.DrillStatusPassed {
		t.Fatalf("reconciled terminal event changed result=%#v reports=%#v", got, reports)
	}
	if len(attempts) != 3 || !reflect.DeepEqual(attempts[1], attempts[2]) {
		t.Fatalf("terminal retry was not byte-equivalent: %#v", attempts)
	}
}

func TestRunLifecycleReconcilesPendingEventsWithoutHistoryGhosts(t *testing.T) {
	wantErr := errors.New("directory sync outcome uncertain")
	tests := []struct {
		name       string
		uncertain  model.RunEventType
		finish     model.DrillStatus
		wantStatus model.DrillStatus
		wantTypes  []model.RunEventType
	}{
		{
			name:       "run started",
			uncertain:  model.RunEventStarted,
			finish:     model.DrillStatusFailed,
			wantStatus: model.DrillStatusFailed,
			wantTypes:  []model.RunEventType{model.RunEventStarted, model.RunEventFinished},
		},
		{
			name:       "stage started",
			uncertain:  model.RunEventStageStarted,
			finish:     model.DrillStatusFailed,
			wantStatus: model.DrillStatusFailed,
			wantTypes:  []model.RunEventType{model.RunEventStarted, model.RunEventStageStarted, model.RunEventFinished},
		},
		{
			name:       "run finished",
			uncertain:  model.RunEventFinished,
			finish:     model.DrillStatusPassed,
			wantStatus: model.DrillStatusPassed,
			wantTypes:  []model.RunEventType{model.RunEventStarted, model.RunEventFinished},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := baseLifecycleResult(time.Now().UTC())
			reports := []model.DrillResult{}
			stored := map[uint64]model.RunEvent{}
			remainingSyncFailures := 2
			lifecycle, err := newRunLifecycle(
				&result,
				"attempt-1",
				evidenceSinkFunc(func(_ context.Context, result model.DrillResult) error {
					reports = append(reports, result)
					return nil
				}),
				EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
					if existing, found := stored[event.Sequence]; found && !reflect.DeepEqual(existing, event) {
						return errors.New("immutable event collision")
					}
					stored[event.Sequence] = event
					if event.Type == tt.uncertain && remainingSyncFailures > 0 {
						remainingSyncFailures--
						return wantErr
					}
					return nil
				}),
				nil,
				0,
			)
			if err != nil {
				t.Fatalf("newRunLifecycle() error = %v", err)
			}

			startErr := lifecycle.Start(context.Background())
			var runErr error
			if tt.uncertain == model.RunEventStarted {
				if !errors.Is(startErr, wantErr) {
					t.Fatalf("Start() error = %v, want uncertainty", startErr)
				}
				runErr = startErr
			} else {
				if startErr != nil {
					t.Fatalf("Start() error = %v", startErr)
				}
				if tt.uncertain == model.RunEventStageStarted {
					runErr = lifecycle.RunStage(context.Background(), model.DrillStagePreflight, func() error {
						t.Fatal("operation ran before uncertain stage_started was reconciled")
						return nil
					})
					if !errors.Is(runErr, wantErr) {
						t.Fatalf("RunStage() error = %v, want uncertainty", runErr)
					}
				}
			}
			if tt.finish == model.DrillStatusFailed {
				result.Failure = model.NewDrillFailure(model.DrillStageReportWrite, runErr, nil)
			}
			got, finishErr := lifecycle.Finish(context.Background(), tt.finish, runErr)
			if tt.finish == model.DrillStatusPassed && finishErr != nil {
				t.Fatalf("Finish() error = %v", finishErr)
			}
			if got.Status != tt.wantStatus || len(reports) != 1 || reports[0].Status != tt.wantStatus {
				t.Fatalf("result=%#v reports=%#v", got, reports)
			}
			if len(stored) != len(tt.wantTypes) {
				t.Fatalf("stored events = %#v, want %v", stored, tt.wantTypes)
			}
			for index, wantType := range tt.wantTypes {
				event := stored[uint64(index+1)]
				if event.Type != wantType {
					t.Fatalf("event %d type = %q, want %q: %#v", index+1, event.Type, wantType, event)
				}
				if event.Type == model.RunEventFinished && event.Status != tt.wantStatus {
					t.Fatalf("terminal event status = %q, report status = %q", event.Status, tt.wantStatus)
				}
			}
		})
	}
}

func TestRunLifecycleSuppressesTerminalEventAfterRejectedRunStart(t *testing.T) {
	result := baseLifecycleResult(time.Now().UTC())
	wantErr := errors.New("reject run start")
	attempts := []model.RunEvent{}
	lifecycle, err := newRunLifecycle(
		&result,
		"attempt-1",
		evidenceSinkFunc(func(context.Context, model.DrillResult) error { return nil }),
		EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
			attempts = append(attempts, event)
			if event.Type == model.RunEventStarted {
				return wantErr
			}
			return nil
		}),
		nil,
		0,
	)
	if err != nil {
		t.Fatalf("newRunLifecycle() error = %v", err)
	}
	if err := lifecycle.Start(context.Background()); !errors.Is(err, wantErr) {
		t.Fatalf("Start() error = %v, want run start failure", err)
	}
	got, err := lifecycle.Finish(context.Background(), model.DrillStatusFailed, wantErr)
	if !errors.Is(err, wantErr) || got.Status != model.DrillStatusFailed {
		t.Fatalf("Finish() = (%#v, %v)", got, err)
	}
	if len(attempts) != 3 || attempts[0].Type != model.RunEventStarted ||
		!reflect.DeepEqual(attempts[0], attempts[1]) ||
		!reflect.DeepEqual(attempts[0], attempts[2]) {
		t.Fatalf("events after rejected run start = %#v", attempts)
	}
}

func TestRunLifecycleRetriesRejectedFailedTerminalEvent(t *testing.T) {
	result := baseLifecycleResult(time.Now().UTC())
	wantRunErr := errors.New("probe failed")
	wantEventErr := errors.New("terminal write unavailable")
	attempts := []model.RunEvent{}
	terminalCalls := 0
	lifecycle, err := newRunLifecycle(
		&result,
		"attempt-1",
		nil,
		EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
			attempts = append(attempts, event)
			if event.Type == model.RunEventFinished {
				terminalCalls++
				if terminalCalls == 1 {
					return wantEventErr
				}
			}
			return nil
		}),
		nil,
		0,
	)
	if err != nil {
		t.Fatalf("newRunLifecycle() error = %v", err)
	}
	if err := lifecycle.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	result.Failure = model.NewDrillFailure(model.DrillStageProbeExecution, wantRunErr, nil)
	got, err := lifecycle.Finish(context.Background(), model.DrillStatusFailed, wantRunErr)
	if !errors.Is(err, wantRunErr) || errors.Is(err, wantEventErr) {
		t.Fatalf("Finish() error = %v", err)
	}
	if got.Status != model.DrillStatusFailed || terminalCalls != 2 {
		t.Fatalf("result=%#v terminal_calls=%d", got, terminalCalls)
	}
	first, second := attempts[len(attempts)-2], attempts[len(attempts)-1]
	if first.Sequence != second.Sequence || first.Status != model.DrillStatusFailed || second.Status != model.DrillStatusFailed {
		t.Fatalf("terminal attempts = %#v and %#v", first, second)
	}
}

func TestRunLifecycleSuppressesTerminalWhenDeliveryFails(t *testing.T) {
	result := baseLifecycleResult(time.Now().UTC())
	wantErr := errors.New("report store unavailable")
	events := []model.RunEvent{}
	reportCalls := 0
	lifecycle, err := newRunLifecycle(
		&result,
		"attempt-1",
		evidenceSinkFunc(func(context.Context, model.DrillResult) error {
			reportCalls++
			return wantErr
		}),
		EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
			events = append(events, event)
			return nil
		}),
		nil,
		0,
	)
	if err != nil {
		t.Fatalf("newRunLifecycle() error = %v", err)
	}
	if err := lifecycle.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	got, err := lifecycle.Finish(context.Background(), model.DrillStatusPassed, nil)
	if !errors.Is(err, wantErr) {
		t.Fatalf("Finish() error = %v, want report error", err)
	}
	if got.Status != model.DrillStatusPassed || got.Failure != nil {
		t.Fatalf("unexpected final result %#v", got)
	}
	if reportCalls != 1 {
		t.Fatalf("report calls = %d, want one attempt", reportCalls)
	}
	for _, event := range events {
		if event.Type == model.RunEventFinished {
			t.Fatalf("unresolved report rewrite emitted terminal event: %#v", event)
		}
	}
}

func TestRunLifecyclePreservesDecisionAfterUncertainWrite(t *testing.T) {
	result := baseLifecycleResult(time.Now().UTC())
	wantErr := errors.New("report sync outcome is uncertain")
	reports := []model.DrillResult{}
	lifecycle, err := newRunLifecycle(
		&result,
		"attempt-1",
		evidenceSinkFunc(func(_ context.Context, result model.DrillResult) error {
			reports = append(reports, result)
			if len(reports) <= 2 {
				return wantErr
			}
			return nil
		}),
		nil,
		nil,
		0,
	)
	if err != nil {
		t.Fatalf("newRunLifecycle() error = %v", err)
	}
	if err := lifecycle.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}

	got, err := lifecycle.Finish(context.Background(), model.DrillStatusPassed, nil)
	if !errors.Is(err, wantErr) {
		t.Fatalf("Finish() error = %v, want uncertain write error", err)
	}
	if got.Status != model.DrillStatusPassed || got.Failure != nil {
		t.Fatalf("unexpected final result %#v", got)
	}
	if len(reports) != 1 || !reflect.DeepEqual(reports[0], got) {
		t.Fatalf("unexpected writes: %+v", reports)
	}
}

func TestRunLifecycleFinalizationStageRunsWhenStartEventFails(t *testing.T) {
	result := baseLifecycleResult(time.Now().UTC())
	wantErr := errors.New("event store unavailable")
	operations := 0
	events := []model.RunEvent{}
	lifecycle, err := newRunLifecycle(
		&result,
		"attempt-1",
		nil,
		EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
			if event.Type == model.RunEventStageStarted {
				return wantErr
			}
			events = append(events, event)
			return nil
		}),
		nil,
		0,
	)
	if err != nil {
		t.Fatalf("newRunLifecycle() error = %v", err)
	}
	if err := lifecycle.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	err = lifecycle.RunFinalizationStage(context.Background(), model.DrillStageTargetCleanup, func() error {
		operations++
		return nil
	})
	if operations != 1 {
		t.Fatalf("finalization operation ran %d times, want 1", operations)
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("RunFinalizationStage() error = %v, want event error", err)
	}
	for _, event := range events {
		if event.Type == model.RunEventStageCompleted {
			t.Fatalf("accepted stage_completed without stage_started: %#v", events)
		}
	}
}

func TestNewRunLifecycleValidatesBaseResult(t *testing.T) {
	valid := baseLifecycleResult(time.Now().UTC())
	tests := []struct {
		name string
		edit func(*model.DrillResult)
		want string
	}{
		{name: "nil", edit: nil, want: "result"},
		{name: "id", edit: func(r *model.DrillResult) { r.ID = "" }, want: "id"},
		{name: "id whitespace", edit: func(r *model.DrillResult) { r.ID = " run-1 " }, want: "surrounding whitespace"},
		{name: "id control", edit: func(r *model.DrillResult) { r.ID = "run\n1" }, want: "control characters"},
		{name: "started at", edit: func(r *model.DrillResult) { r.StartedAt = time.Time{} }, want: "started_at"},
		{name: "status", edit: func(r *model.DrillResult) { r.Status = model.DrillStatusPassed }, want: "must start"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var result *model.DrillResult
			if tt.edit != nil {
				copy := valid
				tt.edit(&copy)
				result = &copy
			}
			_, err := newRunLifecycle(result, "attempt-1", nil, nil, nil, 0)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("newRunLifecycle() error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestNewRunLifecycleRejectsInvalidExplicitAttemptID(t *testing.T) {
	result := baseLifecycleResult(time.Now().UTC())
	for _, attemptID := range []string{" attempt-1 ", "attempt\n1", strings.Repeat("a", 513)} {
		_, err := newRunLifecycle(&result, attemptID, nil, nil, nil, 0)
		if err == nil {
			t.Fatalf("newRunLifecycle() accepted invalid attempt id %q", attemptID)
		}
	}
}

func baseLifecycleResult(startedAt time.Time) model.DrillResult {
	return model.DrillResult{
		SchemaVersion:  model.CurrentReportSchemaVersion,
		PGDrillVersion: "pgdrill test",
		ID:             "run-1",
		Target:         model.TargetSpec{Type: model.RestoreTargetLocal},
		RecoveryTarget: model.RecoveryTarget{Type: model.RecoveryTargetLatest},
		StartedAt:      startedAt,
		Status:         model.DrillStatusUnknown,
	}
}

type evidenceSinkFunc func(context.Context, model.DrillResult) error

func (f evidenceSinkFunc) Write(ctx context.Context, result model.DrillResult) error {
	return f(ctx, result)
}
