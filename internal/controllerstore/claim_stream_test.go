package controllerstore

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testClaimStreamID = "11111111111111111111111111111111"

func TestClaimStreamEnrollmentLifecycle(t *testing.T) {
	store, identity := openClaimStreamStore(t, testClaimStreamID, "executor-a")
	defer store.Close() //nolint:errcheck

	enrolled, err := store.enrollClaimStream(
		context.Background(),
		"operator-a",
		"approve executor",
		identity,
		claimStreamMutationOptions{now: func() time.Time { return testTime.Add(time.Minute) }},
	)
	if err != nil || !enrolled.Created || enrolled.Enrollment.Status != ClaimStreamActive ||
		enrolled.Enrollment.Enrolled.Sequence != 1 || enrolled.Enrollment.Revoked != nil {
		t.Fatalf("enrollClaimStream() = %+v, err=%v", enrolled, err)
	}

	retry, err := store.enrollClaimStream(
		context.Background(),
		"operator-b",
		"repeat approval",
		identity,
		claimStreamMutationOptions{now: func() time.Time { return testTime.Add(2 * time.Minute) }},
	)
	if err != nil || retry.Created || retry.Enrollment.Enrolled.EventID != enrolled.Enrollment.Enrolled.EventID {
		t.Fatalf("exact enrollment retry = %+v, err=%v", retry, err)
	}

	stored, found, err := store.ClaimStreamEnrollment(context.Background(), identity)
	if err != nil || !found || stored.Status != ClaimStreamActive {
		t.Fatalf("ClaimStreamEnrollment() = %+v, found=%v, err=%v", stored, found, err)
	}
	wrongExecutor := identity
	wrongExecutor.ExecutorID = "executor-b"
	if _, _, err := store.ClaimStreamEnrollment(context.Background(), wrongExecutor); !errors.Is(err, ErrClaimStreamConflict) {
		t.Fatalf("ClaimStreamEnrollment(wrong executor) error = %v", err)
	}

	revoked, err := store.revokeClaimStream(
		context.Background(),
		"operator-a",
		"remove executor",
		identity,
		claimStreamMutationOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
	)
	if err != nil || !revoked.Created || revoked.Enrollment.Status != ClaimStreamRevoked ||
		revoked.Enrollment.Revoked == nil || revoked.Enrollment.Revoked.Sequence != 2 {
		t.Fatalf("revokeClaimStream() = %+v, err=%v", revoked, err)
	}
	revokeRetry, err := store.RevokeClaimStream(
		context.Background(),
		"operator-b",
		"repeat revocation",
		identity,
	)
	if err != nil || revokeRetry.Created || revokeRetry.Enrollment.Revoked == nil ||
		revokeRetry.Enrollment.Revoked.EventID != revoked.Enrollment.Revoked.EventID {
		t.Fatalf("exact revocation retry = %+v, err=%v", revokeRetry, err)
	}
	if _, err := store.enrollClaimStream(
		context.Background(), "operator-a", "reactivate", identity,
		claimStreamMutationOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	); !errors.Is(err, ErrClaimStreamRevoked) {
		t.Fatalf("enrollClaimStream(revoked) error = %v", err)
	}

	events, err := store.ClaimStreamEvents(context.Background(), 0, 10)
	if err != nil || len(events) != 2 || events[0].Kind != ClaimStreamEnrolledEvent ||
		events[1].Kind != ClaimStreamRevokedEvent {
		t.Fatalf("ClaimStreamEvents() = %+v, err=%v", events, err)
	}
	tail, err := store.ClaimStreamEvents(context.Background(), 1, 1)
	if err != nil || len(tail) != 1 || tail[0].Sequence != 2 {
		t.Fatalf("ClaimStreamEvents(after 1) = %+v, err=%v", tail, err)
	}
	diagnostics, err := store.Diagnostics(context.Background())
	if err != nil || diagnostics.ClaimStreamEnrollmentCount != 1 ||
		diagnostics.CurrentActiveClaimStreams != 0 || diagnostics.CurrentRevokedClaimStreams != 1 ||
		diagnostics.LastClaimStreamEventSequence != 2 {
		t.Fatalf("Diagnostics() = %+v, err=%v", diagnostics, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestClaimStreamEnrollmentRejectsInvalidRequests(t *testing.T) {
	store, identity := openClaimStreamStore(t, testClaimStreamID, "executor-a")
	defer store.Close() //nolint:errcheck

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name     string
		ctx      context.Context
		actor    string
		reason   string
		identity ClaimStreamIdentity
		options  claimStreamMutationOptions
		want     string
	}{
		{name: "nil context", actor: "operator-a", reason: "approve", identity: identity, options: claimStreamOptionsAt(testTime.Add(time.Minute)), want: "context is required"},
		{name: "canceled context", ctx: canceled, actor: "operator-a", reason: "approve", identity: identity, options: claimStreamOptionsAt(testTime.Add(time.Minute)), want: context.Canceled.Error()},
		{name: "invalid stream", ctx: context.Background(), actor: "operator-a", reason: "approve", identity: ClaimStreamIdentity{StreamID: "bad", ExecutorID: identity.ExecutorID, AssignmentEpoch: identity.AssignmentEpoch}, options: claimStreamOptionsAt(testTime.Add(time.Minute)), want: "32 lowercase"},
		{name: "invalid executor", ctx: context.Background(), actor: "operator-a", reason: "approve", identity: ClaimStreamIdentity{StreamID: identity.StreamID, ExecutorID: " executor", AssignmentEpoch: identity.AssignmentEpoch}, options: claimStreamOptionsAt(testTime.Add(time.Minute)), want: "executor_id"},
		{name: "invalid epoch", ctx: context.Background(), actor: "operator-a", reason: "approve", identity: ClaimStreamIdentity{StreamID: identity.StreamID, ExecutorID: identity.ExecutorID, AssignmentEpoch: "bad"}, options: claimStreamOptionsAt(testTime.Add(time.Minute)), want: "64 lowercase"},
		{name: "invalid actor", ctx: context.Background(), actor: "operator a", reason: "approve", identity: identity, options: claimStreamOptionsAt(testTime.Add(time.Minute)), want: "actor_id"},
		{name: "empty reason", ctx: context.Background(), actor: "operator-a", identity: identity, options: claimStreamOptionsAt(testTime.Add(time.Minute)), want: "reason is required"},
		{name: "padded reason", ctx: context.Background(), actor: "operator-a", reason: " approve", identity: identity, options: claimStreamOptionsAt(testTime.Add(time.Minute)), want: "without surrounding"},
		{name: "missing clock", ctx: context.Background(), actor: "operator-a", reason: "approve", identity: identity, want: "clock is required"},
		{name: "clock regression", ctx: context.Background(), actor: "operator-a", reason: "approve", identity: identity, options: claimStreamOptionsAt(testTime.Add(-time.Second)), want: "precedes durable state"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := store.enrollClaimStream(
				test.ctx, test.actor, test.reason, test.identity, test.options,
			)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("enrollClaimStream() error = %v, want %q", err, test.want)
			}
		})
	}

	unknown := identity
	unknown.StreamID = "22222222222222222222222222222222"
	if _, err := store.revokeClaimStream(
		context.Background(), "operator-a", "revoke", unknown,
		claimStreamOptionsAt(testTime.Add(time.Minute)),
	); !errors.Is(err, ErrClaimStreamNotEnrolled) {
		t.Fatalf("revokeClaimStream(unknown) error = %v", err)
	}
	mismatched := identity
	mismatched.AssignmentEpoch = strings.Repeat("f", 64)
	if _, err := store.enrollClaimStream(
		context.Background(), "operator-a", "approve", mismatched,
		claimStreamOptionsAt(testTime.Add(time.Minute)),
	); !errors.Is(err, ErrClaimStreamEpochMismatch) {
		t.Fatalf("enrollClaimStream(wrong epoch) error = %v", err)
	}
	if _, err := store.ClaimStreamEvents(context.Background(), -1, 1); err == nil {
		t.Fatal("ClaimStreamEvents(negative sequence) error = nil")
	}
	if _, err := store.ClaimStreamEvents(context.Background(), 0, 0); err == nil {
		t.Fatal("ClaimStreamEvents(zero limit) error = nil")
	}
}

func TestClaimStreamEnrollmentIsBoundToRestoreLineage(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	original := claimStreamIdentityForTest(t, store, testClaimStreamID, "executor-a")
	if _, err := store.enrollClaimStream(
		context.Background(), "operator-a", "initial approval", original,
		claimStreamOptionsAt(testTime.Add(time.Minute)),
	); err != nil {
		t.Fatal(err)
	}
	backup, err := store.backup(
		context.Background(), filepath.Join(parent, "backup"), deterministicBackupOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	restoredResult, err := restore(
		context.Background(), root, backup.ManifestPath,
		filepath.Join(parent, "rollback"), deterministicRestoreOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close() //nolint:errcheck
	current := claimStreamIdentityForTest(t, restored, testClaimStreamID, "executor-a")
	if current.AssignmentEpoch == original.AssignmentEpoch {
		t.Fatal("restore did not rotate the assignment epoch")
	}
	historical, found, err := restored.ClaimStreamEnrollment(context.Background(), original)
	if err != nil || !found || historical.Status != ClaimStreamActive {
		t.Fatalf("historical enrollment = %+v, found=%v, err=%v", historical, found, err)
	}
	if _, err := restored.enrollClaimStream(
		context.Background(), "operator-a", "stale approval", original,
		claimStreamOptionsAt(testTime.Add(5*time.Hour)),
	); !errors.Is(err, ErrClaimStreamEpochMismatch) {
		t.Fatalf("stale enrollment error = %v", err)
	}
	if _, err := restored.enrollClaimStream(
		context.Background(), "operator-a", "new approval", current,
		claimStreamOptionsAt(testTime.Add(5*time.Hour)),
	); !errors.Is(err, ErrAssignmentBlocked) {
		t.Fatalf("enrollment before restore reconciliation error = %v", err)
	}

	completeAssignmentEpochGate(
		t, restored, restoredResult.Reconciliation, testTime.Add(5*time.Hour),
	)
	enrolled, err := restored.enrollClaimStream(
		context.Background(), "operator-a", "post-restore approval", current,
		claimStreamOptionsAt(testTime.Add(6*time.Hour)),
	)
	if err != nil || !enrolled.Created || enrolled.Enrollment.Status != ClaimStreamActive {
		t.Fatalf("post-restore enrollment = %+v, err=%v", enrolled, err)
	}
	conflict := current
	conflict.ExecutorID = "executor-b"
	if _, err := restored.enrollClaimStream(
		context.Background(), "operator-a", "wrong executor", conflict,
		claimStreamOptionsAt(testTime.Add(6*time.Hour+time.Minute)),
	); !errors.Is(err, ErrClaimStreamConflict) {
		t.Fatalf("stream rebinding error = %v", err)
	}
	diagnostics, err := restored.Diagnostics(context.Background())
	if err != nil || diagnostics.ClaimStreamEnrollmentCount != 2 ||
		diagnostics.CurrentActiveClaimStreams != 1 || diagnostics.CurrentRevokedClaimStreams != 0 {
		t.Fatalf("restored Diagnostics() = %+v, err=%v", diagnostics, err)
	}
	if err := restored.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestClaimStreamEnrollmentSerializesConcurrentRetries(t *testing.T) {
	store, identity := openClaimStreamStore(t, testClaimStreamID, "executor-a")
	defer store.Close() //nolint:errcheck

	start := make(chan struct{})
	results := make(chan ClaimStreamMutationResult, 2)
	errorsChannel := make(chan error, 2)
	var workers sync.WaitGroup
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			result, err := store.enrollClaimStream(
				context.Background(), "operator-a", "approve", identity,
				claimStreamOptionsAt(testTime.Add(time.Minute)),
			)
			results <- result
			errorsChannel <- err
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	close(errorsChannel)

	created := 0
	for err := range errorsChannel {
		if err != nil {
			t.Fatalf("concurrent enrollment error = %v", err)
		}
	}
	for result := range results {
		if result.Created {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("created concurrent enrollments = %d, want 1", created)
	}
	events, err := store.ClaimStreamEvents(context.Background(), 0, 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("events after concurrent enrollment = %+v, err=%v", events, err)
	}
}

func TestClaimStreamMutationSurvivesProcessLossAtCommitBoundary(t *testing.T) {
	if os.Getenv("PGDRILL_CLAIM_STREAM_HELPER") == "1" {
		root := os.Getenv("PGDRILL_CLAIM_STREAM_ROOT")
		operation := os.Getenv("PGDRILL_CLAIM_STREAM_OPERATION")
		wantedStage := os.Getenv("PGDRILL_CLAIM_STREAM_STAGE")
		store, err := open(context.Background(), root, deterministicOptions())
		if err != nil {
			os.Exit(88)
		}
		identity := claimStreamIdentityForTest(t, store, testClaimStreamID, "executor-a")
		options := claimStreamOptionsAt(testTime.Add(2 * time.Minute))
		options.fault = func(stage string) {
			if stage == wantedStage {
				if stage == "before-commit" {
					os.Exit(89)
				}
				os.Exit(90)
			}
		}
		if operation == "enroll" {
			_, err = store.enrollClaimStream(context.Background(), "operator-a", "approve", identity, options)
		} else {
			_, err = store.revokeClaimStream(context.Background(), "operator-a", "revoke", identity, options)
		}
		if err != nil {
			os.Exit(91)
		}
		os.Exit(92)
	}

	for _, test := range []struct {
		operation  string
		stage      string
		exitCode   int
		wantFound  bool
		wantStatus ClaimStreamStatus
	}{
		{operation: "enroll", stage: "before-commit", exitCode: 89},
		{operation: "enroll", stage: "after-commit", exitCode: 90, wantFound: true, wantStatus: ClaimStreamActive},
		{operation: "revoke", stage: "before-commit", exitCode: 89, wantFound: true, wantStatus: ClaimStreamActive},
		{operation: "revoke", stage: "after-commit", exitCode: 90, wantFound: true, wantStatus: ClaimStreamRevoked},
	} {
		t.Run(test.operation+"/"+test.stage, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "state")
			store, err := open(context.Background(), root, deterministicOptions())
			if err != nil {
				t.Fatal(err)
			}
			identity := claimStreamIdentityForTest(t, store, testClaimStreamID, "executor-a")
			if test.operation == "revoke" {
				if _, err := store.enrollClaimStream(
					context.Background(), "operator-a", "approve", identity,
					claimStreamOptionsAt(testTime.Add(time.Minute)),
				); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}

			command := exec.Command(os.Args[0], "-test.run=^TestClaimStreamMutationSurvivesProcessLossAtCommitBoundary$")
			command.Env = append(os.Environ(),
				"PGDRILL_CLAIM_STREAM_HELPER=1",
				"PGDRILL_CLAIM_STREAM_ROOT="+root,
				"PGDRILL_CLAIM_STREAM_OPERATION="+test.operation,
				"PGDRILL_CLAIM_STREAM_STAGE="+test.stage,
			)
			err = command.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != test.exitCode {
				t.Fatalf("helper error = %v, want exit %d", err, test.exitCode)
			}

			reopened, err := open(context.Background(), root, deterministicOptions())
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close() //nolint:errcheck
			stored, found, err := reopened.ClaimStreamEnrollment(context.Background(), identity)
			if err != nil || found != test.wantFound || (found && stored.Status != test.wantStatus) {
				t.Fatalf("state after process loss = %+v, found=%v, err=%v", stored, found, err)
			}
			if err := reopened.Verify(context.Background()); err != nil {
				t.Fatalf("Verify() error = %v", err)
			}
		})
	}
}

func TestClaimStreamVerificationDetectsCorruption(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, *Store, ClaimStreamEnrollment)
	}{
		{
			name: "event content identity",
			mutate: func(t *testing.T, store *Store, _ ClaimStreamEnrollment) {
				t.Helper()
				if _, err := store.database.Exec(`
UPDATE controller_claim_stream_events
SET event_id = ?
WHERE sequence = 1
`, strings.Repeat("0", 64)); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "unknown assignment lineage",
			mutate: func(t *testing.T, store *Store, enrollment ClaimStreamEnrollment) {
				t.Helper()
				unknownEpoch := strings.Repeat("f", 64)
				event := enrollment.Enrolled
				event.Identity.AssignmentEpoch = unknownEpoch
				eventID, err := claimStreamEventIdentity(enrollment.DatabaseID, event)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := store.database.Exec(`
UPDATE controller_claim_stream_events
SET assignment_epoch = ?, event_id = ?
WHERE sequence = 1
`, unknownEpoch, eventID); err != nil {
					t.Fatal(err)
				}
				if _, err := store.database.Exec(`
UPDATE controller_claim_streams
SET assignment_epoch = ?
WHERE stream_id = ?
`, unknownEpoch, enrollment.Identity.StreamID); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "sequence state",
			mutate: func(t *testing.T, store *Store, _ ClaimStreamEnrollment) {
				t.Helper()
				if _, err := store.database.Exec(`
UPDATE controller_claim_stream_event_state
SET last_sequence = 2
WHERE singleton = 1
`); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, identity := openClaimStreamStore(t, testClaimStreamID, "executor-a")
			result, err := store.enrollClaimStream(
				context.Background(), "operator-a", "approve", identity,
				claimStreamOptionsAt(testTime.Add(time.Minute)),
			)
			if err != nil {
				t.Fatal(err)
			}
			test.mutate(t, store, result.Enrollment)
			if err := store.Verify(context.Background()); !errors.Is(err, ErrClaimStreamCorrupt) {
				t.Fatalf("Verify() error = %v, want ErrClaimStreamCorrupt", err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := open(context.Background(), store.root, deterministicOptions()); !errors.Is(err, ErrClaimStreamCorrupt) {
				t.Fatalf("Open() error = %v, want ErrClaimStreamCorrupt", err)
			}
		})
	}
}

func openClaimStreamStore(
	t *testing.T,
	streamID string,
	executorID string,
) (*Store, ClaimStreamIdentity) {
	t.Helper()
	store, err := open(context.Background(), filepath.Join(t.TempDir(), "state"), deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	return store, claimStreamIdentityForTest(t, store, streamID, executorID)
}

func claimStreamIdentityForTest(
	t *testing.T,
	store *Store,
	streamID string,
	executorID string,
) ClaimStreamIdentity {
	t.Helper()
	epoch, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return ClaimStreamIdentity{
		StreamID:        streamID,
		ExecutorID:      executorID,
		AssignmentEpoch: epoch.EpochID,
	}
}

func claimStreamOptionsAt(at time.Time) claimStreamMutationOptions {
	return claimStreamMutationOptions{now: func() time.Time { return at }}
}
