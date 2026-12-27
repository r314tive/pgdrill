package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/controllerstore"
)

const claimOutcomeCrashEnvironment = "PGDRILL_EXECUTOR_CLAIM_OUTCOME_CRASH"

func TestClaimOutcomeAcknowledgementAssignmentRoundTrip(t *testing.T) {
	journal, controller, claim, lease := newAdmittedClaimOutcomeFixture(t)
	t.Cleanup(func() { _ = journal.Close() })

	prepared, err := journal.PrepareClaimOutcomeAcknowledgement(
		context.Background(), claim.ClaimID,
	)
	if err != nil || !prepared.Created {
		t.Fatalf("PrepareClaimOutcomeAcknowledgement() = %+v, err=%v", prepared, err)
	}
	request := prepared.Acknowledgement.Request
	if request.DatabaseID != claim.ControllerID ||
		request.AssignmentEpoch != claim.AssignmentEpoch ||
		request.StreamID != claim.StreamID || request.ClaimSequence != claim.Sequence ||
		request.ClaimID != claim.ClaimID || request.HolderID != claim.HolderID ||
		request.OutcomeKind != controllerstore.ClaimOutcomeAssignment ||
		request.OutcomeDigest != "sha256:"+lease.LeaseID ||
		prepared.Acknowledgement.Receipt != nil ||
		prepared.Acknowledgement.AcknowledgedAt != (time.Time{}) {
		t.Fatalf("prepared acknowledgement = %+v", prepared.Acknowledgement)
	}
	pending, found, err := journal.PendingClaimOutcomeAcknowledgement(
		context.Background(), claim.ClaimID,
	)
	if err != nil || !found ||
		!claimOutcomeAcknowledgementsEqual(pending, prepared.Acknowledgement) {
		t.Fatalf("PendingClaimOutcomeAcknowledgement() = %+v, found=%v, err=%v", pending, found, err)
	}

	accepted, err := controller.AcknowledgeClaimOutcome(context.Background(), request)
	if err != nil || !accepted.Created {
		t.Fatalf("controller AcknowledgeClaimOutcome() = %+v, err=%v", accepted, err)
	}
	acknowledged, err := journal.AcknowledgeClaimOutcome(
		context.Background(), accepted.Receipt,
	)
	if err != nil || !acknowledged.Created ||
		acknowledged.Acknowledgement.Receipt == nil ||
		*acknowledged.Acknowledgement.Receipt != accepted.Receipt ||
		acknowledged.Acknowledgement.AcknowledgedAt.Before(prepared.Acknowledgement.PreparedAt) {
		t.Fatalf("AcknowledgeClaimOutcome() = %+v, err=%v", acknowledged, err)
	}
	if _, found, err := journal.PendingClaimOutcomeAcknowledgement(
		context.Background(), claim.ClaimID,
	); err != nil || found {
		t.Fatalf("pending acknowledged outcome found=%v, err=%v", found, err)
	}

	prepareRetry, err := journal.PrepareClaimOutcomeAcknowledgement(
		context.Background(), claim.ClaimID,
	)
	if err != nil || prepareRetry.Created ||
		!claimOutcomeAcknowledgementsEqual(
			prepareRetry.Acknowledgement, acknowledged.Acknowledgement,
		) {
		t.Fatalf("PrepareClaimOutcomeAcknowledgement() retry = %+v, err=%v", prepareRetry, err)
	}
	acknowledgeRetry, err := journal.AcknowledgeClaimOutcome(
		context.Background(), accepted.Receipt,
	)
	if err != nil || acknowledgeRetry.Created ||
		!claimOutcomeAcknowledgementsEqual(
			acknowledgeRetry.Acknowledgement, acknowledged.Acknowledgement,
		) {
		t.Fatalf("AcknowledgeClaimOutcome() retry = %+v, err=%v", acknowledgeRetry, err)
	}
	diagnostics, err := journal.Diagnostics(context.Background())
	if err != nil || diagnostics.ClaimAcknowledgementCount != 1 ||
		diagnostics.PendingClaimAcknowledgements != 0 {
		t.Fatalf("Diagnostics() = %+v, err=%v", diagnostics, err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClaimOutcomeAcknowledgementResolutionRoundTrip(t *testing.T) {
	journal, controller, claim, resolution := newResolvedClaimOutcomeFixture(t)
	t.Cleanup(func() { _ = journal.Close() })

	prepared, err := journal.PrepareClaimOutcomeAcknowledgement(
		context.Background(), claim.ClaimID,
	)
	if err != nil || !prepared.Created ||
		prepared.Acknowledgement.Request.OutcomeKind != controllerstore.ClaimOutcomeResolution ||
		prepared.Acknowledgement.Request.OutcomeDigest != "sha256:"+resolution.ResolutionID {
		t.Fatalf("PrepareClaimOutcomeAcknowledgement() = %+v, err=%v", prepared, err)
	}
	accepted, err := controller.AcknowledgeClaimOutcome(
		context.Background(), prepared.Acknowledgement.Request,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AcknowledgeClaimOutcome(context.Background(), accepted.Receipt); err != nil {
		t.Fatal(err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClaimOutcomeAcknowledgementRejectsUnavailableAndConflictingInput(t *testing.T) {
	t.Run("pending outcome", func(t *testing.T) {
		journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
		t.Cleanup(func() { _ = journal.Close() })
		prepared, err := journal.PrepareAssignmentClaim(
			context.Background(), testAssignmentEpochIdentity, 5*time.Minute,
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := journal.PrepareClaimOutcomeAcknowledgement(
			context.Background(), prepared.Claim.ClaimID,
		); !errors.Is(err, ErrClaimOutcomeAcknowledgementUnavailable) {
			t.Fatalf("PrepareClaimOutcomeAcknowledgement() error = %v", err)
		}
	})

	t.Run("legacy outcome", func(t *testing.T) {
		journal, _, claim, _ := newResolvedClaimOutcomeFixture(t)
		t.Cleanup(func() { _ = journal.Close() })
		row, found, err := loadAssignmentClaimByID(
			context.Background(), journal.database, claim.ClaimID,
		)
		if err != nil || !found {
			t.Fatalf("loadAssignmentClaimByID() found=%v, err=%v", found, err)
		}
		row.protocol = 2
		row.StreamID = ""
		row.Sequence = 0
		if _, err := deriveClaimOutcomeAcknowledgement(
			context.Background(), journal.database, row,
		); !errors.Is(err, ErrClaimOutcomeAcknowledgementUnavailable) {
			t.Fatalf("derive legacy acknowledgement error = %v", err)
		}
	})

	t.Run("missing and invalid claim", func(t *testing.T) {
		journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
		t.Cleanup(func() { _ = journal.Close() })
		if _, err := journal.PrepareClaimOutcomeAcknowledgement(
			context.Background(), "claim-ffffffffffffffffffffffff",
		); !errors.Is(err, ErrAssignmentClaimNotFound) {
			t.Fatalf("missing claim error = %v", err)
		}
		if _, err := journal.PrepareClaimOutcomeAcknowledgement(
			context.Background(), "bad",
		); err == nil {
			t.Fatal("invalid claim id error = nil")
		}
	})

	t.Run("receipt conflict", func(t *testing.T) {
		journal, controller, claim, _ := newResolvedClaimOutcomeFixture(t)
		t.Cleanup(func() { _ = journal.Close() })
		prepared, err := journal.PrepareClaimOutcomeAcknowledgement(
			context.Background(), claim.ClaimID,
		)
		if err != nil {
			t.Fatal(err)
		}
		accepted, err := controller.AcknowledgeClaimOutcome(
			context.Background(), prepared.Acknowledgement.Request,
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := journal.AcknowledgeClaimOutcome(
			context.Background(), accepted.Receipt,
		); err != nil {
			t.Fatal(err)
		}
		conflict := claimOutcomeReceiptAt(
			t, accepted.Receipt.Acknowledgement,
			accepted.Receipt.AcknowledgedAt.Add(time.Second),
		)
		if _, err := journal.AcknowledgeClaimOutcome(
			context.Background(), conflict,
		); !errors.Is(err, ErrClaimOutcomeAcknowledgementConflict) {
			t.Fatalf("conflicting receipt error = %v", err)
		}
	})

	t.Run("receipt without prepared request", func(t *testing.T) {
		journal, controller, claim, _ := newResolvedClaimOutcomeFixture(t)
		t.Cleanup(func() { _ = journal.Close() })
		request, err := journal.PrepareClaimOutcomeAcknowledgement(
			context.Background(), claim.ClaimID,
		)
		if err != nil {
			t.Fatal(err)
		}
		accepted, err := controller.AcknowledgeClaimOutcome(
			context.Background(), request.Acknowledgement.Request,
		)
		if err != nil {
			t.Fatal(err)
		}
		empty := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "empty"))
		t.Cleanup(func() { _ = empty.Close() })
		if _, err := empty.AcknowledgeClaimOutcome(
			context.Background(), accepted.Receipt,
		); !errors.Is(err, ErrClaimOutcomeAcknowledgementNotFound) {
			t.Fatalf("receipt without request error = %v", err)
		}
	})

	t.Run("public input and closed journal", func(t *testing.T) {
		journal, controller, claim, _ := newResolvedClaimOutcomeFixture(t)
		prepared, err := journal.PrepareClaimOutcomeAcknowledgement(
			context.Background(), claim.ClaimID,
		)
		if err != nil {
			t.Fatal(err)
		}
		accepted, err := controller.AcknowledgeClaimOutcome(
			context.Background(), prepared.Acknowledgement.Request,
		)
		if err != nil {
			t.Fatal(err)
		}
		var nilContext context.Context
		if _, err := journal.PrepareClaimOutcomeAcknowledgement(nilContext, claim.ClaimID); err == nil {
			t.Fatal("PrepareClaimOutcomeAcknowledgement(nil) error = nil")
		}
		if _, _, err := journal.PendingClaimOutcomeAcknowledgement(nilContext, claim.ClaimID); err == nil {
			t.Fatal("PendingClaimOutcomeAcknowledgement(nil) error = nil")
		}
		if _, err := journal.AcknowledgeClaimOutcome(nilContext, accepted.Receipt); err == nil {
			t.Fatal("AcknowledgeClaimOutcome(nil) error = nil")
		}
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := journal.PrepareClaimOutcomeAcknowledgement(
			canceled, claim.ClaimID,
		); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled preparation error = %v", err)
		}
		if _, _, err := journal.PendingClaimOutcomeAcknowledgement(
			canceled, claim.ClaimID,
		); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled pending read error = %v", err)
		}
		if _, err := journal.AcknowledgeClaimOutcome(
			canceled, accepted.Receipt,
		); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled receipt error = %v", err)
		}
		if _, _, err := journal.PendingClaimOutcomeAcknowledgement(
			context.Background(), "bad",
		); err == nil {
			t.Fatal("PendingClaimOutcomeAcknowledgement(invalid claim) error = nil")
		}
		if err := journal.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := journal.PrepareClaimOutcomeAcknowledgement(
			context.Background(), claim.ClaimID,
		); !errors.Is(err, ErrClosed) {
			t.Fatalf("closed preparation error = %v", err)
		}
		if _, err := journal.AcknowledgeClaimOutcome(
			context.Background(), accepted.Receipt,
		); !errors.Is(err, ErrClosed) {
			t.Fatalf("closed receipt error = %v", err)
		}
		if _, _, err := journal.PendingClaimOutcomeAcknowledgement(
			context.Background(), claim.ClaimID,
		); !errors.Is(err, ErrClosed) {
			t.Fatalf("closed pending read error = %v", err)
		}
	})
}

func TestJournalBackupRetainsClaimOutcomeAcknowledgement(t *testing.T) {
	parent := t.TempDir()
	journal, controller, claim, _ := newResolvedClaimOutcomeFixtureAt(
		t, filepath.Join(parent, "executor"),
	)
	t.Cleanup(func() { _ = journal.Close() })
	prepared, err := journal.PrepareClaimOutcomeAcknowledgement(
		context.Background(), claim.ClaimID,
	)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := controller.AcknowledgeClaimOutcome(
		context.Background(), prepared.Acknowledgement.Request,
	)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := journal.AcknowledgeClaimOutcome(
		context.Background(), accepted.Receipt,
	)
	if err != nil {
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
	row, found, err := loadClaimOutcomeAcknowledgementByClaim(
		context.Background(), backup, claim.ClaimID,
	)
	if err != nil || !found || !claimOutcomeAcknowledgementsEqual(
		row.ClaimOutcomeAcknowledgement, committed.Acknowledgement,
	) {
		t.Fatalf("backup acknowledgement = %+v, found=%v, err=%v", row, found, err)
	}
}

func TestExecutorRestorePreservesOnlyAcknowledgementsPresentInSource(t *testing.T) {
	parent := t.TempDir()
	state := filepath.Join(parent, "executor")
	journal, controller, first, _ := newResolvedClaimOutcomeFixtureAt(t, state)
	firstRecord := acknowledgeResolvedClaimOutcome(t, journal, controller, first)
	source, err := journal.backup(
		context.Background(), filepath.Join(parent, "source"),
		deterministicExecutorBackupOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}

	secondPrepared, err := journal.PrepareAssignmentClaim(
		context.Background(), controllerIdentity(t, controller), 5*time.Minute,
	)
	if err != nil || secondPrepared.Claim.Sequence != first.Sequence+1 {
		t.Fatalf("second PrepareAssignmentClaim() = %+v, err=%v", secondPrepared, err)
	}
	secondResolution := controllerClaimResolutionFixture(
		t, controller, secondPrepared.Claim,
	)
	if _, err := journal.ResolveAssignmentClaim(
		context.Background(), secondResolution,
	); err != nil {
		t.Fatal(err)
	}
	acknowledgeResolvedClaimOutcome(t, journal, controller, secondPrepared.Claim)
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}

	result, err := restore(
		context.Background(), state, Config{ExecutorID: "executor-1"},
		source.ManifestPath, filepath.Join(parent, "rollback"),
		deterministicExecutorRestoreOptions(),
	)
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	if _, err := VerifyBackup(context.Background(), result.Rollback.ManifestPath); err != nil {
		t.Fatalf("rollback backup is invalid: %v", err)
	}

	journal, err = Open(context.Background(), state, Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	restored, err := journal.PrepareClaimOutcomeAcknowledgement(
		context.Background(), first.ClaimID,
	)
	if err != nil || restored.Created ||
		!claimOutcomeAcknowledgementsEqual(restored.Acknowledgement, firstRecord) {
		t.Fatalf("restored first acknowledgement = %+v, err=%v", restored, err)
	}
	if _, err := journal.PrepareClaimOutcomeAcknowledgement(
		context.Background(), secondPrepared.Claim.ClaimID,
	); !errors.Is(err, ErrAssignmentClaimNotFound) {
		t.Fatalf("omitted second acknowledgement error = %v", err)
	}
	diagnostics, err := journal.Diagnostics(context.Background())
	if err != nil || diagnostics.LastClaimSequence != secondPrepared.Claim.Sequence ||
		diagnostics.PreservedClaimSequence != secondPrepared.Claim.Sequence ||
		diagnostics.AssignmentClaimCount != 1 ||
		diagnostics.ClaimAcknowledgementCount != 1 ||
		diagnostics.PendingClaimAcknowledgements != 0 {
		t.Fatalf("restored diagnostics = %+v, err=%v", diagnostics, err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeSchemaSixAddsLazyClaimOutcomeAcknowledgement(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "executor")
	journal, _, claim, _ := newResolvedClaimOutcomeFixtureAt(t, root)
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := openDatabase(filepath.Join(root, journalFileName))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`DROP TABLE executor_claim_outcome_acknowledgements`,
		`DELETE FROM executor_schema_migrations WHERE version >= 7`,
		`UPDATE executor_metadata SET schema_version = 6 WHERE singleton = 1`,
		`PRAGMA user_version = 6`,
	} {
		if _, err := database.Exec(statement); err != nil {
			_ = database.Close()
			t.Fatal(err)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	artifact, err := upgrade(
		context.Background(), root, filepath.Join(parent, "pre-upgrade"),
		deterministicExecutorUpgradeOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Manifest.SchemaVersion != 6 {
		t.Fatalf("pre-upgrade backup schema = %d, want 6", artifact.Manifest.SchemaVersion)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatal(err)
	}
	journal, err = Open(context.Background(), root, Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	prepared, err := journal.PrepareClaimOutcomeAcknowledgement(
		context.Background(), claim.ClaimID,
	)
	if err != nil || !prepared.Created {
		t.Fatalf("lazy acknowledgement after upgrade = %+v, err=%v", prepared, err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClaimOutcomeAcknowledgementVerificationDetectsCorruption(t *testing.T) {
	tests := []struct {
		name        string
		acknowledge bool
		statement   string
		arguments   []any
	}{
		{
			name:      "request digest",
			statement: `UPDATE executor_claim_outcome_acknowledgements SET request_sha256 = ?`,
			arguments: []any{strings.Repeat("0", 64)},
		},
		{
			name:        "receipt digest",
			acknowledge: true,
			statement:   `UPDATE executor_claim_outcome_acknowledgements SET receipt_sha256 = ?`,
			arguments:   []any{strings.Repeat("0", 64)},
		},
		{
			name:      "preparation time",
			statement: `UPDATE executor_claim_outcome_acknowledgements SET prepared_at = ?`,
			arguments: []any{"2000-01-01T00:00:00Z"},
		},
		{
			name:        "commit time",
			acknowledge: true,
			statement:   `UPDATE executor_claim_outcome_acknowledgements SET acknowledged_at = ?`,
			arguments:   []any{"2000-01-01T00:00:00Z"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			journal, controller, claim, _ := newResolvedClaimOutcomeFixture(t)
			t.Cleanup(func() { _ = journal.Close() })
			prepared, err := journal.PrepareClaimOutcomeAcknowledgement(
				context.Background(), claim.ClaimID,
			)
			if err != nil {
				t.Fatal(err)
			}
			if test.acknowledge {
				accepted, err := controller.AcknowledgeClaimOutcome(
					context.Background(), prepared.Acknowledgement.Request,
				)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := journal.AcknowledgeClaimOutcome(
					context.Background(), accepted.Receipt,
				); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := journal.database.Exec(test.statement, test.arguments...); err != nil {
				t.Fatal(err)
			}
			if err := journal.Verify(context.Background()); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Verify() error = %v, want ErrCorrupt", err)
			}
		})
	}
}

func TestClaimOutcomeAcknowledgementSurvivesProcessLossAtCommitBoundaries(t *testing.T) {
	if os.Getenv(claimOutcomeCrashEnvironment) == "1" {
		runClaimOutcomeProcessLossHelper()
		return
	}

	for _, operation := range []string{"prepare", "acknowledge"} {
		for _, stage := range []string{"before-commit", "after-commit"} {
			t.Run(operation+"-"+stage, func(t *testing.T) {
				root := filepath.Join(t.TempDir(), "executor")
				journal, controller, claim, resolution := newResolvedClaimOutcomeFixtureAt(t, root)
				request, err := controllerstore.NewClaimOutcomeAcknowledgement(
					resolution.DatabaseID, resolution.ClaimEpoch, resolution.StreamID,
					resolution.ClaimSequence, resolution.ClaimID, resolution.HolderID,
					controllerstore.ClaimOutcomeResolution, "sha256:"+resolution.ResolutionID,
				)
				if err != nil {
					t.Fatal(err)
				}
				accepted, err := controller.AcknowledgeClaimOutcome(context.Background(), request)
				if err != nil {
					t.Fatal(err)
				}
				if operation == "acknowledge" {
					if _, err := journal.PrepareClaimOutcomeAcknowledgement(
						context.Background(), claim.ClaimID,
					); err != nil {
						t.Fatal(err)
					}
				}
				receiptPayload, err := accepted.Receipt.CanonicalJSON()
				if err != nil {
					t.Fatal(err)
				}
				receiptPath := filepath.Join(t.TempDir(), "claim-outcome-receipt.json")
				if err := os.WriteFile(receiptPath, receiptPayload, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := journal.Close(); err != nil {
					t.Fatal(err)
				}

				command := exec.Command(
					os.Args[0],
					"-test.run=^TestClaimOutcomeAcknowledgementSurvivesProcessLossAtCommitBoundaries$",
				)
				command.Env = append(os.Environ(),
					claimOutcomeCrashEnvironment+"=1",
					"PGDRILL_EXECUTOR_CLAIM_OUTCOME_ROOT="+root,
					"PGDRILL_EXECUTOR_CLAIM_OUTCOME_CLAIM_ID="+claim.ClaimID,
					"PGDRILL_EXECUTOR_CLAIM_OUTCOME_OPERATION="+operation,
					"PGDRILL_EXECUTOR_CLAIM_OUTCOME_STAGE="+stage,
					"PGDRILL_EXECUTOR_CLAIM_OUTCOME_RECEIPT="+receiptPath,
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
				wantCreated := stage == "before-commit"
				switch operation {
				case "prepare":
					retry, err := journal.PrepareClaimOutcomeAcknowledgement(
						context.Background(), claim.ClaimID,
					)
					if err != nil || retry.Created != wantCreated || retry.Acknowledgement.Request != request {
						t.Fatalf("preparation retry = %+v, err=%v", retry, err)
					}
				case "acknowledge":
					retry, err := journal.AcknowledgeClaimOutcome(
						context.Background(), accepted.Receipt,
					)
					if err != nil || retry.Created != wantCreated || retry.Acknowledgement.Receipt == nil ||
						*retry.Acknowledgement.Receipt != accepted.Receipt {
						t.Fatalf("receipt retry = %+v, err=%v", retry, err)
					}
				}
				if err := journal.Verify(context.Background()); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func runClaimOutcomeProcessLossHelper() {
	journal, err := Open(
		context.Background(),
		os.Getenv("PGDRILL_EXECUTOR_CLAIM_OUTCOME_ROOT"),
		Config{ExecutorID: "executor-1"},
	)
	if err != nil {
		os.Exit(94)
	}
	stage := os.Getenv("PGDRILL_EXECUTOR_CLAIM_OUTCOME_STAGE")
	fault := func(observed string) {
		if observed != stage {
			return
		}
		if stage == "before-commit" {
			os.Exit(92)
		}
		os.Exit(93)
	}
	switch os.Getenv("PGDRILL_EXECUTOR_CLAIM_OUTCOME_OPERATION") {
	case "prepare":
		_, _ = journal.prepareClaimOutcomeAcknowledgement(
			context.Background(),
			os.Getenv("PGDRILL_EXECUTOR_CLAIM_OUTCOME_CLAIM_ID"),
			operationOptions{fault: fault},
		)
	case "acknowledge":
		payload, err := os.ReadFile(os.Getenv("PGDRILL_EXECUTOR_CLAIM_OUTCOME_RECEIPT"))
		if err != nil {
			os.Exit(95)
		}
		receipt, err := controllerstore.ParseClaimOutcomeAcknowledgementReceipt(payload)
		if err != nil {
			os.Exit(96)
		}
		_, _ = journal.acknowledgeClaimOutcome(
			context.Background(), receipt, operationOptions{fault: fault},
		)
	default:
		os.Exit(97)
	}
	os.Exit(98)
}

func newAdmittedClaimOutcomeFixture(
	t *testing.T,
) (*Journal, *controllerstore.Store, AssignmentClaim, controllerstore.AttemptLease) {
	t.Helper()
	controller, _, snapshot := controllerAssignmentFixture(t)
	assignment, err := snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	lease := assignment.Attempt.Lease
	if lease == nil {
		t.Fatal("controller fixture has no lease")
	}
	streamBytes, err := hex.DecodeString(lease.StreamID)
	if err != nil {
		t.Fatal(err)
	}
	claimBytes, err := hex.DecodeString(strings.TrimPrefix(lease.ClaimID, "claim-"))
	if err != nil {
		t.Fatal(err)
	}
	random := append(append([]byte{}, streamBytes...), claimBytes...)
	random = append(random, make([]byte, 1024)...)
	journal, err := open(
		context.Background(), filepath.Join(t.TempDir(), "executor"),
		Config{ExecutorID: lease.HolderID},
		openOptions{
			now:    func() time.Time { return lease.IssuedAt },
			random: bytes.NewReader(random),
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := journal.PrepareAssignmentClaim(
		context.Background(), assignment.Controller,
		lease.ExpiresAt.Sub(lease.IssuedAt),
	)
	if err != nil {
		_ = journal.Close()
		t.Fatal(err)
	}
	if prepared.Claim.ClaimID != lease.ClaimID ||
		prepared.Claim.StreamID != lease.StreamID ||
		prepared.Claim.Sequence != lease.ClaimSequence {
		_ = journal.Close()
		t.Fatalf("local claim = %+v, controller lease = %+v", prepared.Claim, lease)
	}
	if _, err := journal.AdmitClaimedAssignment(context.Background(), snapshot); err != nil {
		_ = journal.Close()
		t.Fatal(err)
	}
	return journal, controller, prepared.Claim, *lease
}

func newResolvedClaimOutcomeFixture(
	t *testing.T,
) (*Journal, *controllerstore.Store, AssignmentClaim, controllerstore.AttemptClaimResolution) {
	t.Helper()
	return newResolvedClaimOutcomeFixtureAt(t, filepath.Join(t.TempDir(), "executor"))
}

func newResolvedClaimOutcomeFixtureAt(
	t *testing.T,
	root string,
) (*Journal, *controllerstore.Store, AssignmentClaim, controllerstore.AttemptClaimResolution) {
	t.Helper()
	journal := openAssignmentClaimJournal(t, root)
	controller, identity := newClaimResolutionController(t)
	prepared, err := journal.PrepareAssignmentClaim(
		context.Background(), identity, 5*time.Minute,
	)
	if err != nil {
		_ = journal.Close()
		t.Fatal(err)
	}
	resolution := controllerClaimResolutionFixture(t, controller, prepared.Claim)
	if _, err := journal.ResolveAssignmentClaim(context.Background(), resolution); err != nil {
		_ = journal.Close()
		t.Fatal(err)
	}
	return journal, controller, prepared.Claim, resolution
}

func acknowledgeResolvedClaimOutcome(
	t *testing.T,
	journal *Journal,
	controller *controllerstore.Store,
	claim AssignmentClaim,
) ClaimOutcomeAcknowledgement {
	t.Helper()
	prepared, err := journal.PrepareClaimOutcomeAcknowledgement(
		context.Background(), claim.ClaimID,
	)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := controller.AcknowledgeClaimOutcome(
		context.Background(), prepared.Acknowledgement.Request,
	)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := journal.AcknowledgeClaimOutcome(
		context.Background(), accepted.Receipt,
	)
	if err != nil {
		t.Fatal(err)
	}
	return committed.Acknowledgement
}

func controllerIdentity(
	t testing.TB,
	controller *controllerstore.Store,
) controllerstore.AssignmentEpochIdentity {
	t.Helper()
	epoch, err := controller.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return epoch.Identity()
}

func claimOutcomeReceiptAt(
	t testing.TB,
	acknowledgement controllerstore.ClaimOutcomeAcknowledgement,
	acknowledgedAt time.Time,
) controllerstore.ClaimOutcomeAcknowledgementReceipt {
	t.Helper()
	envelope := struct {
		SchemaVersion     string                           `json:"schema_version"`
		AcknowledgementID string                           `json:"acknowledgement_id"`
		DatabaseID        string                           `json:"database_id"`
		AssignmentEpoch   string                           `json:"assignment_epoch"`
		StreamID          string                           `json:"claim_stream_id"`
		ClaimSequence     int64                            `json:"claim_sequence"`
		ClaimID           string                           `json:"claim_id"`
		HolderID          string                           `json:"holder_id"`
		OutcomeKind       controllerstore.ClaimOutcomeKind `json:"outcome_kind"`
		OutcomeDigest     string                           `json:"outcome_digest"`
		AcknowledgedAt    string                           `json:"acknowledged_at"`
	}{
		SchemaVersion:     "pgdrill.controller-claim-outcome-acknowledgement-receipt/v1",
		AcknowledgementID: acknowledgement.AcknowledgementID,
		DatabaseID:        acknowledgement.DatabaseID,
		AssignmentEpoch:   acknowledgement.AssignmentEpoch,
		StreamID:          acknowledgement.StreamID,
		ClaimSequence:     acknowledgement.ClaimSequence,
		ClaimID:           acknowledgement.ClaimID,
		HolderID:          acknowledgement.HolderID,
		OutcomeKind:       acknowledgement.OutcomeKind,
		OutcomeDigest:     acknowledgement.OutcomeDigest,
		AcknowledgedAt:    acknowledgedAt.UTC().Format(time.RFC3339Nano),
	}
	payload, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(payload)
	receipt := controllerstore.ClaimOutcomeAcknowledgementReceipt{
		Acknowledgement: acknowledgement,
		ReceiptID:       hex.EncodeToString(digest[:]),
		AcknowledgedAt:  acknowledgedAt.UTC(),
	}
	if err := receipt.Validate(); err != nil {
		t.Fatal(err)
	}
	return receipt
}

func claimOutcomeAcknowledgementsEqual(
	left ClaimOutcomeAcknowledgement,
	right ClaimOutcomeAcknowledgement,
) bool {
	if left.Request != right.Request || !left.PreparedAt.Equal(right.PreparedAt) ||
		!left.AcknowledgedAt.Equal(right.AcknowledgedAt) ||
		!left.RetiredAt.Equal(right.RetiredAt) ||
		!left.UnavailableAt.Equal(right.UnavailableAt) ||
		(left.Receipt == nil) != (right.Receipt == nil) ||
		(left.Retirement == nil) != (right.Retirement == nil) ||
		(left.Unavailable == nil) != (right.Unavailable == nil) {
		return false
	}
	return (left.Receipt == nil || *left.Receipt == *right.Receipt) &&
		(left.Retirement == nil || *left.Retirement == *right.Retirement) &&
		(left.Unavailable == nil || *left.Unavailable == *right.Unavailable)
}
