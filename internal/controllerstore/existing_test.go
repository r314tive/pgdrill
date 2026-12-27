package controllerstore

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
			path := filepath.Join(root, databaseFileName)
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
			store, err := OpenExisting(ctx, root)
			if err == nil {
				_ = store.Close()
				t.Fatal("uninitialized store accepted")
			}
			if state == "empty database" {
				if !errors.Is(err, ErrWrongDatabase) {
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

func TestOpenExistingPreservesControllerIdentity(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "state")
	store, err := Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	before, err := store.Diagnostics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = OpenExisting(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	after, err := store.Diagnostics(ctx)
	if err != nil || before.DatabaseID != after.DatabaseID {
		t.Fatalf("identity changed: %+v err=%v", after, err)
	}
	if err := store.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}
