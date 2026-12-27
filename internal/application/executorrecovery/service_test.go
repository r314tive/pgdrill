package executorrecovery

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/application/inventory"
	"github.com/r314tive/pgdrill/internal/application/runadmission"
	"github.com/r314tive/pgdrill/internal/application/terminalintake"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/planner"
	"github.com/r314tive/pgdrill/internal/policy"
	"github.com/r314tive/pgdrill/internal/report"
	"github.com/r314tive/pgdrill/internal/runspec"
)

const (
	recoveryPrincipal = "executor-1"
	recoveryAttemptID = "attempt-aaaaaaaaaaaaaaaaaaaaaaaa"
	recoveryClaimID   = "claim-aaaaaaaaaaaaaaaaaaaaaaaa"
)

func TestRunOnceWaitsForAuthoritativeExpiryWithoutRenewing(t *testing.T) {
	fixture := newRecoveryFixture(t)
	controller := &controllerStub{
		gets:      []controllerGet{{attempt: fixture.running, found: true}},
		expireErr: controllerstore.ErrAttemptLeaseNotExpired,
	}
	reports := &reportReaderStub{}
	terminal := &terminalStub{}
	service := mustRecoveryService(t, controller, reports, terminal)

	result, err := service.RunOnce(context.Background(), recoveryPrincipal, fixture.startup)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionAwaitingExpiry || result.Attempt.State != controllerstore.AttemptStateRunning {
		t.Fatalf("RunOnce() = %+v", result)
	}
	if controller.expireCalls != 1 || controller.expireActor != recoveryPrincipal ||
		controller.expireReason != expiryReason || controller.expireProof != fixture.assignment.Proof {
		t.Fatalf("expiry request = %+v", controller)
	}
	if terminal.calls != 0 || reports.calls != 1 {
		t.Fatalf("terminal calls = %d, report calls = %d", terminal.calls, reports.calls)
	}
}

func TestRunOnceWithControllerStoreDoesNotMutateBeforeExpiry(t *testing.T) {
	fixture := newRecoveryFixture(t)
	service := mustRecoveryService(
		t,
		fixture.dispatch,
		&reportReaderStub{},
		&terminalStub{},
	)

	result, err := service.RunOnce(context.Background(), recoveryPrincipal, fixture.startup)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionAwaitingExpiry {
		t.Fatalf("RunOnce() action = %q, want %q", result.Action, ActionAwaitingExpiry)
	}
	current, found, err := fixture.dispatch.Get(context.Background(), recoveryAttemptID)
	if err != nil || !found {
		t.Fatalf("Get() found=%v, err=%v", found, err)
	}
	if current.State != controllerstore.AttemptStateRunning || current.Lease == nil ||
		current.LastEventSequence != fixture.running.LastEventSequence ||
		!current.UpdatedAt.Equal(fixture.running.UpdatedAt) ||
		!current.Lease.ExpiresAt.Equal(fixture.running.Lease.ExpiresAt) {
		t.Fatalf("attempt changed before expiry: before=%+v after=%+v", fixture.running, current)
	}
}

func TestRunOnceQuarantinesExpiredUnknownOutcome(t *testing.T) {
	fixture := newRecoveryFixture(t)
	reconciled := reconciliationAttempt(fixture.running)
	controller := &controllerStub{
		gets:         []controllerGet{{attempt: fixture.running, found: true}},
		expireResult: reconciled,
	}
	service := mustRecoveryService(t, controller, &reportReaderStub{}, &terminalStub{})

	result, err := service.RunOnce(context.Background(), recoveryPrincipal, fixture.startup)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionReconciliationRequired ||
		result.Attempt.State != controllerstore.AttemptStateReconciliationRequired ||
		result.ReportFound {
		t.Fatalf("RunOnce() = %+v", result)
	}
}

func TestRunOncePublishesRetainedReport(t *testing.T) {
	fixture := newRecoveryFixture(t)
	identity, err := report.IdentifyProduced(fixture.report)
	if err != nil {
		t.Fatal(err)
	}
	terminalAttempt := completedAttempt(fixture.running, fixture.report, identity)
	controller := &controllerStub{gets: []controllerGet{{attempt: fixture.running, found: true}}}
	reports := &reportReaderStub{value: fixture.report, found: true}
	terminal := &terminalStub{result: terminalintake.CompleteResult{
		Attempt: terminalAttempt, ReportIdentity: identity, Created: true,
	}}
	service := mustRecoveryService(t, controller, reports, terminal)

	result, err := service.RunOnce(context.Background(), recoveryPrincipal, fixture.startup)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionTerminalCommitted || !result.ReportFound ||
		result.ReportIdentity != identity || result.Attempt.State != controllerstore.AttemptStateTerminal {
		t.Fatalf("RunOnce() = %+v", result)
	}
	if terminal.calls != 1 || terminal.principal != recoveryPrincipal ||
		terminal.request.Proof != fixture.assignment.Proof || controller.expireCalls != 0 {
		t.Fatalf("terminal request = %+v, expiry calls = %d", terminal, controller.expireCalls)
	}
}

func TestRunOnceResolvesUncertainTerminalResponse(t *testing.T) {
	fixture := newRecoveryFixture(t)
	identity, err := report.IdentifyProduced(fixture.report)
	if err != nil {
		t.Fatal(err)
	}
	terminalAttempt := completedAttempt(fixture.running, fixture.report, identity)
	controller := &controllerStub{gets: []controllerGet{
		{attempt: fixture.running, found: true},
		{attempt: terminalAttempt, found: true},
	}}
	service := mustRecoveryService(
		t,
		controller,
		&reportReaderStub{value: fixture.report, found: true},
		&terminalStub{
			result: terminalintake.CompleteResult{
				Attempt: terminalAttempt, ReportIdentity: identity,
			},
			errs: []error{errors.New("terminal response lost"), nil},
		},
	)

	result, err := service.RunOnce(context.Background(), recoveryPrincipal, fixture.startup)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionTerminalCommitted || result.ReportIdentity != identity ||
		controller.getCalls != 2 {
		t.Fatalf("RunOnce() = %+v, controller reads = %d", result, controller.getCalls)
	}
}

func TestRunOnceResolvesConcurrentExpiry(t *testing.T) {
	fixture := newRecoveryFixture(t)
	reconciled := reconciliationAttempt(fixture.running)
	controller := &controllerStub{
		gets: []controllerGet{
			{attempt: fixture.running, found: true},
			{attempt: reconciled, found: true},
		},
		expireErr: controllerstore.ErrAttemptConflict,
	}
	service := mustRecoveryService(t, controller, &reportReaderStub{}, &terminalStub{})

	result, err := service.RunOnce(context.Background(), recoveryPrincipal, fixture.startup)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionReconciliationRequired || controller.getCalls != 2 {
		t.Fatalf("RunOnce() = %+v, controller reads = %d", result, controller.getCalls)
	}
}

func TestRunOnceRecognizesSettledControllerStates(t *testing.T) {
	fixture := newRecoveryFixture(t)
	identity, err := report.IdentifyProduced(fixture.report)
	if err != nil {
		t.Fatal(err)
	}
	replacementRunning := replacementRunningAttempt(fixture.running)
	tests := []struct {
		name       string
		attempt    controllerstore.Attempt
		report     model.DrillResult
		reportSeen bool
		want       Action
	}{
		{
			name: "terminal", attempt: completedAttempt(fixture.running, fixture.report, identity),
			report: fixture.report, reportSeen: true, want: ActionTerminalCommitted,
		},
		{
			name: "reconciliation required", attempt: reconciliationAttempt(fixture.running),
			want: ActionReconciliationRequired,
		},
		{name: "queued after reconciliation", attempt: queuedAttempt(fixture.running), want: ActionAuthorityChanged},
		{name: "new lease", attempt: replacementLeaseAttempt(fixture.running), want: ActionAuthorityChanged},
		{name: "replacement running", attempt: replacementRunning, want: ActionAuthorityChanged},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			terminal := &terminalStub{}
			if test.want == ActionTerminalCommitted {
				terminal.result = terminalintake.CompleteResult{
					Attempt: test.attempt, ReportIdentity: identity,
				}
			}
			service := mustRecoveryService(
				t,
				&controllerStub{gets: []controllerGet{{attempt: test.attempt, found: true}}},
				&reportReaderStub{value: test.report, found: test.reportSeen},
				terminal,
			)
			result, err := service.RunOnce(context.Background(), recoveryPrincipal, fixture.startup)
			if err != nil {
				t.Fatal(err)
			}
			if result.Action != test.want {
				t.Fatalf("RunOnce() action = %q, want %q", result.Action, test.want)
			}
		})
	}
}

func TestRunOnceFailsClosedOnDivergence(t *testing.T) {
	fixture := newRecoveryFixture(t)
	identity, err := report.IdentifyProduced(fixture.report)
	if err != nil {
		t.Fatal(err)
	}
	badTerminal := completedAttempt(fixture.running, fixture.report, identity)
	badTerminal.Terminal.ReportDigest = "sha256:" + repeatHex("b")
	terminalWithoutEvent := completedAttempt(fixture.running, fixture.report, identity)
	terminalWithoutEvent.LastEventSequence = fixture.startup.Observation.EventSequence
	renewalWithoutEvent := cloneAttempt(fixture.running)
	renewalWithoutEvent.Lease.ExpiresAt = renewalWithoutEvent.Lease.ExpiresAt.Add(time.Minute)
	replacementWithoutEvent := replacementRunningAttempt(fixture.running)
	replacementWithoutEvent.LastEventSequence = fixture.startup.Observation.EventSequence
	queuedTooSoon := queuedAttempt(fixture.running)
	queuedTooSoon.LastEventSequence = fixture.startup.Observation.EventSequence + 1
	replacementLeaseTooSoon := replacementLeaseAttempt(fixture.running)
	replacementLeaseTooSoon.LastEventSequence = fixture.startup.Observation.EventSequence + 2
	replacementRunningTooSoon := replacementRunningAttempt(fixture.running)
	replacementRunningTooSoon.LastEventSequence = fixture.startup.Observation.EventSequence + 3
	queuedBeforeDeadline := queuedAttempt(fixture.running)
	queuedBeforeDeadline.UpdatedAt = fixture.startup.Observation.ObservedAt
	reconciliationBeforeDeadline := reconciliationAttempt(fixture.running)
	reconciliationBeforeDeadline.UpdatedAt = fixture.startup.Observation.ObservedAt
	replacementBeforeDeadline := replacementLeaseAttempt(fixture.running)
	replacementBeforeDeadline.Lease.IssuedAt = fixture.startup.Observation.ObservedAt
	replacementBeforeDeadline.UpdatedAt = fixture.startup.Observation.ObservedAt
	replacementBeforeDeadline.Lease.ExpiresAt = fixture.startup.Observation.ControllerExpiresAt.Add(time.Minute)
	runningWithTerminal := cloneAttempt(fixture.running)
	runningWithTerminal.Terminal = &controllerstore.AttemptTerminalRecord{
		Status: string(fixture.report.Status), ReportDigest: identity.Digest,
		OccurredAt: runningWithTerminal.UpdatedAt,
	}
	reconciliationWithTerminal := reconciliationAttempt(fixture.running)
	reconciliationWithTerminal.Terminal = runningWithTerminal.Terminal
	terminalWithWrongTime := completedAttempt(fixture.running, fixture.report, identity)
	terminalWithWrongTime.Terminal.OccurredAt = terminalWithWrongTime.UpdatedAt.Add(time.Second)
	regressed := fixture.running
	regressed.State = controllerstore.AttemptStateLeased
	tests := []struct {
		name       string
		principal  string
		attempt    controllerstore.Attempt
		found      bool
		report     model.DrillResult
		reportSeen bool
		readErr    error
		want       error
	}{
		{name: "missing controller attempt", principal: recoveryPrincipal, want: ErrControllerAttemptMissing},
		{
			name: "controller identity mismatch", principal: recoveryPrincipal,
			attempt: mutateRunID(fixture.running), found: true, want: ErrControllerAttemptMismatch,
		},
		{
			name: "event sequence regression", principal: recoveryPrincipal,
			attempt: mutateSequence(fixture.running), found: true, want: ErrControllerAttemptMismatch,
		},
		{
			name: "state changed at startup event sequence", principal: recoveryPrincipal,
			attempt: terminalWithoutEvent, found: true, report: fixture.report, reportSeen: true,
			want: ErrControllerAttemptMismatch,
		},
		{
			name: "lease renewed at startup event sequence", principal: recoveryPrincipal,
			attempt: renewalWithoutEvent, found: true, want: ErrControllerAttemptMismatch,
		},
		{
			name: "claim replaced at startup event sequence", principal: recoveryPrincipal,
			attempt: replacementWithoutEvent, found: true, want: ErrControllerAttemptMismatch,
		},
		{
			name: "queued without expiry and reconciliation events", principal: recoveryPrincipal,
			attempt: queuedTooSoon, found: true, want: ErrControllerAttemptMismatch,
		},
		{
			name: "replacement lease without complete transition path", principal: recoveryPrincipal,
			attempt: replacementLeaseTooSoon, found: true, want: ErrControllerAttemptMismatch,
		},
		{
			name: "replacement running without complete transition path", principal: recoveryPrincipal,
			attempt: replacementRunningTooSoon, found: true, want: ErrControllerAttemptMismatch,
		},
		{
			name: "queued transition before retained deadline", principal: recoveryPrincipal,
			attempt: queuedBeforeDeadline, found: true, want: ErrControllerAttemptMismatch,
		},
		{
			name: "reconciliation transition before retained deadline", principal: recoveryPrincipal,
			attempt: reconciliationBeforeDeadline, found: true, want: ErrControllerAttemptMismatch,
		},
		{
			name: "replacement claim before retained deadline", principal: recoveryPrincipal,
			attempt: replacementBeforeDeadline, found: true, want: ErrControllerAttemptMismatch,
		},
		{
			name: "running state with terminal record", principal: recoveryPrincipal,
			attempt: runningWithTerminal, found: true, want: ErrControllerAttemptMismatch,
		},
		{
			name: "reconciliation state with terminal record", principal: recoveryPrincipal,
			attempt: reconciliationWithTerminal, found: true, want: ErrControllerAttemptMismatch,
		},
		{
			name: "terminal occurrence differs from update time", principal: recoveryPrincipal,
			attempt: terminalWithWrongTime, found: true, report: fixture.report, reportSeen: true,
			want: ErrControllerAttemptMismatch,
		},
		{
			name: "running state regression", principal: recoveryPrincipal,
			attempt: regressed, found: true, want: ErrControllerAttemptMismatch,
		},
		{
			name: "terminal report missing", principal: recoveryPrincipal,
			attempt: completedAttempt(fixture.running, fixture.report, identity), found: true,
			want: ErrTerminalReportMissing,
		},
		{
			name: "terminal digest mismatch", principal: recoveryPrincipal,
			attempt: badTerminal, found: true, report: fixture.report, reportSeen: true,
			want: ErrTerminalReportMismatch,
		},
		{
			name: "unreadable report", principal: recoveryPrincipal,
			attempt: fixture.running, found: true, readErr: errors.New("history unavailable"),
		},
		{
			name: "wrong principal", principal: "executor-2",
			want: executorprincipal.ErrLeaseHolderMismatch,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			controller := &controllerStub{gets: []controllerGet{{attempt: test.attempt, found: test.found}}}
			service := mustRecoveryService(
				t,
				controller,
				&reportReaderStub{value: test.report, found: test.reportSeen, err: test.readErr},
				&terminalStub{},
			)
			_, err := service.RunOnce(context.Background(), test.principal, fixture.startup)
			want := test.want
			if test.readErr != nil {
				want = test.readErr
			}
			if err == nil || !errors.Is(err, want) {
				t.Fatalf("RunOnce() error = %v, want %v", err, want)
			}
		})
	}
}

func TestRunOnceConvergesAfterTransitionRaces(t *testing.T) {
	fixture := newRecoveryFixture(t)
	replacementRunning := replacementRunningAttempt(fixture.running)
	changedWithoutEvent := cloneAttempt(fixture.running)
	changedWithoutEvent.Lease.ExpiresAt = changedWithoutEvent.Lease.ExpiresAt.Add(time.Minute)
	want := errors.New("transition response unavailable")
	tests := []struct {
		name       string
		report     bool
		settled    controllerstore.Attempt
		wantAction Action
		wantError  bool
	}{
		{name: "expiry raced with requeue", settled: queuedAttempt(fixture.running), wantAction: ActionAuthorityChanged},
		{name: "expiry raced with replacement lease", settled: replacementLeaseAttempt(fixture.running), wantAction: ActionAuthorityChanged},
		{name: "expiry raced with replacement running", settled: replacementRunning, wantAction: ActionAuthorityChanged},
		{name: "expiry did not commit", settled: fixture.running, wantError: true},
		{name: "terminal raced with expiry", report: true, settled: reconciliationAttempt(fixture.running), wantAction: ActionReconciliationRequired},
		{name: "terminal raced with requeue", report: true, settled: queuedAttempt(fixture.running), wantAction: ActionAuthorityChanged},
		{name: "lease changed without event", settled: changedWithoutEvent, wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			controller := &controllerStub{
				gets: []controllerGet{
					{attempt: fixture.running, found: true},
					{attempt: test.settled, found: true},
				},
				expireErr: want,
			}
			reports := &reportReaderStub{}
			terminal := &terminalStub{err: want}
			if test.report {
				reports.value = fixture.report
				reports.found = true
			}
			service := mustRecoveryService(t, controller, reports, terminal)
			result, err := service.RunOnce(context.Background(), recoveryPrincipal, fixture.startup)
			if test.wantError {
				if !errors.Is(err, want) {
					t.Fatalf("RunOnce() error = %v, want transition error", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if result.Action != test.wantAction || result.ReportFound != test.report {
				t.Fatalf("RunOnce() = %+v", result)
			}
		})
	}
}

func TestRunOnceRejectsInvalidTransitionResponses(t *testing.T) {
	fixture := newRecoveryFixture(t)
	identity, err := report.IdentifyProduced(fixture.report)
	if err != nil {
		t.Fatal(err)
	}
	badCompletion := completedAttempt(fixture.running, fixture.report, identity)
	badCompletion.Terminal.Status = "passed"
	completionWithoutEvent := completedAttempt(fixture.running, fixture.report, identity)
	completionWithoutEvent.LastEventSequence = fixture.running.LastEventSequence
	terminalRetryChanged := completedAttempt(fixture.running, fixture.report, identity)
	changedTerminalResult := cloneAttempt(terminalRetryChanged)
	changedTerminalResult.LastEventSequence++
	changedTerminalResult.UpdatedAt = changedTerminalResult.UpdatedAt.Add(time.Second)
	changedTerminalResult.Terminal.OccurredAt = changedTerminalResult.UpdatedAt
	badLease := cloneAttempt(fixture.running)
	badLease.Lease.LeaseID = repeatHex("d")
	badReconciliation := reconciliationAttempt(fixture.running)
	badReconciliation.Lease = replacementLeaseAttempt(fixture.running).Lease
	expiryWithoutEvent := reconciliationAttempt(fixture.running)
	expiryWithoutEvent.LastEventSequence = fixture.running.LastEventSequence
	badReplacement := replacementLeaseAttempt(fixture.running)
	badReplacement.Lease.LeaseID = ""
	tests := []struct {
		name       string
		current    controllerstore.Attempt
		report     model.DrillResult
		reportSeen bool
		expired    controllerstore.Attempt
		completed  terminalintake.CompleteResult
		want       error
	}{
		{
			name: "same claim with different lease", current: badLease,
			want: ErrControllerAttemptMismatch,
		},
		{
			name: "reconciliation under replacement lease", current: badReconciliation,
			want: ErrControllerAttemptMismatch,
		},
		{
			name: "malformed replacement lease", current: badReplacement,
			want: ErrControllerAttemptMismatch,
		},
		{
			name: "expiry returned running", current: fixture.running,
			expired: fixture.running, want: ErrControllerAttemptMismatch,
		},
		{
			name: "expiry did not append event", current: fixture.running,
			expired: expiryWithoutEvent, want: ErrControllerAttemptMismatch,
		},
		{
			name: "terminal intake returned different status", current: fixture.running,
			report: fixture.report, reportSeen: true,
			completed: terminalintake.CompleteResult{Attempt: badCompletion, ReportIdentity: identity},
			want:      ErrControllerAttemptMismatch,
		},
		{
			name: "terminal intake did not append event", current: fixture.running,
			report: fixture.report, reportSeen: true,
			completed: terminalintake.CompleteResult{
				Attempt: completionWithoutEvent, ReportIdentity: identity,
			},
			want: ErrControllerAttemptMismatch,
		},
		{
			name: "terminal retry changed committed event", current: terminalRetryChanged,
			report: fixture.report, reportSeen: true,
			completed: terminalintake.CompleteResult{
				Attempt: changedTerminalResult, ReportIdentity: identity,
			},
			want: ErrControllerAttemptMismatch,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			controller := &controllerStub{
				gets:         []controllerGet{{attempt: test.current, found: true}},
				expireResult: test.expired,
			}
			service := mustRecoveryService(
				t,
				controller,
				&reportReaderStub{value: test.report, found: test.reportSeen},
				&terminalStub{result: test.completed},
			)
			_, err := service.RunOnce(context.Background(), recoveryPrincipal, fixture.startup)
			if !errors.Is(err, test.want) {
				t.Fatalf("RunOnce() error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestRunOnceRejectsReportIdentityAndControllerReadFailures(t *testing.T) {
	fixture := newRecoveryFixture(t)
	wrongReport := fixture.report
	wrongReport.AttemptID = "attempt-bbbbbbbbbbbbbbbbbbbbbbbb"
	readErr := errors.New("controller read failed")
	tests := []struct {
		name       string
		controller *controllerStub
		reports    *reportReaderStub
		want       error
	}{
		{
			name:       "wrong report identity",
			controller: &controllerStub{gets: []controllerGet{{attempt: fixture.running, found: true}}},
			reports:    &reportReaderStub{value: wrongReport, found: true}, want: ErrTerminalReportMismatch,
		},
		{
			name:       "controller read failure",
			controller: &controllerStub{gets: []controllerGet{{err: readErr}}},
			reports:    &reportReaderStub{}, want: readErr,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service := mustRecoveryService(t, test.controller, test.reports, &terminalStub{})
			_, err := service.RunOnce(context.Background(), recoveryPrincipal, fixture.startup)
			if !errors.Is(err, test.want) {
				t.Fatalf("RunOnce() error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestRunOnceRejectsLeaseExpiryRegressionFromStartupObservation(t *testing.T) {
	fixture := newRecoveryFixture(t)
	startup := fixture.startup
	startup.Observation.ControllerExpiresAt = fixture.running.Lease.ExpiresAt.Add(time.Minute)
	service := mustRecoveryService(
		t,
		&controllerStub{gets: []controllerGet{{attempt: fixture.running, found: true}}},
		&reportReaderStub{},
		&terminalStub{},
	)

	if _, err := service.RunOnce(context.Background(), recoveryPrincipal, startup); !errors.Is(err, ErrControllerAttemptMismatch) {
		t.Fatalf("RunOnce() error = %v, want ErrControllerAttemptMismatch", err)
	}
}

func TestServiceRejectsInvalidConstructionAndContext(t *testing.T) {
	controller := &controllerStub{}
	reports := &reportReaderStub{}
	terminal := &terminalStub{}
	if _, err := New(nil, reports, terminal); err == nil {
		t.Fatal("New(nil controller) succeeded")
	}
	if _, err := New(controller, nil, terminal); err == nil {
		t.Fatal("New(nil reports) succeeded")
	}
	if _, err := New(controller, reports, nil); err == nil {
		t.Fatal("New(nil terminal) succeeded")
	}
	var service *Service
	if _, err := service.RunOnce(context.Background(), recoveryPrincipal, executor.StartupAssignment{}); err == nil {
		t.Fatal("nil Service.RunOnce() succeeded")
	}
	service = mustRecoveryService(t, controller, reports, terminal)
	var nilContext context.Context
	if _, err := service.RunOnce(nilContext, recoveryPrincipal, executor.StartupAssignment{}); err == nil {
		t.Fatal("RunOnce(nil context) succeeded")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.RunOnce(canceled, recoveryPrincipal, executor.StartupAssignment{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("RunOnce(canceled) error = %v", err)
	}
}

type recoveryFixture struct {
	assignment attemptdispatch.Assignment
	dispatch   *attemptdispatch.Service
	startup    executor.StartupAssignment
	running    controllerstore.Attempt
	report     model.DrillResult
}

func newRecoveryFixture(t *testing.T) recoveryFixture {
	t.Helper()
	ctx := context.Background()
	store, err := controllerstore.Open(ctx, filepath.Join(t.TempDir(), "controller"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	inventoryService, err := inventory.New(store)
	if err != nil {
		t.Fatal(err)
	}
	fleet, err := planner.LoadFile(filepath.Join("..", "..", "planner", "testdata", "fleet.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	clearRecoveryFleetRevisions(&fleet)
	inventorySnapshot, err := inventoryService.Replace(ctx, inventory.ReplaceRequest{
		ExpectedGeneration: 0, ActorID: "operator-1",
		Reason: "running recovery fixture", Fleet: fleet,
	})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planner.Build(inventorySnapshot.Fleet)
	if err != nil {
		t.Fatal(err)
	}
	admissions, err := runadmission.New(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admissions.Admit(ctx, runadmission.AdmitRequest{
		ExpectedInventoryGeneration: inventorySnapshot.Generation,
		ExpectedPlanDigest:          plan.Digest, RunID: plan.Runs[0].RunID,
		ActorID: "operator-1", Reason: "running recovery fixture",
	}); err != nil {
		t.Fatal(err)
	}
	dispatch, err := attemptdispatch.New(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dispatch.Create(ctx, attemptdispatch.CreateRequest{
		RunID: plan.Runs[0].RunID, AttemptID: recoveryAttemptID,
		ActorID: "operator-1", Reason: "running recovery fixture",
	}); err != nil {
		t.Fatal(err)
	}
	epoch, err := store.CurrentAssignmentEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const streamID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if _, err := store.EnrollClaimStream(
		ctx, "test-operator", "test executor enrollment",
		controllerstore.ClaimStreamIdentity{
			StreamID: streamID, ExecutorID: recoveryPrincipal, AssignmentEpoch: epoch.EpochID,
		},
	); err != nil {
		t.Fatal(err)
	}
	claimed, err := dispatch.ClaimNext(ctx, attemptdispatch.ClaimRequest{
		ClaimID: recoveryClaimID, StreamID: streamID, Sequence: 1, ExecutorID: recoveryPrincipal,
		AssignmentEpoch: epoch.EpochID, LeaseDuration: 5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := attemptdispatch.SnapshotAssignment(claimed.Assignment)
	if err != nil {
		t.Fatal(err)
	}
	lease := claimed.Assignment.Attempt.Lease
	record := executor.AssignmentRecord{
		AssignmentDigest: snapshot.Digest(), ClaimID: lease.ClaimID,
		AttemptID: claimed.Assignment.Attempt.AttemptID, RunID: claimed.Assignment.Attempt.RunID,
		SpecDigest:    claimed.Assignment.Attempt.SpecDigest,
		MutationScope: claimed.Assignment.Attempt.MutationScope,
		LeaseID:       lease.LeaseID, HolderID: lease.HolderID, LeaseGeneration: lease.Generation,
		FencingToken: lease.FencingToken, IssuedAt: lease.IssuedAt,
		InitialExpiresAt: lease.ExpiresAt, KnownExpiresAt: lease.ExpiresAt,
		AdmittedAt: lease.IssuedAt, Snapshot: snapshot,
	}
	running, err := dispatch.Start(ctx, recoveryPrincipal, claimed.Assignment.Proof)
	if err != nil {
		t.Fatal(err)
	}
	startup := executor.StartupAssignment{
		Assignment: record, Disposition: executor.StartupDispositionActive,
		Observation: executor.StartupObservation{
			ControllerID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", SessionID: repeatHex("b"),
			Generation: 1, ClaimID: record.ClaimID, AssignmentDigest: record.AssignmentDigest,
			AttemptID: record.AttemptID, LeaseID: record.LeaseID, HolderID: record.HolderID,
			LeaseGeneration: record.LeaseGeneration, FencingToken: record.FencingToken,
			Disposition: executor.StartupDispositionActive, AuthorityState: executor.StartupAuthorityRunning,
			ObservedAt: running.UpdatedAt, ControllerExpiresAt: running.Lease.ExpiresAt,
			EventSequence: running.LastEventSequence,
		},
	}
	return recoveryFixture{
		assignment: claimed.Assignment, dispatch: dispatch, startup: startup, running: running,
		report: recoveryReport(t, plan.Runs[0]),
	}
}

func recoveryReport(t *testing.T, run planner.PlannedRun) model.DrillResult {
	t.Helper()
	spec, err := runspec.New(run.Spec)
	if err != nil {
		t.Fatal(err)
	}
	document := spec.Document()
	startedAt := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	finishedAt := startedAt.Add(time.Minute)
	evaluation, err := policy.Evaluate(document.Policy, document.RecoveryTarget, policy.Facts{
		StartedAt: startedAt, EvaluatedAt: finishedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	result := model.DrillResult{
		SchemaVersion: model.CurrentReportSchemaVersion, PGDrillVersion: "v0.3.0-test",
		ID: run.RunID, AttemptID: recoveryAttemptID, SpecDigest: run.SpecDigest, Spec: &document,
		Cluster: document.Cluster, Provider: document.Source.Provider,
		Target: document.Target.Spec, RecoveryTarget: document.RecoveryTarget,
		StartedAt: startedAt, FinishedAt: finishedAt, Status: model.DrillStatusFailed,
		Failure:  model.NewDrillFailure(model.DrillStagePreflight, errors.New("preflight failed"), nil),
		Evidence: []model.EvidenceRecord{}, Artifacts: []model.ArtifactRef{},
		PolicyEvaluation: &evaluation,
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("recoveryReport() error = %v", err)
	}
	return result
}

type controllerGet struct {
	attempt controllerstore.Attempt
	found   bool
	err     error
}

type controllerStub struct {
	gets         []controllerGet
	getCalls     int
	expireResult controllerstore.Attempt
	expireErr    error
	expireCalls  int
	expireProof  controllerstore.LeaseProof
	expireActor  string
	expireReason string
}

func (c *controllerStub) Get(
	_ context.Context,
	_ string,
) (controllerstore.Attempt, bool, error) {
	index := c.getCalls
	c.getCalls++
	if len(c.gets) == 0 {
		return controllerstore.Attempt{}, false, nil
	}
	if index >= len(c.gets) {
		index = len(c.gets) - 1
	}
	result := c.gets[index]
	return cloneAttempt(result.attempt), result.found, result.err
}

func (c *controllerStub) Expire(
	_ context.Context,
	proof controllerstore.LeaseProof,
	actor string,
	reason string,
) (controllerstore.Attempt, error) {
	c.expireCalls++
	c.expireProof = proof
	c.expireActor = actor
	c.expireReason = reason
	return cloneAttempt(c.expireResult), c.expireErr
}

type reportReaderStub struct {
	value model.DrillResult
	found bool
	err   error
	calls int
}

func (r *reportReaderStub) LoadReport(
	context.Context,
	string,
	string,
) (model.DrillResult, bool, error) {
	r.calls++
	return r.value, r.found, r.err
}

type terminalStub struct {
	result    terminalintake.CompleteResult
	err       error
	errs      []error
	calls     int
	principal string
	request   terminalintake.CompleteRequest
}

func (s *terminalStub) Complete(
	_ context.Context,
	principal string,
	request terminalintake.CompleteRequest,
) (terminalintake.CompleteResult, error) {
	index := s.calls
	s.calls++
	s.principal = principal
	s.request = request
	if index < len(s.errs) {
		return s.result, s.errs[index]
	}
	return s.result, s.err
}

func mustRecoveryService(
	t *testing.T,
	controller Controller,
	reports ReportReader,
	terminal TerminalCompleter,
) *Service {
	t.Helper()
	service, err := New(controller, reports, terminal)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func completedAttempt(
	running controllerstore.Attempt,
	value model.DrillResult,
	identity report.ProducedReportIdentity,
) controllerstore.Attempt {
	result := cloneAttempt(running)
	result.State = controllerstore.AttemptStateTerminal
	result.LastEventSequence++
	result.UpdatedAt = result.UpdatedAt.Add(time.Second)
	result.Lease = nil
	result.Terminal = &controllerstore.AttemptTerminalRecord{
		Status: string(value.Status), ReportDigest: identity.Digest, OccurredAt: result.UpdatedAt,
	}
	return result
}

func reconciliationAttempt(running controllerstore.Attempt) controllerstore.Attempt {
	result := cloneAttempt(running)
	result.State = controllerstore.AttemptStateReconciliationRequired
	result.LastEventSequence++
	result.UpdatedAt = result.Lease.ExpiresAt
	if !result.UpdatedAt.After(running.UpdatedAt) {
		result.UpdatedAt = running.UpdatedAt.Add(time.Nanosecond)
	}
	return result
}

func queuedAttempt(running controllerstore.Attempt) controllerstore.Attempt {
	result := reconciliationAttempt(running)
	result.State = controllerstore.AttemptStateQueued
	result.LastEventSequence++
	result.UpdatedAt = result.UpdatedAt.Add(time.Second)
	result.Lease = nil
	return result
}

func replacementLeaseAttempt(running controllerstore.Attempt) controllerstore.Attempt {
	result := queuedAttempt(running)
	result.State = controllerstore.AttemptStateLeased
	result.LastEventSequence++
	result.UpdatedAt = result.UpdatedAt.Add(time.Second)
	result.Lease = &controllerstore.AttemptLease{
		ClaimID: "claim-bbbbbbbbbbbbbbbbbbbbbbbb", LeaseID: repeatHex("c"),
		Generation: running.Lease.Generation + 1, FencingToken: running.Lease.FencingToken + 1,
		HolderID: "executor-2", IssuedAt: result.UpdatedAt,
		ExpiresAt: result.UpdatedAt.Add(5 * time.Minute),
	}
	return result
}

func replacementRunningAttempt(running controllerstore.Attempt) controllerstore.Attempt {
	result := replacementLeaseAttempt(running)
	result.State = controllerstore.AttemptStateRunning
	result.LastEventSequence++
	result.UpdatedAt = result.UpdatedAt.Add(time.Second)
	return result
}

func cloneAttempt(value controllerstore.Attempt) controllerstore.Attempt {
	result := value
	if value.Lease != nil {
		lease := *value.Lease
		result.Lease = &lease
	}
	if value.Terminal != nil {
		terminal := *value.Terminal
		result.Terminal = &terminal
	}
	return result
}

func mutateRunID(value controllerstore.Attempt) controllerstore.Attempt {
	value.RunID += "-other"
	return value
}

func mutateSequence(value controllerstore.Attempt) controllerstore.Attempt {
	value.LastEventSequence--
	return value
}

func repeatHex(value string) string {
	result := ""
	for len(result) < 64 {
		result += value
	}
	return result[:64]
}

func clearRecoveryFleetRevisions(fleet *planner.Fleet) {
	for index := range fleet.Sources {
		fleet.Sources[index].Revision = ""
	}
	for poolIndex := range fleet.TargetPools {
		fleet.TargetPools[poolIndex].Revision = ""
		for targetIndex := range fleet.TargetPools[poolIndex].Targets {
			fleet.TargetPools[poolIndex].Targets[targetIndex].Revision = ""
		}
	}
	for index := range fleet.ProbeProfiles {
		fleet.ProbeProfiles[index].Revision = ""
	}
	for index := range fleet.RecoveryPolicies {
		fleet.RecoveryPolicies[index].Revision = ""
	}
	for index := range fleet.DrillSets {
		fleet.DrillSets[index].Revision = ""
	}
}
