package core

import (
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/checkpoint"
	"github.com/r314tive/pgdrill/internal/model"
)

// Simulate losing the executor before the first operation intent. Even an
// empty operation list must not authorize a second run_started.
func TestReplayBeforeFirstIntent(t *testing.T) {
	id := recoveryAttempt(t.TempDir()).Identity
	store := checkpoint.DirectoryStore{Path: t.TempDir() + "/journal"}
	release, err := claimFreshAttempt(t.Context(), store, id, model.DrillModeNative, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if again, err := claimFreshAttempt(t.Context(), checkpoint.DirectoryStore{Path: store.Path}, id, model.DrillModeNative, time.Second); err == nil {
		again()
		t.Fatal("second admission before first operation")
	}
}
