package controllerstore

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/durablefs"
)

func TestCurrentAssignmentEpochTracksCommittedRestoreLineage(t *testing.T) {
	store, _ := newAttemptStore(t, "a")

	genesis, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if genesis.DatabaseID != "000102030405060708090a0b0c0d0e0f" ||
		genesis.GateGeneration != 0 || genesis.RestoreID != "" ||
		genesis.SourceSHA256 != "" || !genesis.ActivatedAt.Equal(testTime) ||
		genesis.EpochID != "984b1aefc9d9e0cdf8a25dd143fb91be7e2d23e5f76668b1ff4fb6f73c39974b" {
		t.Fatalf("genesis assignment epoch = %+v", genesis)
	}
	if err := genesis.Validate(); err != nil {
		t.Fatal(err)
	}
	retry, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil || retry != genesis || retry.Identity() != genesis.Identity() {
		t.Fatalf("CurrentAssignmentEpoch() retry = %+v, err=%v", retry, err)
	}
	diagnostics, err := store.Diagnostics(context.Background())
	if err != nil || diagnostics.AssignmentEpoch != genesis.EpochID {
		t.Fatalf("Diagnostics() = %+v, err=%v", diagnostics, err)
	}

	gate := createReconciliationGateAt(
		t, store, "1111111111111111", testTime.Add(4*time.Minute),
	)
	restored, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if restored.DatabaseID != genesis.DatabaseID || restored.EpochID == genesis.EpochID ||
		restored.GateGeneration != gate.Generation || restored.RestoreID != gate.RestoreID ||
		restored.SourceSHA256 != gate.SourceSHA256 || !restored.ActivatedAt.Equal(gate.CreatedAt) {
		t.Fatalf("restored assignment epoch = %+v, genesis=%+v, gate=%+v", restored, genesis, gate)
	}
	completeAssignmentEpochGate(t, store, gate, testTime.Add(5*time.Minute))
	completed, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil || completed != restored {
		t.Fatalf("completed assignment epoch = %+v, err=%v, want %+v", completed, err, restored)
	}
}

func TestDelayedPreRestoreClaimCannotAcquirePostRestoreAttempt(t *testing.T) {
	parent := t.TempDir()
	state := filepath.Join(parent, "state")
	store, err := open(context.Background(), state, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	prepareRunAdmissionInventory(t, store)
	admitted := admitRunForTest(
		t, store, 1, testAdmittedRunInput("a"), testTime.Add(2*time.Minute),
	)
	createAttemptAt(
		t, store, admitted.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute),
	)
	preRestoreEpoch, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	source, err := store.backup(
		context.Background(), filepath.Join(parent, "source"), deterministicBackupOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	delayed := ClaimRequest{
		ClaimID: testClaimA, HolderID: "executor-a",
		AssignmentEpoch: preRestoreEpoch.EpochID, LeaseDuration: 5 * time.Minute,
	}
	closed, err := store.reconcileAttemptClaim(
		context.Background(), delayed,
		attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Hour) }},
	)
	if err != nil || closed.Resolution == nil || !closed.ResolutionCreated {
		t.Fatalf("pre-restore reconciliation = %+v, err=%v", closed, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	restoreResult, err := restore(
		context.Background(), state, source.ManifestPath,
		filepath.Join(parent, "rollback"), deterministicRestoreOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := open(context.Background(), state, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close() //nolint:errcheck
	postRestoreEpoch, err := restored.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if postRestoreEpoch.EpochID == preRestoreEpoch.EpochID ||
		postRestoreEpoch.RestoreID != restoreResult.Reconciliation.RestoreID ||
		postRestoreEpoch.SourceSHA256 != source.Manifest.SHA256 {
		t.Fatalf("post-restore assignment epoch = %+v, pre-restore=%+v", postRestoreEpoch, preRestoreEpoch)
	}
	completeAssignmentEpochGate(
		t, restored, restoreResult.Reconciliation, testTime.Add(4*time.Hour+time.Minute),
	)
	stable, err := restored.CurrentAssignmentEpoch(context.Background())
	if err != nil || stable != postRestoreEpoch {
		t.Fatalf("assignment epoch after gate completion = %+v, err=%v", stable, err)
	}

	if _, err := restored.claimNextAttempt(
		context.Background(), delayed,
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Hour) }},
	); !errors.Is(err, ErrAttemptEpochMismatch) {
		t.Fatalf("delayed ClaimNextAttempt() error = %v, want ErrAttemptEpochMismatch", err)
	}
	queued, found, err := restored.Attempt(context.Background(), testAttemptA)
	if err != nil || !found || queued.State != AttemptStateQueued || queued.Lease != nil {
		t.Fatalf("attempt after delayed claim = %+v, found=%v, err=%v", queued, found, err)
	}
	resolved, err := restored.reconcileAttemptClaim(
		context.Background(), delayed,
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Hour) }},
	)
	if err != nil || resolved.Resolution == nil || !resolved.ResolutionCreated ||
		resolved.Resolution.ClaimEpoch != preRestoreEpoch.EpochID ||
		resolved.Resolution.ControllerEpoch != postRestoreEpoch.EpochID ||
		resolved.Resolution.Disposition != AttemptClaimUnassigned {
		t.Fatalf("post-restore stale claim resolution = %+v, err=%v", resolved, err)
	}
	if _, err := restored.claimNextAttempt(
		context.Background(), delayed,
		attemptOptions{now: func() time.Time { return testTime.Add(5*time.Hour + time.Minute) }},
	); !errors.Is(err, ErrAttemptClaimResolved) {
		t.Fatalf("resolved delayed ClaimNextAttempt() error = %v", err)
	}
	current := claimRequestForTest(
		t, restored, testClaimB, "executor-b", 5*time.Minute,
	)
	claimed, err := restored.claimNextAttempt(
		context.Background(), current,
		attemptOptions{now: func() time.Time { return testTime.Add(5*time.Hour + 2*time.Minute) }},
	)
	if err != nil || !claimed.Created || claimed.Attempt.AttemptID != testAttemptA {
		t.Fatalf("current-epoch ClaimNextAttempt() = %+v, err=%v", claimed, err)
	}
	if err := restored.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestExistingClaimResolutionIsConfirmedForRestoredEpoch(t *testing.T) {
	parent := t.TempDir()
	state := filepath.Join(parent, "state")
	store, err := open(context.Background(), state, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	preRestoreEpoch, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	request := ClaimRequest{
		ClaimID: testClaimA, HolderID: "executor-a",
		AssignmentEpoch: preRestoreEpoch.EpochID, LeaseDuration: 5 * time.Minute,
	}
	first, err := store.reconcileAttemptClaim(context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(time.Hour) }})
	if err != nil || first.Resolution == nil || !first.ResolutionCreated {
		t.Fatalf("initial reconciliation = %+v, err=%v", first, err)
	}
	original := *first.Resolution
	source, err := store.backup(context.Background(), filepath.Join(parent, "source"),
		deterministicBackupOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	restoreResult, err := restore(context.Background(), state, source.ManifestPath,
		filepath.Join(parent, "rollback"), deterministicRestoreOptions())
	if err != nil {
		t.Fatal(err)
	}
	restored, err := open(context.Background(), state, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close() //nolint:errcheck
	postRestoreEpoch, err := restored.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if postRestoreEpoch.EpochID == preRestoreEpoch.EpochID {
		t.Fatal("restore did not advance the assignment epoch")
	}
	completeAssignmentEpochGate(
		t, restored, restoreResult.Reconciliation, testTime.Add(5*time.Hour),
	)

	confirmed, err := restored.reconcileAttemptClaim(context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Hour) }})
	if err != nil || confirmed.Resolution == nil || confirmed.ResolutionCreated ||
		confirmed.Resolution.ClaimEpoch != preRestoreEpoch.EpochID ||
		confirmed.Resolution.ControllerEpoch != postRestoreEpoch.EpochID ||
		confirmed.Resolution.Sequence != original.Sequence ||
		!confirmed.Resolution.ResolvedAt.Equal(original.ResolvedAt) ||
		confirmed.Resolution.ResolutionID == original.ResolutionID {
		t.Fatalf("post-restore confirmation = %+v, err=%v, original=%+v", confirmed, err, original)
	}
	retry, err := restored.reconcileAttemptClaim(context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(7 * time.Hour) }})
	if err != nil || retry.Resolution == nil || *retry.Resolution != *confirmed.Resolution {
		t.Fatalf("confirmation retry = %+v, err=%v, want %+v", retry, err, confirmed)
	}
	metadata, err := validateSchemaMetadata(context.Background(), restored.database, currentSchema)
	if err != nil {
		t.Fatal(err)
	}
	stored, found, err := loadAttemptClaimResolutionByClaim(
		context.Background(), restored.database, metadata, request.ClaimID,
	)
	if err != nil || !found || stored != original {
		t.Fatalf("stored resolution = %+v, found=%v, err=%v, want %+v", stored, found, err, original)
	}
	if err := restored.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAssignmentEpochValidationRejectsMalformedContent(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	valid, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		mutate func(*AssignmentEpoch)
	}{
		{name: "database identity", mutate: func(epoch *AssignmentEpoch) { epoch.DatabaseID = "bad" }},
		{name: "epoch identity", mutate: func(epoch *AssignmentEpoch) { epoch.EpochID = strings.Repeat("0", 64) }},
		{name: "activation", mutate: func(epoch *AssignmentEpoch) { epoch.ActivatedAt = time.Time{} }},
		{name: "genesis restore id", mutate: func(epoch *AssignmentEpoch) { epoch.RestoreID = "1111111111111111" }},
		{name: "negative generation", mutate: func(epoch *AssignmentEpoch) { epoch.GateGeneration = -1 }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidate := valid
			test.mutate(&candidate)
			if err := candidate.Validate(); err == nil {
				t.Fatal("Validate() error = nil")
			}
		})
	}
}

func TestCurrentAssignmentEpochValidatesContextAndStore(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	//lint:ignore SA1012 exercising the explicit nil-context contract
	if _, err := store.CurrentAssignmentEpoch(nil); err == nil {
		t.Fatal("CurrentAssignmentEpoch(nil) error = nil")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.CurrentAssignmentEpoch(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("CurrentAssignmentEpoch(canceled) error = %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CurrentAssignmentEpoch(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("CurrentAssignmentEpoch(closed) error = %v", err)
	}
	var nilStore *Store
	if _, err := nilStore.CurrentAssignmentEpoch(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("CurrentAssignmentEpoch(nil store) error = %v", err)
	}
}

func TestAssignmentEpochSurvivesFailedAndExplicitRestoreRollback(t *testing.T) {
	t.Run("automatic rollback", func(t *testing.T) {
		fixture := newRestoreFixture(t)
		before := assignmentEpochForState(t, fixture.state)
		options := deterministicRestoreOptions()
		replaceCalls := 0
		options.files.replace = func(source, target string) error {
			replaceCalls++
			if err := replaceDatabaseFile(source, target); err != nil {
				return err
			}
			if replaceCalls == 1 {
				return errors.New("injected uncertain replace failure")
			}
			return nil
		}
		if _, err := restore(
			context.Background(), fixture.state, fixture.source.ManifestPath,
			fixture.rollbackDir, options,
		); err == nil || !strings.Contains(err.Error(), "injected uncertain replace failure") {
			t.Fatalf("Restore() error = %v", err)
		}
		after := assignmentEpochForState(t, fixture.state)
		if after != before {
			t.Fatalf("assignment epoch after automatic rollback = %+v, want %+v", after, before)
		}
	})

	t.Run("operator rollback after process loss", func(t *testing.T) {
		fixture := newRestoreFixture(t)
		before := assignmentEpochForState(t, fixture.state)
		runRestoreCrashProcess(t, fixture, restoreCrashAfterReplace, 77)
		if err := RecoverRestore(context.Background(), fixture.state, RestoreRollback); err != nil {
			t.Fatal(err)
		}
		after := assignmentEpochForState(t, fixture.state)
		if after != before {
			t.Fatalf("assignment epoch after explicit rollback = %+v, want %+v", after, before)
		}
	})

	t.Run("operator rollback after gate publication", func(t *testing.T) {
		fixture := newRestoreFixture(t)
		before := assignmentEpochForState(t, fixture.state)
		options := deterministicRestoreOptions()
		options.files.remove = func(path string) error {
			if filepath.Base(path) == restoreMarkerFileName {
				return errors.New("injected marker removal failure")
			}
			return durablefs.Remove(path)
		}
		if _, err := restore(
			context.Background(), fixture.state, fixture.source.ManifestPath,
			fixture.rollbackDir, options,
		); !errors.Is(err, ErrRestorePending) {
			t.Fatalf("Restore() error = %v, want ErrRestorePending", err)
		}
		if err := RecoverRestore(context.Background(), fixture.state, RestoreRollback); err != nil {
			t.Fatal(err)
		}
		after := assignmentEpochForState(t, fixture.state)
		if after != before {
			t.Fatalf("assignment epoch after gate rollback = %+v, want %+v", after, before)
		}
		assertNoReconciliationGate(t, fixture.state)
	})
}

func assignmentEpochForState(t testing.TB, state string) AssignmentEpoch {
	t.Helper()
	store, err := open(context.Background(), state, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := store.CurrentAssignmentEpoch(context.Background())
	if closeErr := store.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	return epoch
}

func completeAssignmentEpochGate(
	t *testing.T,
	store *Store,
	gate ReconciliationGate,
	start time.Time,
) {
	t.Helper()
	completeRequirementAt(
		t, store, gate, ReconciliationExecutionState,
		digestOf("1"), digestOf("2"), start,
	)
	completeRequirementAt(
		t, store, gate, ReconciliationOwnedResources,
		digestOf("3"), digestOf("4"), start.Add(time.Minute),
	)
	snapshot, err := store.TerminalReportSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	result, err := store.completeReconciliationRequirement(
		context.Background(), gate.Identity(), ReconciliationTerminalReports,
		snapshot.Digest, digestOf("5"), "operator-1", "terminal reports verified",
		reconciliationOptions{now: func() time.Time { return start.Add(2 * time.Minute) }},
	)
	if err != nil || !result.Created || result.Gate.CompletedAt == nil {
		t.Fatalf("complete reconciliation gate = %+v, err=%v", result, err)
	}
}
