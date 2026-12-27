package executorstartup

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
)

func TestLocalObserverMapsControllerAuthorityWithoutMutatingIt(t *testing.T) {
	request := localObservationRequest()
	now := request.Session.StartedAt.Add(time.Minute)
	states := []struct {
		name        string
		attempt     controllerstore.Attempt
		found       bool
		disposition executor.StartupDisposition
		authority   executor.StartupAuthorityState
	}{
		{name: "absent", found: false, disposition: executor.StartupDispositionInactive, authority: executor.StartupAuthorityAbsent},
		{name: "leased", found: true, attempt: localAttempt(request, controllerstore.AttemptStateLeased), disposition: executor.StartupDispositionActive, authority: executor.StartupAuthorityLeased},
		{name: "running", found: true, attempt: localAttempt(request, controllerstore.AttemptStateRunning), disposition: executor.StartupDispositionActive, authority: executor.StartupAuthorityRunning},
		{name: "queued", found: true, attempt: localAttempt(request, controllerstore.AttemptStateQueued), disposition: executor.StartupDispositionInactive, authority: executor.StartupAuthorityReleased},
		{name: "expired", found: true, attempt: localAttempt(request, controllerstore.AttemptStateReconciliationRequired), disposition: executor.StartupDispositionInactive, authority: executor.StartupAuthorityExpired},
		{name: "terminal", found: true, attempt: localAttempt(request, controllerstore.AttemptStateTerminal), disposition: executor.StartupDispositionInactive, authority: executor.StartupAuthorityTerminal},
	}
	for _, test := range states {
		t.Run(test.name, func(t *testing.T) {
			controller := &fakeController{
				diagnostics: controllerstore.Diagnostics{DatabaseID: testControllerID},
				attempt:     test.attempt,
				found:       test.found,
			}
			observer, err := newLocalObserver(controller, func() time.Time { return now })
			if err != nil {
				t.Fatal(err)
			}
			observation, err := observer.Observe(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if observation.Disposition != test.disposition || observation.AuthorityState != test.authority ||
				observation.ControllerID != request.Session.ControllerID ||
				observation.SessionID != request.Session.SessionID ||
				observation.ClaimID != request.Assignment.ClaimID ||
				controller.diagnosticsCalls != 1 || controller.attemptCalls != 1 {
				t.Fatalf("Observe() = %+v, controller=%+v", observation, controller)
			}
			if test.disposition == executor.StartupDispositionActive {
				if !observation.ControllerExpiresAt.Equal(test.attempt.Lease.ExpiresAt) {
					t.Fatalf("controller expiry = %s, want %s", observation.ControllerExpiresAt, test.attempt.Lease.ExpiresAt)
				}
			} else if !observation.ControllerExpiresAt.IsZero() {
				t.Fatalf("inactive controller expiry = %s", observation.ControllerExpiresAt)
			}
		})
	}
}

func TestLocalObserverReportsSupersededLease(t *testing.T) {
	request := localObservationRequest()
	attempt := localAttempt(request, controllerstore.AttemptStateRunning)
	attempt.Lease.ClaimID = "claim-bbbbbbbbbbbbbbbbbbbbbbbb"
	attempt.LastEventSequence++
	controller := &fakeController{
		diagnostics: controllerstore.Diagnostics{DatabaseID: testControllerID},
		attempt:     attempt, found: true,
	}
	observer, err := newLocalObserver(controller, func() time.Time { return request.Session.StartedAt })
	if err != nil {
		t.Fatal(err)
	}
	observation, err := observer.Observe(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if observation.Disposition != executor.StartupDispositionInactive ||
		observation.AuthorityState != executor.StartupAuthoritySuperseded {
		t.Fatalf("Observe() = %+v", observation)
	}
}

func TestLocalObserverRejectsMismatchedStaleOrMalformedControllerState(t *testing.T) {
	request := localObservationRequest()
	want := errors.New("injected failure")
	tests := []struct {
		name       string
		controller *fakeController
		now        time.Time
		want       error
	}{
		{
			name:       "diagnostics error",
			controller: &fakeController{diagnosticsErr: want},
			now:        request.Session.StartedAt,
			want:       want,
		},
		{
			name:       "database mismatch",
			controller: &fakeController{diagnostics: controllerstore.Diagnostics{DatabaseID: "22222222222222222222222222222222"}},
			now:        request.Session.StartedAt,
			want:       ErrControllerMismatch,
		},
		{
			name: "controller reconciliation pending",
			controller: &fakeController{diagnostics: controllerstore.Diagnostics{
				DatabaseID:        testControllerID,
				AssignmentBlocked: true,
			}},
			now:  request.Session.StartedAt,
			want: ErrControllerReconciliationPending,
		},
		{
			name: "controller reconciliation requirements pending",
			controller: &fakeController{diagnostics: controllerstore.Diagnostics{
				DatabaseID: testControllerID,
				PendingReconciliation: []controllerstore.ReconciliationRequirement{
					controllerstore.ReconciliationExecutionState,
				},
			}},
			now:  request.Session.StartedAt,
			want: ErrControllerReconciliationPending,
		},
		{
			name:       "attempt error",
			controller: &fakeController{diagnostics: controllerstore.Diagnostics{DatabaseID: testControllerID}, attemptErr: want},
			now:        request.Session.StartedAt,
			want:       want,
		},
		{
			name: "attempt mismatch",
			controller: func() *fakeController {
				attempt := localAttempt(request, controllerstore.AttemptStateQueued)
				attempt.RunID = "other"
				return &fakeController{diagnostics: controllerstore.Diagnostics{DatabaseID: testControllerID}, attempt: attempt, found: true}
			}(),
			now:  request.Session.StartedAt,
			want: ErrControllerMismatch,
		},
		{
			name: "active without lease",
			controller: func() *fakeController {
				attempt := localAttempt(request, controllerstore.AttemptStateRunning)
				attempt.Lease = nil
				return &fakeController{diagnostics: controllerstore.Diagnostics{DatabaseID: testControllerID}, attempt: attempt, found: true}
			}(),
			now:  request.Session.StartedAt,
			want: ErrControllerMismatch,
		},
		{
			name: "elapsed active deadline",
			controller: &fakeController{
				diagnostics: controllerstore.Diagnostics{DatabaseID: testControllerID},
				attempt:     localAttempt(request, controllerstore.AttemptStateLeased), found: true,
			},
			now:  request.Session.StartedAt.Add(20 * time.Minute),
			want: ErrControllerAuthorityStale,
		},
		{
			name: "inactive retains lease",
			controller: func() *fakeController {
				attempt := localAttempt(request, controllerstore.AttemptStateQueued)
				attempt.Lease = exactLocalLease(request)
				return &fakeController{diagnostics: controllerstore.Diagnostics{DatabaseID: testControllerID}, attempt: attempt, found: true}
			}(),
			now:  request.Session.StartedAt,
			want: ErrControllerMismatch,
		},
		{
			name: "unsupported state",
			controller: &fakeController{
				diagnostics: controllerstore.Diagnostics{DatabaseID: testControllerID},
				attempt:     localAttempt(request, controllerstore.AttemptState("unsupported")), found: true,
			},
			now:  request.Session.StartedAt,
			want: ErrControllerMismatch,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			observer, err := newLocalObserver(test.controller, func() time.Time { return test.now })
			if err != nil {
				t.Fatal(err)
			}
			if _, err := observer.Observe(context.Background(), request); !errors.Is(err, test.want) {
				t.Fatalf("Observe() error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestLocalObserverValidatesDependenciesContextAndClock(t *testing.T) {
	request := localObservationRequest()
	controller := &fakeController{diagnostics: controllerstore.Diagnostics{DatabaseID: testControllerID}}
	if _, err := NewLocalObserver(nil); err == nil {
		t.Fatal("NewLocalObserver(nil) succeeded")
	}
	if _, err := newLocalObserver(controller, nil); err == nil {
		t.Fatal("newLocalObserver(nil clock) succeeded")
	}
	observer, err := NewLocalObserver(controller)
	if err != nil {
		t.Fatal(err)
	}
	var nilContext context.Context
	if _, err := observer.Observe(nilContext, request); err == nil {
		t.Fatal("Observe(nil) succeeded")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := observer.Observe(ctx, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("Observe(canceled) error = %v", err)
	}
	var nilObserver *LocalObserver
	if _, err := nilObserver.Observe(context.Background(), request); err == nil {
		t.Fatal("nil LocalObserver.Observe() succeeded")
	}
	zeroClock, err := newLocalObserver(controller, func() time.Time { return time.Time{} })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zeroClock.Observe(context.Background(), request); err == nil {
		t.Fatal("Observe(zero clock) succeeded")
	}
}

func TestLocalObserverFloorsObservationAtDurableControllerTime(t *testing.T) {
	request := localObservationRequest()
	attempt := localAttempt(request, controllerstore.AttemptStateQueued)
	attempt.UpdatedAt = request.Session.StartedAt.Add(2 * time.Minute)
	controller := &fakeController{
		diagnostics: controllerstore.Diagnostics{DatabaseID: testControllerID},
		attempt:     attempt, found: true,
	}
	observer, err := newLocalObserver(controller, func() time.Time {
		return request.Assignment.AdmittedAt.Add(-time.Hour)
	})
	if err != nil {
		t.Fatal(err)
	}
	observation, err := observer.Observe(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if !observation.ObservedAt.Equal(attempt.UpdatedAt) {
		t.Fatalf("ObservedAt = %s, want %s", observation.ObservedAt, attempt.UpdatedAt)
	}
}

func TestLocalObserverUsesLatestDurableObservationFloor(t *testing.T) {
	for _, found := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent", true: "found"}[found], func(t *testing.T) {
			request := localObservationRequest()
			request.Assignment.AdmittedAt = request.Session.StartedAt.Add(2 * time.Minute)
			attempt := localAttempt(request, controllerstore.AttemptStateQueued)
			attempt.UpdatedAt = request.Session.StartedAt.Add(time.Minute)
			controller := &fakeController{
				diagnostics: controllerstore.Diagnostics{DatabaseID: testControllerID},
				attempt:     attempt,
				found:       found,
			}
			observer, err := newLocalObserver(controller, func() time.Time {
				return request.Session.StartedAt
			})
			if err != nil {
				t.Fatal(err)
			}
			observation, err := observer.Observe(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if !observation.ObservedAt.Equal(request.Assignment.AdmittedAt) {
				t.Fatalf("ObservedAt = %s, want %s", observation.ObservedAt, request.Assignment.AdmittedAt)
			}
		})
	}
}

type fakeController struct {
	diagnostics      controllerstore.Diagnostics
	attempt          controllerstore.Attempt
	found            bool
	diagnosticsErr   error
	attemptErr       error
	diagnosticsCalls int
	attemptCalls     int
}

func (c *fakeController) Diagnostics(context.Context) (controllerstore.Diagnostics, error) {
	c.diagnosticsCalls++
	return c.diagnostics, c.diagnosticsErr
}

func (c *fakeController) Attempt(context.Context, string) (controllerstore.Attempt, bool, error) {
	c.attemptCalls++
	return c.attempt, c.found, c.attemptErr
}

func localObservationRequest() ObservationRequest {
	session := testStartupSession(1)
	assignment := testAssignment("a")
	assignment.LeaseGeneration = 3
	assignment.FencingToken = 7
	assignment.AdmittedAt = session.StartedAt.Add(-time.Minute)
	return ObservationRequest{Session: session, Assignment: assignment}
}

func localAttempt(request ObservationRequest, state controllerstore.AttemptState) controllerstore.Attempt {
	attempt := controllerstore.Attempt{
		AttemptID:     request.Assignment.AttemptID,
		RunID:         request.Assignment.RunID,
		SpecDigest:    request.Assignment.SpecDigest,
		MutationScope: request.Assignment.MutationScope,
		State:         state, LastEventSequence: 10,
		UpdatedAt: request.Session.StartedAt,
	}
	if state == controllerstore.AttemptStateLeased || state == controllerstore.AttemptStateRunning {
		attempt.Lease = exactLocalLease(request)
	}
	return attempt
}

func exactLocalLease(request ObservationRequest) *controllerstore.AttemptLease {
	return &controllerstore.AttemptLease{
		ClaimID: request.Assignment.ClaimID, LeaseID: request.Assignment.LeaseID,
		HolderID:     request.Assignment.HolderID,
		Generation:   request.Assignment.LeaseGeneration,
		FencingToken: request.Assignment.FencingToken,
		ExpiresAt:    request.Session.StartedAt.Add(10 * time.Minute),
	}
}
