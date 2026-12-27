package controllerstore

import (
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const claimOutcomeAcknowledgementCrashEnvironment = "PGDRILL_CLAIM_OUTCOME_ACKNOWLEDGEMENT_CRASH"

func TestClaimOutcomeAcknowledgementAssignmentIsExactAfterRevocation(t *testing.T) {
	store, admitted := newAttemptStore(t, "a")
	createAttemptAt(
		t, store, admitted.Run.RunID, testAttemptA, "target:a",
		testTime.Add(3*time.Minute),
	)
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("7", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	request := claimRequestAtPosition(identity, testClaimA, 41, time.Minute)
	claimed, err := store.claimNextAttempt(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	)
	if err != nil || claimed.Attempt.Lease == nil {
		t.Fatalf("ClaimNextAttempt() = %+v, err=%v", claimed, err)
	}
	acknowledgement := acknowledgementForLease(t, store, claimed.Attempt.Lease)
	if _, err := store.revokeClaimStream(
		context.Background(), "operator-a", "retire executor", identity,
		claimStreamOptionsAt(testTime.Add(5*time.Minute)),
	); err != nil {
		t.Fatal(err)
	}

	acceptedAt := testTime.Add(6 * time.Minute)
	accepted, err := store.acknowledgeClaimOutcome(
		context.Background(), acknowledgement,
		attemptOptions{now: func() time.Time { return acceptedAt }},
	)
	if err != nil || !accepted.Created ||
		accepted.Receipt.Acknowledgement != acknowledgement ||
		!accepted.Receipt.AcknowledgedAt.Equal(acceptedAt) {
		t.Fatalf("AcknowledgeClaimOutcome() = %+v, err=%v", accepted, err)
	}
	retry, err := store.acknowledgeClaimOutcome(
		context.Background(), acknowledgement,
		attemptOptions{now: func() time.Time { return acceptedAt.Add(time.Hour) }},
	)
	if err != nil || retry.Created || retry.Receipt != accepted.Receipt {
		t.Fatalf("AcknowledgeClaimOutcome(retry) = %+v, err=%v", retry, err)
	}
	assertClaimAcknowledgementPosition(t, store, identity, 41, 41)

	payload, err := acknowledgement.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseClaimOutcomeAcknowledgement(payload)
	if err != nil || parsed != acknowledgement {
		t.Fatalf("ParseClaimOutcomeAcknowledgement() = %+v, err=%v", parsed, err)
	}
	receiptPayload, err := accepted.Receipt.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	parsedReceipt, err := ParseClaimOutcomeAcknowledgementReceipt(receiptPayload)
	if err != nil || parsedReceipt != accepted.Receipt {
		t.Fatalf("ParseClaimOutcomeAcknowledgementReceipt() = %+v, err=%v", parsedReceipt, err)
	}

	diagnostics, err := store.Diagnostics(context.Background())
	if err != nil || diagnostics.ClaimAcknowledgementCount != 1 ||
		diagnostics.UnacknowledgedClaimOutcomeCount != 0 ||
		diagnostics.ClaimPositionsBeyondAcknowledgedPrefix != 0 {
		t.Fatalf("Diagnostics() = %+v, err=%v", diagnostics, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClaimOutcomeAcknowledgementAtMaximumStreamSequenceVerifies(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("f", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	request := claimRequestAtPosition(identity, testClaimA, math.MaxInt64, time.Minute)
	resolved, err := store.reconcileAttemptClaim(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
	)
	if err != nil || resolved.Resolution == nil {
		t.Fatalf("ReconcileAttemptClaim() = %+v, err=%v", resolved, err)
	}
	acknowledgement := acknowledgementForResolution(t, resolved.Resolution)
	if _, err := store.acknowledgeClaimOutcome(
		context.Background(), acknowledgement,
		attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	); err != nil {
		t.Fatal(err)
	}
	assertClaimAcknowledgementPosition(
		t, store, identity, math.MaxInt64, math.MaxInt64,
	)
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClaimOutcomeAcknowledgementResolutionAdvancesOnlyContiguousPrefix(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("8", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	firstRequest := claimRequestAtPosition(identity, testClaimA, 10, time.Minute)
	firstResult, err := store.reconcileAttemptClaim(
		context.Background(), firstRequest,
		attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
	)
	if err != nil || firstResult.Resolution == nil {
		t.Fatalf("ReconcileAttemptClaim(first) = %+v, err=%v", firstResult, err)
	}
	secondRequest := claimRequestAtPosition(identity, testClaimB, 11, time.Minute)
	secondResult, err := store.reconcileAttemptClaim(
		context.Background(), secondRequest,
		attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	)
	if err != nil || secondResult.Resolution == nil {
		t.Fatalf("ReconcileAttemptClaim(second) = %+v, err=%v", secondResult, err)
	}
	first := acknowledgementForResolution(t, firstResult.Resolution)
	second := acknowledgementForResolution(t, secondResult.Resolution)

	secondAccepted, err := store.acknowledgeClaimOutcome(
		context.Background(), second,
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	)
	if err != nil || !secondAccepted.Created {
		t.Fatalf("AcknowledgeClaimOutcome(second) = %+v, err=%v", secondAccepted, err)
	}
	assertClaimAcknowledgementPosition(t, store, identity, 10, 9)
	diagnostics, err := store.Diagnostics(context.Background())
	if err != nil || diagnostics.ClaimAcknowledgementCount != 1 ||
		diagnostics.UnacknowledgedClaimOutcomeCount != 1 ||
		diagnostics.ClaimPositionsBeyondAcknowledgedPrefix != 2 {
		t.Fatalf("Diagnostics(after gap) = %+v, err=%v", diagnostics, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() with retained acknowledgement gap error = %v", err)
	}

	firstAccepted, err := store.acknowledgeClaimOutcome(
		context.Background(), first,
		attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
	)
	if err != nil || !firstAccepted.Created {
		t.Fatalf("AcknowledgeClaimOutcome(first) = %+v, err=%v", firstAccepted, err)
	}
	assertClaimAcknowledgementPosition(t, store, identity, 10, 11)
	retry, err := store.acknowledgeClaimOutcome(
		context.Background(), second,
		attemptOptions{now: func() time.Time { return testTime.Add(7 * time.Minute) }},
	)
	if err != nil || retry.Created || retry.Receipt != secondAccepted.Receipt {
		t.Fatalf("AcknowledgeClaimOutcome(second retry) = %+v, err=%v", retry, err)
	}
	diagnostics, err = store.Diagnostics(context.Background())
	if err != nil || diagnostics.ClaimAcknowledgementCount != 2 ||
		diagnostics.UnacknowledgedClaimOutcomeCount != 0 ||
		diagnostics.ClaimPositionsBeyondAcknowledgedPrefix != 0 {
		t.Fatalf("Diagnostics(after closure) = %+v, err=%v", diagnostics, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClaimOutcomeAcknowledgementRejectsMissingAndConflictingInput(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("9", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	request := claimRequestAtPosition(identity, testClaimA, 1, time.Minute)
	resolved, err := store.reconcileAttemptClaim(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
	)
	if err != nil || resolved.Resolution == nil {
		t.Fatal(err)
	}
	valid := acknowledgementForResolution(t, resolved.Resolution)
	if _, err := store.acknowledgeClaimOutcome(
		context.Background(), valid,
		attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	); err != nil {
		t.Fatal(err)
	}

	conflict, err := NewClaimOutcomeAcknowledgement(
		valid.DatabaseID, valid.AssignmentEpoch, valid.StreamID,
		valid.ClaimSequence, valid.ClaimID, valid.HolderID,
		ClaimOutcomeAssignment, "sha256:"+strings.Repeat("a", 64),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.acknowledgeClaimOutcome(
		context.Background(), conflict,
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	); !errors.Is(err, ErrClaimOutcomeAcknowledgementConflict) {
		t.Fatalf("conflicting acknowledgement error = %v", err)
	}

	missing, err := NewClaimOutcomeAcknowledgement(
		valid.DatabaseID, valid.AssignmentEpoch, valid.StreamID,
		2, testClaimB, valid.HolderID,
		ClaimOutcomeResolution, "sha256:"+strings.Repeat("b", 64),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.acknowledgeClaimOutcome(
		context.Background(), missing,
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	); !errors.Is(err, ErrClaimOutcomeNotFound) {
		t.Fatalf("missing outcome acknowledgement error = %v", err)
	}

	wrongDatabase, err := NewClaimOutcomeAcknowledgement(
		strings.Repeat("f", 32), valid.AssignmentEpoch, valid.StreamID,
		valid.ClaimSequence, valid.ClaimID, valid.HolderID,
		valid.OutcomeKind, valid.OutcomeDigest,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.acknowledgeClaimOutcome(
		context.Background(), wrongDatabase,
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	); !errors.Is(err, ErrClaimOutcomeAcknowledgementConflict) {
		t.Fatalf("wrong database acknowledgement error = %v", err)
	}

	invalid := valid
	invalid.AcknowledgementID = strings.Repeat("0", 64)
	if _, err := store.AcknowledgeClaimOutcome(context.Background(), invalid); err == nil {
		t.Fatal("AcknowledgeClaimOutcome(invalid identity) error = nil")
	}
	var nilContext context.Context
	if _, err := store.acknowledgeClaimOutcome(
		nilContext, valid, attemptOptions{now: time.Now},
	); err == nil {
		t.Fatal("AcknowledgeClaimOutcome(nil context) error = nil")
	}
	if _, err := store.acknowledgeClaimOutcome(
		context.Background(), valid, attemptOptions{},
	); err == nil {
		t.Fatal("AcknowledgeClaimOutcome(nil clock) error = nil")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.acknowledgeClaimOutcome(
		canceled, valid, attemptOptions{now: time.Now},
	); !errors.Is(err, context.Canceled) {
		t.Fatalf("AcknowledgeClaimOutcome(canceled) error = %v", err)
	}
}

func TestClaimOutcomeAcknowledgementRejectsRegressedControllerTime(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("e", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	firstResult, err := store.reconcileAttemptClaim(
		context.Background(), claimRequestAtPosition(identity, testClaimA, 1, time.Minute),
		attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
	)
	if err != nil || firstResult.Resolution == nil {
		t.Fatalf("first ReconcileAttemptClaim() = %+v, err=%v", firstResult, err)
	}
	secondResult, err := store.reconcileAttemptClaim(
		context.Background(), claimRequestAtPosition(identity, testClaimB, 2, time.Minute),
		attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	)
	if err != nil || secondResult.Resolution == nil {
		t.Fatalf("second ReconcileAttemptClaim() = %+v, err=%v", secondResult, err)
	}
	if _, err := store.acknowledgeClaimOutcome(
		context.Background(), acknowledgementForResolution(t, secondResult.Resolution),
		attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := store.acknowledgeClaimOutcome(
		context.Background(), acknowledgementForResolution(t, firstResult.Resolution),
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	); err == nil || !strings.Contains(err.Error(), "time precedes durable state") {
		t.Fatalf("regressed acknowledgement time error = %v", err)
	}
	assertClaimAcknowledgementPosition(t, store, identity, 1, 0)
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClaimOutcomeAcknowledgementVerificationDetectsCorruption(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*testing.T, *Store, ClaimOutcomeAcknowledgementResult)
	}{
		{
			name: "outcome digest",
			mutate: func(t *testing.T, store *Store, _ ClaimOutcomeAcknowledgementResult) {
				if _, err := store.database.Exec(`
UPDATE controller_claim_outcome_acknowledgements
SET outcome_digest = ?
`, "sha256:"+strings.Repeat("f", 64)); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "missing watermark",
			mutate: func(t *testing.T, store *Store, _ ClaimOutcomeAcknowledgementResult) {
				if _, err := store.database.Exec(`DELETE FROM controller_claim_acknowledgement_positions`); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "wrong watermark head",
			mutate: func(t *testing.T, store *Store, accepted ClaimOutcomeAcknowledgementResult) {
				if _, err := store.database.Exec(`
UPDATE controller_claim_acknowledgement_positions
SET last_acknowledgement_id = ?
`, strings.Repeat("e", 64)); err == nil {
					t.Fatal("watermark accepted a missing acknowledgement reference")
				}
				if _, err := store.database.Exec(`
UPDATE controller_claim_outcome_acknowledgements
SET receipt_id = ?
WHERE acknowledgement_id = ?
`, strings.Repeat("e", 64), accepted.Receipt.Acknowledgement.AcknowledgementID); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "latest acknowledgement time",
			mutate: func(t *testing.T, store *Store, _ ClaimOutcomeAcknowledgementResult) {
				if _, err := store.database.Exec(`
UPDATE controller_claim_acknowledgement_positions
SET latest_acknowledged_at = ?
`, testTime.Add(24*time.Hour).Format(time.RFC3339Nano)); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store, _ := newAttemptStore(t, "a")
			identity := claimStreamIdentityForTest(
				t, store, strings.Repeat("a", databaseIdentityLen*2), "executor-a",
			)
			enrollClaimStreamForPositionTest(t, store, identity)
			resolved, err := store.reconcileAttemptClaim(
				context.Background(), claimRequestAtPosition(identity, testClaimA, 1, time.Minute),
				attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
			)
			if err != nil || resolved.Resolution == nil {
				t.Fatal(err)
			}
			accepted, err := store.acknowledgeClaimOutcome(
				context.Background(), acknowledgementForResolution(t, resolved.Resolution),
				attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
			)
			if err != nil {
				t.Fatal(err)
			}
			test.mutate(t, store, accepted)
			if err := store.Verify(context.Background()); !errors.Is(err, ErrClaimStreamCorrupt) {
				t.Fatalf("Verify() error = %v, want ErrClaimStreamCorrupt", err)
			}
		})
	}
}

func TestClaimOutcomeAcknowledgementSurvivesBackupAndRestore(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("b", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	firstResult, err := store.reconcileAttemptClaim(
		context.Background(), claimRequestAtPosition(identity, testClaimA, 1, time.Minute),
		attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
	)
	if err != nil || firstResult.Resolution == nil {
		t.Fatalf("first ReconcileAttemptClaim() = %+v, err=%v", firstResult, err)
	}
	first, err := store.acknowledgeClaimOutcome(
		context.Background(), acknowledgementForResolution(t, firstResult.Resolution),
		attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	)
	if err != nil {
		t.Fatal(err)
	}
	root := store.root
	parent := filepath.Dir(root)
	source, err := store.backup(
		context.Background(), filepath.Join(parent, "source"),
		deterministicBackupOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}

	secondResult, err := store.reconcileAttemptClaim(
		context.Background(), claimRequestAtPosition(identity, testClaimB, 2, time.Minute),
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	)
	if err != nil || secondResult.Resolution == nil {
		t.Fatalf("second ReconcileAttemptClaim() = %+v, err=%v", secondResult, err)
	}
	second, err := store.acknowledgeClaimOutcome(
		context.Background(), acknowledgementForResolution(t, secondResult.Resolution),
		attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	restored, err := restore(
		context.Background(), root, source.ManifestPath,
		filepath.Join(parent, "rollback"), deterministicRestoreOptions(),
	)
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	if _, err := VerifyBackup(context.Background(), restored.Rollback.ManifestPath); err != nil {
		t.Fatalf("rollback backup is invalid: %v", err)
	}
	store, err = open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck
	metadata, err := validateSchemaMetadata(context.Background(), store.database, currentSchema)
	if err != nil {
		t.Fatal(err)
	}
	retained, found, err := loadClaimOutcomeAcknowledgementByID(
		context.Background(), store.database, metadata.databaseID,
		first.Receipt.Acknowledgement.AcknowledgementID,
	)
	if err != nil || !found || retained != first.Receipt {
		t.Fatalf("restored first acknowledgement = %+v, found=%v, err=%v", retained, found, err)
	}
	if _, found, err := loadClaimOutcomeAcknowledgementByID(
		context.Background(), store.database, metadata.databaseID,
		second.Receipt.Acknowledgement.AcknowledgementID,
	); err != nil || found {
		t.Fatalf("omitted second acknowledgement found=%v, err=%v", found, err)
	}
	retry, err := store.AcknowledgeClaimOutcome(
		context.Background(), first.Receipt.Acknowledgement,
	)
	if err != nil || retry.Created || retry.Receipt != first.Receipt {
		t.Fatalf("restored exact retry = %+v, err=%v", retry, err)
	}
	if retry, err := store.AcknowledgeClaimOutcome(
		context.Background(), second.Receipt.Acknowledgement,
	); err != nil || retry.Unavailable == nil || retry.Unavailable.Acknowledgement != second.Receipt.Acknowledgement ||
		retry.Retired != nil || retry.Receipt != (ClaimOutcomeAcknowledgementReceipt{}) || retry.Created {
		t.Fatalf("outcome omitted by restore = %+v, err=%v", retry, err)
	}
	diagnostics, err := store.Diagnostics(context.Background())
	if err != nil || diagnostics.ClaimAcknowledgementCount != 1 ||
		diagnostics.UnacknowledgedClaimOutcomeCount != 0 ||
		diagnostics.ClaimPositionsBeyondAcknowledgedPrefix != 0 {
		t.Fatalf("restored diagnostics = %+v, err=%v", diagnostics, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeFromSchemaTenInitializesClaimAcknowledgementWatermark(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("c", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	resolved, err := store.reconcileAttemptClaim(
		context.Background(), claimRequestAtPosition(identity, testClaimA, 7, time.Minute),
		attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
	)
	if err != nil || resolved.Resolution == nil {
		t.Fatalf("ReconcileAttemptClaim() = %+v, err=%v", resolved, err)
	}
	root := store.root
	path := store.path
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	mutateDatabase(t, path, `
DROP TABLE controller_claim_retirement_positions;
DROP TABLE controller_claim_retirement_checkpoints;
DROP TABLE controller_claim_retirement_state;
DROP TABLE controller_claim_acknowledgement_positions;
DROP TABLE controller_claim_outcome_acknowledgements;
DELETE FROM controller_schema_migrations WHERE version >= 11;
UPDATE controller_metadata SET schema_version = 10 WHERE singleton = 1;
`)
	mutateDatabase(t, path, `PRAGMA user_version = 10`)

	artifact, err := upgrade(
		context.Background(), root, filepath.Join(filepath.Dir(root), "pre-upgrade"),
		deterministicUpgradeOptions(31),
	)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Manifest.SchemaVersion != 10 {
		t.Fatalf("pre-upgrade backup schema = %d, want 10", artifact.Manifest.SchemaVersion)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatal(err)
	}
	store, err = open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck
	assertClaimAcknowledgementPosition(t, store, identity, 7, 6)
	accepted, err := store.acknowledgeClaimOutcome(
		context.Background(), acknowledgementForResolution(t, resolved.Resolution),
		attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	)
	if err != nil || !accepted.Created {
		t.Fatalf("post-upgrade acknowledgement = %+v, err=%v", accepted, err)
	}
	assertClaimAcknowledgementPosition(t, store, identity, 7, 7)
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClaimOutcomeAcknowledgementSurvivesProcessLossAtCommitBoundary(t *testing.T) {
	if os.Getenv(claimOutcomeAcknowledgementCrashEnvironment) == "1" {
		runClaimOutcomeAcknowledgementProcessLossHelper()
		return
	}

	for _, stage := range []string{"before-commit", "after-commit"} {
		t.Run(stage, func(t *testing.T) {
			store, _ := newAttemptStore(t, "a")
			identity := claimStreamIdentityForTest(
				t, store, strings.Repeat("d", databaseIdentityLen*2), "executor-a",
			)
			enrollClaimStreamForPositionTest(t, store, identity)
			resolved, err := store.reconcileAttemptClaim(
				context.Background(), claimRequestAtPosition(identity, testClaimA, 1, time.Minute),
				attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
			)
			if err != nil || resolved.Resolution == nil {
				t.Fatalf("ReconcileAttemptClaim() = %+v, err=%v", resolved, err)
			}
			request := acknowledgementForResolution(t, resolved.Resolution)
			payload, err := request.CanonicalJSON()
			if err != nil {
				t.Fatal(err)
			}
			requestPath := filepath.Join(t.TempDir(), "claim-outcome-acknowledgement.json")
			if err := os.WriteFile(requestPath, payload, 0o600); err != nil {
				t.Fatal(err)
			}
			root := store.root
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			command := exec.Command(
				os.Args[0],
				"-test.run=^TestClaimOutcomeAcknowledgementSurvivesProcessLossAtCommitBoundary$",
			)
			command.Env = append(os.Environ(),
				claimOutcomeAcknowledgementCrashEnvironment+"=1",
				"PGDRILL_CLAIM_OUTCOME_ACKNOWLEDGEMENT_ROOT="+root,
				"PGDRILL_CLAIM_OUTCOME_ACKNOWLEDGEMENT_STAGE="+stage,
				"PGDRILL_CLAIM_OUTCOME_ACKNOWLEDGEMENT_REQUEST="+requestPath,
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
			retry, err := store.AcknowledgeClaimOutcome(context.Background(), request)
			if err != nil || retry.Created != (stage == "before-commit") {
				t.Fatalf("AcknowledgeClaimOutcome() retry = %+v, err=%v", retry, err)
			}
			assertClaimAcknowledgementPosition(t, store, identity, 1, 1)
			if err := store.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func runClaimOutcomeAcknowledgementProcessLossHelper() {
	store, err := Open(
		context.Background(), os.Getenv("PGDRILL_CLAIM_OUTCOME_ACKNOWLEDGEMENT_ROOT"),
	)
	if err != nil {
		os.Exit(94)
	}
	payload, err := os.ReadFile(os.Getenv("PGDRILL_CLAIM_OUTCOME_ACKNOWLEDGEMENT_REQUEST"))
	if err != nil {
		os.Exit(95)
	}
	request, err := ParseClaimOutcomeAcknowledgement(payload)
	if err != nil {
		os.Exit(96)
	}
	stage := os.Getenv("PGDRILL_CLAIM_OUTCOME_ACKNOWLEDGEMENT_STAGE")
	_, _ = store.acknowledgeClaimOutcome(
		context.Background(), request,
		attemptOptions{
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

func acknowledgementForLease(
	t testing.TB,
	store *Store,
	lease *AttemptLease,
) ClaimOutcomeAcknowledgement {
	t.Helper()
	diagnostics, err := store.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	acknowledgement, err := NewClaimOutcomeAcknowledgement(
		diagnostics.DatabaseID, lease.AssignmentEpoch, lease.StreamID,
		lease.ClaimSequence, lease.ClaimID, lease.HolderID,
		ClaimOutcomeAssignment, "sha256:"+lease.LeaseID,
	)
	if err != nil {
		t.Fatal(err)
	}
	return acknowledgement
}

func acknowledgementForResolution(
	t testing.TB,
	resolution *AttemptClaimResolution,
) ClaimOutcomeAcknowledgement {
	t.Helper()
	acknowledgement, err := NewClaimOutcomeAcknowledgement(
		resolution.DatabaseID, resolution.ClaimEpoch, resolution.StreamID,
		resolution.ClaimSequence, resolution.ClaimID, resolution.HolderID,
		ClaimOutcomeResolution, "sha256:"+resolution.ResolutionID,
	)
	if err != nil {
		t.Fatal(err)
	}
	return acknowledgement
}

func assertClaimAcknowledgementPosition(
	t testing.TB,
	store *Store,
	identity ClaimStreamIdentity,
	wantBaseline int64,
	wantAcknowledgedThrough int64,
) {
	t.Helper()
	position, err := loadClaimAcknowledgementPosition(
		context.Background(), store.database, identity.StreamID, identity.AssignmentEpoch,
	)
	if err != nil {
		t.Fatal(err)
	}
	if position.baseline != wantBaseline ||
		position.acknowledgedThrough != wantAcknowledgedThrough {
		t.Fatalf(
			"claim acknowledgement position = %+v, want baseline=%d through=%d",
			position,
			wantBaseline,
			wantAcknowledgedThrough,
		)
	}
}
