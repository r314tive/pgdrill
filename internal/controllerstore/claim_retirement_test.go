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

const claimRetirementCrashEnvironment = "PGDRILL_CLAIM_RETIREMENT_CRASH"

func TestClaimRetirementRejectsAcknowledgedPrefixBeforeDetailedLookup(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("a", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	firstRequest := claimRequestAtPosition(identity, testClaimA, 10, time.Minute)
	secondRequest := claimRequestAtPosition(identity, testClaimB, 11, time.Minute)
	first := resolveUnassignedClaimForRetirementTest(
		t, store, firstRequest, testTime.Add(4*time.Minute),
	)
	second := resolveUnassignedClaimForRetirementTest(
		t, store, secondRequest, testTime.Add(5*time.Minute),
	)
	acknowledgeResolutionForRetirementTest(
		t, store, first, testTime.Add(6*time.Minute),
	)
	acknowledgeResolutionForRetirementTest(
		t, store, second, testTime.Add(7*time.Minute),
	)

	request := ClaimRetirementRequest{
		StreamID: identity.StreamID, AssignmentEpoch: identity.AssignmentEpoch,
		ThroughSequence: 11,
	}
	plan, err := store.PlanClaimRetirement(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if plan.StreamID != identity.StreamID || plan.ExecutorID != identity.ExecutorID ||
		plan.AssignmentEpoch != identity.AssignmentEpoch || plan.BaselineSequence != 10 ||
		plan.ClaimStreamLastSequence != 11 || plan.PreviousRetiredThroughSequence != 9 ||
		plan.ThroughSequence != 11 || plan.AcknowledgedThroughSequence != 11 ||
		plan.ClaimCount != 2 || plan.PreviousCheckpointID != "" {
		t.Fatalf("PlanClaimRetirement() = %+v", plan)
	}
	assertClaimRetirementPlanRoundTrip(t, plan)

	retiredAt := testTime.Add(8 * time.Minute)
	committed, err := store.applyClaimRetirement(
		context.Background(), "operator-a", "retire acknowledged prefix",
		request, plan.PlanDigest,
		claimRetirementOptions{now: func() time.Time { return retiredAt }},
	)
	if err != nil || !committed.Created {
		t.Fatalf("ApplyClaimRetirement() = %+v, err=%v", committed, err)
	}
	if committed.Checkpoint.Plan != plan ||
		!committed.Checkpoint.RetiredAt.Equal(retiredAt) {
		t.Fatalf("ApplyClaimRetirement() checkpoint = %+v", committed.Checkpoint)
	}
	assertClaimRetirementCheckpointRoundTrip(t, committed.Checkpoint)
	retry, err := store.applyClaimRetirement(
		context.Background(), "operator-a", "retire acknowledged prefix",
		request, plan.PlanDigest,
		claimRetirementOptions{now: func() time.Time { return retiredAt.Add(time.Hour) }},
	)
	if err != nil || retry.Created || retry.Checkpoint != committed.Checkpoint {
		t.Fatalf("ApplyClaimRetirement(retry) = %+v, err=%v", retry, err)
	}

	if _, err := store.claimNextAttempt(
		context.Background(), firstRequest,
		attemptOptions{now: func() time.Time { return retiredAt.Add(time.Minute) }},
	); !errors.Is(err, ErrAttemptClaimRetired) {
		t.Fatalf("ClaimNextAttempt(retired) error = %v", err)
	}
	reconciled, err := store.reconcileAttemptClaim(
		context.Background(), firstRequest,
		attemptOptions{now: func() time.Time { return retiredAt.Add(2 * time.Minute) }},
	)
	if err != nil || reconciled.Retired == nil ||
		reconciled.Assignment != nil || reconciled.Resolution != nil ||
		reconciled.ResolutionCreated {
		t.Fatalf("ReconcileAttemptClaim(retired) = %+v, err=%v", reconciled, err)
	}
	receipt := *reconciled.Retired
	if receipt.ClaimID != firstRequest.ClaimID ||
		receipt.ClaimSequence != firstRequest.Sequence ||
		receipt.RetiredThroughSequence != 11 ||
		receipt.RetirementCheckpointID != committed.Checkpoint.CheckpointID ||
		!receipt.RetiredAt.Equal(retiredAt) {
		t.Fatalf("retired receipt = %+v", receipt)
	}
	assertRetiredClaimReceiptRoundTrip(t, receipt)
	diagnostics, err := store.Diagnostics(context.Background())
	if err != nil || diagnostics.ClaimRetirementCheckpointCount != 1 ||
		diagnostics.RetiredClaimPositionCount != 2 ||
		diagnostics.AcknowledgedPositionsAwaitingRetirement != 0 ||
		diagnostics.ClaimStreamsWithRetirementProgress != 1 {
		t.Fatalf("Diagnostics() = %+v, err=%v", diagnostics, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}

	changed := firstRequest
	changed.ClaimID = "claim-cccccccccccccccccccccccc"
	changedReceipt, err := store.ReconcileAttemptClaim(context.Background(), changed)
	if err != nil || changedReceipt.Retired == nil ||
		changedReceipt.Retired.ClaimID != changed.ClaimID ||
		changedReceipt.Retired.ReceiptID == receipt.ReceiptID {
		t.Fatalf("ReconcileAttemptClaim(changed retired input) = %+v, err=%v", changedReceipt, err)
	}
}

func TestClaimRetirementTracksClaimAuthorityAcrossAttemptReassignment(t *testing.T) {
	store, admitted := newAttemptStore(t, "a")
	createAttemptAt(
		t, store, admitted.Run.RunID, testAttemptA, "target:a",
		testTime.Add(3*time.Minute),
	)
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("c", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	firstRequest := claimRequestAtPosition(identity, testClaimA, 30, 10*time.Minute)
	first, err := store.claimNextAttempt(
		context.Background(), firstRequest,
		attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	)
	if err != nil || first.Attempt.Lease == nil {
		t.Fatalf("ClaimNextAttempt(first) = %+v, err=%v", first, err)
	}
	if _, err := store.acknowledgeClaimOutcome(
		context.Background(), acknowledgementForLease(t, store, first.Attempt.Lease),
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	); err != nil {
		t.Fatal(err)
	}
	retirementRequest := ClaimRetirementRequest{
		StreamID: identity.StreamID, AssignmentEpoch: identity.AssignmentEpoch,
		ThroughSequence: 30,
	}
	if _, err := store.PlanClaimRetirement(context.Background(), retirementRequest); !errors.Is(err, ErrClaimRetirementNotEligible) {
		t.Fatalf("PlanClaimRetirement(active lease) error = %v", err)
	}

	transitionAt(
		t, store, proofOf(first.Attempt), eventLeaseReleased,
		testTime.Add(6*time.Minute), 0, "operator-a", "",
	)
	secondRequest := claimRequestAtPosition(identity, testClaimB, 31, 10*time.Minute)
	second, err := store.claimNextAttempt(
		context.Background(), secondRequest,
		attemptOptions{now: func() time.Time { return testTime.Add(7 * time.Minute) }},
	)
	if err != nil || second.Attempt.Lease == nil ||
		second.Attempt.Lease.ClaimID != secondRequest.ClaimID {
		t.Fatalf("ClaimNextAttempt(second) = %+v, err=%v", second, err)
	}
	plan, err := store.PlanClaimRetirement(context.Background(), retirementRequest)
	if err != nil || plan.ClaimStreamLastSequence != 31 || plan.ThroughSequence != 30 {
		t.Fatalf("PlanClaimRetirement(reassigned attempt) = %+v, err=%v", plan, err)
	}
	if _, err := store.applyClaimRetirement(
		context.Background(), "operator-a", "retire deactivated claim authority",
		retirementRequest, plan.PlanDigest,
		claimRetirementOptions{now: func() time.Time {
			return testTime.Add(5*time.Minute + 30*time.Second)
		}},
	); !errors.Is(err, ErrClaimRetirementConflict) {
		t.Fatalf("ApplyClaimRetirement(before deactivation) error = %v", err)
	}
	if _, err := store.applyClaimRetirement(
		context.Background(), "operator-a", "retire deactivated claim authority",
		retirementRequest, plan.PlanDigest,
		claimRetirementOptions{now: func() time.Time { return testTime.Add(8 * time.Minute) }},
	); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClaimRetirementRejectsRunningAndUnreconciledAuthority(t *testing.T) {
	store, admitted := newAttemptStore(t, "a")
	createAttemptAt(t, store, admitted.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("1", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	request := claimRequestAtPosition(identity, testClaimA, 1, 10*time.Minute)
	claimed, err := store.claimNextAttempt(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.acknowledgeClaimOutcome(
		context.Background(), acknowledgementForLease(t, store, claimed.Attempt.Lease),
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	); err != nil {
		t.Fatal(err)
	}
	retirement := ClaimRetirementRequest{
		StreamID: identity.StreamID, AssignmentEpoch: identity.AssignmentEpoch,
		ThroughSequence: 1,
	}
	transitionAt(t, store, proofOf(claimed.Attempt), eventExecutionStarted, testTime.Add(6*time.Minute), 0, "", "")
	if _, err := store.PlanClaimRetirement(context.Background(), retirement); !errors.Is(err, ErrClaimRetirementNotEligible) {
		t.Fatalf("PlanClaimRetirement(running) error = %v", err)
	}
	transitionAt(t, store, proofOf(claimed.Attempt), eventLeaseExpired, testTime.Add(15*time.Minute), 0, "operator-a", "")
	if _, err := store.PlanClaimRetirement(context.Background(), retirement); !errors.Is(err, ErrClaimRetirementNotEligible) {
		t.Fatalf("PlanClaimRetirement(reconciliation required) error = %v", err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClaimRetirementOperationsRejectCorruptMaterializedHead(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("e", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	claimRequest := claimRequestAtPosition(identity, testClaimA, 10, time.Minute)
	resolution := resolveUnassignedClaimForRetirementTest(
		t, store, claimRequest, testTime.Add(4*time.Minute),
	)
	acknowledgeResolutionForRetirementTest(
		t, store, resolution, testTime.Add(5*time.Minute),
	)
	request := ClaimRetirementRequest{
		StreamID: identity.StreamID, AssignmentEpoch: identity.AssignmentEpoch,
		ThroughSequence: 10,
	}
	plan, err := store.PlanClaimRetirement(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.applyClaimRetirement(
		context.Background(), "operator-a", "retire test claim",
		request, plan.PlanDigest,
		claimRetirementOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := store.database.Exec(`
UPDATE controller_claim_retirement_positions
SET baseline_sequence = 9
WHERE stream_id = ? AND assignment_epoch = ?
`, identity.StreamID, identity.AssignmentEpoch); err != nil {
		t.Fatal(err)
	}

	if _, err := store.PlanClaimRetirement(context.Background(), request); !errors.Is(err, ErrClaimStreamCorrupt) {
		t.Fatalf("PlanClaimRetirement(corrupt head) error = %v", err)
	}
	if _, err := store.ClaimNextAttempt(context.Background(), claimRequest); !errors.Is(err, ErrClaimStreamCorrupt) {
		t.Fatalf("ClaimNextAttempt(corrupt head) error = %v", err)
	}
	if _, err := store.ReconcileAttemptClaim(context.Background(), claimRequest); !errors.Is(err, ErrClaimStreamCorrupt) {
		t.Fatalf("ReconcileAttemptClaim(corrupt head) error = %v", err)
	}
	nextRequest := claimRequestAtPosition(identity, testClaimB, 11, time.Minute)
	if _, err := store.ClaimNextAttempt(context.Background(), nextRequest); !errors.Is(err, ErrClaimStreamCorrupt) {
		t.Fatalf("ClaimNextAttempt(after corrupt head) error = %v", err)
	}
	if _, err := store.ReconcileAttemptClaim(context.Background(), nextRequest); !errors.Is(err, ErrClaimStreamCorrupt) {
		t.Fatalf("ReconcileAttemptClaim(after corrupt head) error = %v", err)
	}
}

func TestClaimRetirementFailsClosedWhenAcceptedStreamLacksWatermark(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("9", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	request := claimRequestAtPosition(identity, testClaimA, 4, time.Minute)
	resolveUnassignedClaimForRetirementTest(
		t, store, request, testTime.Add(4*time.Minute),
	)
	if _, err := store.database.Exec(`
DELETE FROM controller_claim_retirement_positions
WHERE stream_id = ? AND assignment_epoch = ?
`, identity.StreamID, identity.AssignmentEpoch); err != nil {
		t.Fatal(err)
	}

	retirement := ClaimRetirementRequest{
		StreamID: identity.StreamID, AssignmentEpoch: identity.AssignmentEpoch,
		ThroughSequence: request.Sequence,
	}
	if _, err := store.PlanClaimRetirement(context.Background(), retirement); !errors.Is(err, ErrClaimStreamCorrupt) {
		t.Fatalf("PlanClaimRetirement() error = %v", err)
	}
	if _, err := store.ClaimNextAttempt(context.Background(), request); !errors.Is(err, ErrClaimStreamCorrupt) {
		t.Fatalf("ClaimNextAttempt() error = %v", err)
	}
	if _, err := store.ReconcileAttemptClaim(context.Background(), request); !errors.Is(err, ErrClaimStreamCorrupt) {
		t.Fatalf("ReconcileAttemptClaim() error = %v", err)
	}
}

func TestClaimRetirementPlanRejectsOversizedBatch(t *testing.T) {
	store, checkpoint := newRetiredClaimStoreForTest(t)
	defer store.Close() //nolint:errcheck
	plan := checkpoint.Plan
	plan.PreviousRetiredThroughSequence = plan.BaselineSequence - 1
	plan.PreviousCheckpointID = ""
	plan.ThroughSequence = plan.BaselineSequence + MaxClaimRetirementBatchClaims
	plan.ClaimStreamLastSequence = plan.ThroughSequence
	plan.AcknowledgedThroughSequence = plan.ThroughSequence
	plan.ClaimCount = MaxClaimRetirementBatchClaims + 1
	var err error
	plan.PlanDigest, err = claimRetirementPlanDigest(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.Validate(); err == nil {
		t.Fatal("ClaimRetirementPlan.Validate() accepted an oversized batch")
	}
}

func TestClaimRetirementVerificationDetectsTampering(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, *Store)
	}{
		{
			name: "checkpoint content",
			mutate: func(t *testing.T, store *Store) {
				if _, err := store.database.Exec(`
UPDATE controller_claim_retirement_checkpoints SET actor_id = 'operator-b'
`); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "global state time",
			mutate: func(t *testing.T, store *Store) {
				if _, err := store.database.Exec(`
UPDATE controller_claim_retirement_state SET last_retired_at = ?
`, testTime.Add(30*time.Minute).Format(time.RFC3339Nano)); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "materialized position time",
			mutate: func(t *testing.T, store *Store) {
				if _, err := store.database.Exec(`
UPDATE controller_claim_retirement_positions SET advanced_at = ?
`, testTime.Add(30*time.Minute).Format(time.RFC3339Nano)); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "missing materialized position",
			mutate: func(t *testing.T, store *Store) {
				if _, err := store.database.Exec(`DELETE FROM controller_claim_retirement_positions`); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, _ := newRetiredClaimStoreForTest(t)
			test.mutate(t, store)
			if err := store.Verify(context.Background()); !errors.Is(err, ErrClaimStreamCorrupt) {
				t.Fatalf("Verify() error = %v", err)
			}
		})
	}
}

func TestClaimRetirementSurvivesBackupAndRestoreWithCurrentEpochReceipt(t *testing.T) {
	store, checkpoint := newRetiredClaimStoreForTest(t)
	root := store.root
	parent := filepath.Dir(root)
	source, err := store.backup(
		context.Background(), filepath.Join(parent, "source"), deterministicBackupOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	result, err := restore(
		context.Background(), root, source.ManifestPath,
		filepath.Join(parent, "rollback"), deterministicRestoreOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(context.Background(), result.Rollback.ManifestPath); err != nil {
		t.Fatal(err)
	}
	store, err = open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck
	current, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if current.EpochID == checkpoint.Plan.ControllerEpoch {
		t.Fatal("restored controller epoch did not advance")
	}
	request := claimRequestAtPosition(ClaimStreamIdentity{
		StreamID: checkpoint.Plan.StreamID, ExecutorID: checkpoint.Plan.ExecutorID,
		AssignmentEpoch: checkpoint.Plan.AssignmentEpoch,
	}, testClaimA, 1, time.Minute)
	reconciled, err := store.ReconcileAttemptClaim(context.Background(), request)
	if err != nil || reconciled.Retired == nil ||
		reconciled.Retired.ControllerEpoch != current.EpochID ||
		reconciled.Retired.ClaimEpoch != checkpoint.Plan.AssignmentEpoch ||
		reconciled.Retired.RetirementCheckpointID != checkpoint.CheckpointID {
		t.Fatalf("ReconcileAttemptClaim(restored retired) = %+v, err=%v", reconciled, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeFromSchemaElevenInitializesClaimRetirementWatermark(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("e", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	request := claimRequestAtPosition(identity, testClaimA, 7, time.Minute)
	resolution := resolveUnassignedClaimForRetirementTest(
		t, store, request, testTime.Add(4*time.Minute),
	)
	acknowledgeResolutionForRetirementTest(
		t, store, resolution, testTime.Add(5*time.Minute),
	)
	root := store.root
	path := store.path
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	mutateDatabase(t, path, `
DROP TABLE controller_claim_retirement_positions;
DROP TABLE controller_claim_retirement_checkpoints;
DROP TABLE controller_claim_retirement_state;
DELETE FROM controller_schema_migrations WHERE version = 12;
UPDATE controller_metadata SET schema_version = 11 WHERE singleton = 1;
`)
	mutateDatabase(t, path, `PRAGMA user_version = 11`)

	artifact, err := upgrade(
		context.Background(), root, filepath.Join(filepath.Dir(root), "pre-upgrade"),
		deterministicUpgradeOptions(33),
	)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Manifest.SchemaVersion != 11 {
		t.Fatalf("pre-upgrade backup schema = %d, want 11", artifact.Manifest.SchemaVersion)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatal(err)
	}
	store, err = open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck
	position, err := loadClaimRetirementPosition(
		context.Background(), store.database, identity.StreamID, identity.AssignmentEpoch,
	)
	if err != nil || position.baseline != 7 || position.retiredThrough != 6 ||
		position.lastCheckpoint != "" || !position.advancedAt.IsZero() {
		t.Fatalf("migrated claim retirement position = %+v, err=%v", position, err)
	}
	diagnostics, err := store.Diagnostics(context.Background())
	if err != nil || diagnostics.ClaimRetirementCheckpointCount != 0 ||
		diagnostics.RetiredClaimPositionCount != 0 ||
		diagnostics.AcknowledgedPositionsAwaitingRetirement != 1 {
		t.Fatalf("migrated diagnostics = %+v, err=%v", diagnostics, err)
	}
	retirementRequest := ClaimRetirementRequest{
		StreamID: identity.StreamID, AssignmentEpoch: identity.AssignmentEpoch,
		ThroughSequence: 7,
	}
	plan, err := store.PlanClaimRetirement(context.Background(), retirementRequest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyClaimRetirement(
		context.Background(), "operator-a", "retire migrated acknowledged claim",
		retirementRequest, plan.PlanDigest,
	); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClaimRetirementSurvivesProcessLossAtCommitBoundary(t *testing.T) {
	if os.Getenv(claimRetirementCrashEnvironment) == "1" {
		runClaimRetirementProcessLossHelper()
		return
	}
	for _, stage := range []string{"before-commit", "after-commit"} {
		t.Run(stage, func(t *testing.T) {
			store, _ := newAttemptStore(t, "a")
			identity := claimStreamIdentityForTest(
				t, store, strings.Repeat("f", databaseIdentityLen*2), "executor-a",
			)
			enrollClaimStreamForPositionTest(t, store, identity)
			claimRequest := claimRequestAtPosition(identity, testClaimA, 1, time.Minute)
			resolution := resolveUnassignedClaimForRetirementTest(
				t, store, claimRequest, testTime.Add(4*time.Minute),
			)
			acknowledgeResolutionForRetirementTest(
				t, store, resolution, testTime.Add(5*time.Minute),
			)
			request := ClaimRetirementRequest{
				StreamID: identity.StreamID, AssignmentEpoch: identity.AssignmentEpoch,
				ThroughSequence: 1,
			}
			plan, err := store.PlanClaimRetirement(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			payload, err := plan.CanonicalJSON()
			if err != nil {
				t.Fatal(err)
			}
			planPath := filepath.Join(t.TempDir(), "claim-retirement-plan.json")
			if err := os.WriteFile(planPath, payload, 0o600); err != nil {
				t.Fatal(err)
			}
			root := store.root
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			command := exec.Command(
				os.Args[0],
				"-test.run=^TestClaimRetirementSurvivesProcessLossAtCommitBoundary$",
			)
			command.Env = append(os.Environ(),
				claimRetirementCrashEnvironment+"=1",
				"PGDRILL_CLAIM_RETIREMENT_ROOT="+root,
				"PGDRILL_CLAIM_RETIREMENT_STAGE="+stage,
				"PGDRILL_CLAIM_RETIREMENT_PLAN="+planPath,
			)
			err = command.Run()
			var exitErr *exec.ExitError
			wantExit := 92
			if stage == "after-commit" {
				wantExit = 93
			}
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != wantExit {
				t.Fatalf("helper error = %v, want exit %d", err, wantExit)
			}

			store, err = Open(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close() //nolint:errcheck
			retry, err := store.ApplyClaimRetirement(
				context.Background(), "operator-a", "retire crash-tested claim",
				request, plan.PlanDigest,
			)
			if err != nil || retry.Created != (stage == "before-commit") {
				t.Fatalf("ApplyClaimRetirement(retry) = %+v, err=%v", retry, err)
			}
			if err := store.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func runClaimRetirementProcessLossHelper() {
	store, err := Open(context.Background(), os.Getenv("PGDRILL_CLAIM_RETIREMENT_ROOT"))
	if err != nil {
		os.Exit(94)
	}
	payload, err := os.ReadFile(os.Getenv("PGDRILL_CLAIM_RETIREMENT_PLAN"))
	if err != nil {
		os.Exit(95)
	}
	plan, err := ParseClaimRetirementPlan(payload)
	if err != nil {
		os.Exit(96)
	}
	stage := os.Getenv("PGDRILL_CLAIM_RETIREMENT_STAGE")
	_, _ = store.applyClaimRetirement(
		context.Background(), "operator-a", "retire crash-tested claim",
		ClaimRetirementRequest{
			StreamID: plan.StreamID, AssignmentEpoch: plan.AssignmentEpoch,
			ThroughSequence: plan.ThroughSequence,
		},
		plan.PlanDigest,
		claimRetirementOptions{
			now: time.Now,
			fault: func(observed string) {
				if observed != stage {
					return
				}
				if stage == "before-commit" {
					os.Exit(92)
				}
				os.Exit(93)
			},
		},
	)
	os.Exit(97)
}

func TestClaimRetirementRequiresContiguousAcknowledgementAndFreshConfirmation(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("b", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	firstRequest := claimRequestAtPosition(identity, testClaimA, 20, time.Minute)
	secondRequest := claimRequestAtPosition(identity, testClaimB, 21, time.Minute)
	first := resolveUnassignedClaimForRetirementTest(
		t, store, firstRequest, testTime.Add(4*time.Minute),
	)
	second := resolveUnassignedClaimForRetirementTest(
		t, store, secondRequest, testTime.Add(5*time.Minute),
	)
	acknowledgeResolutionForRetirementTest(
		t, store, second, testTime.Add(6*time.Minute),
	)
	request := ClaimRetirementRequest{
		StreamID: identity.StreamID, AssignmentEpoch: identity.AssignmentEpoch,
		ThroughSequence: 21,
	}
	if _, err := store.PlanClaimRetirement(context.Background(), request); !errors.Is(err, ErrClaimRetirementNotEligible) {
		t.Fatalf("PlanClaimRetirement(gap) error = %v", err)
	}
	acknowledgeResolutionForRetirementTest(
		t, store, first, testTime.Add(7*time.Minute),
	)
	plan, err := store.PlanClaimRetirement(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}

	firstOnly := request
	firstOnly.ThroughSequence = 20
	firstPlan, err := store.PlanClaimRetirement(context.Background(), firstOnly)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.applyClaimRetirement(
		context.Background(), "operator-a", "retire first position",
		firstOnly, firstPlan.PlanDigest,
		claimRetirementOptions{now: func() time.Time { return testTime.Add(8 * time.Minute) }},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := store.applyClaimRetirement(
		context.Background(), "operator-a", "retire stale plan",
		request, plan.PlanDigest,
		claimRetirementOptions{now: func() time.Time { return testTime.Add(9 * time.Minute) }},
	); !errors.Is(err, ErrClaimRetirementConflict) {
		t.Fatalf("ApplyClaimRetirement(stale) error = %v", err)
	}

	fresh, err := store.PlanClaimRetirement(context.Background(), request)
	if err != nil || fresh.PreviousRetiredThroughSequence != 20 ||
		fresh.PreviousCheckpointID == "" || fresh.ClaimCount != 1 ||
		fresh.PlanDigest == plan.PlanDigest {
		t.Fatalf("PlanClaimRetirement(fresh) = %+v, err=%v", fresh, err)
	}
}

func TestClaimRetirementApplyRequiresExactAttributionAndCausalTime(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("8", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	claimRequest := claimRequestAtPosition(identity, testClaimA, 1, time.Minute)
	resolution := resolveUnassignedClaimForRetirementTest(
		t, store, claimRequest, testTime.Add(4*time.Minute),
	)
	acknowledgeResolutionForRetirementTest(
		t, store, resolution, testTime.Add(6*time.Minute),
	)
	request := ClaimRetirementRequest{
		StreamID: identity.StreamID, AssignmentEpoch: identity.AssignmentEpoch,
		ThroughSequence: 1,
	}
	plan, err := store.PlanClaimRetirement(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.applyClaimRetirement(
		context.Background(), "operator-a", "retire causally ordered claim",
		request, plan.PlanDigest,
		claimRetirementOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	); !errors.Is(err, ErrClaimRetirementConflict) {
		t.Fatalf("ApplyClaimRetirement(before acknowledgement) error = %v", err)
	}
	diagnostics, err := store.Diagnostics(context.Background())
	if err != nil || diagnostics.ClaimRetirementCheckpointCount != 0 ||
		diagnostics.RetiredClaimPositionCount != 0 {
		t.Fatalf("Diagnostics() after rejected retirement = %+v, err=%v", diagnostics, err)
	}
	committed, err := store.applyClaimRetirement(
		context.Background(), "operator-a", "retire causally ordered claim",
		request, plan.PlanDigest,
		claimRetirementOptions{now: func() time.Time { return testTime.Add(7 * time.Minute) }},
	)
	if err != nil || !committed.Created {
		t.Fatalf("ApplyClaimRetirement() = %+v, err=%v", committed, err)
	}
	for _, test := range []struct {
		name   string
		actor  string
		reason string
	}{
		{name: "actor", actor: "operator-b", reason: "retire causally ordered claim"},
		{name: "reason", actor: "operator-a", reason: "different reviewed intent"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := store.ApplyClaimRetirement(
				context.Background(), test.actor, test.reason,
				request, plan.PlanDigest,
			); !errors.Is(err, ErrClaimRetirementConflict) {
				t.Fatalf("ApplyClaimRetirement(conflicting retry) error = %v", err)
			}
		})
	}
}

func TestClaimRetirementRejectsClockBeforeRestoredEpoch(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("f", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	claim := claimRequestAtPosition(identity, testClaimA, 1, time.Minute)
	resolution := resolveUnassignedClaimForRetirementTest(
		t, store, claim, testTime.Add(4*time.Minute),
	)
	acknowledgeResolutionForRetirementTest(t, store, resolution, testTime.Add(5*time.Minute))
	createReconciliationGateAt(t, store, "7777777777777777", testTime.Add(10*time.Minute))
	request := ClaimRetirementRequest{
		StreamID: identity.StreamID, AssignmentEpoch: identity.AssignmentEpoch,
		ThroughSequence: 1,
	}
	plan, err := store.PlanClaimRetirement(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.applyClaimRetirement(
		context.Background(), "operator-a", "retire historical claim",
		request, plan.PlanDigest,
		claimRetirementOptions{now: func() time.Time { return testTime.Add(9 * time.Minute) }},
	); !errors.Is(err, ErrClaimRetirementConflict) {
		t.Fatalf("ApplyClaimRetirement(before epoch activation) error = %v", err)
	}
	if _, err := store.applyClaimRetirement(
		context.Background(), "operator-a", "retire historical claim",
		request, plan.PlanDigest,
		claimRetirementOptions{now: func() time.Time { return testTime.Add(11 * time.Minute) }},
	); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func resolveUnassignedClaimForRetirementTest(
	t testing.TB,
	store *Store,
	request ClaimRequest,
	at time.Time,
) *AttemptClaimResolution {
	t.Helper()
	result, err := store.reconcileAttemptClaim(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return at }},
	)
	if err != nil || result.Resolution == nil || result.Assignment != nil || result.Retired != nil {
		t.Fatalf("ReconcileAttemptClaim() = %+v, err=%v", result, err)
	}
	return result.Resolution
}

func newRetiredClaimStoreForTest(t *testing.T) (*Store, ClaimRetirementCheckpoint) {
	t.Helper()
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("d", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	request := claimRequestAtPosition(identity, testClaimA, 1, time.Minute)
	resolution := resolveUnassignedClaimForRetirementTest(
		t, store, request, testTime.Add(4*time.Minute),
	)
	acknowledgeResolutionForRetirementTest(
		t, store, resolution, testTime.Add(5*time.Minute),
	)
	retirementRequest := ClaimRetirementRequest{
		StreamID: identity.StreamID, AssignmentEpoch: identity.AssignmentEpoch,
		ThroughSequence: 1,
	}
	plan, err := store.PlanClaimRetirement(context.Background(), retirementRequest)
	if err != nil {
		t.Fatal(err)
	}
	result, err := store.applyClaimRetirement(
		context.Background(), "operator-a", "retire test claim",
		retirementRequest, plan.PlanDigest,
		claimRetirementOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
	)
	if err != nil {
		t.Fatal(err)
	}
	return store, result.Checkpoint
}

func acknowledgeResolutionForRetirementTest(
	t testing.TB,
	store *Store,
	resolution *AttemptClaimResolution,
	at time.Time,
) ClaimOutcomeAcknowledgementReceipt {
	t.Helper()
	result, err := store.acknowledgeClaimOutcome(
		context.Background(), acknowledgementForResolution(t, resolution),
		attemptOptions{now: func() time.Time { return at }},
	)
	if err != nil || !result.Created {
		t.Fatalf("AcknowledgeClaimOutcome() = %+v, err=%v", result, err)
	}
	return result.Receipt
}

func assertClaimRetirementPlanRoundTrip(t testing.TB, plan ClaimRetirementPlan) {
	t.Helper()
	payload, err := plan.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseClaimRetirementPlan(payload)
	if err != nil || parsed != plan {
		t.Fatalf("ParseClaimRetirementPlan() = %+v, err=%v", parsed, err)
	}
}

func assertClaimRetirementCheckpointRoundTrip(
	t testing.TB,
	checkpoint ClaimRetirementCheckpoint,
) {
	t.Helper()
	payload, err := checkpoint.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseClaimRetirementCheckpoint(payload)
	if err != nil || parsed != checkpoint {
		t.Fatalf("ParseClaimRetirementCheckpoint() = %+v, err=%v", parsed, err)
	}
}

func assertRetiredClaimReceiptRoundTrip(t testing.TB, receipt RetiredClaimReceipt) {
	t.Helper()
	payload, err := receipt.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseRetiredClaimReceipt(payload)
	if err != nil || parsed != receipt {
		t.Fatalf("ParseRetiredClaimReceipt() = %+v, err=%v", parsed, err)
	}
}
