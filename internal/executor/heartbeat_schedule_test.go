package executor

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestHeartbeatScheduleStateAndDeadlineCompareAndSwap(t *testing.T) {
	_, intake, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}

	state, err := journal.HeartbeatScheduleState(context.Background(), admitted.Assignment.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	if state.Assignment.ClaimID != admitted.Assignment.ClaimID || state.PendingHeartbeat != nil {
		t.Fatalf("initial HeartbeatScheduleState() = %+v", state)
	}
	initialDeadline := state.Assignment.KnownExpiresAt
	prepared, err := journal.PrepareHeartbeatForDeadline(
		context.Background(), admitted.Assignment.ClaimID, initialDeadline,
	)
	if err != nil || !prepared.Created || prepared.Heartbeat.Sequence != 1 {
		t.Fatalf("PrepareHeartbeatForDeadline() = %+v, err=%v", prepared, err)
	}
	pendingState, err := journal.HeartbeatScheduleState(context.Background(), admitted.Assignment.ClaimID)
	if err != nil || pendingState.PendingHeartbeat == nil ||
		pendingState.PendingHeartbeat.HeartbeatID != prepared.Heartbeat.HeartbeatID {
		t.Fatalf("pending HeartbeatScheduleState() = %+v, err=%v", pendingState, err)
	}

	// A pending request wins over an obsolete expected deadline because no later
	// sequence may be created until this exact request is resolved.
	pendingRetry, err := journal.PrepareHeartbeatForDeadline(
		context.Background(), admitted.Assignment.ClaimID, initialDeadline.Add(-time.Second),
	)
	if err != nil || pendingRetry.Created || pendingRetry.Heartbeat != prepared.Heartbeat {
		t.Fatalf("pending PrepareHeartbeatForDeadline() = %+v, err=%v", pendingRetry, err)
	}

	accepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(prepared.Heartbeat))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AcknowledgeHeartbeat(context.Background(), accepted.Receipt); err != nil {
		t.Fatal(err)
	}
	advanced, err := journal.HeartbeatScheduleState(context.Background(), admitted.Assignment.ClaimID)
	if err != nil || advanced.PendingHeartbeat != nil ||
		!advanced.Assignment.KnownExpiresAt.Equal(accepted.Receipt.RenewedExpiresAt) {
		t.Fatalf("advanced HeartbeatScheduleState() = %+v, err=%v", advanced, err)
	}
	if _, err := journal.PrepareHeartbeatForDeadline(
		context.Background(), admitted.Assignment.ClaimID, initialDeadline,
	); !errors.Is(err, ErrHeartbeatStateChanged) {
		t.Fatalf("stale PrepareHeartbeatForDeadline() error = %v", err)
	}
	second, err := journal.PrepareHeartbeatForDeadline(
		context.Background(), admitted.Assignment.ClaimID, advanced.Assignment.KnownExpiresAt,
	)
	if err != nil || !second.Created || second.Heartbeat.Sequence != 2 {
		t.Fatalf("second PrepareHeartbeatForDeadline() = %+v, err=%v", second, err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentDeadlinePreparationConvergesOnOneRequest(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}

	results := make([]PrepareHeartbeatResult, 2)
	errorsSeen := make([]error, 2)
	var wait sync.WaitGroup
	wait.Add(2)
	for index := range results {
		go func(index int) {
			defer wait.Done()
			results[index], errorsSeen[index] = journal.PrepareHeartbeatForDeadline(
				context.Background(), admitted.Assignment.ClaimID, admitted.Assignment.KnownExpiresAt,
			)
		}(index)
	}
	wait.Wait()
	created := 0
	for index := range results {
		if errorsSeen[index] != nil {
			t.Fatalf("PrepareHeartbeatForDeadline(%d) error = %v", index, errorsSeen[index])
		}
		if results[index].Created {
			created++
		}
	}
	if created != 1 || results[0].Heartbeat != results[1].Heartbeat {
		t.Fatalf("concurrent preparation results = %+v", results)
	}
}

func TestHeartbeatScheduleStateValidatesInputsAndLifecycle(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	assignment, err := snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}

	var nilContext context.Context
	if _, err := journal.HeartbeatScheduleState(nilContext, assignment.Proof.ClaimID); err == nil {
		t.Fatal("HeartbeatScheduleState(nil) succeeded")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := journal.HeartbeatScheduleState(canceled, assignment.Proof.ClaimID); !errors.Is(err, context.Canceled) {
		t.Fatalf("HeartbeatScheduleState(canceled) error = %v", err)
	}
	if _, err := journal.HeartbeatScheduleState(context.Background(), "invalid"); err == nil {
		t.Fatal("HeartbeatScheduleState(invalid claim) succeeded")
	}
	if _, err := journal.HeartbeatScheduleState(context.Background(), assignment.Proof.ClaimID); !errors.Is(err, ErrAssignmentNotFound) {
		t.Fatalf("HeartbeatScheduleState(missing assignment) error = %v", err)
	}
	if _, err := journal.PrepareHeartbeatForDeadline(
		context.Background(), assignment.Proof.ClaimID, time.Time{},
	); err == nil {
		t.Fatal("PrepareHeartbeatForDeadline(zero deadline) succeeded")
	}
	if _, err := journal.PrepareHeartbeatForDeadline(
		nilContext, assignment.Proof.ClaimID, assignment.Attempt.Lease.ExpiresAt,
	); err == nil {
		t.Fatal("PrepareHeartbeatForDeadline(nil context) succeeded")
	}
	if _, err := journal.PrepareHeartbeatForDeadline(
		canceled, assignment.Proof.ClaimID, assignment.Attempt.Lease.ExpiresAt,
	); !errors.Is(err, context.Canceled) {
		t.Fatalf("PrepareHeartbeatForDeadline(canceled) error = %v", err)
	}
	if _, err := journal.PrepareHeartbeatForDeadline(
		context.Background(), assignment.Proof.ClaimID,
		time.Date(2026, 8, 31, 12, 0, 0, 0, time.FixedZone("test", 3600)),
	); err == nil {
		t.Fatal("PrepareHeartbeatForDeadline(non-UTC deadline) succeeded")
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.HeartbeatScheduleState(context.Background(), assignment.Proof.ClaimID); !errors.Is(err, ErrClosed) {
		t.Fatalf("HeartbeatScheduleState(closed) error = %v", err)
	}
	var nilJournal *Journal
	if _, err := nilJournal.HeartbeatScheduleState(context.Background(), assignment.Proof.ClaimID); !errors.Is(err, ErrClosed) {
		t.Fatalf("HeartbeatScheduleState(nil journal) error = %v", err)
	}
}

func TestHeartbeatScheduleStateSurfacesStorageFailures(t *testing.T) {
	tests := map[string]func(*testing.T, *Journal){
		"closed database": func(t *testing.T, journal *Journal) {
			if err := journal.database.Close(); err != nil {
				t.Fatal(err)
			}
		},
		"missing metadata": func(t *testing.T, journal *Journal) {
			if _, err := journal.database.Exec(
				`ALTER TABLE executor_metadata RENAME TO executor_metadata_broken`,
			); err != nil {
				t.Fatal(err)
			}
		},
		"changed executor identity": func(t *testing.T, journal *Journal) {
			if _, err := journal.database.Exec(
				`UPDATE executor_metadata SET executor_id = 'executor-other'`,
			); err != nil {
				t.Fatal(err)
			}
		},
		"missing assignment table": func(t *testing.T, journal *Journal) {
			if _, err := journal.database.Exec(
				`ALTER TABLE executor_assignments RENAME TO executor_assignments_broken`,
			); err != nil {
				t.Fatal(err)
			}
		},
		"missing heartbeat state": func(t *testing.T, journal *Journal) {
			if _, err := journal.database.Exec(
				`ALTER TABLE executor_heartbeat_state RENAME TO executor_heartbeat_state_broken`,
			); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, damage := range tests {
		t.Run(name, func(t *testing.T) {
			_, _, snapshot := controllerAssignmentFixture(t)
			journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
			t.Cleanup(func() { _ = journal.Close() })
			admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
			if err != nil {
				t.Fatal(err)
			}
			damage(t, journal)
			if _, err := journal.HeartbeatScheduleState(
				context.Background(), admitted.Assignment.ClaimID,
			); err == nil {
				t.Fatal("HeartbeatScheduleState() succeeded after storage failure")
			}
		})
	}
}
