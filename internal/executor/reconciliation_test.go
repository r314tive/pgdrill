package executor

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
)

func TestReconciliationSnapshotPagesSurviveRestart(t *testing.T) {
	_, intakeC, snapshotC := controllerAssignmentFixtureForIDs(
		t,
		"attempt-cccccccccccccccccccccccc",
		"claim-cccccccccccccccccccccccc",
	)
	_, _, snapshotA := controllerAssignmentFixtureForIDs(
		t,
		"attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		"claim-aaaaaaaaaaaaaaaaaaaaaaaa",
	)
	_, _, snapshotB := controllerAssignmentFixtureForIDs(
		t,
		"attempt-bbbbbbbbbbbbbbbbbbbbbbbb",
		"claim-bbbbbbbbbbbbbbbbbbbbbbbb",
	)

	root := filepath.Join(t.TempDir(), "executor")
	journal := openFixtureJournal(t, root, snapshotC)
	for _, snapshot := range []attemptdispatch.AssignmentSnapshot{snapshotC, snapshotA, snapshotB} {
		if _, err := journal.AdmitAssignment(context.Background(), snapshot); err != nil {
			t.Fatal(err)
		}
	}

	assignmentB, err := snapshotB.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	pendingB, err := journal.PrepareHeartbeat(context.Background(), assignmentB.Proof.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	assignmentC, err := snapshotC.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	preparedC, err := journal.PrepareHeartbeat(context.Background(), assignmentC.Proof.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	acceptedC, err := intakeC.Accept(context.Background(), "executor-1", heartbeatRequest(preparedC.Heartbeat))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AcknowledgeHeartbeat(context.Background(), acceptedC.Receipt); err != nil {
		t.Fatal(err)
	}

	captured, err := journal.SnapshotForReconciliation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if captured.JournalID == "" || captured.ExecutorID != "executor-1" ||
		captured.SchemaVersion != currentSchema || captured.AssignmentCount != 3 ||
		!validPrefixedDigest(captured.StateDigest) {
		t.Fatalf("SnapshotForReconciliation() = %+v", captured)
	}
	entries := collectReconciliationAssignments(t, journal, captured, 1)
	if len(entries) != 3 {
		t.Fatalf("reconciliation assignment count = %d, want 3", len(entries))
	}
	wantClaims := []string{
		"claim-aaaaaaaaaaaaaaaaaaaaaaaa",
		"claim-bbbbbbbbbbbbbbbbbbbbbbbb",
		"claim-cccccccccccccccccccccccc",
	}
	for index, entry := range entries {
		if entry.Assignment.ClaimID != wantClaims[index] {
			t.Fatalf("assignment[%d] claim = %q, want %q", index, entry.Assignment.ClaimID, wantClaims[index])
		}
	}
	if entries[0].PendingHeartbeat != nil {
		t.Fatalf("assignment A pending heartbeat = %+v", entries[0].PendingHeartbeat)
	}
	if entries[1].PendingHeartbeat == nil ||
		entries[1].PendingHeartbeat.HeartbeatID != pendingB.Heartbeat.HeartbeatID ||
		entries[1].PendingHeartbeat.Sequence != pendingB.Heartbeat.Sequence {
		t.Fatalf("assignment B pending heartbeat = %+v", entries[1].PendingHeartbeat)
	}
	if entries[2].PendingHeartbeat != nil ||
		!entries[2].Assignment.KnownExpiresAt.Equal(acceptedC.Receipt.RenewedExpiresAt) {
		t.Fatalf("assignment C reconciliation state = %+v", entries[2])
	}
	if err := journal.VerifyReconciliationSnapshot(context.Background(), captured); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}

	journal, err = Open(context.Background(), root, Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	afterRestart, err := journal.SnapshotForReconciliation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if afterRestart != captured {
		t.Fatalf("snapshot after restart = %+v, want %+v", afterRestart, captured)
	}
	restartedEntries := collectReconciliationAssignments(t, journal, afterRestart, 2)
	if !reflect.DeepEqual(restartedEntries, entries) {
		t.Fatalf("entries after restart changed\n got: %+v\nwant: %+v", restartedEntries, entries)
	}
}

func TestReconciliationSnapshotRejectsStateChange(t *testing.T) {
	t.Run("new assignment", func(t *testing.T) {
		_, _, first := controllerAssignmentFixtureForIDs(
			t,
			"attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
			"claim-aaaaaaaaaaaaaaaaaaaaaaaa",
		)
		_, _, second := controllerAssignmentFixtureForIDs(
			t,
			"attempt-bbbbbbbbbbbbbbbbbbbbbbbb",
			"claim-bbbbbbbbbbbbbbbbbbbbbbbb",
		)
		journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), first)
		t.Cleanup(func() { _ = journal.Close() })
		if _, err := journal.AdmitAssignment(context.Background(), first); err != nil {
			t.Fatal(err)
		}
		captured, err := journal.SnapshotForReconciliation(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := journal.AdmitAssignment(context.Background(), second); err != nil {
			t.Fatal(err)
		}
		assertReconciliationChanged(t, journal, captured, ReconciliationCursor{})
	})

	t.Run("pending heartbeat", func(t *testing.T) {
		_, _, snapshot := controllerAssignmentFixture(t)
		journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
		t.Cleanup(func() { _ = journal.Close() })
		admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
		if err != nil {
			t.Fatal(err)
		}
		captured, err := journal.SnapshotForReconciliation(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID); err != nil {
			t.Fatal(err)
		}
		assertReconciliationChanged(t, journal, captured, ReconciliationCursor{})
	})

	t.Run("acknowledged heartbeat", func(t *testing.T) {
		_, intake, snapshot := controllerAssignmentFixture(t)
		journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
		t.Cleanup(func() { _ = journal.Close() })
		admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
		if err != nil {
			t.Fatal(err)
		}
		captured, err := journal.SnapshotForReconciliation(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		accepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(prepared.Heartbeat))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := journal.AcknowledgeHeartbeat(context.Background(), accepted.Receipt); err != nil {
			t.Fatal(err)
		}
		assertReconciliationChanged(t, journal, captured, ReconciliationCursor{})
	})

	t.Run("local admission time", func(t *testing.T) {
		_, _, snapshot := controllerAssignmentFixture(t)
		journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
		t.Cleanup(func() { _ = journal.Close() })
		admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
		if err != nil {
			t.Fatal(err)
		}
		captured, err := journal.SnapshotForReconciliation(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := journal.database.ExecContext(context.Background(), `
UPDATE executor_assignments
SET admitted_at = ?
WHERE claim_id = ?
`, canonicalTime(admitted.Assignment.AdmittedAt.Add(time.Nanosecond)), admitted.Assignment.ClaimID); err != nil {
			t.Fatal(err)
		}
		assertReconciliationChanged(t, journal, captured, ReconciliationCursor{})
	})
}

func TestReconciliationPageAndMutationRemainDetectable(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	captured, err := journal.SnapshotForReconciliation(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	var group sync.WaitGroup
	group.Add(2)
	pageResult := make(chan error, 1)
	mutationResult := make(chan error, 1)
	go func() {
		defer group.Done()
		<-start
		_, err := journal.ReconciliationAssignments(
			context.Background(), captured, ReconciliationCursor{}, 1,
		)
		pageResult <- err
	}()
	go func() {
		defer group.Done()
		<-start
		_, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
		mutationResult <- err
	}()
	close(start)
	group.Wait()
	pageErr := <-pageResult
	if pageErr != nil && !errors.Is(pageErr, ErrReconciliationChanged) {
		t.Fatalf("concurrent ReconciliationAssignments() error = %v", pageErr)
	}
	if err := <-mutationResult; err != nil {
		t.Fatalf("concurrent PrepareHeartbeat() error = %v", err)
	}
	if err := journal.VerifyReconciliationSnapshot(context.Background(), captured); !errors.Is(err, ErrReconciliationChanged) {
		t.Fatalf("VerifyReconciliationSnapshot() error = %v", err)
	}
}

func TestReconciliationDetectsHistoricalReceiptCorruption(t *testing.T) {
	_, intake, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(prepared.Heartbeat))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AcknowledgeHeartbeat(context.Background(), accepted.Receipt); err != nil {
		t.Fatal(err)
	}
	captured, err := journal.SnapshotForReconciliation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.database.ExecContext(context.Background(), `
UPDATE executor_heartbeats
SET receipt_payload = ?
WHERE heartbeat_id = ?
`, []byte(`{}`), prepared.Heartbeat.HeartbeatID); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.ReconciliationAssignments(
		context.Background(), captured, ReconciliationCursor{}, 1,
	); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("ReconciliationAssignments() corruption error = %v", err)
	}
	if err := journal.VerifyReconciliationSnapshot(context.Background(), captured); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("VerifyReconciliationSnapshot() corruption error = %v", err)
	}
	if _, err := journal.SnapshotForReconciliation(context.Background()); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("SnapshotForReconciliation() corruption error = %v", err)
	}
}

func TestReconciliationValidatesInputsAndClosedJournal(t *testing.T) {
	_, _, assignmentSnapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), assignmentSnapshot)
	captured, err := journal.SnapshotForReconciliation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if captured.AssignmentCount != 0 {
		t.Fatalf("empty assignment count = %d", captured.AssignmentCount)
	}
	emptyPage, err := journal.ReconciliationAssignments(
		context.Background(), captured, ReconciliationCursor{}, 1,
	)
	if err != nil || !emptyPage.Complete || len(emptyPage.Assignments) != 0 || emptyPage.Next != (ReconciliationCursor{}) {
		t.Fatalf("empty ReconciliationAssignments() = %+v, err=%v", emptyPage, err)
	}

	var nilContext context.Context
	if _, err := journal.SnapshotForReconciliation(nilContext); err == nil {
		t.Fatal("SnapshotForReconciliation(nil) succeeded")
	}
	if _, err := journal.ReconciliationAssignments(nilContext, captured, ReconciliationCursor{}, 1); err == nil {
		t.Fatal("ReconciliationAssignments(nil) succeeded")
	}
	if err := journal.VerifyReconciliationSnapshot(nilContext, captured); err == nil {
		t.Fatal("VerifyReconciliationSnapshot(nil) succeeded")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := journal.SnapshotForReconciliation(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("SnapshotForReconciliation(canceled) error = %v", err)
	}
	if _, err := journal.ReconciliationAssignments(canceled, captured, ReconciliationCursor{}, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("ReconciliationAssignments(canceled) error = %v", err)
	}
	if err := journal.VerifyReconciliationSnapshot(canceled, captured); !errors.Is(err, context.Canceled) {
		t.Fatalf("VerifyReconciliationSnapshot(canceled) error = %v", err)
	}

	invalidSnapshots := []ReconciliationSnapshot{
		{},
		changedReconciliationSnapshot(captured, func(value *ReconciliationSnapshot) { value.JournalID = "bad" }),
		changedReconciliationSnapshot(captured, func(value *ReconciliationSnapshot) { value.ExecutorID = "" }),
		changedReconciliationSnapshot(captured, func(value *ReconciliationSnapshot) { value.SchemaVersion++ }),
		changedReconciliationSnapshot(captured, func(value *ReconciliationSnapshot) { value.AssignmentCount = -1 }),
		changedReconciliationSnapshot(captured, func(value *ReconciliationSnapshot) { value.AssignmentCount = maxRetainedAssignments + 1 }),
		changedReconciliationSnapshot(captured, func(value *ReconciliationSnapshot) { value.StateDigest = "sha256:bad" }),
	}
	for index, invalid := range invalidSnapshots {
		if _, err := journal.ReconciliationAssignments(
			context.Background(), invalid, ReconciliationCursor{}, 1,
		); err == nil {
			t.Fatalf("ReconciliationAssignments(invalid %d) succeeded", index)
		}
		if err := journal.VerifyReconciliationSnapshot(context.Background(), invalid); err == nil {
			t.Fatalf("VerifyReconciliationSnapshot(invalid %d) succeeded", index)
		}
	}
	if _, err := journal.ReconciliationAssignments(
		context.Background(), captured, ReconciliationCursor{}, 0,
	); err == nil {
		t.Fatal("ReconciliationAssignments(limit 0) succeeded")
	}
	if _, err := journal.ReconciliationAssignments(
		context.Background(), captured, ReconciliationCursor{}, MaxReconciliationPageLimit+1,
	); err == nil {
		t.Fatal("ReconciliationAssignments(oversized limit) succeeded")
	}
	if _, err := journal.ReconciliationAssignments(
		context.Background(), captured,
		ReconciliationCursor{claimID: "invalid", stateDigest: captured.StateDigest}, 1,
	); err == nil {
		t.Fatal("ReconciliationAssignments(invalid cursor) succeeded")
	}
	if _, err := journal.ReconciliationAssignments(
		context.Background(), captured,
		ReconciliationCursor{
			claimID:     "claim-ffffffffffffffffffffffff",
			stateDigest: captured.StateDigest,
		}, 1,
	); !errors.Is(err, ErrReconciliationChanged) {
		t.Fatalf("ReconciliationAssignments(missing cursor) error = %v", err)
	}

	changedDigest := changedReconciliationSnapshot(captured, func(value *ReconciliationSnapshot) {
		value.StateDigest = "sha256:" + strings.Repeat("f", 64)
	})
	if _, err := journal.ReconciliationAssignments(
		context.Background(), changedDigest, ReconciliationCursor{}, 1,
	); !errors.Is(err, ErrReconciliationChanged) {
		t.Fatalf("ReconciliationAssignments(changed digest) error = %v", err)
	}
	if err := journal.VerifyReconciliationSnapshot(context.Background(), changedDigest); !errors.Is(err, ErrReconciliationChanged) {
		t.Fatalf("VerifyReconciliationSnapshot(changed digest) error = %v", err)
	}

	var nilJournal *Journal
	if _, err := nilJournal.SnapshotForReconciliation(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("nil SnapshotForReconciliation() error = %v", err)
	}
	if _, err := nilJournal.ReconciliationAssignments(
		context.Background(), captured, ReconciliationCursor{}, 1,
	); !errors.Is(err, ErrClosed) {
		t.Fatalf("nil ReconciliationAssignments() error = %v", err)
	}
	if err := nilJournal.VerifyReconciliationSnapshot(context.Background(), captured); !errors.Is(err, ErrClosed) {
		t.Fatalf("nil VerifyReconciliationSnapshot() error = %v", err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.SnapshotForReconciliation(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed SnapshotForReconciliation() error = %v", err)
	}
	if _, err := journal.ReconciliationAssignments(
		context.Background(), captured, ReconciliationCursor{}, 1,
	); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed ReconciliationAssignments() error = %v", err)
	}
	if err := journal.VerifyReconciliationSnapshot(context.Background(), captured); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed VerifyReconciliationSnapshot() error = %v", err)
	}
}

func FuzzValidateReconciliationSnapshot(f *testing.F) {
	f.Add(
		strings.Repeat("a", 32),
		"executor-1",
		currentSchema,
		1,
		"sha256:"+strings.Repeat("b", 64),
	)
	f.Fuzz(func(
		t *testing.T,
		journalID string,
		executorID string,
		schemaVersion int,
		assignmentCount int,
		stateDigest string,
	) {
		_ = validateReconciliationSnapshot(ReconciliationSnapshot{
			JournalID:       journalID,
			ExecutorID:      executorID,
			SchemaVersion:   schemaVersion,
			AssignmentCount: assignmentCount,
			StateDigest:     stateDigest,
		})
	})
}

func collectReconciliationAssignments(
	t *testing.T,
	journal *Journal,
	snapshot ReconciliationSnapshot,
	limit int,
) []ReconciliationAssignment {
	t.Helper()
	var result []ReconciliationAssignment
	var cursor ReconciliationCursor
	for pageIndex := 0; pageIndex <= snapshot.AssignmentCount; pageIndex++ {
		page, err := journal.ReconciliationAssignments(context.Background(), snapshot, cursor, limit)
		if err != nil {
			t.Fatal(err)
		}
		retry, err := journal.ReconciliationAssignments(context.Background(), snapshot, cursor, limit)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(retry, page) {
			t.Fatalf("reconciliation page retry changed\n got: %+v\nwant: %+v", retry, page)
		}
		result = append(result, page.Assignments...)
		if page.Complete {
			return result
		}
		if page.Next == (ReconciliationCursor{}) {
			t.Fatal("incomplete reconciliation page has an empty cursor")
		}
		cursor = page.Next
	}
	t.Fatal("reconciliation pagination did not complete")
	return nil
}

func assertReconciliationChanged(
	t *testing.T,
	journal *Journal,
	snapshot ReconciliationSnapshot,
	cursor ReconciliationCursor,
) {
	t.Helper()
	if _, err := journal.ReconciliationAssignments(context.Background(), snapshot, cursor, 1); !errors.Is(err, ErrReconciliationChanged) {
		t.Fatalf("ReconciliationAssignments() error = %v", err)
	}
	if err := journal.VerifyReconciliationSnapshot(context.Background(), snapshot); !errors.Is(err, ErrReconciliationChanged) {
		t.Fatalf("VerifyReconciliationSnapshot() error = %v", err)
	}
}

func changedReconciliationSnapshot(
	value ReconciliationSnapshot,
	change func(*ReconciliationSnapshot),
) ReconciliationSnapshot {
	change(&value)
	return value
}
