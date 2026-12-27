package executorstartup

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/executor"
)

func TestServiceReconcilesBoundedPagesAndCommitsCompleteObservations(t *testing.T) {
	session := testStartupSession(2)
	first := testAssignment("a")
	second := testAssignment("b")
	pending := testPending(first)
	journal := &fakeJournal{
		session: session,
		pages: []executor.ReconciliationPage{
			{
				Assignments: []executor.ReconciliationAssignment{{
					Assignment: first, PendingHeartbeat: &pending,
				}},
			},
			{
				Assignments: []executor.ReconciliationAssignment{{Assignment: second}},
				Complete:    true,
			},
		},
	}
	observer := &fakeObserver{observe: func(request ObservationRequest) (executor.StartupObservation, error) {
		observation := matchingObservation(request)
		if request.Assignment.ClaimID == first.ClaimID {
			if request.PendingHeartbeat == nil || request.PendingHeartbeat.HeartbeatID != pending.HeartbeatID {
				t.Fatalf("pending request = %+v", request.PendingHeartbeat)
			}
			request.PendingHeartbeat.HeartbeatID = "changed"
			observation.Disposition = executor.StartupDispositionActive
			observation.AuthorityState = executor.StartupAuthorityLeased
			observation.ControllerExpiresAt = observation.ObservedAt.Add(time.Minute)
		} else {
			if request.PendingHeartbeat != nil {
				t.Fatalf("unexpected pending request = %+v", request.PendingHeartbeat)
			}
			observation.Disposition = executor.StartupDispositionInactive
			observation.AuthorityState = executor.StartupAuthorityAbsent
		}
		return observation, nil
	}}
	service, err := New(journal, observer, Config{
		ControllerID: testControllerID,
		PageLimit:    1,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.Reconcile(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Session != journal.committed || result.Observed != 2 ||
		result.Active != 1 || result.Inactive != 1 || observer.calls != 2 ||
		journal.pageCalls != 2 || len(journal.observations) != 2 {
		t.Fatalf("Reconcile() = %+v, observer=%d pages=%d observations=%d", result, observer.calls, journal.pageCalls, len(journal.observations))
	}
	if pending.HeartbeatID == "changed" {
		t.Fatal("observer mutated journal-owned pending heartbeat")
	}
}

func TestServiceFailsClosedAtEveryExternalBoundary(t *testing.T) {
	want := errors.New("injected failure")
	tests := []struct {
		name    string
		journal *fakeJournal
		observe func(ObservationRequest) (executor.StartupObservation, error)
		wantErr error
	}{
		{
			name:    "begin",
			journal: &fakeJournal{beginErr: want},
			observe: func(ObservationRequest) (executor.StartupObservation, error) {
				return executor.StartupObservation{}, nil
			},
			wantErr: want,
		},
		{
			name:    "page",
			journal: &fakeJournal{session: testStartupSession(1), pageErr: want},
			observe: func(ObservationRequest) (executor.StartupObservation, error) {
				return executor.StartupObservation{}, nil
			},
			wantErr: want,
		},
		{
			name:    "observer",
			journal: oneAssignmentJournal(),
			observe: func(ObservationRequest) (executor.StartupObservation, error) {
				return executor.StartupObservation{}, want
			},
			wantErr: want,
		},
		{
			name:    "identity",
			journal: oneAssignmentJournal(),
			observe: func(request ObservationRequest) (executor.StartupObservation, error) {
				observation := matchingObservation(request)
				observation.SessionID = "startup-bbbbbbbbbbbbbbbbbbbbbbbb"
				return observation, nil
			},
			wantErr: ErrObservationMismatch,
		},
		{
			name:    "disposition",
			journal: oneAssignmentJournal(),
			observe: func(request ObservationRequest) (executor.StartupObservation, error) {
				observation := matchingObservation(request)
				observation.Disposition = "unsupported"
				return observation, nil
			},
			wantErr: ErrObservationMismatch,
		},
		{
			name: "incomplete",
			journal: &fakeJournal{
				session: testStartupSession(1),
				pages:   []executor.ReconciliationPage{{Complete: true}},
			},
			observe: func(ObservationRequest) (executor.StartupObservation, error) {
				return executor.StartupObservation{}, nil
			},
			wantErr: ErrObservationMismatch,
		},
		{
			name: "non-progressing page",
			journal: &fakeJournal{
				session: testStartupSession(1),
				pages:   []executor.ReconciliationPage{{}},
			},
			observe: func(ObservationRequest) (executor.StartupObservation, error) {
				return executor.StartupObservation{}, nil
			},
			wantErr: ErrReconciliationPage,
		},
		{
			name: "oversized page",
			journal: &fakeJournal{
				session: testStartupSession(2),
				pages: []executor.ReconciliationPage{{
					Assignments: []executor.ReconciliationAssignment{
						{Assignment: testAssignment("a")},
						{Assignment: testAssignment("b")},
					},
					Complete: true,
				}},
			},
			observe: func(request ObservationRequest) (executor.StartupObservation, error) {
				observation := matchingObservation(request)
				observation.Disposition = executor.StartupDispositionActive
				return observation, nil
			},
			wantErr: ErrReconciliationPage,
		},
		{
			name: "more assignments than snapshot",
			journal: &fakeJournal{
				session: testStartupSession(1),
				pages: []executor.ReconciliationPage{
					{
						Assignments: []executor.ReconciliationAssignment{{
							Assignment: testAssignment("a"),
						}},
					},
					{
						Assignments: []executor.ReconciliationAssignment{{
							Assignment: testAssignment("b"),
						}},
						Complete: true,
					},
				},
			},
			observe: func(request ObservationRequest) (executor.StartupObservation, error) {
				observation := matchingObservation(request)
				observation.Disposition = executor.StartupDispositionActive
				return observation, nil
			},
			wantErr: ErrReconciliationPage,
		},
		{
			name: "commit",
			journal: func() *fakeJournal {
				value := oneAssignmentJournal()
				value.commitErr = want
				return value
			}(),
			observe: func(request ObservationRequest) (executor.StartupObservation, error) {
				observation := matchingObservation(request)
				observation.Disposition = executor.StartupDispositionInactive
				return observation, nil
			},
			wantErr: want,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, err := New(test.journal, &fakeObserver{observe: test.observe}, Config{
				ControllerID: testControllerID,
				PageLimit:    1,
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := service.Reconcile(context.Background()); !errors.Is(err, test.wantErr) {
				t.Fatalf("Reconcile() error = %v, want %v", err, test.wantErr)
			}
		})
	}
}

func TestServiceValidatesConstructionContextAndEveryIdentityField(t *testing.T) {
	journal := oneAssignmentJournal()
	observer := &fakeObserver{observe: func(request ObservationRequest) (executor.StartupObservation, error) {
		return matchingObservation(request), nil
	}}
	if _, err := New(nil, observer, Config{ControllerID: testControllerID, PageLimit: 1}); err == nil {
		t.Fatal("New(nil journal) succeeded")
	}
	if _, err := New(journal, nil, Config{ControllerID: testControllerID, PageLimit: 1}); !errors.Is(err, ErrObserverRequired) {
		t.Fatalf("New(nil observer) error = %v", err)
	}
	for _, config := range []Config{
		{ControllerID: "invalid", PageLimit: 1},
		{ControllerID: testControllerID, PageLimit: 0},
		{ControllerID: testControllerID, PageLimit: executor.MaxReconciliationPageLimit + 1},
	} {
		if _, err := New(journal, observer, config); err == nil {
			t.Fatalf("New(%+v) succeeded", config)
		}
	}
	service, err := New(journal, observer, Config{ControllerID: testControllerID, PageLimit: 1})
	if err != nil {
		t.Fatal(err)
	}
	var nilContext context.Context
	if _, err := service.Reconcile(nilContext); err == nil {
		t.Fatal("Reconcile(nil) succeeded")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.Reconcile(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Reconcile(canceled) error = %v", err)
	}
	var nilService *Service
	if _, err := nilService.Reconcile(context.Background()); err == nil {
		t.Fatal("nil Service.Reconcile() succeeded")
	}

	request := ObservationRequest{Session: testStartupSession(1), Assignment: testAssignment("a")}
	base := matchingObservation(request)
	mutations := []func(*executor.StartupObservation){
		func(value *executor.StartupObservation) { value.ControllerID = "22222222222222222222222222222222" },
		func(value *executor.StartupObservation) { value.SessionID = "startup-bbbbbbbbbbbbbbbbbbbbbbbb" },
		func(value *executor.StartupObservation) { value.Generation++ },
		func(value *executor.StartupObservation) { value.ClaimID = "claim-bbbbbbbbbbbbbbbbbbbbbbbb" },
		func(value *executor.StartupObservation) { value.AssignmentDigest = "sha256:" + stringsOf("b", 64) },
		func(value *executor.StartupObservation) { value.AttemptID = "attempt-bbbbbbbbbbbbbbbbbbbbbbbb" },
		func(value *executor.StartupObservation) { value.LeaseID = stringsOf("b", 64) },
		func(value *executor.StartupObservation) { value.HolderID = "executor-2" },
		func(value *executor.StartupObservation) { value.LeaseGeneration++ },
		func(value *executor.StartupObservation) { value.FencingToken++ },
	}
	for index, mutate := range mutations {
		changed := base
		mutate(&changed)
		if err := validateObservationIdentity(request, changed); !errors.Is(err, ErrObservationMismatch) {
			t.Fatalf("mutation %d error = %v", index, err)
		}
	}
	if err := validateObservationIdentity(request, base); err != nil {
		t.Fatal(err)
	}
}

const testControllerID = "11111111111111111111111111111111"

type fakeJournal struct {
	session      executor.StartupSession
	pages        []executor.ReconciliationPage
	beginErr     error
	pageErr      error
	commitErr    error
	pageCalls    int
	observations []executor.StartupObservation
	committed    executor.StartupSession
}

func (j *fakeJournal) BeginStartupReconciliation(
	context.Context,
	string,
) (executor.StartupSession, error) {
	if j.beginErr != nil {
		return executor.StartupSession{}, j.beginErr
	}
	return j.session, nil
}

func (j *fakeJournal) ReconciliationAssignments(
	context.Context,
	executor.ReconciliationSnapshot,
	executor.ReconciliationCursor,
	int,
) (executor.ReconciliationPage, error) {
	if j.pageErr != nil {
		return executor.ReconciliationPage{}, j.pageErr
	}
	if j.pageCalls >= len(j.pages) {
		return executor.ReconciliationPage{Complete: true}, nil
	}
	result := j.pages[j.pageCalls]
	j.pageCalls++
	return result, nil
}

func (j *fakeJournal) CommitStartupReconciliation(
	_ context.Context,
	session executor.StartupSession,
	observations []executor.StartupObservation,
) (executor.StartupSession, error) {
	if j.commitErr != nil {
		return executor.StartupSession{}, j.commitErr
	}
	j.observations = append([]executor.StartupObservation(nil), observations...)
	session.Phase = executor.StartupPhaseReady
	session.CommittedAt = session.StartedAt.Add(time.Second)
	session.DispositionDigest = "sha256:" + stringsOf("a", 64)
	j.committed = session
	return session, nil
}

type fakeObserver struct {
	observe func(ObservationRequest) (executor.StartupObservation, error)
	calls   int
}

func (o *fakeObserver) Observe(
	_ context.Context,
	request ObservationRequest,
) (executor.StartupObservation, error) {
	o.calls++
	return o.observe(request)
}

func oneAssignmentJournal() *fakeJournal {
	return &fakeJournal{
		session: testStartupSession(1),
		pages: []executor.ReconciliationPage{{
			Assignments: []executor.ReconciliationAssignment{{Assignment: testAssignment("a")}},
			Complete:    true,
		}},
	}
}

func testStartupSession(assignments int) executor.StartupSession {
	startedAt := time.Date(2026, 8, 31, 10, 0, 0, 0, time.UTC)
	return executor.StartupSession{
		SessionID: "startup-aaaaaaaaaaaaaaaaaaaaaaaa", ControllerID: testControllerID,
		Generation: 2, Phase: executor.StartupPhaseReconciling,
		Snapshot: executor.ReconciliationSnapshot{
			JournalID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", ExecutorID: "executor-1",
			SchemaVersion: 2, AssignmentCount: assignments,
			StateDigest: "sha256:" + stringsOf("a", 64),
		},
		StartedAt: startedAt,
	}
}

func testAssignment(identity string) executor.AssignmentRecord {
	return executor.AssignmentRecord{
		AssignmentDigest: "sha256:" + stringsOf(identity, 64),
		ClaimID:          "claim-" + stringsOf(identity, 24),
		AttemptID:        "attempt-" + stringsOf(identity, 24),
		RunID:            "run-" + identity,
		SpecDigest:       "sha256:" + stringsOf(identity, 64),
		MutationScope:    "target:" + identity,
		LeaseID:          stringsOf(identity, 64), HolderID: "executor-1",
		LeaseGeneration: 1, FencingToken: 1,
		AdmittedAt: time.Date(2026, 8, 31, 9, 0, 0, 0, time.UTC),
	}
}

func testPending(assignment executor.AssignmentRecord) executor.Heartbeat {
	return executor.Heartbeat{
		HeartbeatID: "heartbeat-aaaaaaaaaaaaaaaaaaaaaaaa",
		ClaimID:     assignment.ClaimID, Sequence: 1,
	}
}

func matchingObservation(request ObservationRequest) executor.StartupObservation {
	assignment := request.Assignment
	return executor.StartupObservation{
		ControllerID: request.Session.ControllerID,
		SessionID:    request.Session.SessionID, Generation: request.Session.Generation,
		ClaimID: assignment.ClaimID, AssignmentDigest: assignment.AssignmentDigest,
		AttemptID: assignment.AttemptID, LeaseID: assignment.LeaseID,
		HolderID: assignment.HolderID, LeaseGeneration: assignment.LeaseGeneration,
		FencingToken: assignment.FencingToken,
		ObservedAt:   request.Session.StartedAt,
	}
}

func stringsOf(value string, count int) string {
	result := ""
	for range count {
		result += value
	}
	return result
}
