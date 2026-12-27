package executor

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestJournalDiagnosticsReportsDurabilityAndQueueState(t *testing.T) {
	_, intake, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })

	empty, err := journal.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if empty.JournalID != journal.journalID || empty.ExecutorID != "executor-1" ||
		empty.SchemaVersion != currentSchema || empty.ApplicationID != executorApplicationID ||
		empty.CreatedAt.IsZero() || empty.ClaimStreamID != journal.journalID ||
		empty.LastClaimSequence != 0 || empty.PreservedClaimSequence != 0 ||
		!empty.LastClaimPreparedAt.IsZero() ||
		empty.SQLiteVersion == "" {
		t.Fatalf("unexpected journal identity diagnostics: %+v", empty)
	}
	if empty.JournalMode != "delete" || empty.Synchronous != "extra" ||
		!empty.ForeignKeys || empty.TrustedSchema || empty.QueryOnly ||
		empty.BusyTimeout != busyTimeout || empty.MaxConnections != 1 {
		t.Fatalf("unexpected durability diagnostics: %+v", empty)
	}
	if empty.AssignmentCount != 0 || empty.AssignmentClaimCount != 0 ||
		empty.PendingAssignmentClaimCount != 0 || empty.ResolvedAssignmentClaimCount != 0 ||
		empty.HeartbeatCount != 0 ||
		empty.PendingHeartbeatCount != 0 ||
		empty.AssignmentLimit != maxRetainedAssignments ||
		empty.AssignmentClaimLimit != maxRetainedAssignmentClaims ||
		empty.HeartbeatPerClaimLimit != maxHeartbeatsPerClaim ||
		empty.StartupGeneration != 1 || empty.StartupPhase != startupPhaseUnresolved ||
		empty.StartupAssignmentCount != 0 || empty.StartupActiveCount != 0 ||
		empty.StartupInactiveCount != 0 {
		t.Fatalf("unexpected empty queue diagnostics: %+v", empty)
	}

	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := journal.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if pending.AssignmentCount != 1 || pending.HeartbeatCount != 1 ||
		pending.PendingHeartbeatCount != 1 {
		t.Fatalf("unexpected pending queue diagnostics: %+v", pending)
	}
	accepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(prepared.Heartbeat))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AcknowledgeHeartbeat(context.Background(), accepted.Receipt); err != nil {
		t.Fatal(err)
	}
	acknowledged, err := journal.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if acknowledged.AssignmentCount != 1 || acknowledged.HeartbeatCount != 1 ||
		acknowledged.PendingHeartbeatCount != 0 {
		t.Fatalf("unexpected acknowledged queue diagnostics: %+v", acknowledged)
	}
	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	observation := activeStartupObservation(admitted.Assignment, session)
	observation.EventSequence = accepted.Receipt.EventSequence
	observation.ControllerExpiresAt = accepted.Receipt.RenewedExpiresAt
	ready, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{observation},
	)
	if err != nil {
		t.Fatal(err)
	}
	reconciled, err := journal.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if reconciled.StartupGeneration != ready.Generation ||
		reconciled.StartupPhase != string(StartupPhaseReady) ||
		reconciled.StartupAssignmentCount != 1 || reconciled.StartupActiveCount != 1 ||
		reconciled.StartupInactiveCount != 0 {
		t.Fatalf("unexpected reconciled startup diagnostics: %+v", reconciled)
	}
	active, err := journal.ActivateStartupSession(context.Background(), ready)
	if err != nil {
		t.Fatal(err)
	}
	supervising, err := journal.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if supervising.StartupGeneration != active.Generation ||
		supervising.StartupPhase != string(StartupPhaseSupervising) ||
		supervising.StartupActiveCount != 1 {
		t.Fatalf("unexpected supervising startup diagnostics: %+v", supervising)
	}
	if err := journal.ReleaseStartupSession(context.Background(), active); err != nil {
		t.Fatal(err)
	}
	released, err := journal.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if released.StartupGeneration != active.Generation+1 ||
		released.StartupPhase != startupPhaseUnresolved ||
		released.StartupAssignmentCount != 0 || released.StartupActiveCount != 0 ||
		released.StartupInactiveCount != 0 {
		t.Fatalf("unexpected released startup diagnostics: %+v", released)
	}
}

func TestJournalDiagnosticsValidatesInputsAndState(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)

	var nilContext context.Context
	if _, err := journal.Diagnostics(nilContext); err == nil || !strings.Contains(err.Error(), "context is required") {
		t.Fatalf("Diagnostics(nil) error = %v", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := journal.Diagnostics(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Diagnostics(canceled) error = %v", err)
	}
	if _, err := journal.database.Exec(`PRAGMA synchronous=OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.Diagnostics(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "synchronous") {
		t.Fatalf("Diagnostics() durability error = %v", err)
	}
	if _, err := journal.database.Exec(`PRAGMA synchronous=EXTRA`); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.Diagnostics(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("Diagnostics(closed) error = %v", err)
	}
	var nilJournal *Journal
	if _, err := nilJournal.Diagnostics(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("Diagnostics(nil journal) error = %v", err)
	}
}

func TestSynchronousName(t *testing.T) {
	tests := map[int64]string{
		0: "off", 1: "normal", 2: "full", 3: "extra", 4: "unknown(4)",
	}
	for value, want := range tests {
		if got := synchronousName(value); got != want {
			t.Errorf("synchronousName(%d) = %q, want %q", value, got, want)
		}
	}
	if busyTimeout != 5*time.Second {
		t.Fatalf("busy timeout = %s", busyTimeout)
	}
}
