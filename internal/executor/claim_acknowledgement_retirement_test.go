package executor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/r314tive/pgdrill/internal/controllerstore"
)

func TestRetiredClaimAcknowledgementJournalIsImmutable(t *testing.T) {
	for _, first := range []string{"retirement", "acceptance"} {
		t.Run(first, func(t *testing.T) {
			journal, controller, claim, _ := newResolvedClaimOutcomeFixture(t)
			t.Cleanup(func() { _ = journal.Close() })
			prepared, err := journal.PrepareClaimOutcomeAcknowledgement(context.Background(), claim.ClaimID)
			if err != nil {
				t.Fatal(err)
			}
			accepted, retired := acknowledgeAndRetireForJournalTest(t, controller, prepared.Acknowledgement.Request)
			var result AcknowledgeClaimOutcomeResult
			if first == "retirement" {
				result, err = journal.RetireClaimOutcomeAcknowledgement(context.Background(), retired)
			} else {
				result, err = journal.AcknowledgeClaimOutcome(context.Background(), accepted)
			}
			if err != nil || !result.Created {
				t.Fatalf("first receipt = %+v, err=%v", result, err)
			}
			if err := journal.Close(); err != nil {
				t.Fatal(err)
			}
			journal, err = Open(context.Background(), journal.root, Config{ExecutorID: "executor-1"})
			if err != nil {
				t.Fatal(err)
			}
			var retry AcknowledgeClaimOutcomeResult
			if first == "retirement" {
				retry, err = journal.RetireClaimOutcomeAcknowledgement(context.Background(), retired)
			} else {
				retry, err = journal.AcknowledgeClaimOutcome(context.Background(), accepted)
			}
			if err != nil || retry.Created || !claimOutcomeAcknowledgementsEqual(retry.Acknowledgement, result.Acknowledgement) {
				t.Fatalf("retry = %+v, err=%v", retry, err)
			}
			if first == "retirement" {
				_, err = journal.AcknowledgeClaimOutcome(context.Background(), accepted)
				if result.Acknowledgement.Receipt != nil || result.Acknowledgement.Retirement == nil ||
					!result.Acknowledgement.AcknowledgedAt.IsZero() || result.Acknowledgement.RetiredAt.IsZero() {
					t.Fatal("retirement masquerades as acknowledgement")
				}
			} else {
				_, err = journal.RetireClaimOutcomeAcknowledgement(context.Background(), retired)
			}
			if !errors.Is(err, ErrClaimOutcomeAcknowledgementConflict) {
				t.Fatalf("replacement error = %v", err)
			}
			if _, found, err := journal.PendingClaimOutcomeAcknowledgement(context.Background(), claim.ClaimID); err != nil || found {
				t.Fatalf("pending=%v, err=%v", found, err)
			}
			if err := journal.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
			diagnostics, err := journal.Diagnostics(context.Background())
			if err != nil || diagnostics.PendingClaimAcknowledgements != 0 {
				t.Fatalf("diagnostics = %+v, err=%v", diagnostics, err)
			}
			if (diagnostics.RetiredClaimAcknowledgements == 1) != (first == "retirement") {
				t.Fatalf("retired acknowledgement count = %d", diagnostics.RetiredClaimAcknowledgements)
			}
			// Closing delivery must preserve the original claim outcome.
			retained, err := journal.PrepareClaimOutcomeAcknowledgement(context.Background(), claim.ClaimID)
			if err != nil || retained.Created || !claimOutcomeAcknowledgementsEqual(retained.Acknowledgement, result.Acknowledgement) {
				t.Fatalf("retained outcome=%+v, err=%v", retained, err)
			}
		})
	}
}

func TestRetiredClaimAcknowledgementRejectsMismatchedRequest(t *testing.T) {
	journal, controller, claim, _ := newResolvedClaimOutcomeFixture(t)
	t.Cleanup(func() { _ = journal.Close() })
	prepared, err := journal.PrepareClaimOutcomeAcknowledgement(context.Background(), claim.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	_, retired := acknowledgeAndRetireForJournalTest(t, controller, prepared.Acknowledgement.Request)
	request := prepared.Acknowledgement.Request
	request, err = controllerstore.NewClaimOutcomeAcknowledgement(request.DatabaseID, request.AssignmentEpoch,
		request.StreamID, request.ClaimSequence, request.ClaimID, request.HolderID, request.OutcomeKind,
		"sha256:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee")
	if err != nil {
		t.Fatal(err)
	}
	changed, err := controller.AcknowledgeClaimOutcome(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.RetireClaimOutcomeAcknowledgement(context.Background(), *changed.Retired); !errors.Is(err, ErrClaimOutcomeAcknowledgementConflict) {
		t.Fatalf("mismatch error=%v", err)
	}
	//lint:ignore SA1012 Explicitly exercise the public nil-context boundary.
	if _, err := journal.RetireClaimOutcomeAcknowledgement(nil, retired); err == nil {
		t.Fatal("accepted nil context")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := journal.RetireClaimOutcomeAcknowledgement(canceled, retired); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled error=%v", err)
	}
	if _, found, err := journal.PendingClaimOutcomeAcknowledgement(context.Background(), claim.ClaimID); err != nil || !found {
		t.Fatalf("pending=%v, err=%v", found, err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.RetireClaimOutcomeAcknowledgement(context.Background(), retired); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed error=%v", err)
	}
	var absent *Journal
	if _, err := absent.RetireClaimOutcomeAcknowledgement(context.Background(), retired); !errors.Is(err, ErrClosed) {
		t.Fatalf("nil journal error=%v", err)
	}
}

func TestRetiredClaimAcknowledgementProcessLoss(t *testing.T) {
	const crashEnvironment = "PGDRILL_ACK_RETIREMENT_CRASH"
	if stage := os.Getenv(crashEnvironment); stage != "" {
		journal, err := Open(context.Background(), os.Getenv("PGDRILL_ACK_RETIREMENT_ROOT"), Config{ExecutorID: "executor-1"})
		if err != nil {
			os.Exit(94)
		}
		payload, err := os.ReadFile(os.Getenv("PGDRILL_ACK_RETIREMENT_RECEIPT"))
		if err != nil {
			os.Exit(95)
		}
		receipt, err := controllerstore.ParseRetiredClaimAcknowledgementReceipt(payload)
		if err != nil {
			os.Exit(96)
		}
		_, _ = journal.retireClaimOutcomeAcknowledgement(context.Background(), receipt, operationOptions{fault: func(at string) {
			if stage == at {
				os.Exit(92)
			}
		}})
		os.Exit(97)
	}
	for _, stage := range []string{"before-commit", "after-commit"} {
		t.Run(stage, func(t *testing.T) {
			journal, controller, claim, _ := newResolvedClaimOutcomeFixture(t)
			prepared, err := journal.PrepareClaimOutcomeAcknowledgement(context.Background(), claim.ClaimID)
			if err != nil {
				t.Fatal(err)
			}
			_, retired := acknowledgeAndRetireForJournalTest(t, controller, prepared.Acknowledgement.Request)
			payload, err := retired.CanonicalJSON()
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
			command := exec.Command(os.Args[0], "-test.run=^TestRetiredClaimAcknowledgementProcessLoss$")
			command.Env = append(os.Environ(), crashEnvironment+"="+stage, "PGDRILL_ACK_RETIREMENT_ROOT="+journal.root, "PGDRILL_ACK_RETIREMENT_RECEIPT="+path)
			output, err := command.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 92 {
				t.Fatalf("crash error=%v, output=%s", err, output)
			}
			journal, err = Open(context.Background(), journal.root, Config{ExecutorID: "executor-1"})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = journal.Close() })
			if _, pending, err := journal.PendingClaimOutcomeAcknowledgement(context.Background(), claim.ClaimID); err != nil || pending != (stage == "before-commit") {
				t.Fatalf("pending=%v, err=%v", pending, err)
			}
			result, err := journal.RetireClaimOutcomeAcknowledgement(context.Background(), retired)
			if err != nil || result.Created != (stage == "before-commit") {
				t.Fatalf("retry=%+v, err=%v", result, err)
			}
			if err := journal.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRetiredClaimAcknowledgementRestoreAndCorruption(t *testing.T) {
	for _, sourceRetired := range []bool{false, true} {
		name := "pending source"
		if sourceRetired {
			name = "retired source"
		}
		t.Run(name, func(t *testing.T) {
			journal, controller, claim, _ := newResolvedClaimOutcomeFixture(t)
			prepared, err := journal.PrepareClaimOutcomeAcknowledgement(context.Background(), claim.ClaimID)
			if err != nil {
				t.Fatal(err)
			}
			_, retired := acknowledgeAndRetireForJournalTest(t, controller, prepared.Acknowledgement.Request)
			if sourceRetired {
				if _, err := journal.RetireClaimOutcomeAcknowledgement(context.Background(), retired); err != nil {
					t.Fatal(err)
				}
			}
			parent := t.TempDir()
			source, err := journal.backup(context.Background(), filepath.Join(parent, "source"), deterministicExecutorBackupOptions())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := journal.RetireClaimOutcomeAcknowledgement(context.Background(), retired); err != nil {
				t.Fatal(err)
			}
			root := journal.root
			if err := journal.Close(); err != nil {
				t.Fatal(err)
			}
			result, err := restore(context.Background(), root, Config{ExecutorID: "executor-1"}, source.ManifestPath,
				filepath.Join(parent, "rollback"), deterministicExecutorRestoreOptions())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := VerifyBackup(context.Background(), result.Rollback.ManifestPath); err != nil {
				t.Fatal(err)
			}
			journal, err = Open(context.Background(), root, Config{ExecutorID: "executor-1"})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = journal.Close() })
			if _, pending, err := journal.PendingClaimOutcomeAcknowledgement(context.Background(), claim.ClaimID); err != nil || pending == sourceRetired {
				t.Fatalf("restored pending=%v, err=%v", pending, err)
			}
			replayed, err := journal.RetireClaimOutcomeAcknowledgement(context.Background(), retired)
			if err != nil || replayed.Created == sourceRetired || replayed.Acknowledgement.Retirement == nil || *replayed.Acknowledgement.Retirement != retired {
				t.Fatalf("restored retry=%+v, err=%v", replayed, err)
			}
			if err := journal.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
			if _, err := journal.database.Exec(`UPDATE executor_claim_outcome_acknowledgements SET receipt_kind = 'acknowledgement' WHERE claim_id = ?`, claim.ClaimID); err != nil {
				t.Fatal(err)
			}
			if err := journal.Verify(context.Background()); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("mixed receipt Verify error=%v", err)
			}
			if err := journal.Close(); err != nil {
				t.Fatal(err)
			}
			if reopened, err := Open(context.Background(), root, Config{ExecutorID: "executor-1"}); !errors.Is(err, ErrCorrupt) {
				if reopened != nil {
					_ = reopened.Close()
				}
				t.Fatalf("mixed receipt Open error=%v", err)
			}
		})
	}
}

func acknowledgeAndRetireForJournalTest(t *testing.T, controller *controllerstore.Store, request controllerstore.ClaimOutcomeAcknowledgement) (controllerstore.ClaimOutcomeAcknowledgementReceipt, controllerstore.RetiredClaimAcknowledgementReceipt) {
	t.Helper()
	accepted, err := controller.AcknowledgeClaimOutcome(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	retirementRequest := controllerstore.ClaimRetirementRequest{StreamID: request.StreamID, AssignmentEpoch: request.AssignmentEpoch, ThroughSequence: request.ClaimSequence}
	plan, err := controller.PlanClaimRetirement(context.Background(), retirementRequest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := controller.ApplyClaimRetirement(context.Background(), "operator-1", "retire acknowledged claim", retirementRequest, plan.PlanDigest); err != nil {
		t.Fatal(err)
	}
	retired, err := controller.AcknowledgeClaimOutcome(context.Background(), request)
	if err != nil || retired.Retired == nil {
		t.Fatalf("retired receipt=%+v, err=%v", retired, err)
	}
	return accepted.Receipt, *retired.Retired
}
