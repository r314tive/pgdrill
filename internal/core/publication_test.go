package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/publication"
	"github.com/r314tive/pgdrill/internal/checkpoint"
	"github.com/r314tive/pgdrill/internal/history"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

func TestPublicationRejectsConflictingEvidence(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	req := publication.Request{
		RunID:          "conflict",
		AttemptID:      "one",
		CheckpointPath: filepath.Join(root, "journal"),
		HistoryPath:    filepath.Join(root, "history"),
		ReportPath:     filepath.Join(root, "report.json"),
	}
	engine, run, _ := nativeAssuranceFixture(&fakeTarget{})
	run.ID, run.AttemptID = req.RunID, req.AttemptID
	store := checkpoint.DirectoryStore{Path: req.CheckpointPath}
	engine.Checkpoints = store
	engine.Sink = report.JSONFileSink{Path: req.ReportPath}
	h := history.DirectoryStore{Path: req.HistoryPath}
	lost := errors.New("terminal delivery interrupted")
	var terminal model.RunEvent
	engine.EventSink = EventSinkFunc(func(ctx context.Context, event model.RunEvent) error {
		if event.Type == model.RunEventFinished {
			terminal = event
			return lost
		}
		return h.WriteEvent(ctx, event)
	})
	if _, err := engine.Run(ctx, run); !errors.Is(err, lost) {
		t.Fatal(err)
	}
	plan, err := publication.Reconcile(ctx, req, "")
	if err != nil || !plan.AppendTerminal {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	record, err := h.ShowAttempt(ctx, run.ID, run.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	prefix := record.Attempts[0]
	if prefix.Report != nil || uint64(len(prefix.Events)) != terminal.Sequence-1 {
		t.Fatal("plan changed history")
	}
	reject := func(q publication.Request, want string) {
		t.Helper()
		if _, err := publication.Reconcile(ctx, q, ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("expected %q, got %v", want, err)
		}
	}
	alternate := req
	alternate.HistoryPath = filepath.Join(root, "other")
	for i, event := range prefix.Events {
		if i == 0 {
			event.OccurredAt = event.OccurredAt.Add(-time.Second)
		}
		if err := (history.DirectoryStore{Path: alternate.HistoryPath}).WriteEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	reject(alternate, "prefix digest")
	alternate = req
	alternate.ReportPath = filepath.Join(root, "link")
	if err := os.Symlink(req.ReportPath, alternate.ReportPath); err == nil {
		reject(alternate, "regular file")
	}
	changed, err := report.ReadJSONFile(req.ReportPath)
	if err != nil {
		t.Fatal(err)
	}
	changed.FinishedAt = changed.FinishedAt.Add(time.Nanosecond)
	alternate.ReportPath = filepath.Join(root, "changed.json")
	if err := (report.JSONFileSink{Path: alternate.ReportPath}).Write(ctx, changed); err != nil {
		t.Fatal(err)
	}
	reject(alternate, "report disagrees")
	terminal.Message = "different immutable payload"
	if err := h.WriteEvent(ctx, terminal); err != nil {
		t.Fatal(err)
	}
	reject(req, "conflicting terminal event")
	if _, err := publication.Reconcile(ctx, req, plan.Digest); err == nil {
		t.Fatal("applied stale evidence")
	}
	cursor, err := store.Execution(ctx, plan.Identity)
	if err != nil || cursor.Phase != model.ExecutionReported {
		t.Fatalf("cursor=%s err=%v", cursor.Phase, err)
	}
	after, err := h.ShowAttempt(ctx, run.ID, run.AttemptID)
	if err != nil || after.Attempts[0].Report != nil {
		t.Fatal("conflict changed history")
	}
	ops, err := store.List(ctx, plan.Identity)
	if err != nil || len(ops) == 0 {
		t.Fatal("no operations")
	}
	op := ops[0]
	op.Reconciled = true
	if err := store.Save(ctx, op); err != nil {
		t.Fatal(err)
	}
	reject(req, "differs from journal")
}

func TestPublicationRedeliversWithoutHistory(t *testing.T) {
	ctx := t.Context()
	f := newDecisionFixture(t)
	engine, run := f.engine(&fakeTarget{})
	engine.EventSink = nil
	lost := errors.New("report directory unavailable")
	engine.Sink = evidenceSinkFunc(func(context.Context, model.DrillResult) error { return lost })
	if _, err := engine.Run(ctx, run); !errors.Is(err, lost) {
		t.Fatal(err)
	}
	req := publication.Request{RunID: run.ID, AttemptID: run.AttemptID, CheckpointPath: f.journal.Path, ReportPath: f.sink.Path}
	if _, err := publication.Reconcile(ctx, req, ""); err == nil {
		t.Fatal("accepted missing identity")
	}
	req.SpecDigest = run.Spec.Digest()
	for _, phase := range []model.ExecutionPhase{model.ExecutionDecided, model.ExecutionFinished} {
		plan, err := publication.Reconcile(ctx, req, "")
		if err != nil || plan.Phase != phase || !plan.RestoreReport || plan.SaveReport || plan.AppendTerminal || plan.Finish != (phase == model.ExecutionDecided) {
			t.Fatalf("plan=%+v err=%v", plan, err)
		}
		if _, err := os.Stat(req.ReportPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("inspection wrote report: %v", err)
		}
		done, err := publication.Reconcile(ctx, req, plan.Digest)
		if err != nil || done.RestoreReport || done.Phase != model.ExecutionFinished || done.Status != model.DrillStatusPassed {
			t.Fatalf("done=%+v err=%v", done, err)
		}
		if err := os.WriteFile(req.ReportPath, []byte("truncated"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := publication.Reconcile(ctx, req, ""); err == nil {
			t.Fatal("accepted truncated public file")
		}
		if err := os.Remove(req.ReportPath); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPublicationRepairsHistoryAfterPathReuse(t *testing.T) {
	ctx := t.Context()
	f := newDecisionFixture(t)
	engine, run := f.engine(&fakeTarget{})
	lost := errors.New("public write failed")
	engine.Sink = evidenceSinkFunc(func(context.Context, model.DrillResult) error { return lost })
	if _, err := engine.Run(ctx, run); !errors.Is(err, lost) {
		t.Fatal(err)
	}
	req := publication.Request{RunID: run.ID, AttemptID: run.AttemptID, HistoryPath: f.history.Path, CheckpointPath: f.journal.Path, ReportPath: f.sink.Path}
	first, err := publication.Reconcile(ctx, req, "")
	if err != nil || !first.RestoreReport || !first.Finish {
		t.Fatalf("plan=%+v err=%v", first, err)
	}
	other, next := f.engine(&fakeTarget{})
	next.AttemptID = "attempt-two"
	if _, err := other.Run(ctx, next); err != nil {
		t.Fatal(err)
	}
	if _, err := publication.Reconcile(ctx, req, first.Digest); err == nil {
		t.Fatal("accepted stale plan after path reuse")
	}
	plan, err := publication.Reconcile(ctx, req, "")
	if err != nil || plan.RestoreReport || plan.Finish || !plan.SaveReport || plan.SupersededBy == "" {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	done, err := publication.Reconcile(ctx, req, plan.Digest)
	if err != nil || done.Phase != model.ExecutionDecided || done.SaveReport || done.AppendTerminal {
		t.Fatalf("history repair=%+v err=%v", done, err)
	}
	visible, err := report.ReadJSONFile(req.ReportPath)
	if err != nil || visible.AttemptID != next.AttemptID {
		t.Fatalf("unrelated report replaced: %v", err)
	}
	req.ReportPath = filepath.Join(t.TempDir(), "archive", "one.json")
	plan, err = publication.Reconcile(ctx, req, "")
	if err != nil || !plan.RestoreReport || !plan.Finish {
		t.Fatalf("redelivery=%+v err=%v", plan, err)
	}
	done, err = publication.Reconcile(ctx, req, plan.Digest)
	if err != nil || done.Phase != model.ExecutionFinished || done.ReportDigest != first.ReportDigest {
		t.Fatalf("delivery=%+v err=%v", done, err)
	}
}

func TestPublicationLegacyReportedRequiresPublicFile(t *testing.T) {
	ctx := t.Context()
	f := newDecisionFixture(t)
	engine, run := f.engine(&fakeTarget{})
	lost := errors.New("terminal write failed")
	engine.EventSink = EventSinkFunc(func(ctx context.Context, e model.RunEvent) error {
		if e.Type == model.RunEventFinished {
			return lost
		}
		return f.history.WriteEvent(ctx, e)
	})
	if _, err := engine.Run(ctx, run); !errors.Is(err, lost) {
		t.Fatal(err)
	}
	// Model a pre-upgrade cursor. v2 hashed compact JSON and had neither a
	// staged source nor a terminal event attribute binding the report.
	id := model.AttemptIdentity{RunID: run.ID, AttemptID: run.AttemptID, SpecDigest: run.Spec.Digest()}
	cursor, err := f.journal.Execution(ctx, id)
	if err != nil || cursor.Phase != model.ExecutionReported {
		t.Fatalf("phase=%s err=%v", cursor.Phase, err)
	}
	r, err := report.ReadJSONFile(f.sink.Path)
	if err != nil {
		t.Fatal(err)
	}
	cursor.Schema = model.ExecutionSchemaV2
	cursor.ReportSizeBytes = 0
	cursor.ReportDigest, err = model.ReportDigest(r)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(cursor)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(f.journal.Path, "*.owner", "execution.json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("cursor files=%v err=%v", paths, err)
	}
	if err := os.WriteFile(paths[0], data, 0600); err != nil {
		t.Fatal(err)
	}
	req := publication.Request{RunID: run.ID, AttemptID: run.AttemptID, HistoryPath: f.history.Path, CheckpointPath: f.journal.Path, ReportPath: f.sink.Path + ".missing"}
	if _, err := publication.Reconcile(ctx, req, ""); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy missing projection: %v", err)
	}
	req.ReportPath = f.sink.Path
	plan, err := publication.Reconcile(ctx, req, "")
	if err != nil || !plan.AppendTerminal || plan.RestoreReport || !plan.Finish {
		t.Fatalf("legacy plan=%+v err=%v", plan, err)
	}
	done, err := publication.Reconcile(ctx, req, plan.Digest)
	if err != nil || done.Phase != model.ExecutionFinished || done.ReportDigest != cursor.ReportDigest {
		t.Fatalf("legacy delivery=%+v err=%v", done, err)
	}
}

func TestPublicationRejectsAliasOfPrivateSource(t *testing.T) {
	ctx := t.Context()
	f := newDecisionFixture(t)
	engine, run := f.engine(&fakeTarget{})
	lost := errors.New("public write failed")
	engine.Sink = evidenceSinkFunc(func(context.Context, model.DrillResult) error { return lost })
	if _, e := engine.Run(ctx, run); !errors.Is(e, lost) {
		t.Fatal(e)
	}
	paths, e := filepath.Glob(filepath.Join(f.journal.Path, "*.delivery", "*.json"))
	if e != nil || len(paths) != 1 {
		t.Fatal(paths, e)
	}
	if e = os.Link(paths[0], f.sink.Path); e != nil {
		t.Fatal(e)
	}
	req := publication.Request{RunID: run.ID, AttemptID: run.AttemptID, HistoryPath: f.history.Path, CheckpointPath: f.journal.Path, ReportPath: f.sink.Path}
	if _, err := publication.Reconcile(ctx, req, ""); err == nil || !strings.Contains(err.Error(), "independent") {
		t.Fatalf("aliased file accepted: %v", err)
	}
}
