//go:build unix

package executor

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenRejectsUnsafeJournalPaths(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*testing.T, string)
	}{
		{
			name: "permissive directory",
			setup: func(t *testing.T, root string) {
				t.Helper()
				if err := os.MkdirAll(root, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(root, 0o755); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "directory path is a file",
			setup: func(t *testing.T, root string) {
				t.Helper()
				if err := os.WriteFile(root, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "directory path is a symlink",
			setup: func(t *testing.T, root string) {
				t.Helper()
				target := root + "-target"
				if err := os.MkdirAll(target, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, root); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "database file is permissive",
			setup: func(t *testing.T, root string) {
				t.Helper()
				if err := os.MkdirAll(root, 0o700); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(root, journalFileName)
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "executor")
			test.setup(t, root)
			if journal, err := Open(context.Background(), root, Config{ExecutorID: "executor-1"}); err == nil {
				_ = journal.Close()
				t.Fatal("Open() accepted an unsafe journal path")
			}
		})
	}
}
