package heartbeatschedule

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/heartbeatdelivery"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
)

const testClaimID = "claim-aaaaaaaaaaaaaaaaaaaaaaaa"

var (
	testDeadline        = time.Date(2026, 8, 31, 12, 20, 0, 0, time.UTC)
	testRenewalDuration = 10 * time.Minute
)

func TestRunOnceWaitsUntilExplicitDueTime(t *testing.T) {
	config := testConfig()
	now := testDeadline.Add(-config.RenewalLeadTime - time.Nanosecond)
	journal := &fakeJournal{states: []executor.HeartbeatScheduleState{testState(testDeadline)}}
	delivery := &fakeDelivery{}
	service := newTestService(t, journal, delivery, config, now)

	result, err := service.RunOnce(context.Background(), testClaimID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionWait || result.Preparation != nil || result.Delivery != nil ||
		journal.prepareCalls != 0 || delivery.calls != 0 {
		t.Fatalf("RunOnce() = %+v, prepare=%d delivery=%d", result, journal.prepareCalls, delivery.calls)
	}
	if !result.Timing.ObservedAt.Equal(now) ||
		result.Timing.RenewalDuration != testRenewalDuration ||
		!result.Timing.AcceptanceWindowOpensAt.Equal(testDeadline.Add(-9*time.Minute-30*time.Second)) ||
		!result.Timing.DueAt.Equal(testDeadline.Add(-4*time.Minute)) ||
		!result.Timing.LatestExpectedDispatchAt.Equal(testDeadline.Add(-time.Minute)) ||
		!result.Timing.KnownControllerExpiresAt.Equal(testDeadline) ||
		result.Timing.PastExpectedDispatchWindow {
		t.Fatalf("timing = %+v", result.Timing)
	}
}

func TestRunOncePreparesAndDeliversAtDueTime(t *testing.T) {
	config := testConfig()
	state := testState(testDeadline)
	prepared := executor.PrepareHeartbeatResult{
		Created: true,
		Heartbeat: executor.Heartbeat{
			HeartbeatID: "heartbeat-aaaaaaaaaaaaaaaaaaaaaaaa",
			ClaimID:     testClaimID,
			Sequence:    1,
		},
	}
	delivered := heartbeatdelivery.Result{Heartbeat: prepared.Heartbeat, ControllerCreated: true, AcknowledgementCreated: true}
	journal := &fakeJournal{states: []executor.HeartbeatScheduleState{state}, prepared: prepared}
	delivery := &fakeDelivery{result: delivered}
	service := newTestService(t, journal, delivery, config, testDeadline.Add(-config.RenewalLeadTime))

	result, err := service.RunOnce(context.Background(), testClaimID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionPreparedAndDelivered || result.Preparation == nil ||
		result.Delivery == nil || *result.Preparation != prepared || *result.Delivery != delivered ||
		journal.prepareCalls != 1 || delivery.calls != 1 ||
		!journal.expectedDeadline.Equal(state.Assignment.KnownExpiresAt) {
		t.Fatalf("RunOnce() = %+v, journal=%+v delivery=%+v", result, journal, delivery)
	}
}

func TestRunOnceDeliversExistingPendingRequestBeforeDueTime(t *testing.T) {
	config := testConfig()
	state := testState(testDeadline)
	pending := testPendingHeartbeat()
	state.PendingHeartbeat = &pending
	delivered := heartbeatdelivery.Result{Heartbeat: pending}
	journal := &fakeJournal{states: []executor.HeartbeatScheduleState{state}}
	delivery := &fakeDelivery{result: delivered}
	service := newTestService(t, journal, delivery, config, testDeadline.Add(-time.Hour))

	result, err := service.RunOnce(context.Background(), testClaimID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionDeliveredPending || result.Preparation != nil ||
		result.Delivery == nil || *result.Delivery != delivered ||
		journal.prepareCalls != 0 || delivery.calls != 1 {
		t.Fatalf("RunOnce() = %+v, prepare=%d delivery=%d", result, journal.prepareCalls, delivery.calls)
	}
}

func TestRunOnceStillAttemptsAfterExpectedDispatchWindow(t *testing.T) {
	config := testConfig()
	state := testState(testDeadline)
	prepared := executor.PrepareHeartbeatResult{Created: false, Heartbeat: testPendingHeartbeat()}
	journal := &fakeJournal{states: []executor.HeartbeatScheduleState{state}, prepared: prepared}
	delivery := &fakeDelivery{}
	now := testDeadline.Add(-(config.MaxClockSkew + config.DeliveryBudget))
	service := newTestService(t, journal, delivery, config, now)

	result, err := service.RunOnce(context.Background(), testClaimID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionDeliveredPending || !result.Timing.PastExpectedDispatchWindow ||
		result.Preparation == nil || result.Preparation.Created || delivery.calls != 1 {
		t.Fatalf("late RunOnce() = %+v", result)
	}
}

func TestRunOnceConvergesWhenConcurrentWorkAdvancesState(t *testing.T) {
	config := testConfig()
	advancedDeadline := testDeadline.Add(testRenewalDuration)
	journal := &fakeJournal{
		states:     []executor.HeartbeatScheduleState{testState(testDeadline), testState(advancedDeadline)},
		prepareErr: fmt.Errorf("concurrent acknowledgement: %w", executor.ErrHeartbeatStateChanged),
	}
	delivery := &fakeDelivery{}
	service := newTestService(t, journal, delivery, config, testDeadline)

	result, err := service.RunOnce(context.Background(), testClaimID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionStateChanged || result.Preparation != nil || result.Delivery != nil ||
		!result.State.Assignment.KnownExpiresAt.Equal(advancedDeadline) ||
		journal.stateCalls != 2 || delivery.calls != 0 {
		t.Fatalf("changed RunOnce() = %+v, journal=%+v", result, journal)
	}
}

func TestRunOnceConvergesWhenConcurrentDeliveryConsumesPending(t *testing.T) {
	config := testConfig()
	state := testState(testDeadline)
	pending := testPendingHeartbeat()
	state.PendingHeartbeat = &pending
	advanced := testState(testDeadline.Add(testRenewalDuration))
	journal := &fakeJournal{states: []executor.HeartbeatScheduleState{state, advanced}}
	delivery := &fakeDelivery{err: heartbeatdelivery.ErrPendingHeartbeatNotFound}
	service := newTestService(t, journal, delivery, config, testDeadline)

	result, err := service.RunOnce(context.Background(), testClaimID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionStateChanged || result.State.PendingHeartbeat != nil ||
		journal.stateCalls != 2 || delivery.calls != 1 {
		t.Fatalf("concurrent delivery RunOnce() = %+v", result)
	}
}

func TestRunOnceSurfacesBoundaryFailures(t *testing.T) {
	config := testConfig()
	wantState := errors.New("journal unavailable")
	wantPrepare := errors.New("journal write failed")
	wantDelivery := errors.New("controller unavailable")
	wantRefresh := errors.New("journal refresh failed")

	tests := map[string]struct {
		journal  *fakeJournal
		delivery *fakeDelivery
		want     error
	}{
		"state": {
			journal: &fakeJournal{stateErrs: []error{wantState}}, delivery: &fakeDelivery{}, want: wantState,
		},
		"prepare": {
			journal:  &fakeJournal{states: []executor.HeartbeatScheduleState{testState(testDeadline)}, prepareErr: wantPrepare},
			delivery: &fakeDelivery{}, want: wantPrepare,
		},
		"delivery": {
			journal: &fakeJournal{
				states:   []executor.HeartbeatScheduleState{testState(testDeadline)},
				prepared: executor.PrepareHeartbeatResult{Created: true, Heartbeat: testPendingHeartbeat()},
			},
			delivery: &fakeDelivery{err: wantDelivery}, want: wantDelivery,
		},
		"refresh": {
			journal: &fakeJournal{
				states:     []executor.HeartbeatScheduleState{testState(testDeadline)},
				stateErrs:  []error{nil, wantRefresh},
				prepareErr: executor.ErrHeartbeatStateChanged,
			},
			delivery: &fakeDelivery{}, want: wantRefresh,
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			service := newTestService(t, test.journal, test.delivery, config, testDeadline)
			if _, err := service.RunOnce(context.Background(), testClaimID); !errors.Is(err, test.want) {
				t.Fatalf("RunOnce() error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestRunOnceValidatesContextClockAndState(t *testing.T) {
	config := testConfig()
	valid := testState(testDeadline)

	var nilContext context.Context
	service := newTestService(t, &fakeJournal{states: []executor.HeartbeatScheduleState{valid}}, &fakeDelivery{}, config, testDeadline)
	if _, err := service.RunOnce(nilContext, testClaimID); err == nil {
		t.Fatal("RunOnce(nil context) succeeded")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.RunOnce(canceled, testClaimID); !errors.Is(err, context.Canceled) {
		t.Fatalf("RunOnce(canceled) error = %v", err)
	}

	zeroClock, err := newService(
		&fakeJournal{states: []executor.HeartbeatScheduleState{valid}},
		&fakeDelivery{}, config, func() time.Time { return time.Time{} },
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zeroClock.RunOnce(context.Background(), testClaimID); err == nil {
		t.Fatal("RunOnce(zero clock) succeeded")
	}

	invalidStates := []executor.HeartbeatScheduleState{
		{},
		{Assignment: executor.AssignmentRecord{ClaimID: "another", KnownExpiresAt: testDeadline}},
		{Assignment: executor.AssignmentRecord{ClaimID: testClaimID, KnownExpiresAt: testDeadline.In(time.FixedZone("test", 3600))}},
		func() executor.HeartbeatScheduleState {
			state := valid
			state.Assignment.IssuedAt = time.Time{}
			return state
		}(),
		func() executor.HeartbeatScheduleState {
			state := valid
			state.Assignment.InitialExpiresAt = testDeadline.In(time.FixedZone("test", 3600))
			return state
		}(),
		func() executor.HeartbeatScheduleState {
			state := valid
			state.Assignment.KnownExpiresAt = state.Assignment.InitialExpiresAt.Add(-time.Nanosecond)
			return state
		}(),
		func() executor.HeartbeatScheduleState {
			state := valid
			state.Assignment.InitialExpiresAt = state.Assignment.IssuedAt.Add(
				controllerstore.MinAttemptLeaseDuration - time.Nanosecond,
			)
			return state
		}(),
		func() executor.HeartbeatScheduleState {
			state := valid
			state.Assignment.InitialExpiresAt = state.Assignment.IssuedAt.Add(
				controllerstore.MaxAttemptLeaseDuration + time.Nanosecond,
			)
			state.Assignment.KnownExpiresAt = state.Assignment.InitialExpiresAt
			return state
		}(),
		func() executor.HeartbeatScheduleState {
			state := valid
			state.Assignment.InitialExpiresAt = state.Assignment.IssuedAt.Add(
				config.RenewalLeadTime + config.MaxClockSkew,
			)
			return state
		}(),
		func() executor.HeartbeatScheduleState {
			state := valid
			pending := testPendingHeartbeat()
			pending.Sequence = 0
			state.PendingHeartbeat = &pending
			return state
		}(),
	}
	for index, state := range invalidStates {
		service := newTestService(t, &fakeJournal{states: []executor.HeartbeatScheduleState{state}}, &fakeDelivery{}, config, testDeadline)
		if _, err := service.RunOnce(context.Background(), testClaimID); err == nil {
			t.Fatalf("RunOnce(invalid state %d) succeeded", index)
		}
	}

	ctx, cancelAfterRead := context.WithCancel(context.Background())
	journal := &fakeJournal{states: []executor.HeartbeatScheduleState{valid}, afterState: cancelAfterRead}
	service = newTestService(t, journal, &fakeDelivery{}, config, testDeadline)
	if _, err := service.RunOnce(ctx, testClaimID); !errors.Is(err, context.Canceled) {
		t.Fatalf("RunOnce(canceled after read) error = %v", err)
	}

	ctx, cancelAfterPrepare := context.WithCancel(context.Background())
	journal = &fakeJournal{
		states:       []executor.HeartbeatScheduleState{valid},
		prepared:     executor.PrepareHeartbeatResult{Created: true, Heartbeat: testPendingHeartbeat()},
		afterPrepare: cancelAfterPrepare,
	}
	service = newTestService(t, journal, &fakeDelivery{}, config, testDeadline)
	if _, err := service.RunOnce(ctx, testClaimID); !errors.Is(err, context.Canceled) {
		t.Fatalf("RunOnce(canceled after prepare) error = %v", err)
	}

	journal = &fakeJournal{
		states:     []executor.HeartbeatScheduleState{valid, {}},
		prepareErr: executor.ErrHeartbeatStateChanged,
	}
	service = newTestService(t, journal, &fakeDelivery{}, config, testDeadline)
	if _, err := service.RunOnce(context.Background(), testClaimID); err == nil {
		t.Fatal("RunOnce(invalid refreshed state) succeeded")
	}

	var nilService *Service
	if _, err := nilService.RunOnce(context.Background(), testClaimID); err == nil {
		t.Fatal("nil Service.RunOnce() succeeded")
	}
}

func TestNewValidatesDependenciesAndTimingPolicy(t *testing.T) {
	valid := testConfig()
	journal := &fakeJournal{}
	delivery := &fakeDelivery{}
	if _, err := New(journal, delivery, valid); err != nil {
		t.Fatal(err)
	}
	if _, err := newService(nil, delivery, valid, time.Now); err == nil {
		t.Fatal("newService(nil journal) succeeded")
	}
	if _, err := newService(journal, nil, valid, time.Now); err == nil {
		t.Fatal("newService(nil delivery) succeeded")
	}
	if _, err := newService(journal, delivery, valid, nil); err == nil {
		t.Fatal("newService(nil clock) succeeded")
	}

	invalid := []Config{
		withLead(valid, 0),
		withLead(valid, controllerstore.MaxAttemptLeaseDuration+time.Nanosecond),
		withSkew(valid, -time.Nanosecond),
		withSkew(valid, controllerstore.MaxAttemptLeaseDuration+time.Nanosecond),
		withBudget(valid, 0),
		withBudget(valid, controllerstore.MaxAttemptLeaseDuration+time.Nanosecond),
		withLead(valid, valid.MaxClockSkew+valid.DeliveryBudget),
	}
	for index, config := range invalid {
		if _, err := newService(journal, delivery, config, time.Now); err == nil {
			t.Fatalf("newService(invalid config %d) succeeded", index)
		}
	}
}

func newTestService(
	t *testing.T,
	journal Journal,
	delivery Delivery,
	config Config,
	now time.Time,
) *Service {
	t.Helper()
	service, err := newService(journal, delivery, config, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func testConfig() Config {
	return Config{
		RenewalLeadTime: 4 * time.Minute,
		MaxClockSkew:    30 * time.Second,
		DeliveryBudget:  30 * time.Second,
	}
}

func testState(deadline time.Time) executor.HeartbeatScheduleState {
	return executor.HeartbeatScheduleState{
		Assignment: executor.AssignmentRecord{
			ClaimID:          testClaimID,
			IssuedAt:         testDeadline.Add(-testRenewalDuration),
			InitialExpiresAt: testDeadline,
			KnownExpiresAt:   deadline,
		},
	}
}

func testPendingHeartbeat() executor.Heartbeat {
	return executor.Heartbeat{
		HeartbeatID: "heartbeat-aaaaaaaaaaaaaaaaaaaaaaaa",
		ClaimID:     testClaimID,
		Sequence:    1,
	}
}

func withLead(config Config, value time.Duration) Config {
	config.RenewalLeadTime = value
	return config
}

func withSkew(config Config, value time.Duration) Config {
	config.MaxClockSkew = value
	return config
}

func withBudget(config Config, value time.Duration) Config {
	config.DeliveryBudget = value
	return config
}

type fakeJournal struct {
	states           []executor.HeartbeatScheduleState
	stateErrs        []error
	stateCalls       int
	prepared         executor.PrepareHeartbeatResult
	prepareErr       error
	prepareCalls     int
	expectedDeadline time.Time
	afterState       func()
	afterPrepare     func()
}

func (j *fakeJournal) HeartbeatScheduleState(
	context.Context,
	string,
) (executor.HeartbeatScheduleState, error) {
	index := j.stateCalls
	j.stateCalls++
	if j.afterState != nil {
		callback := j.afterState
		j.afterState = nil
		callback()
	}
	if index < len(j.stateErrs) && j.stateErrs[index] != nil {
		return executor.HeartbeatScheduleState{}, j.stateErrs[index]
	}
	if len(j.states) == 0 {
		return executor.HeartbeatScheduleState{}, nil
	}
	if index >= len(j.states) {
		index = len(j.states) - 1
	}
	return j.states[index], nil
}

func (j *fakeJournal) PrepareHeartbeatForDeadline(
	_ context.Context,
	_ string,
	expected time.Time,
) (executor.PrepareHeartbeatResult, error) {
	j.prepareCalls++
	j.expectedDeadline = expected
	if j.afterPrepare != nil {
		callback := j.afterPrepare
		j.afterPrepare = nil
		callback()
	}
	return j.prepared, j.prepareErr
}

type fakeDelivery struct {
	result heartbeatdelivery.Result
	err    error
	calls  int
}

func (d *fakeDelivery) DeliverPending(
	context.Context,
	string,
) (heartbeatdelivery.Result, error) {
	d.calls++
	return d.result, d.err
}
