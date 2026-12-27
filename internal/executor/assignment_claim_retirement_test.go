package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/controllerstore"
)

const assignmentClaimRetirementCrashEnvironment = "PGDRILL_EXECUTOR_CLAIM_RETIREMENT_CRASH"

func TestRetireAssignmentClaimCommitsControllerEvidence(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	controller, identity := newClaimResolutionController(t)
	prepared, err := journal.PrepareAssignmentClaim(context.Background(), identity, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	resolution, retirement := controllerClaimRetirementFixture(t, controller, prepared.Claim)

	retired, err := journal.RetireAssignmentClaim(context.Background(), retirement)
	if err != nil || !retired.Created || retired.Record.Claim != prepared.Claim ||
		retired.Record.Retirement != retirement ||
		retired.Record.ResolvedAt.Before(retirement.RetiredAt) {
		t.Fatalf("RetireAssignmentClaim() = %+v, err=%v", retired, err)
	}
	if _, found, err := journal.PendingAssignmentClaim(context.Background()); err != nil || found {
		t.Fatalf("PendingAssignmentClaim() found=%v, err=%v", found, err)
	}
	retry, err := journal.RetireAssignmentClaim(context.Background(), retirement)
	if err != nil || retry.Created || retry.Record != retired.Record {
		t.Fatalf("RetireAssignmentClaim(retry) = %+v, err=%v", retry, err)
	}
	if _, err := journal.ResolveAssignmentClaim(context.Background(), resolution); !errors.Is(err, ErrAssignmentClaimConflict) {
		t.Fatalf("ResolveAssignmentClaim() after retirement error = %v", err)
	}
	if _, err := journal.PrepareClaimOutcomeAcknowledgement(
		context.Background(), prepared.Claim.ClaimID,
	); !errors.Is(err, ErrClaimOutcomeAcknowledgementUnavailable) {
		t.Fatalf("PrepareClaimOutcomeAcknowledgement(retired) error = %v", err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	diagnostics, err := journal.Diagnostics(context.Background())
	if err != nil || diagnostics.ResolvedAssignmentClaimCount != 0 ||
		diagnostics.RetiredAssignmentClaimCount != 1 {
		t.Fatalf("Diagnostics() = %+v, err=%v", diagnostics, err)
	}

	next, err := journal.PrepareAssignmentClaim(context.Background(), identity, 4*time.Minute)
	if err != nil || !next.Created || next.Claim.Sequence != prepared.Claim.Sequence+1 {
		t.Fatalf("next PrepareAssignmentClaim() = %+v, err=%v", next, err)
	}
}

func TestRetireAssignmentClaimRejectsResolvedAndMismatchedClaims(t *testing.T) {
	t.Run("already resolved", func(t *testing.T) {
		journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
		t.Cleanup(func() { _ = journal.Close() })
		controller, identity := newClaimResolutionController(t)
		prepared, err := journal.PrepareAssignmentClaim(context.Background(), identity, 5*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		resolution, retirement := controllerClaimRetirementFixture(t, controller, prepared.Claim)
		if _, err := journal.ResolveAssignmentClaim(context.Background(), resolution); err != nil {
			t.Fatal(err)
		}
		if _, err := journal.RetireAssignmentClaim(context.Background(), retirement); !errors.Is(err, ErrAssignmentClaimConflict) {
			t.Fatalf("RetireAssignmentClaim() error = %v", err)
		}
	})

	t.Run("mismatched request", func(t *testing.T) {
		journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
		t.Cleanup(func() { _ = journal.Close() })
		controller, identity := newClaimResolutionController(t)
		prepared, err := journal.PrepareAssignmentClaim(context.Background(), identity, 5*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		mismatched := prepared.Claim
		mismatched.HolderID = "executor-2"
		_, retirement := controllerClaimRetirementFixture(t, controller, mismatched)
		if _, err := journal.RetireAssignmentClaim(context.Background(), retirement); !errors.Is(err, ErrAssignmentClaimConflict) {
			t.Fatalf("RetireAssignmentClaim() error = %v", err)
		}
	})
}

func TestRetireAssignmentClaimValidatesContextJournalAndReceipt(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	controller, identity := newClaimResolutionController(t)
	prepared, err := journal.PrepareAssignmentClaim(context.Background(), identity, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, retirement := controllerClaimRetirementFixture(t, controller, prepared.Claim)
	//lint:ignore SA1012 exercising the explicit nil-context contract
	if _, err := journal.RetireAssignmentClaim(nil, retirement); err == nil {
		t.Fatal("RetireAssignmentClaim(nil) error = nil")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := journal.RetireAssignmentClaim(canceled, retirement); !errors.Is(err, context.Canceled) {
		t.Fatalf("RetireAssignmentClaim(canceled) error = %v", err)
	}
	invalid := retirement
	invalid.ReceiptID = ""
	if _, err := journal.RetireAssignmentClaim(context.Background(), invalid); err == nil {
		t.Fatal("RetireAssignmentClaim(invalid) error = nil")
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.RetireAssignmentClaim(context.Background(), retirement); !errors.Is(err, ErrClosed) {
		t.Fatalf("RetireAssignmentClaim(closed) error = %v", err)
	}
	var nilJournal *Journal
	if _, err := nilJournal.RetireAssignmentClaim(context.Background(), retirement); !errors.Is(err, ErrClosed) {
		t.Fatalf("RetireAssignmentClaim(nil journal) error = %v", err)
	}
}

func TestJournalBackupAndRestoreRetainAssignmentClaimRetirement(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "executor")
	journal := openAssignmentClaimJournal(t, root)
	t.Cleanup(func() { _ = journal.Close() })
	controller, identity := newClaimResolutionController(t)
	prepared, err := journal.PrepareAssignmentClaim(context.Background(), identity, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, retirement := controllerClaimRetirementFixture(t, controller, prepared.Claim)
	if _, err := journal.RetireAssignmentClaim(context.Background(), retirement); err != nil {
		t.Fatal(err)
	}
	artifact, err := journal.backup(
		context.Background(), filepath.Join(parent, "backups"),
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
	row, found, err := loadAssignmentClaimByID(
		context.Background(), backup, prepared.Claim.ClaimID,
	)
	if err != nil || !found || row.retirement == nil ||
		*row.retirement != retirement || row.resolution != nil {
		t.Fatalf("backup retirement = %+v, found=%v, err=%v", row.retirement, found, err)
	}
	next, err := journal.PrepareAssignmentClaim(context.Background(), identity, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	restored, err := restore(
		context.Background(), root, Config{ExecutorID: "executor-1"},
		artifact.ManifestPath, filepath.Join(parent, "rollback"),
		deterministicExecutorRestoreOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(context.Background(), restored.Rollback.ManifestPath); err != nil {
		t.Fatal(err)
	}
	journal, err = Open(context.Background(), root, Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatal(err)
	}
	retry, err := journal.RetireAssignmentClaim(context.Background(), retirement)
	if err != nil || retry.Created || retry.Record.Retirement != retirement {
		t.Fatalf("restored retirement = %+v, err=%v", retry, err)
	}
	if _, err := journal.PrepareClaimOutcomeAcknowledgement(
		context.Background(), prepared.Claim.ClaimID,
	); !errors.Is(err, ErrClaimOutcomeAcknowledgementUnavailable) {
		t.Fatalf("restored retirement acknowledgement error = %v", err)
	}
	continued, err := journal.PrepareAssignmentClaim(context.Background(), identity, 5*time.Minute)
	if err != nil || !continued.Created || continued.Claim.Sequence != next.Claim.Sequence+1 {
		t.Fatalf("claim after restore = %+v, err=%v", continued, err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeHistoricalSchemasPreservesClaimAcknowledgements(t *testing.T) {
	for _, schema := range []int{7, 8, 9} {
		for _, name := range []string{"pending", "accepted", "retired"} {
			if name == "retired" && schema < 9 {
				continue
			}
			t.Run(fmt.Sprintf("schema-%d/%s", schema, name), func(t *testing.T) {
				parent := t.TempDir()
				source := filepath.Join(parent, "source")
				journal, controller, claim, resolution := newResolvedClaimOutcomeFixtureAt(t, source)
				t.Cleanup(func() { _ = journal.Close() })
				prepared, err := journal.PrepareClaimOutcomeAcknowledgement(context.Background(), claim.ClaimID)
				if err != nil {
					t.Fatal(err)
				}
				want := prepared.Acknowledgement
				if name == "accepted" {
					want = acknowledgeResolvedClaimOutcome(t, journal, controller, claim)
				} else if name == "retired" {
					_, retirement := acknowledgeAndRetireForJournalTest(t, controller, want.Request)
					result, err := journal.RetireClaimOutcomeAcknowledgement(context.Background(), retirement)
					if err != nil {
						t.Fatal(err)
					}
					want = result.Acknowledgement
				}
				pending, err := journal.PrepareAssignmentClaim(
					context.Background(), controllerIdentity(t, controller), 5*time.Minute,
				)
				if err != nil {
					t.Fatal(err)
				}
				if err := journal.Close(); err != nil {
					t.Fatal(err)
				}

				root := filepath.Join(parent, "historical")
				metadata := createEmptyExecutorJournalAtSchema(t, root, schema)
				if metadata.journalID != claim.StreamID {
					t.Fatal("fixture journals have different identities")
				}
				database, err := openDatabase(filepath.Join(root, journalFileName))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = database.Close() })
				if _, err := database.Exec(`ATTACH DATABASE ? AS source`, filepath.Join(source, journalFileName)); err != nil {
					t.Fatal(err)
				}
				// Use historical DDL with real protocol payloads and child rows.
				for _, table := range []string{
					"executor_startup_state", "executor_claim_stream_state", "executor_assignment_claims",
					"executor_claim_outcome_acknowledgements",
				} {
					if _, err := database.Exec("DELETE FROM main." + table); err != nil {
						t.Fatal(err)
					}
					columns := "*"
					if table == "executor_claim_outcome_acknowledgements" && schema < 9 {
						columns = "claim_id, acknowledgement_id, request_payload, request_sha256, prepared_at, receipt_id, receipt_payload, receipt_sha256, acknowledged_at"
					}
					if _, err := database.Exec("INSERT INTO main." + table + " SELECT " + columns + " FROM source." + table); err != nil {
						t.Fatal(err)
					}
				}
				if err := database.Close(); err != nil {
					t.Fatal(err)
				}
				if _, err := Open(context.Background(), root, Config{ExecutorID: "executor-1"}); !errors.Is(err, ErrJournalMigrationRequired) {
					t.Fatalf("Open(historical schema) error = %v", err)
				}
				backup, err := upgrade(
					context.Background(), root, filepath.Join(parent, "pre-upgrade"),
					deterministicExecutorUpgradeOptions(),
				)
				if err != nil {
					t.Fatal(err)
				}
				if backup.Manifest.SchemaVersion != schema {
					t.Fatalf("pre-upgrade schema = %d, want %d", backup.Manifest.SchemaVersion, schema)
				}
				if _, err := VerifyBackup(context.Background(), backup.ManifestPath); err != nil {
					t.Fatal(err)
				}
				journal, err = Open(context.Background(), root, Config{ExecutorID: "executor-1"})
				if err != nil {
					t.Fatal(err)
				}
				retry, err := journal.PrepareClaimOutcomeAcknowledgement(context.Background(), claim.ClaimID)
				if err != nil || retry.Created || !claimOutcomeAcknowledgementsEqual(retry.Acknowledgement, want) {
					t.Fatalf("migrated acknowledgement = %+v, err=%v", retry, err)
				}
				resolved, err := journal.ResolveAssignmentClaim(context.Background(), resolution)
				if err != nil || resolved.Created || resolved.Record.Claim != claim {
					t.Fatalf("migrated resolution = %+v, err=%v", resolved, err)
				}
				retained, found, err := journal.PendingAssignmentClaim(context.Background())
				if err != nil || !found || retained != pending.Claim {
					t.Fatalf("migrated pending claim = %+v, found=%v, err=%v", retained, found, err)
				}
				if err := journal.Verify(context.Background()); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestRetireAssignmentClaimSurvivesProcessLossAtCommitBoundaries(t *testing.T) {
	if os.Getenv(assignmentClaimRetirementCrashEnvironment) == "1" {
		runAssignmentClaimRetirementProcessLossHelper()
		return
	}
	for _, stage := range []string{"before-commit", "after-commit"} {
		t.Run(stage, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "executor")
			journal := openAssignmentClaimJournal(t, root)
			controller, identity := newClaimResolutionController(t)
			prepared, err := journal.PrepareAssignmentClaim(
				context.Background(), identity, 5*time.Minute,
			)
			if err != nil {
				t.Fatal(err)
			}
			_, retirement := controllerClaimRetirementFixture(t, controller, prepared.Claim)
			payload, err := retirement.CanonicalJSON()
			if err != nil {
				t.Fatal(err)
			}
			retirementPath := filepath.Join(t.TempDir(), "claim-retirement.json")
			if err := os.WriteFile(retirementPath, payload, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := journal.Close(); err != nil {
				t.Fatal(err)
			}
			command := exec.Command(
				os.Args[0],
				"-test.run=^TestRetireAssignmentClaimSurvivesProcessLossAtCommitBoundaries$",
			)
			command.Env = append(os.Environ(),
				assignmentClaimRetirementCrashEnvironment+"=1",
				"PGDRILL_EXECUTOR_CLAIM_RETIREMENT_ROOT="+root,
				"PGDRILL_EXECUTOR_CLAIM_RETIREMENT_STAGE="+stage,
				"PGDRILL_EXECUTOR_CLAIM_RETIREMENT_PAYLOAD="+retirementPath,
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
			retry, err := journal.RetireAssignmentClaim(context.Background(), retirement)
			if err != nil || retry.Created != (stage == "before-commit") {
				t.Fatalf("RetireAssignmentClaim(retry) = %+v, err=%v", retry, err)
			}
			if err := journal.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func runAssignmentClaimRetirementProcessLossHelper() {
	journal, err := Open(
		context.Background(), os.Getenv("PGDRILL_EXECUTOR_CLAIM_RETIREMENT_ROOT"),
		Config{ExecutorID: "executor-1"},
	)
	if err != nil {
		os.Exit(94)
	}
	payload, err := os.ReadFile(os.Getenv("PGDRILL_EXECUTOR_CLAIM_RETIREMENT_PAYLOAD"))
	if err != nil {
		os.Exit(95)
	}
	retirement, err := controllerstore.ParseRetiredClaimReceipt(payload)
	if err != nil {
		os.Exit(96)
	}
	stage := os.Getenv("PGDRILL_EXECUTOR_CLAIM_RETIREMENT_STAGE")
	_, _ = journal.retireAssignmentClaim(
		context.Background(), retirement,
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

func controllerClaimRetirementFixture(
	t testing.TB,
	store *controllerstore.Store,
	claim AssignmentClaim,
) (controllerstore.AttemptClaimResolution, controllerstore.RetiredClaimReceipt) {
	t.Helper()
	resolution := controllerClaimResolutionFixture(t, store, claim)
	acknowledgement, err := controllerstore.NewClaimOutcomeAcknowledgement(
		resolution.DatabaseID, resolution.ClaimEpoch, resolution.StreamID,
		resolution.ClaimSequence, resolution.ClaimID, resolution.HolderID,
		controllerstore.ClaimOutcomeResolution, "sha256:"+resolution.ResolutionID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcknowledgeClaimOutcome(context.Background(), acknowledgement); err != nil {
		t.Fatal(err)
	}
	request := controllerstore.ClaimRetirementRequest{
		StreamID: resolution.StreamID, AssignmentEpoch: resolution.ClaimEpoch,
		ThroughSequence: resolution.ClaimSequence,
	}
	plan, err := store.PlanClaimRetirement(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyClaimRetirement(
		context.Background(), "test-operator", "test acknowledged claim retirement",
		request, plan.PlanDigest,
	); err != nil {
		t.Fatal(err)
	}
	result, err := store.ReconcileAttemptClaim(context.Background(), controllerstore.ClaimRequest{
		ClaimID: claim.ClaimID, StreamID: claim.StreamID, Sequence: claim.Sequence,
		HolderID: claim.HolderID, AssignmentEpoch: claim.AssignmentEpoch,
		LeaseDuration: claim.LeaseDuration,
	})
	if err != nil || result.Retired == nil || result.Assignment != nil || result.Resolution != nil {
		t.Fatalf("ReconcileAttemptClaim(retired) = %+v, err=%v", result, err)
	}
	return resolution, *result.Retired
}
