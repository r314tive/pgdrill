package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestInspectAllExecutorSchemasWithoutWrites(t *testing.T) {
	for schema := oldestSchema; schema <= currentSchema; schema++ {
		t.Run(fmt.Sprint(schema), func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "executor")
			metadata := createEmptyExecutorJournalAtSchema(t, root, schema)
			if err := os.WriteFile(filepath.Join(root, lockFileName), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, journalFileName)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			stat, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			result, err := Inspect(context.Background(), root, InspectionOptions{Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			if result.JournalID != metadata.journalID || result.ExecutorID != metadata.executorID || result.StateSchema != schema || result.SourceSHA256 != fmt.Sprintf("sha256:%x", sha256.Sum256(before)) {
				t.Fatalf("inspection=%+v", result)
			}
			if (result.Startup != nil) != (schema >= 2) || (result.Claims != nil) != (schema >= 3) || (result.Acknowledgements != nil) != (schema >= 7) {
				t.Fatalf("historical fields=%+v", result)
			}
			if schema >= 3 && (result.Claims.LastSequence != nil) != (schema >= 6) {
				t.Fatal("invented historical stream position")
			}
			if schema >= 7 && (result.Acknowledgements.UnavailableAfterRestore != nil) != (schema >= 10) {
				t.Fatal("invented historical unavailable-outcome counter")
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			current, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) || !stat.ModTime().Equal(current.ModTime()) || len(entries) != 2 {
				t.Fatal("inspection changed state")
			}
		})
	}
}

func TestInspectExecutorPreservesStartupSession(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	defer journal.Close() //nolint:errcheck
	session, err := journal.BeginStartupReconciliation(context.Background(), testStartupControllerID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.CommitStartupReconciliation(context.Background(), session, nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if result, err := Inspect(ctx, journal.root, InspectionOptions{Limit: 10}); !errors.Is(err, context.DeadlineExceeded) || !reflect.DeepEqual(result, Inspection{}) {
		t.Fatalf("online result=%+v, err=%v", result, err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(journal.root, journalFileName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Inspect(context.Background(), journal.root, InspectionOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if result.Startup == nil || result.Startup.Phase != "ready" || result.Startup.Generation != session.Generation {
		t.Fatalf("startup=%+v", result.Startup)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("inspection invalidated startup")
	}
}

func TestInspectExecutorOutstandingAcknowledgements(t *testing.T) {
	for _, kind := range []string{"pending", "unavailable", "accepted"} {
		t.Run(kind, func(t *testing.T) {
			journal, receipt, accepted, _ := unavailableJournalFixture(t)
			defer journal.Close() //nolint:errcheck
			var err error
			if kind == "unavailable" {
				_, err = journal.MarkClaimOutcomeUnavailable(context.Background(), receipt)
			}
			if kind == "accepted" {
				_, err = journal.AcknowledgeClaimOutcome(context.Background(), accepted)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := journal.Close(); err != nil {
				t.Fatal(err)
			}
			result, err := Inspect(context.Background(), journal.root, InspectionOptions{Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			a := result.Acknowledgements
			if a == nil || a.Total != 1 || (a.Pending == 1) != (kind == "pending") || a.UnavailableAfterRestore == nil || (*a.UnavailableAfterRestore == 1) != (kind == "unavailable") {
				t.Fatalf("counts=%+v", a)
			}
			if kind == "accepted" {
				if len(a.Items) != 0 {
					t.Fatal("accepted receipt is outstanding")
				}
				return
			}
			if len(a.Items) != 1 || a.Items[0].ClaimID != receipt.Acknowledgement.ClaimID || a.NextAfterClaimID != "" {
				t.Fatalf("page=%+v", a)
			}
			if kind == "unavailable" && (a.Items[0].ReceiptID != receipt.ReceiptID || a.Items[0].ReceiptControllerEpoch != receipt.ControllerEpoch.EpochID || a.Items[0].UnavailableAt == nil || a.Items[0].State != "unavailable_after_restore") {
				t.Fatalf("item=%+v", a.Items[0])
			}
		})
	}
}

func TestInspectExecutorPagesAndVerifiesWholeJournal(t *testing.T) {
	journal, controller, claim, _ := newResolvedClaimOutcomeFixture(t)
	defer journal.Close() //nolint:errcheck
	var ids []string
	for i := range 4 {
		if i > 0 {
			prepared, err := journal.PrepareAssignmentClaim(context.Background(), controllerIdentity(t, controller), time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			claim = prepared.Claim
			resolution := controllerClaimResolutionFixture(t, controller, claim)
			if _, err := journal.ResolveAssignmentClaim(context.Background(), resolution); err != nil {
				t.Fatal(err)
			}
		}
		if i == 0 {
			acknowledgeResolvedClaimOutcome(t, journal, controller, claim)
			continue
		}
		if _, err := journal.PrepareClaimOutcomeAcknowledgement(context.Background(), claim.ClaimID); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, claim.ClaimID)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(ids)
	var seen []string
	cursor, digest := "", ""
	for i := range len(ids) {
		result, err := Inspect(context.Background(), journal.root, InspectionOptions{Limit: 1, AfterClaimID: cursor})
		if err != nil {
			t.Fatal(err)
		}
		if i > 0 && digest != result.SourceSHA256 {
			t.Fatal("read changed database digest")
		}
		digest = result.SourceSHA256
		a := result.Acknowledgements
		if a.Total != 4 || a.Pending != 3 || len(a.Items) != 1 || a.AfterClaimID != cursor {
			t.Fatalf("page=%+v", a)
		}
		seen = append(seen, a.Items[0].ClaimID)
		cursor = a.NextAfterClaimID
		if (cursor == "") != (i == len(ids)-1) {
			t.Fatal("wrong continuation cursor")
		}
	}
	if !slices.Equal(ids, seen) {
		t.Fatalf("got=%v want=%v", seen, ids)
	}
	path := filepath.Join(journal.root, journalFileName)
	db, err := openDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE executor_claim_outcome_acknowledgements SET request_payload = x'7b7d' WHERE claim_id = ?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if result, err := Inspect(context.Background(), journal.root, InspectionOptions{Limit: 1, AfterClaimID: ids[1]}); !errors.Is(err, ErrCorrupt) || !reflect.DeepEqual(result, Inspection{}) {
		t.Fatalf("hidden corruption=%+v, err=%v", result, err)
	}
}

func TestInspectExecutorRejectsInvalidState(t *testing.T) {
	for _, variant := range []string{"pending restore", "missing lock", "wal", "future schema", "foreign database"} {
		t.Run(variant, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "executor")
			journal := openAssignmentClaimJournal(t, root)
			if err := journal.Close(); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, journalFileName)
			var err error
			switch variant {
			case "pending restore":
				err = os.WriteFile(filepath.Join(root, restoreMarkerFileName), []byte("pending"), 0o600)
			case "missing lock":
				err = os.Remove(filepath.Join(root, lockFileName))
			case "wal":
				err = os.WriteFile(path+"-wal", []byte("unrecovered"), 0o600)
			default:
				db, openErr := openDatabase(path)
				if openErr != nil {
					t.Fatal(openErr)
				}
				query := `PRAGMA user_version = 999`
				if variant == "foreign database" {
					query = `PRAGMA application_id = 42`
				}
				_, err = db.Exec(query)
				if closeErr := db.Close(); closeErr != nil {
					t.Fatal(closeErr)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if result, err := Inspect(context.Background(), root, InspectionOptions{Limit: 10}); err == nil || !reflect.DeepEqual(result, Inspection{}) {
				t.Fatalf("unsafe result=%+v, err=%v", result, err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("failed inspection changed state")
			}
		})
	}
	for _, options := range []InspectionOptions{{}, {Limit: -1}, {Limit: MaxInspectionPage + 1}, {Limit: 1, AfterClaimID: "invalid"}} {
		if err := options.Validate(); err == nil {
			t.Fatal("accepted invalid options")
		}
	}
	missing := filepath.Join(t.TempDir(), "missing")
	if _, err := Inspect(context.Background(), missing, InspectionOptions{Limit: 1}); err == nil {
		t.Fatal("accepted missing journal")
	}
	if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created root")
	}
	var nilContext context.Context
	if _, err := Inspect(nilContext, missing, InspectionOptions{Limit: 1}); err == nil {
		t.Fatal("accepted nil context")
	}
}
