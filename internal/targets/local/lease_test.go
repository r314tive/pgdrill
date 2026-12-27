package local

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestLeaseExcludesRecoveryAndIndependentExecution(t *testing.T) {
	ctx := t.Context()
	spec := model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: filepath.Join(t.TempDir(), "missing", "parent", "restore")}
	target := new(Target)
	release, err := target.AcquireRecoveryTarget(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, _, err := new(Target).AcquireTarget(ctx, spec); err == nil || !strings.Contains(err.Error(), "local target busy") {
		t.Fatalf("concurrent execution: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(spec.WorkDir)); !os.IsNotExist(err) {
		t.Fatalf("unexpected parent: %v", err)
	}
	release()
	_, done, err := target.AcquireTarget(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	release()
	if _, err := new(Target).AcquireRecoveryTarget(ctx, spec); err == nil {
		t.Fatal("recovery acquired active workspace")
	}
	other := spec
	other.WorkDir += "-other"
	_, free, err := new(Target).AcquireTarget(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	free()
	done()
	unlock, err := new(Target).AcquireRecoveryTarget(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	done()
	if _, err := new(Target).AcquireRecoveryTarget(ctx, spec); err == nil {
		t.Fatal("stale release unlocked later recovery")
	}
}

func TestLeaseChecksEachMissingParent(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first")
	second := filepath.Join(first, "second")
	spec := model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: filepath.Join(second, "restore")}
	// Pause execution at the instant another process can see first.
	mkdir := func(path string, mode os.FileMode) error {
		if path != first {
			t.Fatalf("crossed recovery guard to create %s", path)
		}
		if err := os.Mkdir(path, mode); err != nil {
			return err
		}
		release, err := new(Target).AcquireRecoveryTarget(t.Context(), spec)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
		return nil
	}
	_, _, err := acquireWorkspace(t.Context(), spec.WorkDir, mkdir)
	if err == nil || !strings.Contains(err.Error(), "local target busy") {
		t.Fatalf("concurrent creation: %v", err)
	}
	if _, err := os.Stat(second); !os.IsNotExist(err) {
		t.Fatalf("unexpected second directory: %v", err)
	}
}
