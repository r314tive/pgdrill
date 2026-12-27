//go:build unix

package controllerstore

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestBackupFilesArePrivate(t *testing.T) {
	artifact := createBackup(t)
	for _, path := range []string{artifact.DatabasePath, artifact.ManifestPath} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Errorf("%s mode = %o, want 600", path, got)
		}
	}
}

func TestVerifyBackupRejectsPermissiveManifest(t *testing.T) {
	artifact := createBackup(t)
	if err := os.Chmod(artifact.ManifestPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err == nil || errors.Is(err, ErrInvalidBackup) {
		t.Fatalf("VerifyBackup() error = %v, want private-file rejection", err)
	}
}
