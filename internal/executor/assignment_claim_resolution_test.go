package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/controllerstore"
)

func TestResolveAssignmentClaimCommitsControllerEvidence(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	controller, identity := newClaimResolutionController(t)
	prepared, err := journal.PrepareAssignmentClaim(context.Background(), identity, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	resolution := controllerClaimResolutionFixture(t, controller, prepared.Claim)

	resolved, err := journal.ResolveAssignmentClaim(context.Background(), resolution)
	if err != nil || !resolved.Created || resolved.Record.Claim != prepared.Claim ||
		resolved.Record.Resolution != resolution || resolved.Record.ResolvedAt.Before(resolution.ResolvedAt) {
		t.Fatalf("ResolveAssignmentClaim() = %+v, err=%v", resolved, err)
	}
	if _, found, err := journal.PendingAssignmentClaim(context.Background()); err != nil || found {
		t.Fatalf("PendingAssignmentClaim() found=%v, err=%v", found, err)
	}
	retry, err := journal.ResolveAssignmentClaim(context.Background(), resolution)
	if err != nil || retry.Created || retry.Record != resolved.Record {
		t.Fatalf("ResolveAssignmentClaim() retry = %+v, err=%v", retry, err)
	}
	diagnostics, err := journal.Diagnostics(context.Background())
	if err != nil || diagnostics.AssignmentClaimCount != 1 ||
		diagnostics.PendingAssignmentClaimCount != 0 ||
		diagnostics.ResolvedAssignmentClaimCount != 1 {
		t.Fatalf("resolved diagnostics = %+v, err=%v", diagnostics, err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}

	_, _, snapshot := controllerAssignmentFixtureForIDs(
		t,
		"attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		prepared.Claim.ClaimID,
		prepared.Claim,
	)
	if _, err := journal.AdmitClaimedAssignment(context.Background(), snapshot); !errors.Is(err, ErrAssignmentClaimConflict) {
		t.Fatalf("AdmitClaimedAssignment() after resolution error = %v", err)
	}
	if _, err := journal.AdmitAssignment(context.Background(), snapshot); !errors.Is(err, ErrAssignmentClaimConflict) {
		t.Fatalf("AdmitAssignment() after resolution error = %v", err)
	}
	next, err := journal.PrepareAssignmentClaim(context.Background(), identity, 4*time.Minute)
	if err != nil || !next.Created || next.Claim.ClaimID == prepared.Claim.ClaimID ||
		next.Claim.StreamID != prepared.Claim.StreamID || next.Claim.Sequence != prepared.Claim.Sequence+1 {
		t.Fatalf("next PrepareAssignmentClaim() = %+v, err=%v", next, err)
	}
}

func TestResolveAssignmentClaimRejectsMismatchedOrAssignedClaim(t *testing.T) {
	t.Run("mismatched holder", func(t *testing.T) {
		journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
		t.Cleanup(func() { _ = journal.Close() })
		controller, identity := newClaimResolutionController(t)
		prepared, err := journal.PrepareAssignmentClaim(context.Background(), identity, 5*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		mismatched := prepared.Claim
		mismatched.HolderID = "executor-2"
		resolution := controllerClaimResolutionFixture(t, controller, mismatched)
		if _, err := journal.ResolveAssignmentClaim(context.Background(), resolution); !errors.Is(err, ErrAssignmentClaimConflict) {
			t.Fatalf("ResolveAssignmentClaim() mismatch error = %v", err)
		}
	})

	t.Run("missing local claim", func(t *testing.T) {
		journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
		t.Cleanup(func() { _ = journal.Close() })
		controller, identity := newClaimResolutionController(t)
		prepared, err := journal.PrepareAssignmentClaim(context.Background(), identity, 5*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		missing := prepared.Claim
		missing.ClaimID = "claim-ffffffffffffffffffffffff"
		resolution := controllerClaimResolutionFixture(t, controller, missing)
		if _, err := journal.ResolveAssignmentClaim(context.Background(), resolution); !errors.Is(err, ErrAssignmentClaimNotFound) {
			t.Fatalf("ResolveAssignmentClaim() missing error = %v", err)
		}
	})

	t.Run("assigned claim", func(t *testing.T) {
		journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
		t.Cleanup(func() { _ = journal.Close() })
		controller, identity := newClaimResolutionController(t)
		prepared, err := journal.PrepareAssignmentClaim(context.Background(), identity, 5*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		_, _, snapshot := controllerAssignmentFixtureForIDs(
			t, "attempt-aaaaaaaaaaaaaaaaaaaaaaaa", prepared.Claim.ClaimID, prepared.Claim,
		)
		assignment, err := snapshot.Assignment()
		if err != nil {
			t.Fatal(err)
		}
		assignment.Controller = identity
		snapshot, err = attemptdispatch.SnapshotAssignment(assignment)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := journal.AdmitClaimedAssignment(context.Background(), snapshot); err != nil {
			t.Fatal(err)
		}
		resolution := controllerClaimResolutionFixture(t, controller, prepared.Claim)
		if _, err := journal.ResolveAssignmentClaim(context.Background(), resolution); !errors.Is(err, ErrAssignmentClaimConflict) {
			t.Fatalf("ResolveAssignmentClaim() after admission error = %v", err)
		}
	})
}

func TestAssignmentClaimResolutionMatchingRejectsProtocolGenerationDrift(t *testing.T) {
	baseClaim := AssignmentClaim{
		ClaimID:       "claim-aaaaaaaaaaaaaaaaaaaaaaaa",
		HolderID:      "executor-1",
		LeaseDuration: 5 * time.Minute,
	}
	baseResolution := controllerstore.AttemptClaimResolution{
		DatabaseID:    testAssignmentEpochIdentity.DatabaseID,
		ClaimID:       baseClaim.ClaimID,
		HolderID:      baseClaim.HolderID,
		LeaseDuration: baseClaim.LeaseDuration,
	}
	v1Claim := baseClaim
	v1Resolution := baseResolution
	v2Claim := baseClaim
	v2Claim.ControllerID = testAssignmentEpochIdentity.DatabaseID
	v2Claim.AssignmentEpoch = testAssignmentEpochIdentity.EpochID
	v2Resolution := baseResolution
	v2Resolution.ClaimEpoch = testAssignmentEpochIdentity.EpochID
	v2Resolution.ControllerEpoch = testAssignmentEpochIdentity.EpochID
	v3Claim := v2Claim
	v3Claim.StreamID = strings.Repeat("a", journalIdentityBytes*2)
	v3Claim.Sequence = 7
	v3Resolution := v2Resolution
	v3Resolution.StreamID = v3Claim.StreamID
	v3Resolution.ClaimSequence = v3Claim.Sequence

	for _, test := range []struct {
		name       string
		claim      AssignmentClaim
		resolution controllerstore.AttemptClaimResolution
		wantError  bool
	}{
		{name: "v1", claim: v1Claim, resolution: v1Resolution},
		{name: "v2", claim: v2Claim, resolution: v2Resolution},
		{name: "v3", claim: v3Claim, resolution: v3Resolution},
		{name: "v1 claim with v2 resolution", claim: v1Claim, resolution: v2Resolution, wantError: true},
		{name: "v2 claim with v3 resolution", claim: v2Claim, resolution: v3Resolution, wantError: true},
		{name: "v3 claim with v2 resolution", claim: v3Claim, resolution: v2Resolution, wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := matchAssignmentClaimResolution(test.claim, test.resolution)
			if test.wantError && !errors.Is(err, ErrAssignmentClaimConflict) {
				t.Fatalf("matchAssignmentClaimResolution() error = %v, want ErrAssignmentClaimConflict", err)
			}
			if !test.wantError && err != nil {
				t.Fatalf("matchAssignmentClaimResolution() error = %v", err)
			}
		})
	}
}

func TestResolveAssignmentClaimValidatesContextJournalAndReceipt(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	controller, identity := newClaimResolutionController(t)
	prepared, err := journal.PrepareAssignmentClaim(context.Background(), identity, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	resolution := controllerClaimResolutionFixture(t, controller, prepared.Claim)
	//lint:ignore SA1012 exercising the explicit nil-context contract
	if _, err := journal.ResolveAssignmentClaim(nil, resolution); err == nil {
		t.Fatal("ResolveAssignmentClaim(nil) error = nil")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := journal.ResolveAssignmentClaim(canceled, resolution); !errors.Is(err, context.Canceled) {
		t.Fatalf("ResolveAssignmentClaim(canceled) error = %v", err)
	}
	invalid := resolution
	invalid.ResolutionID = "invalid"
	if _, err := journal.ResolveAssignmentClaim(context.Background(), invalid); err == nil {
		t.Fatal("ResolveAssignmentClaim(invalid) error = nil")
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.ResolveAssignmentClaim(context.Background(), resolution); !errors.Is(err, ErrClosed) {
		t.Fatalf("ResolveAssignmentClaim(closed) error = %v", err)
	}
	var nilJournal *Journal
	if _, err := nilJournal.ResolveAssignmentClaim(context.Background(), resolution); !errors.Is(err, ErrClosed) {
		t.Fatalf("ResolveAssignmentClaim(nil journal) error = %v", err)
	}
}

func TestAssignmentClaimResolutionCorruptionIsDetected(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	controller, identity := newClaimResolutionController(t)
	prepared, err := journal.PrepareAssignmentClaim(context.Background(), identity, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	resolution := controllerClaimResolutionFixture(t, controller, prepared.Claim)
	if _, err := journal.ResolveAssignmentClaim(context.Background(), resolution); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.database.Exec(`
UPDATE executor_assignment_claims
SET resolution_sha256 = ?
WHERE claim_id = ?
`, hex.EncodeToString(make([]byte, sha256.Size)), prepared.Claim.ClaimID); err != nil {
		t.Fatal(err)
	}
	if err := journal.Verify(context.Background()); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Verify() error = %v, want ErrCorrupt", err)
	}
	if _, err := journal.ResolveAssignmentClaim(context.Background(), resolution); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("ResolveAssignmentClaim() corrupt error = %v", err)
	}
}

func TestJournalBackupRetainsAssignmentClaimResolution(t *testing.T) {
	parent := t.TempDir()
	journal := openAssignmentClaimJournal(t, filepath.Join(parent, "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	controller, identity := newClaimResolutionController(t)
	prepared, err := journal.PrepareAssignmentClaim(context.Background(), identity, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	resolution := controllerClaimResolutionFixture(t, controller, prepared.Claim)
	if _, err := journal.ResolveAssignmentClaim(context.Background(), resolution); err != nil {
		t.Fatal(err)
	}
	artifact, err := journal.backup(
		context.Background(),
		filepath.Join(parent, "backups"),
		deterministicExecutorBackupOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatal(err)
	}
	backup, err := openReadOnlyBackupDatabase(artifact.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close() //nolint:errcheck
	row, found, err := loadAssignmentClaimByID(context.Background(), backup, prepared.Claim.ClaimID)
	if err != nil || !found || row.resolution == nil || *row.resolution != resolution {
		t.Fatalf("backup resolution = %+v, found=%v, err=%v", row.resolution, found, err)
	}
}

func TestResolveAssignmentClaimSurvivesProcessLossAtCommitBoundaries(t *testing.T) {
	const helperEnvironment = "PGDRILL_EXECUTOR_CLAIM_RESOLUTION_HELPER"
	if os.Getenv(helperEnvironment) == "1" {
		runAssignmentClaimResolutionProcessLossHelper()
		return
	}

	for _, phase := range []string{startupPhaseUnresolved, string(StartupPhaseReady)} {
		t.Run(phase, func(t *testing.T) {
			for _, stage := range []string{"before-commit", "after-commit"} {
				t.Run(stage, func(t *testing.T) {
					root := filepath.Join(t.TempDir(), "executor")
					journal := openAssignmentClaimJournal(t, root)
					controller, identity := newClaimResolutionController(t)
					if phase == string(StartupPhaseReady) {
						session, err := journal.BeginStartupReconciliation(context.Background(), identity.DatabaseID)
						if err != nil {
							t.Fatal(err)
						}
						if _, err := journal.CommitStartupReconciliation(context.Background(), session, nil); err != nil {
							t.Fatal(err)
						}
					}
					prepared, err := journal.PrepareAssignmentClaim(context.Background(), identity, 5*time.Minute)
					if err != nil {
						t.Fatal(err)
					}
					resolution := controllerClaimResolutionFixture(t, controller, prepared.Claim)
					payload, err := resolution.CanonicalJSON()
					if err != nil {
						t.Fatal(err)
					}
					resolutionPath := filepath.Join(t.TempDir(), "claim-resolution.json")
					if err := os.WriteFile(resolutionPath, payload, 0o600); err != nil {
						t.Fatal(err)
					}
					if err := journal.Close(); err != nil {
						t.Fatal(err)
					}
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					command := exec.CommandContext(
						ctx,
						os.Args[0],
						"-test.run=^TestResolveAssignmentClaimSurvivesProcessLossAtCommitBoundaries$",
					)
					command.Env = append(os.Environ(),
						helperEnvironment+"=1",
						"PGDRILL_EXECUTOR_CLAIM_RESOLUTION_ROOT="+root,
						"PGDRILL_EXECUTOR_CLAIM_RESOLUTION_STAGE="+stage,
						"PGDRILL_EXECUTOR_CLAIM_RESOLUTION_PAYLOAD="+resolutionPath,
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

					journal, err = Open(context.Background(), root, Config{ExecutorID: "executor-1"})
					if err != nil {
						t.Fatal(err)
					}
					defer journal.Close() //nolint:errcheck
					diagnostics, err := journal.Diagnostics(context.Background())
					if err != nil {
						t.Fatal(err)
					}
					wantAcquiring := phase == string(StartupPhaseReady) && stage == "before-commit"
					if (diagnostics.StartupPhase == string(StartupPhaseAcquiring)) != wantAcquiring ||
						(diagnostics.PendingAssignmentClaimCount == 1) != (stage == "before-commit") {
						t.Fatalf("non-atomic resolution boundary: %+v", diagnostics)
					}
					retry, err := journal.ResolveAssignmentClaim(context.Background(), resolution)
					if err != nil || retry.Created != (stage == "before-commit") {
						t.Fatalf("ResolveAssignmentClaim() retry = %+v, err=%v", retry, err)
					}
					if err := journal.Verify(context.Background()); err != nil {
						t.Fatal(err)
					}
				})
			}
		})
	}
}

func runAssignmentClaimResolutionProcessLossHelper() {
	journal, err := Open(
		context.Background(),
		os.Getenv("PGDRILL_EXECUTOR_CLAIM_RESOLUTION_ROOT"),
		Config{ExecutorID: "executor-1"},
	)
	if err != nil {
		os.Exit(94)
	}
	payload, err := os.ReadFile(os.Getenv("PGDRILL_EXECUTOR_CLAIM_RESOLUTION_PAYLOAD"))
	if err != nil {
		os.Exit(95)
	}
	resolution, err := controllerstore.ParseAttemptClaimResolution(payload)
	if err != nil {
		os.Exit(96)
	}
	stage := os.Getenv("PGDRILL_EXECUTOR_CLAIM_RESOLUTION_STAGE")
	_, _ = journal.resolveAssignmentClaim(
		context.Background(),
		resolution,
		operationOptions{fault: func(observed string) {
			if observed != stage {
				return
			}
			if stage == "before-commit" {
				os.Exit(92)
			}
			os.Exit(93)
		}},
	)
	os.Exit(97)
}

func controllerClaimResolutionFixture(
	t testing.TB,
	store *controllerstore.Store,
	claim AssignmentClaim,
) controllerstore.AttemptClaimResolution {
	t.Helper()
	if _, err := store.EnrollClaimStream(
		context.Background(),
		"test-operator",
		"test executor enrollment",
		controllerstore.ClaimStreamIdentity{
			StreamID:        claim.StreamID,
			ExecutorID:      claim.HolderID,
			AssignmentEpoch: claim.AssignmentEpoch,
		},
	); err != nil {
		t.Fatal(err)
	}
	result, err := store.ReconcileAttemptClaim(context.Background(), controllerstore.ClaimRequest{
		ClaimID: claim.ClaimID, StreamID: claim.StreamID, Sequence: claim.Sequence,
		HolderID:        claim.HolderID,
		AssignmentEpoch: claim.AssignmentEpoch, LeaseDuration: claim.LeaseDuration,
	})
	if err != nil || result.Resolution == nil || result.Assignment != nil {
		t.Fatalf("ReconcileAttemptClaim() = %+v, err=%v", result, err)
	}
	return *result.Resolution
}

func newClaimResolutionController(
	t testing.TB,
) (*controllerstore.Store, controllerstore.AssignmentEpochIdentity) {
	t.Helper()
	store, err := controllerstore.Open(
		context.Background(), filepath.Join(t.TempDir(), "controller"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	epoch, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return store, epoch.Identity()
}
