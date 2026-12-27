package controllerstore

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"
)

func TestExpireDueAttemptLeasesOrdersAndBoundsBatch(t *testing.T) {
	store, firstRun := newAttemptStore(t, "a")
	secondRun := admitRunForTest(
		t,
		store,
		1,
		testAdmittedRunInput("b"),
		testTime.Add(2*time.Minute+time.Second),
	)
	createAttemptAt(t, store, firstRun.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	createAttemptAt(
		t,
		store,
		secondRun.Run.RunID,
		testAttemptB,
		"target:b",
		testTime.Add(3*time.Minute+time.Second),
	)

	first := claimAt(t, store, testClaimA, "executor-a", time.Minute, testTime.Add(4*time.Minute))
	transitionAt(
		t,
		store,
		proofOf(first.Attempt),
		eventExecutionStarted,
		testTime.Add(4*time.Minute+10*time.Second),
		0,
		"",
		"",
	)
	second := claimAt(
		t,
		store,
		testClaimB,
		"executor-b",
		2*time.Minute,
		testTime.Add(4*time.Minute+20*time.Second),
	)

	firstBatch, err := store.expireDueAttemptLeases(
		context.Background(),
		"controller",
		"heartbeat deadline exceeded",
		1,
		attemptOptions{now: func() time.Time { return testTime.Add(7 * time.Minute) }},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !firstBatch.ObservedAt.Equal(testTime.Add(7*time.Minute)) ||
		len(firstBatch.Expired) != 1 ||
		firstBatch.Expired[0].AttemptID != testAttemptA ||
		firstBatch.Expired[0].State != AttemptStateReconciliationRequired ||
		!firstBatch.DueRemaining {
		t.Fatalf("first expiry batch = %+v", firstBatch)
	}
	retained, found, err := store.Attempt(context.Background(), second.Attempt.AttemptID)
	if err != nil || !found || retained.State != AttemptStateLeased || retained.Lease == nil {
		t.Fatalf("unprocessed attempt = %+v, found=%v, err=%v", retained, found, err)
	}

	secondBatch, err := store.expireDueAttemptLeases(
		context.Background(),
		"controller",
		"heartbeat deadline exceeded",
		1,
		attemptOptions{now: func() time.Time { return testTime.Add(7 * time.Minute) }},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(secondBatch.Expired) != 1 || secondBatch.Expired[0].AttemptID != testAttemptB ||
		secondBatch.Expired[0].State != AttemptStateQueued || secondBatch.Expired[0].Lease != nil ||
		secondBatch.DueRemaining {
		t.Fatalf("second expiry batch = %+v", secondBatch)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestExpireDueAttemptLeasesUsesInclusiveDeadline(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimAt(t, store, testClaimA, "executor-a", time.Minute, testTime.Add(4*time.Minute))

	before, err := store.expireDueAttemptLeases(
		context.Background(),
		"controller",
		"heartbeat deadline exceeded",
		10,
		attemptOptions{now: func() time.Time { return testTime.Add(5*time.Minute - time.Nanosecond) }},
	)
	if err != nil || len(before.Expired) != 0 || before.DueRemaining {
		t.Fatalf("pre-deadline batch = %+v, err=%v", before, err)
	}
	atDeadline, err := store.expireDueAttemptLeases(
		context.Background(),
		"controller",
		"heartbeat deadline exceeded",
		10,
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	)
	if err != nil || len(atDeadline.Expired) != 1 || atDeadline.Expired[0].State != AttemptStateQueued {
		t.Fatalf("deadline batch = %+v, err=%v", atDeadline, err)
	}
}

func TestExpireDueAttemptLeasesRunsWhileRestoreGateBlocksAssignment(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", time.Minute, testTime.Add(4*time.Minute))
	createReconciliationGateAt(t, store, "1111111111111111", testTime.Add(4*time.Minute+time.Second))

	result, err := store.expireDueAttemptLeases(
		context.Background(),
		"controller",
		"heartbeat deadline exceeded",
		10,
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	)
	if err != nil || len(result.Expired) != 1 || result.Expired[0].State != AttemptStateQueued {
		t.Fatalf("expiry under restore gate = %+v, err=%v", result, err)
	}
	epoch, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.claimNextAttempt(
		context.Background(),
		ClaimRequest{
			ClaimID: testClaimB, StreamID: claimed.Attempt.Lease.StreamID,
			Sequence: claimed.Attempt.Lease.ClaimSequence + 1, HolderID: "executor-a",
			AssignmentEpoch: epoch.EpochID, LeaseDuration: time.Minute,
		},
		attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
	); !errors.Is(err, ErrAssignmentBlocked) {
		t.Fatalf("claim under restore gate error = %v", err)
	}
}

func TestExpireDueAttemptLeasesIsSafeUnderConcurrentSweep(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimAt(t, store, testClaimA, "executor-a", time.Minute, testTime.Add(4*time.Minute))
	options := attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }}

	var wait sync.WaitGroup
	results := make(chan LeaseExpiryBatch, 2)
	errorsCh := make(chan error, 2)
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			result, err := store.expireDueAttemptLeases(
				context.Background(),
				"controller",
				"heartbeat deadline exceeded",
				10,
				options,
			)
			results <- result
			errorsCh <- err
		}()
	}
	wait.Wait()
	close(results)
	close(errorsCh)
	for err := range errorsCh {
		if err != nil {
			t.Fatalf("concurrent sweep error = %v", err)
		}
	}
	expired := 0
	for result := range results {
		expired += len(result.Expired)
	}
	if expired != 1 {
		t.Fatalf("concurrent expired count = %d, want 1", expired)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestExpireAttemptLeaseIsExactlyIdempotent(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", time.Minute, testTime.Add(4*time.Minute))
	proof := proofOf(claimed.Attempt)
	first, created, err := store.transitionLease(
		context.Background(),
		proof,
		"heartbeat deadline exceeded",
		0,
		"controller",
		"",
		"",
		"",
		eventLeaseExpired,
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	)
	if err != nil || !created || first.State != AttemptStateQueued {
		t.Fatalf("first expiry = %+v, created=%v, err=%v", first, created, err)
	}
	retry, created, err := store.transitionLease(
		context.Background(),
		proof,
		"heartbeat deadline exceeded",
		0,
		"controller",
		"",
		"",
		"",
		eventLeaseExpired,
		attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
	)
	if err != nil || created || retry.LastEventSequence != first.LastEventSequence {
		t.Fatalf("expiry retry = %+v, created=%v, err=%v", retry, created, err)
	}
	if _, _, err := store.transitionLease(
		context.Background(),
		proof,
		"different reason",
		0,
		"controller",
		"",
		"",
		"",
		eventLeaseExpired,
		attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
	); !errors.Is(err, ErrAttemptConflict) {
		t.Fatalf("conflicting expiry retry error = %v", err)
	}

	second := claimAt(t, store, testClaimB, "executor-b", time.Minute, testTime.Add(7*time.Minute))
	transitionAt(
		t,
		store,
		proofOf(second.Attempt),
		eventLeaseReleased,
		testTime.Add(7*time.Minute+time.Second),
		0,
		"controller",
		"executor drain",
	)
	if _, _, err := store.transitionLease(
		context.Background(),
		proof,
		"heartbeat deadline exceeded",
		0,
		"controller",
		"",
		"",
		"",
		eventLeaseExpired,
		attemptOptions{now: func() time.Time { return testTime.Add(8 * time.Minute) }},
	); !errors.Is(err, ErrAttemptLeaseLost) {
		t.Fatalf("old expiry retry error = %v", err)
	}
}

func TestExpireDueAttemptLeasesRejectsInvalidInputAndCorruption(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimAt(t, store, testClaimA, "executor-a", time.Minute, testTime.Add(4*time.Minute))
	validOptions := attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }}

	var nilContext context.Context
	for name, test := range map[string]func() error{
		"nil context": func() error {
			_, err := store.expireDueAttemptLeases(
				nilContext, "controller", "heartbeat deadline exceeded", 1, validOptions,
			)
			return err
		},
		"invalid actor": func() error {
			_, err := store.expireDueAttemptLeases(
				context.Background(), "bad actor", "heartbeat deadline exceeded", 1, validOptions,
			)
			return err
		},
		"invalid reason": func() error {
			_, err := store.expireDueAttemptLeases(
				context.Background(), "controller", " padded ", 1, validOptions,
			)
			return err
		},
		"zero limit": func() error {
			_, err := store.expireDueAttemptLeases(
				context.Background(), "controller", "heartbeat deadline exceeded", 0, validOptions,
			)
			return err
		},
		"excessive limit": func() error {
			_, err := store.expireDueAttemptLeases(
				context.Background(), "controller", "heartbeat deadline exceeded",
				MaxLeaseExpiryBatchSize+1, validOptions,
			)
			return err
		},
		"nil clock": func() error {
			_, err := store.expireDueAttemptLeases(
				context.Background(), "controller", "heartbeat deadline exceeded", 1, attemptOptions{},
			)
			return err
		},
		"clock rollback": func() error {
			_, err := store.expireDueAttemptLeases(
				context.Background(), "controller", "heartbeat deadline exceeded", 1,
				attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
			)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := test(); err == nil {
				t.Fatal("expiry sweep succeeded")
			}
		})
	}

	if _, err := store.database.Exec(
		`UPDATE controller_attempt_events SET event_id=? WHERE kind='lease_acquired'`,
		"0000000000000000000000000000000000000000000000000000000000000000",
	); err != nil {
		t.Fatal(err)
	}
	if _, err := store.expireDueAttemptLeases(
		context.Background(),
		"controller",
		"heartbeat deadline exceeded",
		1,
		validOptions,
	); !errors.Is(err, ErrAttemptCorrupt) {
		t.Fatalf("corrupt expiry sweep error = %v, want ErrAttemptCorrupt", err)
	}
}

func TestLeaseExpiryBatchSurvivesProcessLossAtCommitBoundary(t *testing.T) {
	if os.Getenv("PGDRILL_LEASE_EXPIRY_HELPER") == "1" {
		store, err := Open(context.Background(), os.Getenv("PGDRILL_ATTEMPT_ROOT"))
		if err != nil {
			os.Exit(84)
		}
		stage := os.Getenv("PGDRILL_ATTEMPT_STAGE")
		_, _ = store.expireDueAttemptLeases(
			context.Background(),
			"controller",
			"heartbeat deadline exceeded",
			10,
			attemptOptions{
				now: func() time.Time { return testTime.Add(9 * time.Minute) },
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
		wantRetry int
	}{
		{stage: "before-commit", exitCode: 82, wantState: AttemptStateRunning, wantRetry: 1},
		{stage: "after-commit", exitCode: 83, wantState: AttemptStateReconciliationRequired},
	} {
		t.Run(test.stage, func(t *testing.T) {
			root, _ := prepareClosedRunningAttemptStore(t)
			command := exec.Command(os.Args[0], "-test.run=^TestLeaseExpiryBatchSurvivesProcessLossAtCommitBoundary$")
			command.Env = append(
				os.Environ(),
				"PGDRILL_LEASE_EXPIRY_HELPER=1",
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
			retry, err := reopened.expireDueAttemptLeases(
				context.Background(),
				"controller",
				"heartbeat deadline exceeded",
				10,
				attemptOptions{now: func() time.Time { return testTime.Add(10 * time.Minute) }},
			)
			if err != nil || len(retry.Expired) != test.wantRetry {
				t.Fatalf("expiry retry = %+v, err=%v", retry, err)
			}
			if err := reopened.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}
