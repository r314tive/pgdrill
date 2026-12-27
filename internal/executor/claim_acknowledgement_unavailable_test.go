package executor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/controllerstore"
)

func TestUnavailableClaimOutcomeRetainsEvidenceAndAttention(t *testing.T) {
	for _, first := range []string{"unavailable", "accepted"} {
		t.Run(first, func(t *testing.T) {
			journal, receipt, accepted, resolution := unavailableJournalFixture(t)
			t.Cleanup(func() { _ = journal.Close() })
			var result AcknowledgeClaimOutcomeResult
			var err error
			if first == "accepted" {
				result, err = journal.AcknowledgeClaimOutcome(context.Background(), accepted)
			} else {
				result, err = journal.MarkClaimOutcomeUnavailable(context.Background(), receipt)
			}
			if err != nil || !result.Created {
				t.Fatalf("first result=%+v, err=%v", result, err)
			}
			if err := journal.Close(); err != nil {
				t.Fatal(err)
			}
			journal, err = Open(context.Background(), journal.root, Config{ExecutorID: "executor-1"})
			if err != nil {
				t.Fatal(err)
			}
			var retry AcknowledgeClaimOutcomeResult
			if first == "accepted" {
				retry, err = journal.AcknowledgeClaimOutcome(context.Background(), accepted)
			} else {
				retry, err = journal.MarkClaimOutcomeUnavailable(context.Background(), receipt)
			}
			if err != nil || retry.Created || !claimOutcomeAcknowledgementsEqual(result.Acknowledgement, retry.Acknowledgement) {
				t.Fatalf("retry=%+v, err=%v", retry, err)
			}
			if first == "accepted" {
				_, err = journal.MarkClaimOutcomeUnavailable(context.Background(), receipt)
			} else {
				_, err = journal.AcknowledgeClaimOutcome(context.Background(), accepted)
			}
			if !errors.Is(err, ErrClaimOutcomeAcknowledgementConflict) {
				t.Fatalf("replacement error=%v", err)
			}
			if _, found, err := journal.PendingClaimOutcomeAcknowledgement(context.Background(), receipt.Acknowledgement.ClaimID); err != nil || found {
				t.Fatalf("pending=%v, err=%v", found, err)
			}
			diagnostics, err := journal.Diagnostics(context.Background())
			if err != nil || diagnostics.PendingClaimAcknowledgements != 0 || diagnostics.ResolvedAssignmentClaimCount != 1 ||
				(diagnostics.UnavailableClaimAcknowledgements == 1) != (first == "unavailable") {
				t.Fatalf("diagnostics=%+v, err=%v", diagnostics, err)
			}
			if first == "unavailable" && (result.Acknowledgement.Unavailable == nil || result.Acknowledgement.UnavailableAt.IsZero() || result.Acknowledgement.Receipt != nil || result.Acknowledgement.Retirement != nil || !result.Acknowledgement.AcknowledgedAt.IsZero() || !result.Acknowledgement.RetiredAt.IsZero()) {
				t.Fatal("unavailable outcome masquerades as success or retirement")
			}
			if retained, err := journal.ResolveAssignmentClaim(context.Background(), resolution); err != nil || retained.Created || retained.Record.Resolution != resolution {
				t.Fatalf("original outcome changed: %+v, err=%v", retained, err)
			}
			if err := journal.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUnavailableClaimOutcomeRestoreAndTypeCorruption(t *testing.T) {
	for _, recorded := range []bool{false, true} {
		name := "pending source"
		if recorded {
			name = "unavailable source"
		}
		t.Run(name, func(t *testing.T) {
			journal, receipt, _, _ := unavailableJournalFixture(t)
			if recorded {
				if _, err := journal.MarkClaimOutcomeUnavailable(context.Background(), receipt); err != nil {
					t.Fatal(err)
				}
			}
			parent := t.TempDir()
			source, err := journal.backup(context.Background(), filepath.Join(parent, "source"), deterministicExecutorBackupOptions())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := journal.MarkClaimOutcomeUnavailable(context.Background(), receipt); err != nil {
				t.Fatal(err)
			}
			root := journal.root
			if err := journal.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := restore(context.Background(), root, Config{ExecutorID: "executor-1"}, source.ManifestPath, filepath.Join(parent, "rollback"), deterministicExecutorRestoreOptions()); err != nil {
				t.Fatal(err)
			}
			journal, err = Open(context.Background(), root, Config{ExecutorID: "executor-1"})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = journal.Close() })
			if _, pending, err := journal.PendingClaimOutcomeAcknowledgement(context.Background(), receipt.Acknowledgement.ClaimID); err != nil || pending == recorded {
				t.Fatalf("pending=%v, err=%v", pending, err)
			}
			if result, err := journal.MarkClaimOutcomeUnavailable(context.Background(), receipt); err != nil || result.Created == recorded {
				t.Fatalf("restored result=%+v, err=%v", result, err)
			}
			if err := journal.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
			if _, err := journal.database.Exec(`UPDATE executor_claim_outcome_acknowledgements SET receipt_kind = 'retirement'`); err != nil {
				t.Fatal(err)
			}
			if err := journal.Verify(context.Background()); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("mixed receipt error=%v", err)
			}
			if err := journal.Close(); err != nil {
				t.Fatal(err)
			}
			if reopened, err := Open(context.Background(), root, Config{ExecutorID: "executor-1"}); !errors.Is(err, ErrCorrupt) {
				if reopened != nil {
					_ = reopened.Close()
				}
				t.Fatalf("Open error=%v", err)
			}
		})
	}
}

func TestUnavailableClaimOutcomeRejectsInvalidOperations(t *testing.T) {
	journal, receipt, _, _ := unavailableJournalFixture(t)
	t.Cleanup(func() { _ = journal.Close() })
	var nilContext context.Context
	if _, err := journal.MarkClaimOutcomeUnavailable(nilContext, receipt); err == nil {
		t.Fatal("accepted nil context")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := journal.MarkClaimOutcomeUnavailable(canceled, receipt); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled error=%v", err)
	}
	if _, err := journal.MarkClaimOutcomeUnavailable(context.Background(), controllerstore.UnavailableClaimAcknowledgementReceipt{}); err == nil {
		t.Fatal("accepted invalid receipt")
	}
	var nilJournal *Journal
	if _, err := nilJournal.MarkClaimOutcomeUnavailable(context.Background(), receipt); err == nil {
		t.Fatal("accepted nil journal")
	}
	// A valid receipt from another durability domain cannot complete this request.
	other, otherReceipt, _, _ := unavailableJournalFixture(t)
	t.Cleanup(func() { _ = other.Close() })
	if _, err := journal.MarkClaimOutcomeUnavailable(context.Background(), otherReceipt); err == nil {
		t.Fatal("accepted another journal's request")
	}
	if pending, found, err := journal.PendingClaimOutcomeAcknowledgement(context.Background(), receipt.Acknowledgement.ClaimID); err != nil || !found || pending.Request != receipt.Acknowledgement {
		t.Fatalf("pending=%+v, found=%v, err=%v", pending, found, err)
	}
	if _, err := journal.database.Exec(`DELETE FROM executor_claim_outcome_acknowledgements`); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.MarkClaimOutcomeUnavailable(context.Background(), receipt); !errors.Is(err, ErrClaimOutcomeAcknowledgementNotFound) {
		t.Fatalf("unprepared error=%v", err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.MarkClaimOutcomeUnavailable(context.Background(), receipt); err == nil {
		t.Fatal("accepted closed journal")
	}
}

func TestUnavailableClaimOutcomeProcessLoss(t *testing.T) {
	const variable = "PGDRILL_UNAVAILABLE_OUTCOME_CRASH"
	if stage := os.Getenv(variable); stage != "" {
		journal, err := Open(context.Background(), os.Getenv("PGDRILL_UNAVAILABLE_OUTCOME_ROOT"), Config{ExecutorID: "executor-1"})
		if err != nil {
			os.Exit(94)
		}
		payload, err := os.ReadFile(os.Getenv("PGDRILL_UNAVAILABLE_OUTCOME_RECEIPT"))
		if err != nil {
			os.Exit(95)
		}
		receipt, err := controllerstore.ParseUnavailableClaimAcknowledgementReceipt(payload)
		if err != nil {
			os.Exit(96)
		}
		_, _ = journal.markClaimOutcomeUnavailable(context.Background(), receipt, operationOptions{fault: func(at string) {
			if stage == at {
				os.Exit(92)
			}
		}})
		os.Exit(97)
	}
	for _, stage := range []string{"before-commit", "after-commit"} {
		t.Run(stage, func(t *testing.T) {
			journal, receipt, _, _ := unavailableJournalFixture(t)
			payload, err := receipt.CanonicalJSON()
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "receipt.json")
			if err := os.WriteFile(path, payload, 0600); err != nil {
				t.Fatal(err)
			}
			if err := journal.Close(); err != nil {
				t.Fatal(err)
			}
			command := exec.Command(os.Args[0], "-test.run=^TestUnavailableClaimOutcomeProcessLoss$")
			command.Env = append(os.Environ(), variable+"="+stage, "PGDRILL_UNAVAILABLE_OUTCOME_ROOT="+journal.root, "PGDRILL_UNAVAILABLE_OUTCOME_RECEIPT="+path)
			output, err := command.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 92 {
				t.Fatalf("exit=%v, output=%s", err, output)
			}
			journal, err = Open(context.Background(), journal.root, Config{ExecutorID: "executor-1"})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = journal.Close() })
			if _, pending, err := journal.PendingClaimOutcomeAcknowledgement(context.Background(), receipt.Acknowledgement.ClaimID); err != nil || pending != (stage == "before-commit") {
				t.Fatalf("pending=%v, err=%v", pending, err)
			}
			if result, err := journal.MarkClaimOutcomeUnavailable(context.Background(), receipt); err != nil || result.Created != (stage == "before-commit") {
				t.Fatalf("retry=%+v, err=%v", result, err)
			}
			if err := journal.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func unavailableJournalFixture(t *testing.T) (*Journal, controllerstore.UnavailableClaimAcknowledgementReceipt, controllerstore.ClaimOutcomeAcknowledgementReceipt, controllerstore.AttemptClaimResolution) {
	t.Helper()
	parent := t.TempDir()
	root := filepath.Join(parent, "controller")
	controller, err := controllerstore.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controller.Close() })
	source, err := controller.Backup(context.Background(), filepath.Join(parent, "source"))
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := controller.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	journal := openAssignmentClaimJournal(t, filepath.Join(parent, "executor"))
	claim, err := journal.PrepareAssignmentClaim(context.Background(), epoch.Identity(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	resolution := controllerClaimResolutionFixture(t, controller, claim.Claim)
	if _, err := journal.ResolveAssignmentClaim(context.Background(), resolution); err != nil {
		t.Fatal(err)
	}
	prepared, err := journal.PrepareClaimOutcomeAcknowledgement(context.Background(), claim.Claim.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := controller.AcknowledgeClaimOutcome(context.Background(), prepared.Acknowledgement.Request)
	if err != nil {
		t.Fatal(err)
	}
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := controllerstore.Restore(context.Background(), root, source.ManifestPath, filepath.Join(parent, "rollback")); err != nil {
		t.Fatal(err)
	}
	controller, err = controllerstore.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	result, err := controller.AcknowledgeClaimOutcome(context.Background(), prepared.Acknowledgement.Request)
	if err != nil || result.Unavailable == nil {
		t.Fatalf("controller response=%+v, err=%v", result, err)
	}
	return journal, *result.Unavailable, accepted.Receipt, resolution
}
