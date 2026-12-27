package controllerstore

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestOwnedResourceSnapshotTracksAttemptsAfterMutationBoundary(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))

	empty, err := store.OwnedResourceSnapshot(context.Background())
	if err != nil || len(empty.References) != 0 || !validRunDigest(empty.Digest) {
		t.Fatalf("queued snapshot = %+v, err=%v", empty, err)
	}
	claimed := claimAt(t, store, testClaimA, "executor-a", 10*time.Minute, testTime.Add(4*time.Minute))
	leased, err := store.OwnedResourceSnapshot(context.Background())
	if err != nil || leased.Digest != empty.Digest || len(leased.References) != 0 {
		t.Fatalf("leased snapshot = %+v, err=%v", leased, err)
	}

	proof := proofOf(claimed.Attempt)
	transitionAt(t, store, proof, eventExecutionStarted, testTime.Add(5*time.Minute), 0, "", "")
	running, err := store.OwnedResourceSnapshot(context.Background())
	if err != nil || len(running.References) != 1 || running.Digest == empty.Digest {
		t.Fatalf("running snapshot = %+v, err=%v", running, err)
	}
	reference := running.References[0]
	if reference.AttemptID != testAttemptA || reference.RunID != run.Run.RunID ||
		reference.SpecDigest != run.Run.SpecDigest || reference.MutationScope != "target:a" ||
		reference.State != AttemptStateRunning || reference.ExecutionStartedSequence <= reference.CreatedSequence ||
		!validRunDigest(reference.RunPayloadDigest) {
		t.Fatalf("running reference = %+v", reference)
	}

	transitionAt(t, store, proof, eventTerminal, testTime.Add(6*time.Minute), 0, "",
		"passed\x00"+digestOf("7"))
	terminal, err := store.OwnedResourceSnapshot(context.Background())
	if err != nil || len(terminal.References) != 1 ||
		terminal.References[0].State != AttemptStateTerminal || terminal.Digest == running.Digest {
		t.Fatalf("terminal snapshot = %+v, err=%v", terminal, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestOwnedResourceCompletionRequiresExecutionStateAndStableSubject(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", 3*time.Minute, testTime.Add(4*time.Minute))
	proof := proofOf(claimed.Attempt)
	transitionAt(t, store, proof, eventExecutionStarted, testTime.Add(5*time.Minute), 0, "", "")
	gate := createReconciliationGateAt(t, store, "1414141414141414", testTime.Add(6*time.Minute))
	snapshot, err := store.OwnedResourceSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.completeReconciliationRequirement(
		context.Background(), gate.Identity(), ReconciliationOwnedResources,
		snapshot.Digest, digestOf("8"), "operator-1", "resource ownership verified",
		reconciliationOptions{now: func() time.Time { return testTime.Add(7 * time.Minute) }},
	); !errors.Is(err, ErrReconciliationPrerequisite) {
		t.Fatalf("early completion error = %v, want ErrReconciliationPrerequisite", err)
	}

	transitionAt(t, store, proof, eventLeaseExpired, testTime.Add(8*time.Minute), 0, "operator-1", "")
	completeRequirementAt(t, store, gate, ReconciliationExecutionState,
		"", digestOf("9"), testTime.Add(9*time.Minute))
	transitionAt(t, store, proof, eventReconciliationCompleted, testTime.Add(10*time.Minute), 0,
		"operator-1", digestOf("a"))
	if _, err := store.completeReconciliationRequirement(
		context.Background(), gate.Identity(), ReconciliationOwnedResources,
		snapshot.Digest, digestOf("b"), "operator-1", "resource ownership verified",
		reconciliationOptions{now: func() time.Time { return testTime.Add(11 * time.Minute) }},
	); !errors.Is(err, ErrReconciliationConflict) {
		t.Fatalf("stale completion error = %v, want ErrReconciliationConflict", err)
	}

	current, err := store.OwnedResourceSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	completed, err := store.completeReconciliationRequirement(
		context.Background(), gate.Identity(), ReconciliationOwnedResources,
		current.Digest, digestOf("b"), "operator-1", "resource ownership verified",
		reconciliationOptions{now: func() time.Time { return testTime.Add(12 * time.Minute) }},
	)
	if err != nil || !completed.Created {
		t.Fatalf("current completion = %+v, err=%v", completed, err)
	}
}

func TestOwnedResourceSnapshotValidatesContext(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	var nilContext context.Context
	if _, err := store.OwnedResourceSnapshot(nilContext); err == nil {
		t.Fatal("OwnedResourceSnapshot(nil) succeeded")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.OwnedResourceSnapshot(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("OwnedResourceSnapshot(canceled) error = %v", err)
	}
}

func TestOwnedResourceCompletionSurvivesProcessLossAtCommitBoundary(t *testing.T) {
	if os.Getenv("PGDRILL_OWNERSHIP_HELPER") == "1" {
		store, err := Open(context.Background(), os.Getenv("PGDRILL_OWNERSHIP_ROOT"))
		if err != nil {
			os.Exit(84)
		}
		gate, found, _ := store.CurrentReconciliationGate(context.Background())
		if !found {
			os.Exit(86)
		}
		_, _ = store.completeReconciliationRequirement(
			context.Background(), gate.Identity(), ReconciliationOwnedResources,
			os.Getenv("PGDRILL_OWNERSHIP_SUBJECT"), digestOf("c"),
			"operator-1", "resource ownership verified",
			reconciliationOptions{
				now: func() time.Time { return testTime.Add(10 * time.Minute) },
				fault: func(observed string) {
					if observed != os.Getenv("PGDRILL_OWNERSHIP_STAGE") {
						return
					}
					if observed == "before-commit" {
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
		wantCompleted bool
	}{
		{stage: "before-commit", exitCode: 82, wantCompleted: false},
		{stage: "after-commit", exitCode: 83, wantCompleted: true},
	} {
		t.Run(test.stage, func(t *testing.T) {
			root, subject := prepareClosedOwnedResourceStore(t)
			command := exec.Command(os.Args[0], "-test.run=^TestOwnedResourceCompletionSurvivesProcessLossAtCommitBoundary$")
			command.Env = append(os.Environ(),
				"PGDRILL_OWNERSHIP_HELPER=1",
				"PGDRILL_OWNERSHIP_ROOT="+root,
				"PGDRILL_OWNERSHIP_STAGE="+test.stage,
				"PGDRILL_OWNERSHIP_SUBJECT="+subject,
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
			gate, found, err := reopened.CurrentReconciliationGate(context.Background())
			if err != nil || !found {
				t.Fatalf("CurrentReconciliationGate() = %+v, found=%v, err=%v", gate, found, err)
			}
			completed := reconciliationRequirementState(gate, ReconciliationOwnedResources).CompletedAt != nil
			if completed != test.wantCompleted {
				t.Fatalf("owned resource requirement completed = %v, want %v", completed, test.wantCompleted)
			}
			if test.wantCompleted {
				retry, err := reopened.CompleteReconciliationRequirement(
					context.Background(), gate.Identity(), ReconciliationOwnedResources,
					subject, digestOf("c"), "operator-1", "resource ownership verified",
				)
				if err != nil || retry.Created {
					t.Fatalf("retry after response loss = %+v, err=%v", retry, err)
				}
			}
			if err := reopened.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func prepareClosedOwnedResourceStore(t *testing.T) (string, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	prepareRunAdmissionInventory(t, store)
	run := admitRunForTest(t, store, 1, testAdmittedRunInput("a"), testTime.Add(2*time.Minute))
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", 10*time.Minute, testTime.Add(4*time.Minute))
	proof := proofOf(claimed.Attempt)
	transitionAt(t, store, proof, eventExecutionStarted, testTime.Add(5*time.Minute), 0, "", "")
	transitionAt(t, store, proof, eventTerminal, testTime.Add(6*time.Minute), 0, "",
		"passed\x00"+digestOf("b"))
	gate := createReconciliationGateAt(t, store, "1515151515151515", testTime.Add(7*time.Minute))
	completeRequirementAt(t, store, gate, ReconciliationExecutionState,
		"", digestOf("a"), testTime.Add(8*time.Minute))
	snapshot, err := store.OwnedResourceSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return root, snapshot.Digest
}
