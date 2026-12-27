package core

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/application/publication"
	"github.com/r314tive/pgdrill/internal/checkpoint"
	"github.com/r314tive/pgdrill/internal/history"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

type decisionFixture struct {
	journal checkpoint.DirectoryStore
	history history.DirectoryStore
	sink    report.JSONFileSink
}

func newDecisionFixture(t *testing.T) decisionFixture {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "report.json")
	return decisionFixture{
		journal: checkpoint.DirectoryStore{Path: checkpoint.PathForReport(path)},
		history: history.DirectoryStore{Path: filepath.Join(root, "history")},
		sink:    report.JSONFileSink{Path: path},
	}
}

func (f decisionFixture) engine(target *fakeTarget) (Engine, DrillRequest) {
	engine, req, _ := nativeAssuranceFixture(target)
	req.ID, req.AttemptID = "decision-run", "attempt-one"
	engine.Checkpoints, engine.EventSink, engine.Sink = f.journal, f.history, f.sink
	return engine, req
}

func (f decisionFixture) assertDelivery(t *testing.T, req DrillRequest, status model.DrillStatus) {
	t.Helper()
	ctx := t.Context()
	id := model.AttemptIdentity{RunID: req.ID, AttemptID: req.AttemptID, SpecDigest: req.Spec.Digest()}
	cursor, err := f.journal.Execution(ctx, id)
	if err != nil || cursor.Phase != model.ExecutionFinished || cursor.Status != status {
		t.Fatalf("journal phase=%q status=%q err=%v", cursor.Phase, cursor.Status, err)
	}
	terminal, err := cursor.TerminalEvent()
	if err != nil {
		t.Fatal(err)
	}
	record, err := f.history.ShowAttempt(ctx, id.RunID, id.AttemptID)
	if err != nil || len(record.Attempts) != 1 {
		t.Fatalf("history attempts=%d err=%v", len(record.Attempts), err)
	}
	events := record.Attempts[0].Events
	if len(events) == 0 || !reflect.DeepEqual(events[len(events)-1], terminal) {
		t.Fatalf("history does not end with journaled event %v", terminal)
	}

	// Simulate the CLI stopping before its post-engine history save. Check
	// that the original verdict is still deliverable from persisted evidence.
	request := publication.Request{RunID: id.RunID, AttemptID: id.AttemptID, HistoryPath: f.history.Path, CheckpointPath: f.journal.Path, ReportPath: f.sink.Path}
	plan, err := publication.Reconcile(ctx, request, "")
	if err != nil || plan.Status != status {
		t.Fatalf("inspect publication: %+v err=%v", plan, err)
	}
	done, err := publication.Reconcile(ctx, request, plan.Digest)
	if err != nil || done.Status != status || done.AppendTerminal || done.Finish || done.SaveReport {
		t.Fatalf("complete publication: %+v err=%v", done, err)
	}
}

func TestDecisionCancellationDuringPublicWrite(t *testing.T) {
	f := newDecisionFixture(t)
	engine, req := f.engine(&fakeTarget{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	writes := 0
	engine.Sink = evidenceSinkFunc(func(write context.Context, r model.DrillResult) error {
		writes++
		if err := f.sink.Write(write, r); err != nil {
			return err
		}
		if writes != 1 {
			return nil
		}
		cancel()
		id := model.AttemptIdentity{RunID: req.ID, AttemptID: req.AttemptID, SpecDigest: req.Spec.Digest()}
		cursor, err := f.journal.Execution(t.Context(), id)
		if err != nil || cursor.Status != model.DrillStatusPassed {
			t.Errorf("public write preceded durable verdict: status=%q err=%v", cursor.Status, err)
		}
		visible, err := report.ReadJSONFile(f.sink.Path)
		if err != nil {
			return err
		}
		var metrics strings.Builder
		if err := report.WritePrometheus(&metrics, visible); err != nil {
			return err
		}
		for _, line := range strings.Split(metrics.String(), "\n") {
			if strings.HasPrefix(line, "pgdrill_drill_status{") && strings.HasSuffix(line, `status="passed"} 1`) {
				return nil
			}
		}
		return errors.New("passed verdict missing from public metrics")
	})
	r, err := engine.Run(ctx, req)
	if err != nil || writes != 1 || r.Status != model.DrillStatusPassed {
		t.Fatalf("result=%q writes=%d err=%v", r.Status, writes, err)
	}
	f.assertDelivery(t, req, model.DrillStatusPassed)
}

func TestDecisionRejectedStartPreservesPreviousReport(t *testing.T) {
	f := newDecisionFixture(t)
	engine, req := f.engine(&fakeTarget{})
	original, err := engine.Run(t.Context(), req)
	if err != nil || original.Status != model.DrillStatusPassed {
		t.Fatalf("first run: %q err=%v", original.Status, err)
	}
	before, err := os.ReadFile(f.sink.Path)
	if err != nil {
		t.Fatal(err)
	}
	target := &fakeTarget{}
	other, conflict := f.engine(target)
	conflict = nativeRequestWithPolicy(t, conflict, model.RecoveryPolicy{MaximumRTO: "1h"})
	if conflict.Spec.Digest() == original.SpecDigest {
		t.Fatal("expected a conflicting spec")
	}
	if _, err := other.Run(t.Context(), conflict); err == nil || len(target.calls) != 0 {
		t.Fatalf("conflicting start: calls=%v err=%v", target.calls, err)
	}
	after, err := os.ReadFile(f.sink.Path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("conflicting start replaced the public report: %v", err)
	}
	f.assertDelivery(t, req, model.DrillStatusPassed)
}

func TestDecisionFlushesPendingEventBeforeTerminalProof(t *testing.T) {
	f := newDecisionFixture(t)
	engine, req := f.engine(&fakeTarget{})
	attempts := 0
	var pending model.RunEvent
	fault := errors.New("temporary history outage")
	engine.EventSink = EventSinkFunc(func(ctx context.Context, event model.RunEvent) error {
		if event.Type == model.RunEventStageCompleted && event.Stage == model.DrillStagePolicyEvaluation {
			attempts++
			if attempts == 1 {
				pending = event
			} else if !reflect.DeepEqual(pending, event) {
				t.Fatal("retry changed pending event")
			}
			if attempts <= 2 {
				return fault
			}
		}
		return f.history.WriteEvent(ctx, event)
	})
	r, err := engine.Run(t.Context(), req)
	if !errors.Is(err, fault) || attempts != 3 || r.Status != model.DrillStatusFailed {
		t.Fatalf("result=%q attempts=%d err=%v", r.Status, attempts, err)
	}
	f.assertDelivery(t, req, model.DrillStatusFailed)
}

type stageHook struct {
	Journal
	after func(report.Candidate) error
}

func (h stageHook) StageReport(ctx context.Context, r report.Candidate) error {
	if err := h.Journal.StageReport(ctx, r); err != nil {
		return err
	}
	return h.after(r)
}

func TestDecisionStagingBoundary(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "cancel"
		if fail {
			name = "lost acknowledgement"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			engine, req, _ := nativeAssuranceFixture(&fakeTarget{})
			req.ID = "stage"
			req.AttemptID = "one"
			store := checkpoint.NewMemoryStore()
			fault := errors.New("stage ack lost")
			var staged, writes []model.DrillStatus
			engine.Checkpoints = stageHook{store, func(r report.Candidate) error {
				staged = append(staged, r.Status())
				if fail {
					return fault
				}
				cancel()
				return nil
			}}
			engine.Sink = evidenceSinkFunc(func(_ context.Context, r model.DrillResult) error { writes = append(writes, r.Status); return nil })
			result, err := engine.Run(ctx, req)
			id := model.AttemptIdentity{RunID: req.ID, AttemptID: req.AttemptID, SpecDigest: req.Spec.Digest()}
			cursor, readErr := store.Execution(t.Context(), id)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if fail {
				if !errors.Is(err, fault) || len(writes) != 0 || result.ID != "" || cursor.Phase != model.ExecutionPublishing || cursor.ReportDigest != "" {
					t.Fatalf("uncommitted candidate exposed: %+v %v %v", cursor, writes, err)
				}
				return
			}
			if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(staged, []model.DrillStatus{model.DrillStatusPassed, model.DrillStatusAborted}) || !reflect.DeepEqual(writes, staged[1:]) || cursor.Status != model.DrillStatusAborted {
				t.Fatalf("staged=%v writes=%v cursor=%+v err=%v", staged, writes, cursor, err)
			}
			chosen, err := store.StagedReport(t.Context(), id, cursor.ReportDigest)
			if err != nil || !reflect.DeepEqual(chosen, result) {
				t.Fatalf("wrong candidate: %v", err)
			}
		})
	}
}

type rejectOperationSave struct{ Journal }

func (rejectOperationSave) Save(context.Context, model.OperationCheckpoint) error {
	return errors.New("operation update unavailable")
}

func TestDecisionRepairBindsActualFailureJournal(t *testing.T) {
	f := newDecisionFixture(t)
	engine, req := f.engine(&fakeTarget{})
	engine.Checkpoints = rejectOperationSave{f.journal}
	r, err := engine.Run(t.Context(), req)
	if err == nil || r.Status != model.DrillStatusFailed {
		t.Fatalf("status=%s err=%v", r.Status, err)
	}
	id := model.AttemptIdentity{RunID: r.ID, AttemptID: r.AttemptID, SpecDigest: r.SpecDigest}
	ops, err := f.journal.List(t.Context(), id)
	if err != nil || len(ops) == 0 || reflect.DeepEqual(ops, r.Operations) {
		t.Fatalf("expected unpersisted operation updates: %v", err)
	}
	f.assertDelivery(t, req, r.Status)
	op := ops[0]
	op.State = model.OperationStateUnknown
	if err := f.journal.Save(t.Context(), op); err != nil {
		t.Fatal(err)
	}
	_, err = publication.Reconcile(t.Context(), publication.Request{RunID: r.ID, AttemptID: r.AttemptID, HistoryPath: f.history.Path, CheckpointPath: f.journal.Path, ReportPath: f.sink.Path}, "")
	if err == nil || !strings.Contains(err.Error(), "failure journal") {
		t.Fatalf("accepted changed journal: %v", err)
	}
}

func TestDecisionIsolatedFromJournalAndSink(t *testing.T) {
	f := newDecisionFixture(t)
	engine, req := f.engine(&fakeTarget{})
	var staged report.Candidate
	engine.Checkpoints = stageHook{f.journal, func(c report.Candidate) error {
		staged = c
		view, err := c.Result()
		if err != nil {
			return err
		}
		view.Evidence[0].Attributes["mutated"] = "after-stage"
		clear(c.Bytes())
		return nil
	}}
	r, err := engine.Run(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !staged.Valid() || r.Evidence[0].Attributes["mutated"] != "" {
		t.Fatal("journal changed the result")
	}
	r.Evidence[0].Attributes["mutated"] = "after-return"
	public, err := os.ReadFile(f.sink.Path)
	if err != nil || !staged.Matches(public) {
		t.Fatalf("public bytes differ from selected candidate: %v", err)
	}
	f.assertDelivery(t, req, model.DrillStatusPassed)
}
