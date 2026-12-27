package local

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestRecoveryRequiresBoundPostgresReceipt(t *testing.T) {
	for _, tc := range []string{"missing-directory", "missing-receipt", "restore-receipt", "wrong-key", "unplanned-start", "unplanned-pid"} {
		t.Run(tc, func(t *testing.T) {
			work := filepath.Join(t.TempDir(), "restore")
			cfg := Config{RemoveWorkDir: true}
			original := New(cfg, nil)
			if err := prepareTarget(t, original, model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: work}); err != nil {
				t.Fatal(err)
			}
			start := beginLocalOperation(t, original, model.OperationPostgresStart, "start-postgres", 1)
			fresh := New(cfg, nil)
			if err := fresh.BindAttempt(original.attempt); err != nil {
				t.Fatal(err)
			}
			planned := &start
			if tc == "unplanned-start" || tc == "unplanned-pid" {
				planned = nil
			}
			if err := fresh.BindRecoveryStart(planned); err != nil {
				t.Fatal(err)
			}
			if err := fresh.BindRecoveryStart(nil); err == nil {
				t.Fatal("replaced binding")
			}
			switch tc {
			case "missing-directory":
			case "missing-receipt":
				if err := os.Mkdir(filepath.Join(work, receiptDirectory), 0700); err != nil {
					t.Fatal(err)
				}
			case "restore-receipt":
				if err := original.writeOperationReceipt(operationReceipt{OperationKey: start.Key, CompletedAt: time.Now().UTC()}); err != nil {
					t.Fatal(err)
				}
				if err := fresh.BeginOperation(start); err != nil {
					t.Fatal(err)
				}
				result, err := fresh.Reconcile(t.Context(), operationCheckpoint(start))
				if err != nil || result.Disposition != model.ReconciliationUnknown {
					t.Fatalf("invalid receipt resolved as %s, %v", result.Disposition, err)
				}
			case "unplanned-pid":
				if err := os.Mkdir(filepath.Join(work, "data"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(work, "data", "postmaster.pid"), []byte("1"), 0600); err != nil {
					t.Fatal(err)
				}
			case "wrong-key", "unplanned-start":
				other := beginLocalOperation(t, original, model.OperationPostgresStart, "other", 2)
				if err := fresh.BeginOperation(other); err == nil {
					t.Fatal("accepted foreign launch")
				}
				data := filepath.Join(work, "data")
				log := filepath.Join(work, "postgres.log")
				if err := os.Mkdir(data, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(log, nil, 0600); err != nil {
					t.Fatal(err)
				}
				pg := model.RunningPostgres{DataDirectory: data, Host: "127.0.0.1", Port: 15432, ConnString: postgresConnString(15432)}
				if err := original.writeOperationReceipt(operationReceipt{OperationKey: other.Key, State: postgresReceiptLaunchIntent, RecordedAt: time.Now().UTC(), Postgres: &pg, LogPath: log}); err != nil {
					t.Fatal(err)
				}
			}
			cleanup := beginLocalOperation(t, fresh, model.OperationTargetCleanup, "cleanup", 3)
			if _, err := fresh.Reconcile(t.Context(), operationCheckpoint(cleanup)); err == nil || !strings.Contains(err.Error(), "receipt") {
				t.Fatalf("cleanup preflight: %v", err)
			}
			if _, err := fresh.Destroy(t.Context()); err == nil {
				t.Fatal("cleanup accepted invalid process evidence")
			}
			if err := fresh.VerifyRecoveryOwnership(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRecoveryAfterShutdownQuarantine(t *testing.T) {
	work := filepath.Join(t.TempDir(), "restore")
	cfg := Config{RemoveWorkDir: true}
	first := New(cfg, nil)
	if err := prepareTarget(t, first, model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: work}); err != nil {
		t.Fatal(err)
	}
	start := beginLocalOperation(t, first, model.OperationPostgresStart, "start-postgres", 1)
	data := filepath.Join(work, "data")
	log := filepath.Join(work, "postgres.log")
	if err := os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, nil, 0600); err != nil {
		t.Fatal(err)
	}
	pg := model.RunningPostgres{DataDirectory: data, Host: "127.0.0.1", Port: 15432, ConnString: postgresConnString(15432)}
	if err := first.writeOperationReceipt(operationReceipt{OperationKey: start.Key, CompletedAt: time.Now().UTC(), Postgres: &pg, PID: 2147483647, ProcessIdentity: "gone", LogPath: log}); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(work, first.cleanupQuarantinePath()); err != nil {
		t.Fatal(err)
	}
	fresh := New(cfg, nil)
	if err := fresh.BindAttempt(first.attempt); err != nil {
		t.Fatal(err)
	}
	if err := fresh.BindRecoveryStart(&start); err != nil {
		t.Fatal(err)
	}
	cleanup := beginLocalOperation(t, fresh, model.OperationTargetCleanup, "cleanup", 2)
	pidFile := filepath.Join(first.cleanupQuarantinePath(), "data", "postmaster.pid")
	if err := os.WriteFile(pidFile, []byte("alive"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.Reconcile(t.Context(), operationCheckpoint(cleanup)); err == nil {
		t.Fatal("ignored quarantined postmaster.pid")
	}
	if err := os.Remove(pidFile); err != nil {
		t.Fatal(err)
	}
	result, err := fresh.Reconcile(t.Context(), operationCheckpoint(cleanup))
	if err != nil || result.Disposition != model.ReconciliationNotApplied {
		t.Fatalf("quarantine=%s err=%v", result.Disposition, err)
	}
	if _, err := fresh.Destroy(t.Context()); err != nil {
		t.Fatal(err)
	}
	result, err = fresh.Reconcile(t.Context(), operationCheckpoint(cleanup))
	if err != nil || result.Disposition != model.ReconciliationCompleted {
		t.Fatalf("cleanup=%s err=%v", result.Disposition, err)
	}
	if _, err := os.Stat(first.cleanupQuarantinePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("left quarantine: %v", err)
	}
}

func TestRecoveryRefusesReceiptForDifferentDataDirectory(t *testing.T) {
	for _, quarantine := range []bool{false, true} {
		name := "normal"
		if quarantine {
			name = "quarantined"
		}
		t.Run(name, func(t *testing.T) {
			work := filepath.Join(t.TempDir(), "restore")
			cfg := Config{RemoveWorkDir: true}
			original := New(cfg, nil)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(prepareTarget(t, original, model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: work}))
			start := beginLocalOperation(t, original, model.OperationPostgresStart, "start-postgres", 1)
			log := filepath.Join(work, "postgres.log")
			data := filepath.Join(work, "data")
			other := filepath.Join(work, "other")
			must(os.Mkdir(data, 0700))
			must(os.Mkdir(other, 0700))
			must(os.WriteFile(log, nil, 0600))
			must(os.WriteFile(filepath.Join(data, "postmaster.pid"), []byte("unknown\n"+data+"\n"), 0600))
			pg := model.RunningPostgres{DataDirectory: other, Host: "127.0.0.1", Port: 15432, ConnString: postgresConnString(15432)}
			must(original.writeOperationReceipt(operationReceipt{OperationKey: start.Key, CompletedAt: time.Now().UTC(), Postgres: &pg, PID: 2147483647, ProcessIdentity: "gone", LogPath: log}))
			actual := work
			if quarantine {
				actual = original.cleanupQuarantinePath()
				must(os.Rename(work, actual))
			}
			fresh := New(cfg, nil)
			must(fresh.BindAttempt(original.attempt))
			must(fresh.BindRecoveryStart(&start))
			cleanup := beginLocalOperation(t, fresh, model.OperationTargetCleanup, "cleanup", 2)
			if _, err := fresh.Reconcile(t.Context(), operationCheckpoint(cleanup)); err == nil || !strings.Contains(err.Error(), "receipt data directory") {
				t.Fatalf("unrelated directory accepted: %v", err)
			}
			must(fresh.VerifyRecoveryOwnership())
		})
	}
}
