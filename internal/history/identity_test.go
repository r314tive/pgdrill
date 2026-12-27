package history

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestHistoryIdentityPublicationInterrupted(t *testing.T) {
	for _, firstRun := range []bool{true, false} {
		name := "attempt"
		if firstRun {
			name = "run"
		}
		t.Run(name, func(t *testing.T) {
			store := DirectoryStore{Path: filepath.Join(t.TempDir(), "history")}
			ctx := t.Context()
			r := validResult(t, "run", "original", model.DrillStatusPassed)
			if err := store.SaveReport(ctx, r); err != nil {
				t.Fatal(err)
			}
			event := validEvents(r)[0]
			event.AttemptID = "interrupted"
			if firstRun {
				event.RunID = "interrupted"
			}
			dest := filepath.Join(store.Path, "runs", runDirectoryName(event.RunID))
			if !firstRun {
				dest = filepath.Join(dest, "attempts", attemptDirectoryName(event.RunID, event.AttemptID))
			}
			stage := filepath.Join(store.Path, identityStage)
			stop, cancel := context.WithCancel(ctx)
			defer cancel()
			sync := syncDirectory
			t.Cleanup(func() { syncDirectory = sync })
			syncDirectory = func(path string) error {
				if path == stage {
					if _, err := os.Stat(filepath.Join(path, "identity.json")); err == nil {
						cancel()
					}
				}
				return sync(path)
			}
			err := store.WriteEvent(stop, event)
			syncDirectory = sync
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected interruption, got %v", err)
			}
			if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("partial identity directory visible: %v", err)
			}
			// Readers must tolerate a staged identity, but must never promote it.
			if v, err := store.Verify(ctx); err != nil || v.Attempts != 1 || v.TerminalReports != 1 {
				t.Fatalf("verify: %+v %v", v, err)
			}
			if _, err := os.Stat(filepath.Join(stage, "identity.json")); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(filepath.Join(stage, "identity.json"), filepath.Join(stage, ".history-1.tmp")); err != nil {
				t.Fatal(err)
			}
			fresh := event
			fresh.AttemptID = "fresh"
			if err := store.WriteEvent(ctx, fresh); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(stage); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("staging directory after recovery: %v", err)
			}
			if summaries, err := store.List(ctx); err != nil || len(summaries) != 2 {
				t.Fatalf("summaries=%d err=%v", len(summaries), err)
			}
			if _, err := store.Show(ctx, r.ID); err != nil {
				t.Fatal(err)
			}
			if v, err := store.Verify(ctx); err != nil || v.Attempts != 2 || v.Events != 1 {
				t.Fatalf("verify after recovery: %+v %v", v, err)
			}
		})
	}
}

func TestHistoryRecoversOnlyUnpublishedIdentities(t *testing.T) {
	ctx := t.Context()
	store := DirectoryStore{Path: filepath.Join(t.TempDir(), "history")}
	r := validResult(t, "one", "first", model.DrillStatusPassed)
	if err := store.SaveReport(ctx, r); err != nil {
		t.Fatal(err)
	}
	runs := filepath.Join(store.Path, "runs")
	run := filepath.Join(runs, runDirectoryName(r.ID))
	empty := filepath.Join(runs, runDirectoryName("empty"))
	temporary := filepath.Join(run, "attempts", attemptDirectoryName(r.ID, "interrupted"))
	for _, path := range []string{empty, temporary} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(temporary, ".history-123.tmp"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	event := validEvents(r)[0]
	event.AttemptID = "fresh"
	if err := store.WriteEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	if v, err := store.Verify(ctx); err != nil || v.Attempts != 2 || v.TerminalReports != 1 {
		t.Fatalf("verify: %+v %v", v, err)
	}
	attempt := filepath.Join(run, "attempts", attemptDirectoryName(r.ID, r.AttemptID))
	if err := os.Remove(filepath.Join(attempt, "identity.json")); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveReport(ctx, r); err == nil {
		t.Fatal("replaced lost identity over existing data")
	}
	if _, err := os.Stat(filepath.Join(attempt, "report.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(attempt, "identity.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rebound identity: %v", err)
	}
}

func TestHistoryRefusesUnexpectedStageContent(t *testing.T) {
	ctx := t.Context()
	store := DirectoryStore{Path: filepath.Join(t.TempDir(), "history")}
	stage := filepath.Join(store.Path, identityStage)
	if err := os.MkdirAll(stage, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"identity.json", "report.json"} {
		if err := os.WriteFile(filepath.Join(stage, name), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	r := validResult(t, "one", "first", model.DrillStatusPassed)
	if err := store.SaveReport(ctx, r); err == nil || !strings.Contains(err.Error(), "unexpected entry") {
		t.Fatalf("unexpected stage accepted: %v", err)
	}
	if entries, err := os.ReadDir(stage); err != nil || len(entries) != 2 {
		t.Fatalf("unexpected stage mutation: %v %v", entries, err)
	}
}

func TestHistoryEventPayloadSequence(t *testing.T) {
	ctx := t.Context()
	store := DirectoryStore{Path: filepath.Join(t.TempDir(), "history")}
	r := validResult(t, "run", "attempt", model.DrillStatusPassed)
	events := validEvents(r)
	for _, event := range events {
		if err := store.WriteEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveReport(ctx, r); err != nil {
		t.Fatal(err)
	}
	terminal := events[1]
	terminal.Sequence = 99
	data, err := marshalJSON(terminal, MaxEventBytes)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.Path, "runs", runDirectoryName(r.ID), "attempts", attemptDirectoryName(r.ID, r.AttemptID), "events", eventFileName(2))
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Verify(ctx); err == nil || !strings.Contains(err.Error(), "sequence 99") {
		t.Fatalf("verify sequence conflict: %v", err)
	}
	if _, err := store.Show(ctx, r.ID); err == nil {
		t.Fatal("show accepted invalid event sequence")
	}
}

// Exit before deferred cleanup can unlink the temporary name, or after
// publishing the attempt but before committing its first event.
func TestHistoryIdentityProcessExit(t *testing.T) {
	const rootKey = "PGDRILL_TEST_HISTORY_IDENTITY_ROOT"
	const cutKey = "PGDRILL_TEST_HISTORY_IDENTITY_CUT"
	const exitCode = 73
	start := validEvents(validResult(t, "run", "one", model.DrillStatusPassed))[0]
	if root := os.Getenv(rootKey); root != "" {
		store := DirectoryStore{Path: root}
		sync := syncDirectory
		syncDirectory = func(path string) error {
			if os.Getenv(cutKey) == "staged" && filepath.Base(path) == identityStage {
				if _, err := os.Stat(filepath.Join(path, "identity.json")); err == nil {
					os.Exit(exitCode)
				}
			}
			if os.Getenv(cutKey) == "published" && filepath.Base(path) == "events" {
				os.Exit(exitCode)
			}
			return sync(path)
		}
		err := store.WriteEvent(t.Context(), start)
		t.Fatalf("missed crash point: %v", err)
	}
	for _, cut := range []string{"staged", "published"} {
		t.Run(cut, func(t *testing.T) {
			store := DirectoryStore{Path: filepath.Join(t.TempDir(), "history")}
			ctx := t.Context()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHistoryIdentityProcessExit$")
			cmd.Env = append(os.Environ(), rootKey+"="+store.Path, cutKey+"="+cut)
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != exitCode {
				t.Fatalf("%v: %s", err, output)
			}
			before, err := store.Verify(ctx)
			if err != nil || before.Events != 0 || before.TerminalReports != 0 {
				t.Fatalf("before retry: %+v %v", before, err)
			}
			want := 0
			if cut == "published" {
				want = 1
			}
			if before.Attempts != want || before.Runs != want {
				t.Fatalf("partial history: %+v", before)
			}
			if err := store.WriteEvent(ctx, start); err != nil {
				t.Fatal(err)
			}
			after, err := store.Verify(ctx)
			if err != nil || after.Runs != 1 || after.Attempts != 1 || after.Events != 1 {
				t.Fatalf("retry: %+v %v", after, err)
			}
		})
	}
}
