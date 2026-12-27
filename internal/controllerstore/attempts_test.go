package controllerstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testAttemptA = "attempt-aaaaaaaaaaaaaaaaaaaaaaaa"
	testAttemptB = "attempt-bbbbbbbbbbbbbbbbbbbbbbbb"
	testClaimA   = "claim-aaaaaaaaaaaaaaaaaaaaaaaa"
	testClaimB   = "claim-bbbbbbbbbbbbbbbbbbbbbbbb"
)

func TestAttemptLifecycleCompletesWithMonotonicLease(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	created := createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:pool-a/target-a", testTime.Add(3*time.Minute))
	if !created.Created || created.Attempt.State != AttemptStateQueued || created.Attempt.AttemptNumber != 1 {
		t.Fatalf("CreateAttempt() = %+v", created)
	}
	retry := createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:pool-a/target-a", testTime.Add(4*time.Minute))
	if retry.Created || retry.Attempt.LastEventSequence != created.Attempt.LastEventSequence {
		t.Fatalf("exact CreateAttempt() retry = %+v", retry)
	}

	claimed := claimAt(t, store, testClaimA, "executor-a", 5*time.Minute, testTime.Add(4*time.Minute))
	if !claimed.Created || claimed.Attempt.State != AttemptStateLeased || claimed.Attempt.Lease == nil ||
		claimed.Attempt.Lease.Generation != 1 || claimed.Attempt.Lease.FencingToken != 1 {
		t.Fatalf("ClaimNextAttempt() = %+v", claimed)
	}
	claimRetry := claimAt(t, store, testClaimA, "executor-a", 5*time.Minute, testTime.Add(4*time.Minute+time.Second))
	if claimRetry.Created || claimRetry.Attempt.Lease == nil ||
		claimRetry.Attempt.Lease.LeaseID != claimed.Attempt.Lease.LeaseID {
		t.Fatalf("exact ClaimNextAttempt() retry = %+v", claimRetry)
	}
	proof := proofOf(claimed.Attempt)
	running := transitionAt(t, store, proof, eventExecutionStarted, testTime.Add(5*time.Minute), 0, "", "")
	if running.State != AttemptStateRunning {
		t.Fatalf("StartAttempt() state = %q", running.State)
	}
	heartbeat := heartbeatAt(
		t, store, proof, "heartbeat-aaaaaaaaaaaaaaaaaaaaaaaa", 1,
		testTime.Add(6*time.Minute),
	)
	if !heartbeat.Created || !heartbeat.Receipt.RenewedExpiresAt.Equal(testTime.Add(11*time.Minute)) {
		t.Fatalf("AcceptAttemptHeartbeat() = %+v", heartbeat)
	}
	completed := transitionAt(
		t, store, proof, eventTerminal, testTime.Add(7*time.Minute), 0, "", "passed\x00"+digestOf("9"),
	)
	if completed.State != AttemptStateTerminal || completed.Lease != nil || completed.Terminal == nil ||
		completed.Terminal.Status != "passed" || completed.Terminal.ReportDigest != digestOf("9") {
		t.Fatalf("CompleteAttempt() = %+v", completed)
	}
	loaded, found, err := store.Attempt(context.Background(), testAttemptA)
	if err != nil || !found || loaded.State != AttemptStateTerminal || loaded.LastEventSequence != 5 {
		t.Fatalf("Attempt() = %+v, found=%v, err=%v", loaded, found, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestCompleteAttemptIsExactlyIdempotent(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	created, err := store.CreateAttempt(context.Background(), "operator-a", "terminal retry", AttemptInput{
		AttemptID: testAttemptA, RunID: run.Run.RunID, MutationScope: "target:pool-a/target-a",
	})
	if err != nil || !created.Created {
		t.Fatalf("CreateAttempt() = %+v, %v", created, err)
	}
	claimed, err := store.ClaimNextAttempt(
		context.Background(),
		claimRequestForTest(t, store, testClaimA, "executor-a", time.Hour),
	)
	if err != nil || !claimed.Created {
		t.Fatalf("ClaimNextAttempt() = %+v, %v", claimed, err)
	}
	proof := proofOf(claimed.Attempt)
	if _, err := store.StartAttempt(context.Background(), proof); err != nil {
		t.Fatal(err)
	}
	first, err := store.CompleteAttempt(context.Background(), proof, "failed", digestOf("7"))
	if err != nil || !first.Created || first.Attempt.State != AttemptStateTerminal {
		t.Fatalf("CompleteAttempt() = %+v, %v", first, err)
	}
	retry, err := store.CompleteAttempt(context.Background(), proof, "failed", digestOf("7"))
	if err != nil || retry.Created || retry.Attempt.LastEventSequence != first.Attempt.LastEventSequence {
		t.Fatalf("CompleteAttempt() retry = %+v, %v", retry, err)
	}
	if _, err := store.CompleteAttempt(context.Background(), proof, "failed", digestOf("8")); !errors.Is(err, ErrAttemptConflict) {
		t.Fatalf("conflicting terminal retry error = %v", err)
	}
	stale := proof
	stale.FencingToken++
	if _, err := store.CompleteAttempt(context.Background(), stale, "failed", digestOf("7")); !errors.Is(err, ErrAttemptLeaseLost) {
		t.Fatalf("stale terminal retry error = %v", err)
	}
}

func TestCompleteAttemptRetryRejectsHistoricalClaimAfterReplacementTerminal(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(
		t, store, run.Run.RunID, testAttemptA,
		"target:pool-a/target-a", testTime.Add(3*time.Minute),
	)
	first := claimAt(t, store, testClaimA, "executor-a", time.Minute, testTime.Add(4*time.Minute))
	firstProof := proofOf(first.Attempt)
	transitionAt(
		t, store, firstProof, eventExecutionStarted,
		testTime.Add(4*time.Minute+10*time.Second), 0, "", "",
	)
	transitionAt(
		t, store, firstProof, eventLeaseExpired,
		testTime.Add(5*time.Minute), 0, "controller", "heartbeat deadline exceeded",
	)
	transitionAt(
		t, store, firstProof, eventReconciliationCompleted,
		testTime.Add(6*time.Minute), 0, "operator-a", digestOf("6"),
	)
	second := claimAt(t, store, testClaimB, "executor-b", time.Hour, testTime.Add(7*time.Minute))
	secondProof := proofOf(second.Attempt)
	transitionAt(
		t, store, secondProof, eventExecutionStarted,
		testTime.Add(8*time.Minute), 0, "", "",
	)
	transitionAt(
		t, store, secondProof, eventTerminal,
		testTime.Add(9*time.Minute), 0, "", "failed\x00"+digestOf("7"),
	)

	if _, err := store.CompleteAttempt(
		context.Background(), firstProof, "failed", digestOf("7"),
	); !errors.Is(err, ErrAttemptLeaseLost) {
		t.Fatalf("historical terminal retry error = %v, want ErrAttemptLeaseLost", err)
	}
}

func TestStartAttemptIsExactlyIdempotentWhileLeaseIsCurrent(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:pool-a/target-a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", 5*time.Minute, testTime.Add(4*time.Minute))
	proof := proofOf(claimed.Attempt)

	first, created, err := store.transitionLease(
		context.Background(), proof, "execution started", 0, "", "", "", "",
		eventExecutionStarted,
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	)
	if err != nil || !created || first.State != AttemptStateRunning {
		t.Fatalf("first StartAttempt() = %+v, created=%v, err=%v", first, created, err)
	}
	retry, created, err := store.transitionLease(
		context.Background(), proof, "execution started", 0, "", "", "", "",
		eventExecutionStarted,
		attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
	)
	if err != nil || created || retry.State != AttemptStateRunning ||
		retry.LastEventSequence != first.LastEventSequence {
		t.Fatalf("StartAttempt() retry = %+v, created=%v, err=%v", retry, created, err)
	}
	if _, _, err := store.transitionLease(
		context.Background(), proof, "execution started", 0, "", "", "", "",
		eventExecutionStarted,
		attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	); err == nil || !strings.Contains(err.Error(), "time precedes durable state") {
		t.Fatalf("StartAttempt(regressed clock) error = %v", err)
	}

	stale := proof
	stale.FencingToken++
	if _, err := store.StartAttempt(context.Background(), stale); !errors.Is(err, ErrAttemptLeaseLost) {
		t.Fatalf("StartAttempt(stale) error = %v", err)
	}
	if _, _, err := store.transitionLease(
		context.Background(), proof, "execution started", 0, "", "", "", "",
		eventExecutionStarted,
		attemptOptions{now: func() time.Time { return testTime.Add(9 * time.Minute) }},
	); !errors.Is(err, ErrAttemptLeaseLost) {
		t.Fatalf("StartAttempt(expired retry) error = %v", err)
	}
}

func TestAttemptLeaseReleaseExpiryAndReconciliation(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:pool-a/target-a", testTime.Add(3*time.Minute))
	first := claimAt(t, store, testClaimA, "executor-a", time.Minute, testTime.Add(4*time.Minute))
	firstProof := proofOf(first.Attempt)

	released := transitionAt(t, store, firstProof, eventLeaseReleased, testTime.Add(4*time.Minute+30*time.Second), 0, "operator-a", "capacity changed")
	if released.State != AttemptStateQueued || released.Lease != nil {
		t.Fatalf("ReleaseAttemptLease() = %+v", released)
	}
	second := claimAt(t, store, testClaimB, "executor-b", time.Minute, testTime.Add(5*time.Minute))
	if second.Attempt.Lease.Generation != 2 || second.Attempt.Lease.FencingToken != 2 {
		t.Fatalf("second lease = %+v", second.Attempt.Lease)
	}
	secondProof := proofOf(second.Attempt)
	transitionAt(t, store, secondProof, eventExecutionStarted, testTime.Add(5*time.Minute+10*time.Second), 0, "", "")
	if _, _, err := store.transitionLease(
		context.Background(), secondProof, "heartbeat deadline exceeded", 0,
		"controller", "", "", "", eventLeaseExpired,
		attemptOptions{now: func() time.Time { return testTime.Add(5*time.Minute + 30*time.Second) }},
	); !errors.Is(err, ErrAttemptLeaseNotExpired) {
		t.Fatalf("early ExpireAttemptLease() error = %v, want ErrAttemptLeaseNotExpired", err)
	}
	expired := transitionAt(t, store, secondProof, eventLeaseExpired, testTime.Add(6*time.Minute), 0, "controller", "heartbeat deadline exceeded")
	if expired.State != AttemptStateReconciliationRequired || expired.Lease == nil {
		t.Fatalf("ExpireAttemptLease() = %+v", expired)
	}
	if _, err := store.claimNextAttempt(
		context.Background(),
		claimRequestForTest(
			t, store, "claim-cccccccccccccccccccccccc", "executor-c", time.Minute,
		),
		attemptOptions{now: func() time.Time { return testTime.Add(7 * time.Minute) }},
	); !errors.Is(err, ErrAttemptQueueEmpty) {
		t.Fatalf("claim while reconciliation required error = %v", err)
	}
	reconciled := transitionAt(t, store, secondProof, eventReconciliationCompleted, testTime.Add(8*time.Minute), 0, "operator-a", digestOf("8"))
	if reconciled.State != AttemptStateQueued || reconciled.Lease != nil {
		t.Fatalf("RequeueReconciledAttempt() = %+v", reconciled)
	}
	third := claimAt(t, store, "claim-cccccccccccccccccccccccc", "executor-c", time.Minute, testTime.Add(9*time.Minute))
	if third.Attempt.Lease.Generation != 3 || third.Attempt.Lease.FencingToken != 3 {
		t.Fatalf("third lease = %+v", third.Attempt.Lease)
	}
	if _, _, err := store.transitionLease(
		context.Background(), secondProof, "stale executor", 0, "executor-b", "", "", "",
		eventExecutionStarted, attemptOptions{now: func() time.Time { return testTime.Add(9*time.Minute + time.Second) }},
	); !errors.Is(err, ErrAttemptLeaseLost) {
		t.Fatalf("stale lease transition error = %v", err)
	}
}

func TestAttemptPreStartExpiryReturnsToQueue(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:pool-a/target-a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", time.Minute, testTime.Add(4*time.Minute))
	expired := transitionAt(t, store, proofOf(claimed.Attempt), eventLeaseExpired, testTime.Add(5*time.Minute), 0, "controller", "heartbeat deadline exceeded")
	if expired.State != AttemptStateQueued || expired.Lease != nil {
		t.Fatalf("ExpireAttemptLease() = %+v", expired)
	}
}

func TestAttemptQueueHonorsFIFOAndMutationScope(t *testing.T) {
	store, firstRun := newAttemptStore(t, "a")
	secondInput := testAdmittedRunInput("b")
	second := admitRunForTest(t, store, 1, secondInput, testTime.Add(2*time.Minute+time.Second))
	createAttemptAt(t, store, firstRun.Run.RunID, testAttemptA, "target:shared", testTime.Add(3*time.Minute))
	createAttemptAt(t, store, second.Run.RunID, testAttemptB, "target:shared", testTime.Add(3*time.Minute+time.Second))

	firstClaim := claimAt(t, store, testClaimA, "executor-a", 5*time.Minute, testTime.Add(4*time.Minute))
	if firstClaim.Attempt.AttemptID != testAttemptA {
		t.Fatalf("first claim attempt = %q", firstClaim.Attempt.AttemptID)
	}
	if _, err := store.claimNextAttempt(
		context.Background(),
		claimRequestForTest(t, store, testClaimB, "executor-b", 5*time.Minute),
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	); !errors.Is(err, ErrAttemptQueueEmpty) {
		t.Fatalf("blocked scope claim error = %v", err)
	}
}

func TestAttemptPaginationUsesImmutableCreationSequence(t *testing.T) {
	store, firstRun := newAttemptStore(t, "a")
	second := admitRunForTest(
		t, store, 1, testAdmittedRunInput("b"), testTime.Add(2*time.Minute+time.Second),
	)
	createAttemptAt(t, store, firstRun.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	createAttemptAt(t, store, second.Run.RunID, testAttemptB, "target:b", testTime.Add(3*time.Minute+time.Second))
	claimed := claimAt(t, store, testClaimA, "executor-a", time.Minute, testTime.Add(4*time.Minute))
	transitionAt(t, store, proofOf(claimed.Attempt), eventExecutionStarted, testTime.Add(4*time.Minute+time.Second), 0, "", "")

	firstPage, err := store.Attempts(context.Background(), 0, 1)
	if err != nil || len(firstPage) != 1 || firstPage[0].AttemptID != testAttemptA {
		t.Fatalf("first page = %+v, err=%v", firstPage, err)
	}
	if firstPage[0].CreatedSequence != 1 || firstPage[0].LastEventSequence != 4 {
		t.Fatalf("first page sequences = created:%d last:%d", firstPage[0].CreatedSequence, firstPage[0].LastEventSequence)
	}
	secondPage, err := store.Attempts(context.Background(), firstPage[0].CreatedSequence, 1)
	if err != nil || len(secondPage) != 1 || secondPage[0].AttemptID != testAttemptB ||
		secondPage[0].CreatedSequence != 2 {
		t.Fatalf("second page = %+v, err=%v", secondPage, err)
	}
}

func TestAttemptRejectsSecondActiveTryForRun(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	_, err := store.createAttempt(
		context.Background(), "operator-1", "manual evaluation",
		AttemptInput{AttemptID: testAttemptB, RunID: run.Run.RunID, MutationScope: "target:a"},
		attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	)
	if !errors.Is(err, ErrAttemptConflict) {
		t.Fatalf("second active CreateAttempt() error = %v", err)
	}
}

func TestAttemptConcurrentClaimCommitsOnce(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	request := claimRequestForTest(t, store, testClaimA, "executor-a", time.Minute)
	options := attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }}
	var wg sync.WaitGroup
	results := make(chan ClaimResult, 2)
	errorsCh := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := store.claimNextAttempt(context.Background(), request, options)
			results <- result
			errorsCh <- err
		}()
	}
	wg.Wait()
	close(results)
	close(errorsCh)
	created := 0
	for err := range errorsCh {
		if err != nil {
			t.Fatalf("concurrent ClaimNextAttempt() error = %v", err)
		}
	}
	for result := range results {
		if result.Created {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("created claims = %d, want 1", created)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAttemptCreationSurvivesProcessLossAtCommitBoundary(t *testing.T) {
	if os.Getenv("PGDRILL_ATTEMPT_CREATE_HELPER") == "1" {
		store, err := Open(context.Background(), os.Getenv("PGDRILL_ATTEMPT_ROOT"))
		if err != nil {
			os.Exit(84)
		}
		stage := os.Getenv("PGDRILL_ATTEMPT_STAGE")
		_, _ = store.createAttempt(
			context.Background(), "operator-1", "process loss",
			AttemptInput{
				AttemptID:     testAttemptA,
				RunID:         "plan-aaaaaaaaaaaaaaaaaaaaaaaa",
				MutationScope: "target:a",
			},
			attemptOptions{
				now: func() time.Time { return testTime.Add(3 * time.Minute) },
				fault: func(observed string) {
					if observed != stage {
						return
					}
					if stage == "before-commit" {
						os.Exit(82)
					}
					os.Exit(83)
				},
			},
		)
		os.Exit(85)
	}

	for _, test := range []struct {
		stage        string
		exitCode     int
		wantAttempts int
	}{
		{stage: "before-commit", exitCode: 82, wantAttempts: 0},
		{stage: "after-commit", exitCode: 83, wantAttempts: 1},
	} {
		t.Run(test.stage, func(t *testing.T) {
			root := prepareClosedAttemptStore(t, false)
			command := exec.Command(os.Args[0], "-test.run=^TestAttemptCreationSurvivesProcessLossAtCommitBoundary$")
			command.Env = append(os.Environ(),
				"PGDRILL_ATTEMPT_CREATE_HELPER=1",
				"PGDRILL_ATTEMPT_ROOT="+root,
				"PGDRILL_ATTEMPT_STAGE="+test.stage,
			)
			err := command.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != test.exitCode {
				t.Fatalf("helper error = %v, want exit %d", err, test.exitCode)
			}
			reopened, err := Open(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close() //nolint:errcheck
			attempts, err := reopened.Attempts(context.Background(), 0, 10)
			if err != nil || len(attempts) != test.wantAttempts {
				t.Fatalf("attempts after process loss = %+v, err=%v", attempts, err)
			}
			if err := reopened.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAttemptClaimSurvivesProcessLossAtCommitBoundary(t *testing.T) {
	if os.Getenv("PGDRILL_ATTEMPT_CLAIM_HELPER") == "1" {
		store, err := Open(context.Background(), os.Getenv("PGDRILL_ATTEMPT_ROOT"))
		if err != nil {
			os.Exit(84)
		}
		stage := os.Getenv("PGDRILL_ATTEMPT_STAGE")
		_, _ = store.claimNextAttempt(
			context.Background(),
			claimRequestForTest(t, store, testClaimA, "executor-a", time.Minute),
			attemptOptions{
				now: func() time.Time { return testTime.Add(4 * time.Minute) },
				fault: func(observed string) {
					if observed != stage {
						return
					}
					if stage == "before-commit" {
						os.Exit(82)
					}
					os.Exit(83)
				},
			},
		)
		os.Exit(85)
	}

	for _, test := range []struct {
		stage         string
		exitCode      int
		wantState     AttemptState
		wantPositions int
	}{
		{stage: "before-commit", exitCode: 82, wantState: AttemptStateQueued},
		{stage: "after-commit", exitCode: 83, wantState: AttemptStateLeased, wantPositions: 1},
	} {
		t.Run(test.stage, func(t *testing.T) {
			root := prepareClosedAttemptStore(t, true)
			command := exec.Command(os.Args[0], "-test.run=^TestAttemptClaimSurvivesProcessLossAtCommitBoundary$")
			command.Env = append(os.Environ(),
				"PGDRILL_ATTEMPT_CLAIM_HELPER=1",
				"PGDRILL_ATTEMPT_ROOT="+root,
				"PGDRILL_ATTEMPT_STAGE="+test.stage,
			)
			err := command.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != test.exitCode {
				t.Fatalf("helper error = %v, want exit %d", err, test.exitCode)
			}
			reopened, err := Open(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close() //nolint:errcheck
			attempt, found, err := reopened.Attempt(context.Background(), testAttemptA)
			if err != nil || !found || attempt.State != test.wantState {
				t.Fatalf("attempt after process loss = %+v, found=%v, err=%v", attempt, found, err)
			}
			if positions := claimStreamPositionCount(t, reopened); positions != test.wantPositions {
				t.Fatalf("claim stream positions after process loss = %d, want %d", positions, test.wantPositions)
			}
			if err := reopened.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAttemptStartSurvivesProcessLossAtCommitBoundary(t *testing.T) {
	if os.Getenv("PGDRILL_ATTEMPT_START_HELPER") == "1" {
		store, err := Open(context.Background(), os.Getenv("PGDRILL_ATTEMPT_ROOT"))
		if err != nil {
			os.Exit(84)
		}
		attempt, found, err := store.Attempt(context.Background(), testAttemptA)
		if err != nil || !found || attempt.State != AttemptStateLeased || attempt.Lease == nil {
			os.Exit(86)
		}
		stage := os.Getenv("PGDRILL_ATTEMPT_STAGE")
		_, _, _ = store.transitionLease(
			context.Background(), proofOf(attempt), "execution started", 0, "", "", "", "",
			eventExecutionStarted,
			attemptOptions{
				now: func() time.Time { return testTime.Add(5 * time.Minute) },
				fault: func(observed string) {
					if observed != stage {
						return
					}
					if stage == "before-commit" {
						os.Exit(82)
					}
					os.Exit(83)
				},
			},
		)
		os.Exit(85)
	}

	for _, test := range []struct {
		stage     string
		exitCode  int
		wantState AttemptState
	}{
		{stage: "before-commit", exitCode: 82, wantState: AttemptStateLeased},
		{stage: "after-commit", exitCode: 83, wantState: AttemptStateRunning},
	} {
		t.Run(test.stage, func(t *testing.T) {
			root := prepareClosedLeasedAttemptStore(t)
			command := exec.Command(os.Args[0], "-test.run=^TestAttemptStartSurvivesProcessLossAtCommitBoundary$")
			command.Env = append(os.Environ(),
				"PGDRILL_ATTEMPT_START_HELPER=1",
				"PGDRILL_ATTEMPT_ROOT="+root,
				"PGDRILL_ATTEMPT_STAGE="+test.stage,
			)
			err := command.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != test.exitCode {
				t.Fatalf("helper error = %v, want exit %d", err, test.exitCode)
			}
			reopened, err := Open(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close() //nolint:errcheck
			attempt, found, err := reopened.Attempt(context.Background(), testAttemptA)
			if err != nil || !found || attempt.State != test.wantState || attempt.Lease == nil {
				t.Fatalf("attempt after process loss = %+v, found=%v, err=%v", attempt, found, err)
			}
			retry, _, err := reopened.transitionLease(
				context.Background(), proofOf(attempt), "execution started", 0, "", "", "", "",
				eventExecutionStarted,
				attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
			)
			if err != nil || retry.State != AttemptStateRunning {
				t.Fatalf("StartAttempt() retry = %+v, err=%v", retry, err)
			}
			if err := reopened.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAttemptCompletionSurvivesProcessLossAtCommitBoundary(t *testing.T) {
	if os.Getenv("PGDRILL_ATTEMPT_COMPLETE_HELPER") == "1" {
		store, err := Open(context.Background(), os.Getenv("PGDRILL_ATTEMPT_ROOT"))
		if err != nil {
			os.Exit(84)
		}
		attempt, found, err := store.Attempt(context.Background(), testAttemptA)
		if err != nil || !found || attempt.State != AttemptStateRunning || attempt.Lease == nil {
			os.Exit(86)
		}
		stage := os.Getenv("PGDRILL_ATTEMPT_STAGE")
		_, _, _ = store.transitionLease(
			context.Background(), proofOf(attempt), "engine report accepted", 0, "executor-a",
			"", "failed", digestOf("7"), eventTerminal,
			attemptOptions{
				now: func() time.Time { return testTime.Add(6 * time.Minute) },
				fault: func(observed string) {
					if observed != stage {
						return
					}
					if stage == "before-commit" {
						os.Exit(82)
					}
					os.Exit(83)
				},
			},
		)
		os.Exit(85)
	}

	for _, test := range []struct {
		stage     string
		exitCode  int
		wantState AttemptState
	}{
		{stage: "before-commit", exitCode: 82, wantState: AttemptStateRunning},
		{stage: "after-commit", exitCode: 83, wantState: AttemptStateTerminal},
	} {
		t.Run(test.stage, func(t *testing.T) {
			root, proof := prepareClosedRunningAttemptStore(t)
			command := exec.Command(os.Args[0], "-test.run=^TestAttemptCompletionSurvivesProcessLossAtCommitBoundary$")
			command.Env = append(os.Environ(),
				"PGDRILL_ATTEMPT_COMPLETE_HELPER=1",
				"PGDRILL_ATTEMPT_ROOT="+root,
				"PGDRILL_ATTEMPT_STAGE="+test.stage,
			)
			err := command.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != test.exitCode {
				t.Fatalf("helper error = %v, want exit %d", err, test.exitCode)
			}
			reopened, err := Open(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close() //nolint:errcheck
			attempt, found, err := reopened.Attempt(context.Background(), testAttemptA)
			if err != nil || !found || attempt.State != test.wantState {
				t.Fatalf("attempt after process loss = %+v, found=%v, err=%v", attempt, found, err)
			}
			if test.wantState == AttemptStateTerminal {
				retry, err := reopened.CompleteAttempt(context.Background(), proof, "failed", digestOf("7"))
				if err != nil || retry.Created || retry.Attempt.State != AttemptStateTerminal {
					t.Fatalf("CompleteAttempt() retry = %+v, err=%v", retry, err)
				}
			}
			if err := reopened.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAttemptVerifierRejectsCorruption(t *testing.T) {
	tests := []struct {
		name      string
		statement string
		args      []any
	}{
		{name: "event identity", statement: `UPDATE controller_attempt_events SET event_id=? WHERE sequence=1`, args: []any{strings.Repeat("0", 64)}},
		{name: "event sequence head", statement: `UPDATE controller_attempt_state SET last_event_sequence=99 WHERE singleton=1`},
		{name: "fencing head", statement: `UPDATE controller_attempt_state SET last_fencing_token=99 WHERE singleton=1`},
		{name: "lease identity", statement: `UPDATE controller_attempt_leases SET lease_id=? WHERE claim_id=?`, args: []any{strings.Repeat("0", 64), testClaimA}},
		{name: "hidden attempt", statement: `INSERT INTO controller_attempts (attempt_id,run_id,attempt_number,mutation_scope,actor_id,reason,created_at) SELECT ?,run_id,2,'target:hidden','operator-1','hidden','2026-08-26T09:14:11.123456789Z' FROM controller_attempts LIMIT 1`, args: []any{testAttemptB}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store, run := newAttemptStore(t, "a")
			createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
			claimAt(t, store, testClaimA, "executor-a", time.Minute, testTime.Add(4*time.Minute))
			if _, err := store.database.Exec(test.statement, test.args...); err != nil {
				t.Fatal(err)
			}
			if err := store.Verify(context.Background()); !errors.Is(err, ErrAttemptCorrupt) {
				t.Fatalf("Verify() error = %v, want ErrAttemptCorrupt", err)
			}
		})
	}
}

func TestAttemptBackupRestoreRoundTrip(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	artifact, err := store.backup(context.Background(), filepath.Join(t.TempDir(), "backup"), deterministicBackupOptions())
	if err != nil {
		t.Fatal(err)
	}
	verified, err := VerifyBackup(context.Background(), artifact.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if verified.SchemaVersion != currentSchema {
		t.Fatalf("backup schema = %d", verified.SchemaVersion)
	}

	claimed := claimAt(t, store, testClaimA, "executor-a", time.Minute, testTime.Add(4*time.Minute))
	transitionAt(t, store, proofOf(claimed.Attempt), eventExecutionStarted, testTime.Add(4*time.Minute+time.Second), 0, "", "")
	root := store.root
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	result, err := restore(
		context.Background(), root, artifact.ManifestPath,
		filepath.Join(t.TempDir(), "rollback"), deterministicRestoreOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(context.Background(), result.Rollback.ManifestPath); err != nil {
		t.Fatalf("rollback backup is invalid: %v", err)
	}
	restored, err := Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close() //nolint:errcheck
	attempt, found, err := restored.Attempt(context.Background(), testAttemptA)
	if err != nil || !found || attempt.State != AttemptStateQueued || attempt.Lease != nil {
		t.Fatalf("restored attempt = %+v, found=%v, err=%v", attempt, found, err)
	}
	if err := restored.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAttemptReadValidation(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	var nilContext context.Context
	if _, _, err := store.Attempt(nilContext, testAttemptA); err == nil {
		t.Fatal("Attempt(nil) succeeded")
	}
	if _, _, err := store.Attempt(context.Background(), "bad"); err == nil {
		t.Fatal("Attempt(invalid) succeeded")
	}
	if _, err := store.Attempts(context.Background(), -1, 1); err == nil {
		t.Fatal("Attempts(negative) succeeded")
	}
	if _, err := store.Attempts(context.Background(), 0, maxAttemptListLimit+1); err == nil {
		t.Fatal("Attempts(excessive) succeeded")
	}
	if _, err := store.CreateAttempt(context.Background(), "operator-1", "manual", AttemptInput{}); err == nil {
		t.Fatal("CreateAttempt(invalid) succeeded")
	}
}

func newAttemptStore(t *testing.T, marker string) (*Store, RunAdmissionResult) {
	t.Helper()
	store, err := open(context.Background(), filepath.Join(t.TempDir(), "state"), deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	prepareRunAdmissionInventory(t, store)
	return store, admitRunForTest(t, store, 1, testAdmittedRunInput(marker), testTime.Add(2*time.Minute))
}

func prepareClosedAttemptStore(t *testing.T, createAttempt bool) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	prepareRunAdmissionInventory(t, store)
	admitRunForTest(t, store, 1, testAdmittedRunInput("a"), testTime.Add(2*time.Minute))
	if createAttempt {
		createAttemptAt(t, store, "plan-aaaaaaaaaaaaaaaaaaaaaaaa", testAttemptA, "target:a", testTime.Add(3*time.Minute))
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return root
}

func prepareClosedRunningAttemptStore(t *testing.T) (string, LeaseProof) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	prepareRunAdmissionInventory(t, store)
	admitRunForTest(t, store, 1, testAdmittedRunInput("a"), testTime.Add(2*time.Minute))
	createAttemptAt(t, store, "plan-aaaaaaaaaaaaaaaaaaaaaaaa", testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", 5*time.Minute, testTime.Add(4*time.Minute))
	proof := proofOf(claimed.Attempt)
	transitionAt(t, store, proof, eventExecutionStarted, testTime.Add(5*time.Minute), 0, "", "")
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return root, proof
}

func prepareClosedLeasedAttemptStore(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	prepareRunAdmissionInventory(t, store)
	admitRunForTest(t, store, 1, testAdmittedRunInput("a"), testTime.Add(2*time.Minute))
	createAttemptAt(t, store, "plan-aaaaaaaaaaaaaaaaaaaaaaaa", testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimAt(t, store, testClaimA, "executor-a", 5*time.Minute, testTime.Add(4*time.Minute))
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return root
}

func createAttemptAt(
	t *testing.T,
	store *Store,
	runID string,
	attemptID string,
	scope string,
	at time.Time,
) AttemptCreateResult {
	t.Helper()
	result, err := store.createAttempt(
		context.Background(), "operator-1", "manual evaluation",
		AttemptInput{AttemptID: attemptID, RunID: runID, MutationScope: scope},
		attemptOptions{now: func() time.Time { return at }},
	)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func claimAt(
	t *testing.T,
	store *Store,
	claimID string,
	holder string,
	duration time.Duration,
	at time.Time,
) ClaimResult {
	t.Helper()
	result, err := store.claimNextAttempt(
		context.Background(),
		claimRequestForTest(t, store, claimID, holder, duration),
		attemptOptions{now: func() time.Time { return at }},
	)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func claimRequestForTest(
	t testing.TB,
	store *Store,
	claimID string,
	holder string,
	duration time.Duration,
) ClaimRequest {
	t.Helper()
	epoch, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	request := ClaimRequest{
		ClaimID: claimID, HolderID: holder,
		AssignmentEpoch: epoch.EpochID, LeaseDuration: duration,
	}
	existingOutcome := false
	err = store.withDatabase(func(database *sql.DB) error {
		lease, found, err := loadLeaseByClaim(
			context.Background(), database, epoch.DatabaseID, claimID,
		)
		if err != nil {
			return err
		}
		if found {
			existingOutcome = true
			request.StreamID = lease.StreamID
			request.Sequence = lease.ClaimSequence
			if lease.AssignmentEpoch != "" {
				request.AssignmentEpoch = lease.AssignmentEpoch
			}
			return nil
		}
		metadata, err := validateSchemaMetadata(context.Background(), database, currentSchema)
		if err != nil {
			return err
		}
		resolution, found, err := loadAttemptClaimResolutionByClaim(
			context.Background(), database, metadata, claimID,
		)
		if err != nil {
			return err
		}
		if found {
			existingOutcome = true
			request.StreamID = resolution.StreamID
			request.Sequence = resolution.ClaimSequence
			if resolution.ClaimEpoch != "" {
				request.AssignmentEpoch = resolution.ClaimEpoch
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if existingOutcome {
		return request
	}
	sum := sha256.Sum256([]byte("controllerstore-test-stream:" + holder))
	request.StreamID = hex.EncodeToString(sum[:databaseIdentityLen])
	if _, err := store.EnrollClaimStream(
		context.Background(),
		"test-operator",
		"test executor enrollment",
		ClaimStreamIdentity{
			StreamID: request.StreamID, ExecutorID: holder, AssignmentEpoch: epoch.EpochID,
		},
	); err != nil && !errors.Is(err, ErrAssignmentBlocked) {
		t.Fatal(err)
	}
	err = store.withDatabase(func(database *sql.DB) error {
		position, err := loadClaimStreamPosition(
			context.Background(), database, request.StreamID, request.AssignmentEpoch,
		)
		if err != nil {
			return err
		}
		request.Sequence = 1
		if position.found {
			request.Sequence = position.lastSequence + 1
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func transitionAt(
	t *testing.T,
	store *Store,
	proof LeaseProof,
	kind attemptEventKind,
	at time.Time,
	duration time.Duration,
	actorID string,
	extra string,
) Attempt {
	t.Helper()
	reason := map[attemptEventKind]string{
		eventLeaseRenewed:            "lease renewed",
		eventExecutionStarted:        "execution started",
		eventLeaseReleased:           "lease released",
		eventLeaseExpired:            "lease expired",
		eventReconciliationCompleted: "reconciliation completed",
		eventTerminal:                "engine report accepted",
	}[kind]
	reconciliationDigest, terminalStatus, reportDigest := "", "", ""
	if kind == eventReconciliationCompleted {
		reconciliationDigest = extra
	}
	if kind == eventTerminal {
		parts := strings.SplitN(extra, "\x00", 2)
		if len(parts) != 2 {
			t.Fatalf("invalid terminal fixture %q", extra)
		}
		terminalStatus, reportDigest = parts[0], parts[1]
	}
	result, _, err := store.transitionLease(
		context.Background(), proof, reason, duration, actorID,
		reconciliationDigest, terminalStatus, reportDigest, kind,
		attemptOptions{now: func() time.Time { return at }},
	)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func heartbeatAt(
	t *testing.T,
	store *Store,
	proof LeaseProof,
	heartbeatID string,
	sequence int64,
	at time.Time,
) AttemptHeartbeatResult {
	t.Helper()
	result, err := store.acceptAttemptHeartbeat(
		context.Background(),
		AttemptHeartbeatRequest{
			HeartbeatID: heartbeatID, Sequence: sequence, Proof: proof,
		},
		attemptOptions{now: func() time.Time { return at }},
	)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func proofOf(attempt Attempt) LeaseProof {
	return LeaseProof{
		AttemptID: attempt.AttemptID, ClaimID: attempt.Lease.ClaimID,
		LeaseID: attempt.Lease.LeaseID, HolderID: attempt.Lease.HolderID,
		FencingToken: attempt.Lease.FencingToken,
	}
}
