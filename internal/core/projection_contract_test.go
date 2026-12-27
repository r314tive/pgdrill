package core

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/application/publication"
	"github.com/r314tive/pgdrill/internal/model"
)

func TestPublicationInspectsImmutableHistoryBeforePublicRestore(t *testing.T) {
	f := newDecisionFixture(t)
	engine, req := f.engine(&fakeTarget{})
	ctx := t.Context()
	if _, err := engine.Run(ctx, req); err != nil {
		t.Fatal(err)
	}
	f.assertDelivery(t, req, model.DrillStatusPassed)
	request := publication.Request{RunID: req.ID, AttemptID: req.AttemptID, HistoryPath: f.history.Path, CheckpointPath: f.journal.Path, ReportPath: f.sink.Path}
	inspect := func() publication.Plan {
		t.Helper()
		plan, err := publication.Reconcile(ctx, request, "")
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	files, err := filepath.Glob(filepath.Join(f.history.Path, "runs", "*", "attempts", "*", "summary.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("history summaries %v: %v", files, err)
	}
	summary := files[0]
	original, err := os.ReadFile(summary)
	if err != nil {
		t.Fatal(err)
	}
	done := inspect()
	// Simulate process loss after the immutable report link, before the index.
	if err = os.Remove(summary); err != nil {
		t.Fatal(err)
	}
	repair := inspect()
	if !repair.RepairSummary || repair.SaveReport || repair.Digest == done.Digest {
		t.Fatalf("summary repair not bound to plan: %+v", repair)
	}
	if _, err = publication.Reconcile(ctx, request, done.Digest); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("previous plan authorized repair: %v", err)
	}
	if _, err = os.Stat(summary); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("summary changed without approval: %v", err)
	}
	if final, err := publication.Reconcile(ctx, request, repair.Digest); err != nil || final != done {
		t.Fatalf("repair: %+v %v", final, err)
	}
	if b, err := os.ReadFile(summary); err != nil || !bytes.Equal(b, original) {
		t.Fatalf("recreated summary differs: %v", err)
	}
	if err = os.Remove(f.sink.Path); err != nil {
		t.Fatal(err)
	}
	restore := inspect()
	if !restore.RestoreReport {
		t.Fatal("missing restore action")
	}
	attempt := filepath.Dir(summary)
	run := filepath.Dir(filepath.Dir(attempt))
	events, err := filepath.Glob(filepath.Join(attempt, "events", "*.json"))
	if err != nil || len(events) == 0 {
		t.Fatalf("history events %v: %v", events, err)
	}
	terminal := events[len(events)-1]
	for _, path := range []string{
		filepath.Join(attempt, "report.json"), summary, terminal,
		filepath.Join(run, "spec.json"), filepath.Join(run, "identity.json"),
		filepath.Join(attempt, "identity.json"),
	} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, append(b, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		for _, confirm := range []string{"", restore.Digest} {
			if _, err = publication.Reconcile(ctx, request, confirm); err == nil || !strings.Contains(err.Error(), "immutable file") {
				t.Fatalf("%s: expected immutable conflict, got %v", path, err)
			}
			if _, err = os.Stat(f.sink.Path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("public report changed despite %s conflict: %v", path, err)
			}
		}
		if err = os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(terminal)
	if err != nil {
		t.Fatal(err)
	}
	extra := bytes.Replace(b, []byte("{"), []byte(`{"unexpected":true,`), 1)
	if err = os.WriteFile(terminal, extra, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = publication.Reconcile(ctx, request, restore.Digest); err == nil {
		t.Fatal("unexpected terminal field accepted")
	}
	if _, err = os.Stat(f.sink.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("public report changed with an unexpected terminal field: %v", err)
	}
	if err = os.WriteFile(terminal, b, 0600); err != nil {
		t.Fatal(err)
	}
	if final, err := publication.Reconcile(ctx, request, restore.Digest); err != nil || final != done {
		t.Fatalf("restore: %+v %v", final, err)
	}
}
