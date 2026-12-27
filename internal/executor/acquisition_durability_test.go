package executor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
)

func TestAcquisitionProcessLossAtCommitBoundaries(t *testing.T) {
	const helper = "PGDRILL_TEST_ACQUISITION_OPERATION"
	if operation := os.Getenv(helper); operation != "" {
		journal, err := OpenExisting(context.Background(), os.Getenv("PGDRILL_TEST_ACQUISITION_ROOT"), Config{ExecutorID: "executor-1"})
		if err != nil {
			t.Fatal(err)
		}
		fault := operationOptions{fault: func(stage string) {
			if stage == os.Getenv("PGDRILL_TEST_ACQUISITION_STAGE") {
				if stage == "before-commit" {
					os.Exit(51)
				}
				os.Exit(52)
			}
		}}
		if operation == "prepare" {
			first, found, err := journal.Assignment(context.Background(), os.Getenv("PGDRILL_TEST_ACQUISITION_FIRST"))
			if err != nil || !found {
				t.Fatalf("prior assignment: %v", err)
			}
			reconcileAcquisitionFixture(t, journal, first)
			_, err = journal.prepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute, fault)
			if err != nil {
				t.Fatal(err)
			}
		} else {
			payload, err := os.ReadFile(os.Getenv("PGDRILL_TEST_ACQUISITION_SNAPSHOT"))
			if err != nil {
				t.Fatal(err)
			}
			snapshot, err := attemptdispatch.ParseAssignmentSnapshot(payload)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := journal.admitClaimedAssignment(context.Background(), snapshot, fault); err != nil {
				t.Fatal(err)
			}
		}
		t.Fatal("commit boundary was not reached")
	}
	for _, operation := range []string{"prepare", "admit"} {
		for _, stage := range []string{"before-commit", "after-commit"} {
			t.Run(operation+"/"+stage, func(t *testing.T) {
				journal, first, _ := acquisitionFixture(t)
				root := journal.root
				snapshotPath := ""
				if operation == "admit" {
					prepared, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute)
					if err != nil {
						t.Fatal(err)
					}
					_, _, snapshot := controllerAssignmentFixtureForIDs(t, "attempt-bbbbbbbbbbbbbbbbbbbbbbbb", prepared.Claim.ClaimID, prepared.Claim)
					snapshotPath = filepath.Join(t.TempDir(), "assignment.json")
					if err := os.WriteFile(snapshotPath, snapshot.CanonicalJSON(), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := journal.Close(); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAcquisitionProcessLossAtCommitBoundaries$")
				command.Env = append(os.Environ(), helper+"="+operation,
					"PGDRILL_TEST_ACQUISITION_ROOT="+root, "PGDRILL_TEST_ACQUISITION_STAGE="+stage,
					"PGDRILL_TEST_ACQUISITION_FIRST="+first.ClaimID, "PGDRILL_TEST_ACQUISITION_SNAPSHOT="+snapshotPath)
				output, err := command.CombinedOutput()
				var exited *exec.ExitError
				want := 51
				if stage == "after-commit" {
					want = 52
				}
				if !errors.As(err, &exited) || exited.ExitCode() != want {
					t.Fatalf("child did not reach boundary: %v\n%s", err, output)
				}
				reopened, err := OpenExisting(context.Background(), root, Config{ExecutorID: "executor-1"})
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				diagnostics, err := reopened.Diagnostics(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				pending := (operation == "prepare" && stage == "after-commit") || (operation == "admit" && stage == "before-commit")
				if (diagnostics.PendingAssignmentClaimCount == 1) != pending || (diagnostics.StartupPhase == string(StartupPhaseAcquiring)) != pending {
					t.Fatalf("non-atomic pending boundary: %+v", diagnostics)
				}
				assignments := int64(1)
				if operation == "admit" && stage == "after-commit" {
					assignments = 2
				}
				if diagnostics.AssignmentCount != assignments {
					t.Fatalf("non-atomic admission: %+v", diagnostics)
				}
				if err := reopened.Verify(context.Background()); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestAcquisitionBackupRestorePreservesPendingBoundary(t *testing.T) {
	ctx := context.Background()
	journal, _, _ := acquisitionFixture(t)
	prepared, err := journal.PrepareAssignmentClaim(ctx, testAssignmentEpochIdentity, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := journal.backup(ctx, filepath.Join(t.TempDir(), "backup"), deterministicExecutorBackupOptions())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(ctx, artifact.ManifestPath); err != nil {
		t.Fatal(err)
	}
	root := journal.root
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	inspection, err := Inspect(ctx, root, InspectionOptions{Limit: 10})
	if err != nil || inspection.Startup == nil || inspection.Startup.Phase != string(StartupPhaseAcquiring) {
		t.Fatalf("offline inspection: %+v err=%v", inspection, err)
	}
	if _, err := restore(ctx, root, Config{ExecutorID: "executor-1"}, artifact.ManifestPath, filepath.Join(t.TempDir(), "rollback"), deterministicExecutorRestoreOptions()); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenExisting(ctx, root, Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	pending, found, err := reopened.PendingAssignmentClaim(ctx)
	if err != nil || !found || pending != prepared.Claim {
		t.Fatalf("restored request changed: %+v err=%v", pending, err)
	}
	if err := reopened.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAcquisitionUpgradePreservesVersionTenAssignments(t *testing.T) {
	ctx := context.Background()
	_, _, snapshot := controllerAssignmentFixture(t)
	root := filepath.Join(t.TempDir(), "journal")
	createExecutorJournalAtSchema(t, root, snapshot, 10)
	if _, err := OpenExisting(ctx, root, Config{ExecutorID: "executor-1"}); !errors.Is(err, ErrJournalMigrationRequired) {
		t.Fatalf("implicit migration: %v", err)
	}
	artifact, err := upgrade(ctx, root, filepath.Join(t.TempDir(), "pre-upgrade"), deterministicExecutorUpgradeOptions())
	if err != nil || artifact.Manifest.SchemaVersion != 10 {
		t.Fatalf("upgrade: %+v err=%v", artifact.Manifest, err)
	}
	if _, err := VerifyBackup(ctx, artifact.ManifestPath); err != nil {
		t.Fatal(err)
	}
	journal, err := OpenExisting(ctx, root, Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	assignment, err := snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	retained, found, err := journal.Assignment(ctx, assignment.Proof.ClaimID)
	if err != nil || !found || retained.AssignmentDigest != snapshot.Digest() {
		t.Fatalf("old assignment lost: %+v err=%v", retained, err)
	}
	reconcileAcquisitionFixture(t, journal, retained)
	if _, err := journal.PrepareAssignmentClaim(ctx, testAssignmentEpochIdentity, 5*time.Minute); err != nil {
		t.Fatalf("migrated journal cannot acquire: %v", err)
	}
	if err := journal.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}
