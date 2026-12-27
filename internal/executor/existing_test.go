package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenExistingDoesNotBootstrap(t *testing.T) {
	ctx := context.Background()
	for _, state := range []string{"directory missing", "database missing", "empty database"} {
		t.Run(state, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "state")
			path := filepath.Join(root, journalFileName)
			if state != "directory missing" {
				if err := os.Mkdir(root, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if state == "empty database" {
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			journal, err := OpenExisting(ctx, root, Config{ExecutorID: "local-1"})
			if err == nil {
				_ = journal.Close()
				t.Fatal("uninitialized journal accepted")
			}
			if state == "empty database" {
				if !errors.Is(err, ErrWrongJournal) {
					t.Fatal(err)
				}
			} else if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("missing database was created: %v", err)
			}
			if state == "directory missing" {
				if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("missing directory was created: %v", err)
				}
			}
		})
	}
}

func TestOpenExistingPreservesJournalIdentity(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "state")
	journal, err := Open(ctx, root, Config{ExecutorID: "local-1"})
	if err != nil {
		t.Fatal(err)
	}
	before, err := journal.Diagnostics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	journal, err = OpenExisting(ctx, root, Config{ExecutorID: "local-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	after, err := journal.Diagnostics(ctx)
	if err != nil || before.JournalID != after.JournalID || before.ClaimStreamID != after.ClaimStreamID {
		t.Fatalf("identity changed: %+v err=%v", after, err)
	}
	if err := journal.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}
