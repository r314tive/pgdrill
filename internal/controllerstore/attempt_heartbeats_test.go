package controllerstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testHeartbeatA = "heartbeat-aaaaaaaaaaaaaaaaaaaaaaaa"
	testHeartbeatB = "heartbeat-bbbbbbbbbbbbbbbbbbbbbbbb"
)

func TestAcceptAttemptHeartbeatPublicPath(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	created, err := store.CreateAttempt(
		context.Background(), "operator-a", "public heartbeat path",
		AttemptInput{AttemptID: testAttemptA, RunID: run.Run.RunID, MutationScope: "target:a"},
	)
	if err != nil || !created.Created {
		t.Fatalf("CreateAttempt() = %+v, err=%v", created, err)
	}
	claimed, err := store.ClaimNextAttempt(
		context.Background(),
		claimRequestForTest(t, store, testClaimA, "executor-a", time.Hour),
	)
	if err != nil || !claimed.Created {
		t.Fatalf("ClaimNextAttempt() = %+v, err=%v", claimed, err)
	}
	time.Sleep(time.Millisecond)
	result, err := store.AcceptAttemptHeartbeat(context.Background(), AttemptHeartbeatRequest{
		HeartbeatID: testHeartbeatA, Sequence: 1, Proof: proofOf(claimed.Attempt),
	})
	if err != nil || !result.Created || result.Receipt.HeartbeatID != testHeartbeatA ||
		result.Receipt.RenewalDuration != time.Hour {
		t.Fatalf("AcceptAttemptHeartbeat() = %+v, err=%v", result, err)
	}
}

func TestAttemptHeartbeatIsExactlyIdempotentAndMonotonic(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", 10*time.Minute, testTime.Add(4*time.Minute))
	proof := proofOf(claimed.Attempt)
	transitionAt(t, store, proof, eventExecutionStarted, testTime.Add(5*time.Minute), 0, "", "")

	first := heartbeatAt(
		t, store, proof, testHeartbeatA, 1, testTime.Add(6*time.Minute),
	)
	if !first.Created || first.Receipt.HeartbeatID != testHeartbeatA ||
		first.Receipt.AttemptID != proof.AttemptID || first.Receipt.ClaimID != proof.ClaimID ||
		first.Receipt.LeaseID != proof.LeaseID || first.Receipt.HolderID != proof.HolderID ||
		first.Receipt.FencingToken != proof.FencingToken ||
		first.Receipt.Sequence != 1 || first.Receipt.EventSequence != 4 ||
		!first.Receipt.PreviousExpiresAt.Equal(testTime.Add(14*time.Minute)) ||
		!first.Receipt.RenewedExpiresAt.Equal(testTime.Add(16*time.Minute)) ||
		first.Receipt.ReceiptID == "" {
		t.Fatalf("first heartbeat = %+v", first)
	}

	retry := heartbeatAt(
		t, store, proof, testHeartbeatA, 1, testTime.Add(7*time.Minute),
	)
	if retry.Created || retry.Receipt != first.Receipt {
		t.Fatalf("exact heartbeat retry = %+v, want %+v", retry, first)
	}

	second := heartbeatAt(
		t, store, proof, testHeartbeatB, 2, testTime.Add(8*time.Minute),
	)
	if !second.Created || second.Receipt.EventSequence != 5 ||
		!second.Receipt.PreviousExpiresAt.Equal(first.Receipt.RenewedExpiresAt) ||
		!second.Receipt.RenewedExpiresAt.Equal(testTime.Add(18*time.Minute)) {
		t.Fatalf("second heartbeat = %+v", second)
	}

	oldRetry := heartbeatAt(
		t, store, proof, testHeartbeatA, 1, testTime.Add(9*time.Minute),
	)
	if oldRetry.Created || oldRetry.Receipt != first.Receipt {
		t.Fatalf("old heartbeat retry = %+v, want original receipt", oldRetry)
	}
	attempt, found, err := store.Attempt(context.Background(), testAttemptA)
	if err != nil || !found || attempt.Lease == nil ||
		!attempt.Lease.ExpiresAt.Equal(second.Receipt.RenewedExpiresAt) {
		t.Fatalf("attempt after heartbeat retries = %+v, found=%v, err=%v", attempt, found, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestAttemptHeartbeatRejectsIdentityAndSequenceConflicts(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", 10*time.Minute, testTime.Add(4*time.Minute))
	proof := proofOf(claimed.Attempt)
	heartbeatAt(t, store, proof, testHeartbeatA, 1, testTime.Add(6*time.Minute))

	tests := []struct {
		name      string
		request   AttemptHeartbeatRequest
		at        time.Time
		wantError error
	}{
		{
			name: "heartbeat id reused for another sequence",
			request: AttemptHeartbeatRequest{
				HeartbeatID: testHeartbeatA, Sequence: 2, Proof: proof,
			},
			at: testTime.Add(7 * time.Minute), wantError: ErrAttemptHeartbeatConflict,
		},
		{
			name: "heartbeat id reused for another lease proof",
			request: AttemptHeartbeatRequest{
				HeartbeatID: testHeartbeatA, Sequence: 1,
				Proof: func() LeaseProof {
					value := proof
					value.FencingToken++
					return value
				}(),
			},
			at: testTime.Add(7 * time.Minute), wantError: ErrAttemptHeartbeatConflict,
		},
		{
			name: "sequence reused for another heartbeat id",
			request: AttemptHeartbeatRequest{
				HeartbeatID: testHeartbeatB, Sequence: 1, Proof: proof,
			},
			at: testTime.Add(7 * time.Minute), wantError: ErrAttemptHeartbeatConflict,
		},
		{
			name: "sequence gap",
			request: AttemptHeartbeatRequest{
				HeartbeatID: testHeartbeatB, Sequence: 3, Proof: proof,
			},
			at: testTime.Add(7 * time.Minute), wantError: ErrAttemptHeartbeatSequence,
		},
		{
			name: "stale proof",
			request: AttemptHeartbeatRequest{
				HeartbeatID: testHeartbeatB, Sequence: 2,
				Proof: func() LeaseProof {
					value := proof
					value.FencingToken++
					return value
				}(),
			},
			at: testTime.Add(7 * time.Minute), wantError: ErrAttemptLeaseLost,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := store.acceptAttemptHeartbeat(
				context.Background(), test.request,
				attemptOptions{now: func() time.Time { return test.at }},
			)
			if !errors.Is(err, test.wantError) {
				t.Fatalf("AcceptAttemptHeartbeat() error = %v, want %v", err, test.wantError)
			}
		})
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAttemptHeartbeatRequiresCurrentExtensibleLease(t *testing.T) {
	t.Run("deadline is exclusive", func(t *testing.T) {
		store, run := newAttemptStore(t, "a")
		createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
		claimed := claimAt(t, store, testClaimA, "executor-a", time.Minute, testTime.Add(4*time.Minute))
		_, err := store.acceptAttemptHeartbeat(
			context.Background(),
			AttemptHeartbeatRequest{
				HeartbeatID: testHeartbeatA, Sequence: 1, Proof: proofOf(claimed.Attempt),
			},
			attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
		)
		if !errors.Is(err, ErrAttemptLeaseLost) {
			t.Fatalf("heartbeat at deadline error = %v, want ErrAttemptLeaseLost", err)
		}
	})

	t.Run("renewal duration is bound to the initial lease", func(t *testing.T) {
		store, run := newAttemptStore(t, "a")
		createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
		claimed := claimAt(t, store, testClaimA, "executor-a", 10*time.Minute, testTime.Add(4*time.Minute))
		result, err := store.acceptAttemptHeartbeat(
			context.Background(),
			AttemptHeartbeatRequest{
				HeartbeatID: testHeartbeatA, Sequence: 1, Proof: proofOf(claimed.Attempt),
			},
			attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
		)
		if err != nil || result.Receipt.RenewalDuration != 10*time.Minute ||
			!result.Receipt.PreviousExpiresAt.Equal(testTime.Add(14*time.Minute)) ||
			!result.Receipt.RenewedExpiresAt.Equal(testTime.Add(15*time.Minute)) {
			t.Fatalf("lease-bound heartbeat = %+v, err=%v", result, err)
		}
	})

	t.Run("historical retry requires a still-current lease", func(t *testing.T) {
		store, run := newAttemptStore(t, "a")
		createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
		claimed := claimAt(t, store, testClaimA, "executor-a", 2*time.Minute, testTime.Add(4*time.Minute))
		proof := proofOf(claimed.Attempt)
		heartbeat := heartbeatAt(
			t, store, proof, testHeartbeatA, 1, testTime.Add(5*time.Minute),
		)
		_, err := store.acceptAttemptHeartbeat(
			context.Background(),
			AttemptHeartbeatRequest{
				HeartbeatID: testHeartbeatA, Sequence: 1, Proof: proof,
			},
			attemptOptions{now: func() time.Time { return heartbeat.Receipt.RenewedExpiresAt }},
		)
		if !errors.Is(err, ErrAttemptLeaseLost) {
			t.Fatalf("historical retry at deadline error = %v, want ErrAttemptLeaseLost", err)
		}
	})

	t.Run("restore gate blocks new and exact retry", func(t *testing.T) {
		store, run := newAttemptStore(t, "a")
		createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
		claimed := claimAt(t, store, testClaimA, "executor-a", 10*time.Minute, testTime.Add(4*time.Minute))
		proof := proofOf(claimed.Attempt)
		heartbeatAt(t, store, proof, testHeartbeatA, 1, testTime.Add(6*time.Minute))
		createReconciliationGateAt(t, store, "abababababababab", testTime.Add(7*time.Minute))
		for _, request := range []AttemptHeartbeatRequest{
			{HeartbeatID: testHeartbeatA, Sequence: 1, Proof: proof},
			{HeartbeatID: testHeartbeatB, Sequence: 2, Proof: proof},
		} {
			_, err := store.acceptAttemptHeartbeat(
				context.Background(), request,
				attemptOptions{now: func() time.Time { return testTime.Add(8 * time.Minute) }},
			)
			if !errors.Is(err, ErrAssignmentBlocked) {
				t.Fatalf("heartbeat under restore gate error = %v, want ErrAssignmentBlocked", err)
			}
		}
	})
}

func TestLeaseBoundRenewalPreservesHistoricalVariableDuration(t *testing.T) {
	const historicalDuration = 5 * time.Minute

	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", 10*time.Minute, testTime.Add(4*time.Minute))
	proof := proofOf(claimed.Attempt)

	err := store.withDatabase(func(database *sql.DB) error {
		tx, err := database.BeginTx(context.Background(), &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck
		metadata, err := validateSchemaMetadata(context.Background(), tx, currentSchema)
		if err != nil {
			return err
		}
		observedAt, head, err := attemptObservationTime(
			context.Background(), tx, metadata,
			func() time.Time { return testTime.Add(10 * time.Minute) },
		)
		if err != nil {
			return err
		}
		lease, found, err := loadLeaseByClaim(
			context.Background(), tx, metadata.databaseID, proof.ClaimID,
		)
		if err != nil {
			return fmt.Errorf("load historical heartbeat lease: %w", err)
		}
		if !found {
			return fmt.Errorf("load historical heartbeat lease: not found")
		}
		event := attemptEvent{
			Sequence: head.lastSequence + 1, AttemptID: proof.AttemptID,
			Kind: eventLeaseRenewed, StateAfter: AttemptStateLeased,
			ActorID: proof.HolderID, Reason: heartbeatEventReason, OccurredAt: observedAt,
			ClaimID: proof.ClaimID, ExpiresAt: observedAt.Add(historicalDuration),
		}
		event.EventID, err = attemptEventIdentity(metadata.databaseID, event)
		if err != nil {
			return err
		}
		if err := insertAttemptEvent(
			context.Background(), tx, metadata.databaseID, event,
			head.lastFencingToken, head.lastFencingToken,
		); err != nil {
			return err
		}
		record := attemptHeartbeatRecord{
			AttemptHeartbeatReceipt: AttemptHeartbeatReceipt{
				HeartbeatID: testHeartbeatA, AttemptID: proof.AttemptID, ClaimID: proof.ClaimID,
				LeaseID: proof.LeaseID, HolderID: proof.HolderID, FencingToken: proof.FencingToken,
				Sequence: 1, RenewalDuration: historicalDuration, ObservedAt: observedAt,
				PreviousExpiresAt: claimed.Attempt.Lease.ExpiresAt,
				RenewedExpiresAt:  event.ExpiresAt, EventSequence: event.Sequence,
			},
			EventID: event.EventID,
		}
		record.ReceiptID, err = attemptHeartbeatIdentity(metadata.databaseID, record, lease)
		if err != nil {
			return err
		}
		if err := insertAttemptHeartbeat(context.Background(), tx, record); err != nil {
			return err
		}
		return tx.Commit()
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() historical variable duration error = %v", err)
	}
	retry, err := store.acceptAttemptHeartbeat(
		context.Background(),
		AttemptHeartbeatRequest{HeartbeatID: testHeartbeatA, Sequence: 1, Proof: proof},
		attemptOptions{now: func() time.Time { return testTime.Add(11 * time.Minute) }},
	)
	if err != nil || retry.Created || retry.Receipt.RenewalDuration != historicalDuration ||
		!retry.Receipt.RenewedExpiresAt.Equal(testTime.Add(15*time.Minute)) {
		t.Fatalf("historical exact retry = %+v, err=%v", retry, err)
	}

	next, err := store.acceptAttemptHeartbeat(
		context.Background(),
		AttemptHeartbeatRequest{HeartbeatID: testHeartbeatB, Sequence: 2, Proof: proof},
		attemptOptions{now: func() time.Time { return testTime.Add(12 * time.Minute) }},
	)
	if err != nil || next.Receipt.RenewalDuration != 10*time.Minute ||
		!next.Receipt.PreviousExpiresAt.Equal(testTime.Add(15*time.Minute)) ||
		!next.Receipt.RenewedExpiresAt.Equal(testTime.Add(22*time.Minute)) {
		t.Fatalf("post-policy heartbeat = %+v, err=%v", next, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAttemptHeartbeatConcurrentExactRetryCommitsOnce(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", 5*time.Minute, testTime.Add(4*time.Minute))
	request := AttemptHeartbeatRequest{
		HeartbeatID: testHeartbeatA, Sequence: 1, Proof: proofOf(claimed.Attempt),
	}
	options := attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }}

	var wait sync.WaitGroup
	results := make(chan AttemptHeartbeatResult, 2)
	errorsCh := make(chan error, 2)
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			result, err := store.acceptAttemptHeartbeat(context.Background(), request, options)
			results <- result
			errorsCh <- err
		}()
	}
	wait.Wait()
	close(results)
	close(errorsCh)
	for err := range errorsCh {
		if err != nil {
			t.Fatalf("concurrent heartbeat error = %v", err)
		}
	}
	created := 0
	var receipt AttemptHeartbeatReceipt
	for result := range results {
		if result.Created {
			created++
		}
		if receipt.HeartbeatID == "" {
			receipt = result.Receipt
		} else if result.Receipt != receipt {
			t.Fatalf("concurrent receipts differ: %+v != %+v", result.Receipt, receipt)
		}
	}
	if created != 1 {
		t.Fatalf("created heartbeats = %d, want 1", created)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAttemptHeartbeatDeadlineDrivesExpirySweep(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", 2*time.Minute, testTime.Add(4*time.Minute))
	proof := proofOf(claimed.Attempt)
	heartbeat := heartbeatAt(
		t, store, proof, testHeartbeatA, 1, testTime.Add(5*time.Minute),
	)

	before, err := store.expireDueAttemptLeases(
		context.Background(), "controller", "heartbeat deadline exceeded", 10,
		attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
	)
	if err != nil || len(before.Expired) != 0 {
		t.Fatalf("sweep at original deadline = %+v, err=%v", before, err)
	}
	atDeadline, err := store.expireDueAttemptLeases(
		context.Background(), "controller", "heartbeat deadline exceeded", 10,
		attemptOptions{now: func() time.Time { return heartbeat.Receipt.RenewedExpiresAt }},
	)
	if err != nil || len(atDeadline.Expired) != 1 ||
		atDeadline.Expired[0].State != AttemptStateQueued {
		t.Fatalf("sweep at renewed deadline = %+v, err=%v", atDeadline, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAttemptHeartbeatSurvivesProcessLossAtCommitBoundary(t *testing.T) {
	if os.Getenv("PGDRILL_HEARTBEAT_HELPER") == "1" {
		store, err := Open(context.Background(), os.Getenv("PGDRILL_HEARTBEAT_ROOT"))
		if err != nil {
			os.Exit(84)
		}
		attempt, found, err := store.Attempt(context.Background(), testAttemptA)
		if err != nil || !found || attempt.Lease == nil {
			os.Exit(86)
		}
		stage := os.Getenv("PGDRILL_HEARTBEAT_STAGE")
		_, _ = store.acceptAttemptHeartbeat(
			context.Background(),
			AttemptHeartbeatRequest{
				HeartbeatID: testHeartbeatA, Sequence: 1, Proof: proofOf(attempt),
			},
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
		stage       string
		exitCode    int
		wantCreated bool
	}{
		{stage: "before-commit", exitCode: 82, wantCreated: true},
		{stage: "after-commit", exitCode: 83, wantCreated: false},
	} {
		t.Run(test.stage, func(t *testing.T) {
			root, proof := prepareClosedRunningAttemptStore(t)
			command := exec.Command(os.Args[0], "-test.run=^TestAttemptHeartbeatSurvivesProcessLossAtCommitBoundary$")
			command.Env = append(os.Environ(),
				"PGDRILL_HEARTBEAT_HELPER=1",
				"PGDRILL_HEARTBEAT_ROOT="+root,
				"PGDRILL_HEARTBEAT_STAGE="+test.stage,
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
			retry, err := reopened.acceptAttemptHeartbeat(
				context.Background(),
				AttemptHeartbeatRequest{
					HeartbeatID: testHeartbeatA, Sequence: 1, Proof: proof,
				},
				attemptOptions{now: func() time.Time { return testTime.Add(7 * time.Minute) }},
			)
			if err != nil || retry.Created != test.wantCreated || retry.Receipt.EventSequence != 4 {
				t.Fatalf("heartbeat retry = %+v, err=%v, want created=%v", retry, err, test.wantCreated)
			}
			var count int
			if err := reopened.database.QueryRow(`SELECT count(*) FROM controller_attempt_heartbeats`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 1 {
				t.Fatalf("heartbeat rows = %d, want 1", count)
			}
			if err := reopened.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAttemptHeartbeatBackupIsSelfVerifying(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", 10*time.Minute, testTime.Add(4*time.Minute))
	heartbeatAt(
		t, store, proofOf(claimed.Attempt), testHeartbeatA, 1,
		testTime.Add(6*time.Minute),
	)
	artifact, err := store.backup(
		context.Background(), filepath.Join(t.TempDir(), "backup"), deterministicBackupOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := VerifyBackup(context.Background(), artifact.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if verified.SchemaVersion != currentSchema {
		t.Fatalf("backup schema = %d, want %d", verified.SchemaVersion, currentSchema)
	}
}

func TestAttemptHeartbeatVerifierRejectsCorruption(t *testing.T) {
	tests := []struct {
		name      string
		statement string
		args      []any
	}{
		{
			name: "receipt identity",
			statement: `UPDATE controller_attempt_heartbeats
SET receipt_id = ? WHERE heartbeat_id = ?`,
			args: []any{strings.Repeat("0", 64), testHeartbeatA},
		},
		{
			name:      "missing receipt",
			statement: `DELETE FROM controller_attempt_heartbeats WHERE heartbeat_id = ?`,
			args:      []any{testHeartbeatA},
		},
		{
			name: "receipt boundary",
			statement: `UPDATE controller_attempt_heartbeat_state
SET required_after_event_sequence = 3,
    required_after_event_id = (
        SELECT event_id FROM controller_attempt_events WHERE sequence = 3
    )
WHERE singleton = 1`,
		},
		{
			name: "receipt boundary identity",
			statement: `UPDATE controller_attempt_heartbeat_state
SET required_after_event_sequence = 1,
    required_after_event_id = ?
WHERE singleton = 1`,
			args: []any{strings.Repeat("0", 64)},
		},
		{
			name: "renewal duration",
			statement: `UPDATE controller_attempt_heartbeats
SET renewal_duration_ns = ? WHERE heartbeat_id = ?`,
			args: []any{int64(6 * time.Minute), testHeartbeatA},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store, run := newAttemptStore(t, "a")
			createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
			claimed := claimAt(t, store, testClaimA, "executor-a", 10*time.Minute, testTime.Add(4*time.Minute))
			heartbeatAt(
				t, store, proofOf(claimed.Attempt), testHeartbeatA, 1,
				testTime.Add(6*time.Minute),
			)
			if _, err := store.database.Exec(test.statement, test.args...); err != nil {
				t.Fatal(err)
			}
			if err := store.Verify(context.Background()); !errors.Is(err, ErrAttemptCorrupt) {
				t.Fatalf("Verify() error = %v, want ErrAttemptCorrupt", err)
			}
		})
	}
}

func TestAttemptHeartbeatVerifierRejectsReidentifiedChainCorruption(t *testing.T) {
	t.Run("heartbeat sequence gap", func(t *testing.T) {
		store, metadata, lease := newHeartbeatChain(t, testHeartbeatA)
		record, found, err := loadAttemptHeartbeatByID(
			context.Background(), store.database, metadata.databaseID, testHeartbeatA,
		)
		if err != nil || !found {
			t.Fatalf("load heartbeat = %+v, found=%v, err=%v", record, found, err)
		}
		record.Sequence = 2
		record.ReceiptID, err = attemptHeartbeatIdentity(metadata.databaseID, record, lease)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.database.Exec(`
UPDATE controller_attempt_heartbeats
SET heartbeat_sequence = ?, receipt_id = ?
WHERE heartbeat_id = ?
`, record.Sequence, record.ReceiptID, record.HeartbeatID); err != nil {
			t.Fatal(err)
		}
		if err := store.Verify(context.Background()); !errors.Is(err, ErrAttemptCorrupt) ||
			!strings.Contains(err.Error(), "not contiguous") {
			t.Fatalf("Verify() error = %v, want non-contiguous ErrAttemptCorrupt", err)
		}
	})

	t.Run("expiry chain discontinuity", func(t *testing.T) {
		store, metadata, lease := newHeartbeatChain(t, testHeartbeatA, testHeartbeatB)
		record, found, err := loadAttemptHeartbeatByID(
			context.Background(), store.database, metadata.databaseID, testHeartbeatB,
		)
		if err != nil || !found {
			t.Fatalf("load heartbeat = %+v, found=%v, err=%v", record, found, err)
		}
		record.PreviousExpiresAt = record.PreviousExpiresAt.Add(time.Second)
		record.ReceiptID, err = attemptHeartbeatIdentity(metadata.databaseID, record, lease)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.database.Exec(`
UPDATE controller_attempt_heartbeats
SET previous_expires_at = ?, receipt_id = ?
WHERE heartbeat_id = ?
`, record.PreviousExpiresAt.UTC().Format(time.RFC3339Nano),
			record.ReceiptID, record.HeartbeatID); err != nil {
			t.Fatal(err)
		}
		if err := store.Verify(context.Background()); !errors.Is(err, ErrAttemptCorrupt) ||
			!strings.Contains(err.Error(), "expiry chain is discontinuous") {
			t.Fatalf("Verify() error = %v, want discontinuous-chain ErrAttemptCorrupt", err)
		}
	})
}

func newHeartbeatChain(
	t *testing.T,
	heartbeatIDs ...string,
) (*Store, metadata, attemptLeaseRecord) {
	t.Helper()
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", 10*time.Minute, testTime.Add(4*time.Minute))
	proof := proofOf(claimed.Attempt)
	for index, heartbeatID := range heartbeatIDs {
		heartbeatAt(
			t, store, proof, heartbeatID, int64(index+1),
			testTime.Add(time.Duration(6+2*index)*time.Minute),
		)
	}
	metadata, err := validateSchemaMetadata(context.Background(), store.database, currentSchema)
	if err != nil {
		t.Fatal(err)
	}
	lease, found, err := loadLeaseByClaim(
		context.Background(), store.database, metadata.databaseID, proof.ClaimID,
	)
	if err != nil || !found {
		t.Fatalf("load lease = %+v, found=%v, err=%v", lease, found, err)
	}
	return store, metadata, lease
}

func TestAttemptHeartbeatInputValidation(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	valid := AttemptHeartbeatRequest{
		HeartbeatID: testHeartbeatA,
		Sequence:    1,
		Proof: LeaseProof{
			AttemptID: testAttemptA, ClaimID: testClaimA,
			LeaseID: strings.Repeat("a", 64), HolderID: "executor-a", FencingToken: 1,
		},
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name    string
		ctx     context.Context
		request AttemptHeartbeatRequest
		options attemptOptions
	}{
		{name: "nil context", request: valid, options: attemptOptions{now: time.Now}},
		{name: "canceled context", ctx: canceled, request: valid, options: attemptOptions{now: time.Now}},
		{name: "invalid id", ctx: context.Background(), request: func() AttemptHeartbeatRequest {
			value := valid
			value.HeartbeatID = "heartbeat-invalid"
			return value
		}(), options: attemptOptions{now: time.Now}},
		{name: "zero sequence", ctx: context.Background(), request: func() AttemptHeartbeatRequest {
			value := valid
			value.Sequence = 0
			return value
		}(), options: attemptOptions{now: time.Now}},
		{name: "invalid proof", ctx: context.Background(), request: func() AttemptHeartbeatRequest {
			value := valid
			value.Proof = LeaseProof{}
			return value
		}(), options: attemptOptions{now: time.Now}},
		{name: "missing clock", ctx: context.Background(), request: valid},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := store.acceptAttemptHeartbeat(test.ctx, test.request, test.options); err == nil {
				t.Fatal("AcceptAttemptHeartbeat() succeeded")
			}
		})
	}
}
