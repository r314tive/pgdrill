package controllerstore

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReconciliationGateBlocksAssignmentUntilEveryRequirementCompletes(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	gate := createReconciliationGateAt(t, store, "1111111111111111", testTime.Add(4*time.Minute))
	diagnostics, err := store.Diagnostics(context.Background())
	if err != nil || !diagnostics.AssignmentBlocked || diagnostics.ReconciliationGeneration != gate.Generation ||
		len(diagnostics.PendingReconciliation) != len(reconciliationRequirements) {
		t.Fatalf("Diagnostics() = %+v, err=%v", diagnostics, err)
	}
	epoch, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	blockedRequest := ClaimRequest{
		ClaimID: testClaimA, StreamID: strings.Repeat("a", databaseIdentityLen*2),
		Sequence: 1, HolderID: "executor-a",
		AssignmentEpoch: epoch.EpochID, LeaseDuration: time.Minute,
	}

	if _, err := store.claimNextAttempt(
		context.Background(),
		blockedRequest,
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	); !errors.Is(err, ErrAssignmentBlocked) {
		t.Fatalf("ClaimNextAttempt() error = %v, want ErrAssignmentBlocked", err)
	}
	snapshot, err := store.TerminalReportSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.completeReconciliationRequirement(
		context.Background(), gate.Identity(), ReconciliationTerminalReports,
		snapshot.Digest, digestOf("4"), "operator-1", "terminal reports verified",
		reconciliationOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
	); !errors.Is(err, ErrReconciliationPrerequisite) {
		t.Fatalf("early terminal completion error = %v, want ErrReconciliationPrerequisite", err)
	}
	completeRequirementAt(t, store, gate, ReconciliationExecutionState,
		digestOf("6"), digestOf("7"), testTime.Add(6*time.Minute))
	completeRequirementAt(t, store, gate, ReconciliationOwnedResources,
		digestOf("8"), digestOf("9"), testTime.Add(7*time.Minute))
	if _, err := store.claimNextAttempt(
		context.Background(),
		blockedRequest,
		attemptOptions{now: func() time.Time { return testTime.Add(8 * time.Minute) }},
	); !errors.Is(err, ErrAssignmentBlocked) {
		t.Fatalf("claim before report reconciliation error = %v, want ErrAssignmentBlocked", err)
	}
	terminal, err := store.completeReconciliationRequirement(
		context.Background(), gate.Identity(), ReconciliationTerminalReports,
		snapshot.Digest, digestOf("4"), "operator-1", "terminal reports verified",
		reconciliationOptions{now: func() time.Time { return testTime.Add(9 * time.Minute) }},
	)
	if err != nil || !terminal.Created || terminal.Gate.CompletedAt == nil {
		t.Fatalf("terminal completion = %+v, err=%v", terminal, err)
	}
	retry, err := store.completeReconciliationRequirement(
		context.Background(), gate.Identity(), ReconciliationTerminalReports,
		snapshot.Digest, digestOf("4"), "operator-1", "terminal reports verified",
		reconciliationOptions{now: func() time.Time { return testTime.Add(10 * time.Minute) }},
	)
	if err != nil || retry.Created {
		t.Fatalf("terminal retry = %+v, err=%v", retry, err)
	}
	if _, err := store.CompleteReconciliationRequirement(
		context.Background(), gate.Identity(), ReconciliationTerminalReports,
		snapshot.Digest, digestOf("5"), "operator-1", "terminal reports verified",
	); !errors.Is(err, ErrReconciliationConflict) {
		t.Fatalf("conflicting retry error = %v, want ErrReconciliationConflict", err)
	}

	if len(pendingRequirements(terminal.Gate)) != 0 {
		t.Fatalf("completed gate = %+v", terminal.Gate)
	}
	diagnostics, err = store.Diagnostics(context.Background())
	if err != nil || diagnostics.AssignmentBlocked || len(diagnostics.PendingReconciliation) != 0 {
		t.Fatalf("completed Diagnostics() = %+v, err=%v", diagnostics, err)
	}
	claimed, err := store.claimNextAttempt(
		context.Background(),
		claimRequestForTest(t, store, testClaimA, "executor-a", time.Minute),
		attemptOptions{now: func() time.Time { return testTime.Add(11 * time.Minute) }},
	)
	if err != nil || claimed.Attempt.AttemptID != testAttemptA {
		t.Fatalf("claim after reconciliation = %+v, err=%v", claimed, err)
	}
}

func TestReconciliationGateBlocksRenewAndStartButAllowsRelease(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", 10*time.Minute, testTime.Add(4*time.Minute))
	proof := proofOf(claimed.Attempt)
	createReconciliationGateAt(t, store, "2222222222222222", testTime.Add(5*time.Minute))

	for _, kind := range []attemptEventKind{eventLeaseRenewed, eventExecutionStarted} {
		_, _, err := store.transitionLease(
			context.Background(), proof, map[attemptEventKind]string{
				eventLeaseRenewed: "lease renewed", eventExecutionStarted: "execution started",
			}[kind], time.Minute, "executor-a", "", "", "", kind,
			attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
		)
		if !errors.Is(err, ErrAssignmentBlocked) {
			t.Fatalf("transition %q error = %v, want ErrAssignmentBlocked", kind, err)
		}
	}
	released, _, err := store.transitionLease(
		context.Background(), proof, "operator release after restore", 0, "operator-1",
		"", "", "", eventLeaseReleased,
		attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
	)
	if err != nil || released.State != AttemptStateQueued {
		t.Fatalf("release during gate = %+v, err=%v", released, err)
	}
}

func TestTerminalReportRequirementRejectsChangedSubject(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", 10*time.Minute, testTime.Add(4*time.Minute))
	proof := proofOf(claimed.Attempt)
	transitionAt(t, store, proof, eventExecutionStarted, testTime.Add(5*time.Minute), 0, "", "")
	transitionAt(t, store, proof, eventTerminal, testTime.Add(5*time.Minute+30*time.Second), 0, "",
		"passed\x00"+digestOf("a"))
	gate := createReconciliationGateAt(t, store, "3333333333333333", testTime.Add(6*time.Minute))
	completeRequirementAt(t, store, gate, ReconciliationExecutionState,
		digestOf("1"), digestOf("2"), testTime.Add(7*time.Minute))
	completeRequirementAt(t, store, gate, ReconciliationOwnedResources,
		digestOf("3"), digestOf("4"), testTime.Add(8*time.Minute))
	snapshot, err := store.TerminalReportSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.database.Exec(`
UPDATE controller_attempt_events
SET report_digest = ?
WHERE attempt_id = ? AND kind = 'terminal'
`, digestOf("b"), testAttemptA); err != nil {
		t.Fatal(err)
	}

	if _, err := store.completeReconciliationRequirement(
		context.Background(), gate.Identity(), ReconciliationTerminalReports,
		snapshot.Digest, digestOf("b"), "operator-1", "stale audit",
		reconciliationOptions{now: func() time.Time { return testTime.Add(10 * time.Minute) }},
	); !errors.Is(err, ErrReconciliationConflict) {
		t.Fatalf("CompleteReconciliationRequirement() error = %v, want subject conflict", err)
	}
}

func TestReconciliationCompletionRequiresExactCurrentRestoreIdentity(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	first := createReconciliationGateAt(t, store, "6666666666666666", testTime.Add(4*time.Minute))
	second := createReconciliationGateAt(t, store, "7777777777777777", testTime.Add(5*time.Minute))
	if second.Generation != first.Generation+1 {
		t.Fatalf("second generation = %d, want %d", second.Generation, first.Generation+1)
	}
	snapshot, err := store.TerminalReportSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	identities := []ReconciliationGateIdentity{
		first.Identity(),
		{
			DatabaseID: second.DatabaseID,
			Generation: second.Generation,
			RestoreID:  "8888888888888888",
		},
		{
			DatabaseID: strings.Repeat("f", databaseIdentityLen*2),
			Generation: second.Generation,
			RestoreID:  second.RestoreID,
		},
	}
	for _, identity := range identities {
		if _, err := store.CompleteReconciliationRequirement(
			context.Background(), identity, ReconciliationTerminalReports,
			snapshot.Digest, digestOf("a"), "operator-1", "stale restore audit",
		); !errors.Is(err, ErrReconciliationConflict) {
			t.Fatalf("completion with identity %+v error = %v, want ErrReconciliationConflict", identity, err)
		}
	}
	completeRequirementAt(t, store, second, ReconciliationExecutionState,
		digestOf("b"), digestOf("c"), testTime.Add(6*time.Minute))
	completeRequirementAt(t, store, second, ReconciliationOwnedResources,
		digestOf("d"), digestOf("e"), testTime.Add(7*time.Minute))

	completed, err := store.CompleteReconciliationRequirement(
		context.Background(), second.Identity(), ReconciliationTerminalReports,
		snapshot.Digest, digestOf("a"), "operator-1", "current restore audit",
	)
	if err != nil || !completed.Created {
		t.Fatalf("current completion = %+v, err=%v", completed, err)
	}
}

func TestRestoreCreatesNewPendingGateAfterPreviouslyReconciledSnapshot(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	first := createReconciliationGateAt(t, store, "9999999999999999", testTime.Add(4*time.Minute))
	snapshot, err := store.TerminalReportSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	completeRequirementAt(t, store, first, ReconciliationExecutionState,
		digestOf("5"), digestOf("6"), testTime.Add(5*time.Minute))
	completeRequirementAt(t, store, first, ReconciliationOwnedResources,
		digestOf("7"), digestOf("8"), testTime.Add(6*time.Minute))
	completed := completeRequirementAt(t, store, first, ReconciliationTerminalReports,
		snapshot.Digest, digestOf("4"), testTime.Add(7*time.Minute))
	if completed.Gate.CompletedAt == nil {
		t.Fatal("first reconciliation gate did not complete")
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

	restored, err := restore(
		context.Background(), root, backup.ManifestPath, filepath.Join(parent, "rollback"),
		deterministicRestoreOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Reconciliation.Generation != first.Generation+1 ||
		restored.Reconciliation.RestoreID == first.RestoreID ||
		restored.Reconciliation.CompletedAt != nil {
		t.Fatalf("restored reconciliation = %+v, first = %+v", restored.Reconciliation, first)
	}

	reopened, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	epoch, err := reopened.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.ClaimNextAttempt(
		context.Background(),
		ClaimRequest{
			ClaimID: testClaimA, StreamID: strings.Repeat("a", databaseIdentityLen*2),
			Sequence: 1, HolderID: "executor-a",
			AssignmentEpoch: epoch.EpochID, LeaseDuration: time.Minute,
		},
	); !errors.Is(err, ErrAssignmentBlocked) {
		t.Fatalf("ClaimNextAttempt() error = %v, want ErrAssignmentBlocked", err)
	}
	if err := reopened.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestReconciliationCompletionSurvivesProcessLossAtCommitBoundary(t *testing.T) {
	if os.Getenv("PGDRILL_RECONCILIATION_HELPER") == "1" {
		store, err := Open(context.Background(), os.Getenv("PGDRILL_RECONCILIATION_ROOT"))
		if err != nil {
			os.Exit(84)
		}
		stage := os.Getenv("PGDRILL_RECONCILIATION_STAGE")
		gate, found, _ := store.CurrentReconciliationGate(context.Background())
		if !found {
			os.Exit(86)
		}
		_, _ = store.completeReconciliationRequirement(
			context.Background(), gate.Identity(), ReconciliationTerminalReports,
			os.Getenv("PGDRILL_RECONCILIATION_SUBJECT"), digestOf("5"), "operator-1", "process loss audit",
			reconciliationOptions{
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
		stage         string
		exitCode      int
		wantCompleted bool
	}{
		{stage: "before-commit", exitCode: 82, wantCompleted: false},
		{stage: "after-commit", exitCode: 83, wantCompleted: true},
	} {
		t.Run(test.stage, func(t *testing.T) {
			root, subject := prepareClosedReconciliationStore(t)
			command := exec.Command(os.Args[0], "-test.run=^TestReconciliationCompletionSurvivesProcessLossAtCommitBoundary$")
			command.Env = append(os.Environ(),
				"PGDRILL_RECONCILIATION_HELPER=1",
				"PGDRILL_RECONCILIATION_ROOT="+root,
				"PGDRILL_RECONCILIATION_STAGE="+test.stage,
				"PGDRILL_RECONCILIATION_SUBJECT="+subject,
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
			completed := reconciliationRequirementState(gate, ReconciliationTerminalReports).CompletedAt != nil
			if completed != test.wantCompleted {
				t.Fatalf("terminal requirement completed = %v, want %v", completed, test.wantCompleted)
			}
			if test.wantCompleted {
				retry, err := reopened.CompleteReconciliationRequirement(
					context.Background(), gate.Identity(), ReconciliationTerminalReports,
					subject, digestOf("5"), "operator-1", "process loss audit",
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

func TestVerifyRejectsMalformedReconciliationState(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	createReconciliationGateAt(t, store, "4444444444444444", testTime.Add(4*time.Minute))
	if _, err := store.database.Exec(`DELETE FROM controller_reconciliation_requirements WHERE requirement='owned_resources'`); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(context.Background()); !errors.Is(err, ErrReconciliationCorrupt) {
		t.Fatalf("Verify() error = %v, want ErrReconciliationCorrupt", err)
	}
}

func TestVerifyRejectsPartialReconciliationCompletionData(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	createReconciliationGateAt(t, store, "aaaaaaaaaaaaaaaa", testTime.Add(4*time.Minute))
	if _, err := store.database.Exec(`PRAGMA ignore_check_constraints=ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.database.Exec(`
UPDATE controller_reconciliation_requirements
SET evidence_digest = ?
WHERE requirement = 'execution_state'
`, digestOf("a")); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(context.Background()); !errors.Is(err, ErrReconciliationCorrupt) {
		t.Fatalf("Verify() error = %v, want ErrReconciliationCorrupt", err)
	}
}

func TestVerifyRejectsTerminalCompletionBeforePrerequisites(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	gate := createReconciliationGateAt(t, store, "bbbbbbbbbbbbbbbb", testTime.Add(4*time.Minute))
	if _, err := store.database.Exec(`PRAGMA ignore_check_constraints=ON`); err != nil {
		t.Fatal(err)
	}
	completedAt := testTime.Add(5 * time.Minute).Format(time.RFC3339Nano)
	if _, err := store.database.Exec(`
UPDATE controller_reconciliation_requirements
SET subject_digest = ?, evidence_digest = ?, actor_id = ?, reason = ?, completed_at = ?
WHERE gate_generation = ? AND requirement = 'terminal_reports'
`, digestOf("1"), digestOf("2"), "operator-1", "invalid early audit", completedAt, gate.Generation); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(context.Background()); !errors.Is(err, ErrReconciliationCorrupt) {
		t.Fatalf("Verify() error = %v, want ErrReconciliationCorrupt", err)
	}
}

func TestVerifyRejectsOwnedResourceCompletionBeforeExecutionState(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	gate := createReconciliationGateAt(t, store, "eeeeeeeeeeeeeeee", testTime.Add(4*time.Minute))
	completedAt := testTime.Add(5 * time.Minute).Format(time.RFC3339Nano)
	if _, err := store.database.Exec(`
UPDATE controller_reconciliation_requirements
SET subject_digest = ?, evidence_digest = ?, actor_id = ?, reason = ?, completed_at = ?
WHERE gate_generation = ? AND requirement = 'owned_resources'
`, digestOf("1"), digestOf("2"), "operator-1", "invalid early ownership audit",
		completedAt, gate.Generation); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(context.Background()); !errors.Is(err, ErrReconciliationCorrupt) {
		t.Fatalf("Verify() error = %v, want ErrReconciliationCorrupt", err)
	}
}

func TestVerifyRejectsReconciliationCompletionTimeReversal(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	gate := createReconciliationGateAt(t, store, "ffffffffffffffff", testTime.Add(4*time.Minute))
	if _, err := store.database.Exec(`
UPDATE controller_reconciliation_requirements
SET subject_digest = ?, evidence_digest = ?, actor_id = ?, reason = ?, completed_at = ?
WHERE gate_generation = ? AND requirement = 'execution_state'
`, digestOf("1"), digestOf("2"), "operator-1", "execution state verified",
		testTime.Add(6*time.Minute).Format(time.RFC3339Nano), gate.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := store.database.Exec(`
UPDATE controller_reconciliation_requirements
SET subject_digest = ?, evidence_digest = ?, actor_id = ?, reason = ?, completed_at = ?
WHERE gate_generation = ? AND requirement = 'owned_resources'
`, digestOf("3"), digestOf("4"), "operator-1", "resource ownership verified",
		testTime.Add(5*time.Minute).Format(time.RFC3339Nano), gate.Generation); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(context.Background()); !errors.Is(err, ErrReconciliationCorrupt) {
		t.Fatalf("Verify() error = %v, want ErrReconciliationCorrupt", err)
	}
}

func TestVerifyRejectsInvalidReconciliationAttribution(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	gate := createReconciliationGateAt(t, store, "cccccccccccccccc", testTime.Add(4*time.Minute))
	completedAt := testTime.Add(5 * time.Minute).Format(time.RFC3339Nano)
	if _, err := store.database.Exec(`
UPDATE controller_reconciliation_requirements
SET subject_digest = ?, evidence_digest = ?, actor_id = ?, reason = ?, completed_at = ?
WHERE gate_generation = ? AND requirement = 'execution_state'
`, digestOf("1"), digestOf("2"), "operator-1", "invalid\nreason", completedAt, gate.Generation); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(context.Background()); !errors.Is(err, ErrReconciliationCorrupt) {
		t.Fatalf("Verify() error = %v, want ErrReconciliationCorrupt", err)
	}
}

func TestVerifyRejectsCompletedExecutionStateWithActiveControllerAuthority(t *testing.T) {
	store, run := newAttemptStore(t, "a")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimAt(t, store, testClaimA, "executor-a", 10*time.Minute, testTime.Add(4*time.Minute))
	gate := createReconciliationGateAt(t, store, "dddddddddddddddd", testTime.Add(5*time.Minute))
	snapshot, err := store.ExecutionStateSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.database.Exec(`
UPDATE controller_reconciliation_requirements
SET subject_digest = ?, evidence_digest = ?, actor_id = ?, reason = ?, completed_at = ?
WHERE gate_generation = ? AND requirement = 'execution_state'
`, snapshot.Digest, digestOf("2"), "operator-1", "invalid active completion",
		testTime.Add(6*time.Minute).Format(time.RFC3339Nano), gate.Generation); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(context.Background()); !errors.Is(err, ErrReconciliationCorrupt) {
		t.Fatalf("Verify() error = %v, want ErrReconciliationCorrupt", err)
	}
}

func createReconciliationGateAt(
	t *testing.T,
	store *Store,
	restoreID string,
	at time.Time,
) ReconciliationGate {
	t.Helper()
	metadata, err := validateSchemaMetadata(context.Background(), store.database, currentSchema)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	marker := restoreMarker{
		Schema: restoreMarkerSchema, RestoreID: restoreID, DatabaseID: metadata.databaseID,
		SchemaVersion: currentSchema, CreatedAt: at.UTC().Format(time.RFC3339Nano),
		SourceManifest: filepath.Join(root, "source.json"), SourceSizeBytes: 1, SourceSHA256: digestOf("a"),
		RollbackManifest: filepath.Join(root, "rollback.json"), RollbackSizeBytes: 1, RollbackSHA256: digestOf("b"),
		PreviousSizeBytes: 1, PreviousSHA256: digestOf("c"),
	}
	gate, err := createRestoreReconciliation(context.Background(), store.database, metadata, marker)
	if err != nil {
		t.Fatal(err)
	}
	return gate
}

func completeRequirementAt(
	t *testing.T,
	store *Store,
	gate ReconciliationGate,
	requirement ReconciliationRequirement,
	subjectDigest string,
	evidenceDigest string,
	at time.Time,
) ReconciliationCompleteResult {
	t.Helper()
	if requirement == ReconciliationExecutionState {
		snapshot, err := store.ExecutionStateSnapshot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		subjectDigest = snapshot.Digest
	}
	if requirement == ReconciliationOwnedResources {
		snapshot, err := store.OwnedResourceSnapshot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		subjectDigest = snapshot.Digest
	}
	result, err := store.completeReconciliationRequirement(
		context.Background(), gate.Identity(), requirement, subjectDigest, evidenceDigest,
		"operator-1", "restore reconciliation verified",
		reconciliationOptions{now: func() time.Time { return at }},
	)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func pendingRequirements(gate ReconciliationGate) []ReconciliationRequirement {
	var result []ReconciliationRequirement
	for _, requirement := range gate.Requirements {
		if requirement.CompletedAt == nil {
			result = append(result, requirement.Requirement)
		}
	}
	return result
}

func prepareClosedReconciliationStore(t *testing.T) (string, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	gate := createReconciliationGateAt(t, store, "5555555555555555", testTime.Add(4*time.Minute))
	completeRequirementAt(t, store, gate, ReconciliationExecutionState,
		digestOf("1"), digestOf("2"), testTime.Add(5*time.Minute))
	completeRequirementAt(t, store, gate, ReconciliationOwnedResources,
		digestOf("3"), digestOf("4"), testTime.Add(5*time.Minute))
	snapshot, err := store.TerminalReportSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return root, snapshot.Digest
}
