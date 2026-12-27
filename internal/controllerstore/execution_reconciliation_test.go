package controllerstore

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestExecutionStateSnapshotTracksOnlyCurrentAuthorities(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))

	empty, err := store.ExecutionStateSnapshot(context.Background())
	if err != nil || len(empty.Authorities) != 0 || !validRunDigest(empty.Digest) {
		t.Fatalf("queued snapshot = %+v, err=%v", empty, err)
	}
	claimed := claimAt(t, store, testClaimA, "executor-a", 5*time.Minute, testTime.Add(4*time.Minute))
	leased, err := store.ExecutionStateSnapshot(context.Background())
	if err != nil || len(leased.Authorities) != 1 {
		t.Fatalf("leased snapshot = %+v, err=%v", leased, err)
	}
	authority := leased.Authorities[0]
	if authority.AttemptID != testAttemptA || authority.State != AttemptStateLeased ||
		authority.ClaimID != testClaimA || authority.LeaseID != claimed.Attempt.Lease.LeaseID ||
		authority.LeaseGeneration != 1 || authority.FencingToken != 1 ||
		authority.HolderID != "executor-a" || authority.MutationScope != "target:a" {
		t.Fatalf("leased authority = %+v", authority)
	}

	proof := proofOf(claimed.Attempt)
	transitionAt(t, store, proof, eventExecutionStarted, testTime.Add(5*time.Minute), 0, "", "")
	running, err := store.ExecutionStateSnapshot(context.Background())
	if err != nil || len(running.Authorities) != 1 ||
		running.Authorities[0].State != AttemptStateRunning || running.Digest == leased.Digest {
		t.Fatalf("running snapshot = %+v, err=%v", running, err)
	}
	transitionAt(t, store, proof, eventLeaseExpired, testTime.Add(10*time.Minute), 0, "operator-1", "")
	reconciliation, err := store.ExecutionStateSnapshot(context.Background())
	if err != nil || len(reconciliation.Authorities) != 1 ||
		reconciliation.Authorities[0].State != AttemptStateReconciliationRequired ||
		reconciliation.Digest == running.Digest {
		t.Fatalf("reconciliation snapshot = %+v, err=%v", reconciliation, err)
	}
	transitionAt(t, store, proof, eventReconciliationCompleted, testTime.Add(11*time.Minute), 0,
		"operator-1", digestOf("9"))
	requeued, err := store.ExecutionStateSnapshot(context.Background())
	if err != nil || len(requeued.Authorities) != 0 || requeued.Digest != empty.Digest {
		t.Fatalf("requeued snapshot = %+v, err=%v", requeued, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestExecutionStateCompletionRejectsChangedAuthoritySubject(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", 5*time.Minute, testTime.Add(4*time.Minute))
	gate := createReconciliationGateAt(t, store, "1212121212121212", testTime.Add(5*time.Minute))
	snapshot, err := store.ExecutionStateSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.completeReconciliationRequirement(
		context.Background(), gate.Identity(), ReconciliationExecutionState,
		snapshot.Digest, digestOf("7"), "operator-1", "execution state verified",
		reconciliationOptions{now: func() time.Time { return testTime.Add(5*time.Minute + 30*time.Second) }},
	); !errors.Is(err, ErrReconciliationUnsafe) {
		t.Fatalf("leased completion error = %v, want ErrReconciliationUnsafe", err)
	}
	transitionAt(t, store, proofOf(claimed.Attempt), eventLeaseReleased,
		testTime.Add(6*time.Minute), 0, "operator-1", "")

	_, err = store.completeReconciliationRequirement(
		context.Background(), gate.Identity(), ReconciliationExecutionState,
		snapshot.Digest, digestOf("7"), "operator-1", "execution state verified",
		reconciliationOptions{now: func() time.Time { return testTime.Add(7 * time.Minute) }},
	)
	if !errors.Is(err, ErrReconciliationConflict) {
		t.Fatalf("completion error = %v, want ErrReconciliationConflict", err)
	}
	current, err := store.ExecutionStateSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	completed, err := store.completeReconciliationRequirement(
		context.Background(), gate.Identity(), ReconciliationExecutionState,
		current.Digest, digestOf("7"), "operator-1", "execution state verified",
		reconciliationOptions{now: func() time.Time { return testTime.Add(8 * time.Minute) }},
	)
	if err != nil || !completed.Created {
		t.Fatalf("current completion = %+v, err=%v", completed, err)
	}
}

func TestExecutionStateCompletionCannotReExposeRestoredClaim(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", 2*time.Minute, testTime.Add(4*time.Minute))
	proof := proofOf(claimed.Attempt)
	transitionAt(t, store, proof, eventExecutionStarted, testTime.Add(4*time.Minute+30*time.Second), 0, "", "")
	gate := createReconciliationGateAt(t, store, "1313131313131313", testTime.Add(5*time.Minute))
	running, err := store.ExecutionStateSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.completeReconciliationRequirement(
		context.Background(), gate.Identity(), ReconciliationExecutionState,
		running.Digest, digestOf("7"), "operator-1", "execution state verified",
		reconciliationOptions{now: func() time.Time { return testTime.Add(5*time.Minute + 30*time.Second) }},
	); !errors.Is(err, ErrReconciliationUnsafe) {
		t.Fatalf("running completion error = %v, want ErrReconciliationUnsafe", err)
	}

	transitionAt(t, store, proof, eventLeaseExpired, testTime.Add(6*time.Minute), 0, "operator-1", "")
	quiescent, err := store.ExecutionStateSnapshot(context.Background())
	if err != nil || len(quiescent.Authorities) != 1 ||
		quiescent.Authorities[0].State != AttemptStateReconciliationRequired {
		t.Fatalf("quiescent snapshot = %+v, err=%v", quiescent, err)
	}
	completeRequirementAt(t, store, gate, ReconciliationExecutionState,
		quiescent.Digest, digestOf("7"), testTime.Add(7*time.Minute))
	completeRequirementAt(t, store, gate, ReconciliationOwnedResources,
		digestOf("8"), digestOf("9"), testTime.Add(8*time.Minute))
	terminal, err := store.TerminalReportSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	closed := completeRequirementAt(t, store, gate, ReconciliationTerminalReports,
		terminal.Digest, digestOf("a"), testTime.Add(9*time.Minute))
	if closed.Gate.CompletedAt == nil {
		t.Fatal("reconciliation gate did not close")
	}

	_, err = store.claimNextAttempt(
		context.Background(),
		claimRequestForTest(t, store, testClaimA, "executor-a", 2*time.Minute),
		attemptOptions{now: func() time.Time { return testTime.Add(10 * time.Minute) }},
	)
	if !errors.Is(err, ErrAttemptLeaseLost) {
		t.Fatalf("restored claim retry error = %v, want ErrAttemptLeaseLost", err)
	}
	_, err = store.claimNextAttempt(
		context.Background(),
		claimRequestForTest(t, store, testClaimB, "executor-b", 2*time.Minute),
		attemptOptions{now: func() time.Time { return testTime.Add(10 * time.Minute) }},
	)
	if !errors.Is(err, ErrAttemptQueueEmpty) {
		t.Fatalf("new claim error = %v, want ErrAttemptQueueEmpty", err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestExecutionStateSnapshotValidatesContext(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	var nilContext context.Context
	if _, err := store.ExecutionStateSnapshot(nilContext); err == nil {
		t.Fatal("ExecutionStateSnapshot(nil) succeeded")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.ExecutionStateSnapshot(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("ExecutionStateSnapshot(canceled) error = %v", err)
	}
}
