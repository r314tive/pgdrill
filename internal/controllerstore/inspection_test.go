package controllerstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestInspectAllControllerSchemasWithoutWrites(t *testing.T) {
	for schema := oldestSchema; schema <= currentSchema; schema++ {
		t.Run(fmt.Sprint(schema), func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "controller")
			if err := os.Mkdir(root, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, databaseFileName)
			db := openRawDatabase(t, path)
			if err := initializeSchemaThrough(context.Background(), db, deterministicOptions(), schema); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, lockFileName), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			stat, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			result, err := Inspect(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			if result.DatabaseID == "" || result.StateSchema != schema || result.SourceSHA256 != fmt.Sprintf("sha256:%x", sha256.Sum256(before)) {
				t.Fatalf("inspection=%+v", result)
			}
			if (result.Attempts != nil) != (schema >= 4) || (result.AssignmentEpoch != "") != (schema >= 5) || result.RestoreGate != nil {
				t.Fatalf("historical fields=%+v", result)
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

func TestInspectControllerRestoreGateAndOfflineLock(t *testing.T) {
	store, _ := unavailableAcknowledgementStore(t, "before-claim", ClaimOutcomeAssignment)
	root := store.root
	gate, found, err := store.CurrentReconciliationGate(context.Background())
	if err != nil || !found {
		t.Fatalf("gate found=%v: %v", found, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if result, err := Inspect(ctx, root); !errors.Is(err, context.DeadlineExceeded) || !reflect.DeepEqual(result, Inspection{}) {
		t.Fatalf("online inspection=%+v, err=%v", result, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	result, err := Inspect(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if result.RestoreGate == nil || result.RestoreGate.Generation != gate.Generation || result.RestoreGate.RestoreID != gate.RestoreID || result.RestoreGate.CompletedAt != nil || len(result.RestoreGate.Requirements) != len(gate.Requirements) {
		t.Fatalf("gate=%+v", result.RestoreGate)
	}
	for i, requirement := range gate.Requirements {
		if result.RestoreGate.Requirements[i].Requirement != requirement.Requirement {
			t.Fatal("requirement order changed")
		}
	}
}

func TestInspectControllerRefusesUnverifiedState(t *testing.T) {
	for _, variant := range []string{"pending restore", "missing lock", "journal", "future schema", "foreign database", "domain corruption"} {
		t.Run(variant, func(t *testing.T) {
			root, path := createClosedStore(t)
			var err error
			switch variant {
			case "pending restore":
				err = os.WriteFile(filepath.Join(root, restoreMarkerFileName), []byte("pending"), 0o600)
			case "missing lock":
				err = os.Remove(filepath.Join(root, lockFileName))
			case "journal":
				err = os.WriteFile(path+"-journal", []byte("unrecovered"), 0o600)
			default:
				db := openRawDatabase(t, path)
				query := `DELETE FROM controller_claim_retirement_state`
				if variant == "future schema" {
					query = `PRAGMA user_version = 999`
				}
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
			result, err := Inspect(context.Background(), root)
			if err == nil || !reflect.DeepEqual(result, Inspection{}) {
				t.Fatalf("inspection=%+v, err=%v", result, err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("failed inspection changed database")
			}
		})
	}
	missing := filepath.Join(t.TempDir(), "absent")
	if _, err := Inspect(context.Background(), missing); err == nil {
		t.Fatal("accepted missing root")
	}
	if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created root")
	}
	var nilContext context.Context
	if _, err := Inspect(nilContext, missing); err == nil {
		t.Fatal("accepted nil context")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Inspect(ctx, missing); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
