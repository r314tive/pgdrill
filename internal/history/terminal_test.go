package history

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestSaveReportConfirmsTerminalDirectory(t *testing.T) {
	store := DirectoryStore{Path: filepath.Join(t.TempDir(), "history")}
	result := validResult(t, "run", "one", model.DrillStatusPassed)
	events := validEvents(result)
	ctx := t.Context()
	if err := store.WriteEvent(ctx, events[0]); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(store.Path, "runs", runDirectoryName(result.ID), "attempts", attemptDirectoryName(result.ID, result.AttemptID))
	file := filepath.Join(dir, "events", eventFileName(2))
	failure := errors.New("persistent terminal fsync failure")
	orig := syncDirectory
	t.Cleanup(func() { syncDirectory = orig })
	syncDirectory = func(path string) error {
		if path == filepath.Dir(file) {
			if _, err := os.Stat(file); err == nil {
				return failure
			}
		}
		return orig(path)
	}
	for range 2 {
		if err := store.WriteEvent(ctx, events[1]); !errors.Is(err, failure) {
			t.Fatalf("expected failure, got %v", err)
		}
		if err := store.SaveReport(ctx, result); !errors.Is(err, failure) {
			t.Fatalf("failed sync did not block report: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "report.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("report visible before terminal sync: %v", err)
		}
	}
	syncDirectory = orig
	if err := store.SaveReport(ctx, result); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}
