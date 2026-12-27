//go:build unix

package controllerstore

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenCreatesPrivateDirectoryAndFiles(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck

	for _, test := range []struct {
		path string
		mode os.FileMode
	}{
		{path: root, mode: 0o700},
		{path: filepath.Join(root, lockFileName), mode: 0o600},
		{path: filepath.Join(root, databaseFileName), mode: 0o600},
	} {
		info, err := os.Lstat(test.path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != test.mode {
			t.Errorf("%s mode = %o, want %o", test.path, got, test.mode)
		}
	}
}

func TestOpenRejectsPermissiveDirectoryAndDatabase(t *testing.T) {
	t.Run("directory", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "state")
		if err := os.Mkdir(root, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := open(context.Background(), root, deterministicOptions()); err == nil {
			t.Fatal("Open() accepted permissive directory")
		}
	})

	t.Run("database", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "state")
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, databaseFileName), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := open(context.Background(), root, deterministicOptions()); err == nil {
			t.Fatal("Open() accepted permissive database file")
		}
	})
}
