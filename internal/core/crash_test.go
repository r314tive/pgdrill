package core

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/publication"
	"github.com/r314tive/pgdrill/internal/checkpoint"
	"github.com/r314tive/pgdrill/internal/history"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

type interceptJournal struct {
	Journal
	after func(model.Execution) error
}

func (s interceptJournal) Advance(ctx context.Context, prev, next model.Execution) error {
	if err := s.Journal.Advance(ctx, prev, next); err != nil {
		return err
	}
	return s.after(next)
}

func (s interceptJournal) Decide(ctx context.Context, prev, next model.Execution, c report.Candidate) error {
	if err := s.Journal.Decide(ctx, prev, next, c); err != nil {
		return err
	}
	return s.after(next)
}

// Exit inside the engine, bypassing defers. The parent reopens the store
// independently and tries the original request against the same directory.
func TestExecutionProcessExit(t *testing.T) {
	const rootKey = "PGDRILL_TEST_CRASH_ROOT"
	const cutKey = "PGDRILL_TEST_CRASH_AT"
	const exitCode = 73
	if root := os.Getenv(rootKey); root != "" {
		engine, req, _ := nativeAssuranceFixture(&fakeTarget{})
		req.ID = "crash-run"
		req.AttemptID = "crash-attempt"
		cut := func(name string) {
			if name == os.Getenv(cutKey) {
				os.Exit(exitCode)
			}
		}
		engine.Checkpoints = interceptJournal{checkpoint.DirectoryStore{Path: root}, func(e model.Execution) error {
			cut(string(e.Phase) + "/" + string(e.Stage))
			return nil
		}}
		if os.Getenv(cutKey) == "staged" {
			engine.Checkpoints = stageHook{engine.Checkpoints, func(r report.Candidate) error {
				// The parent needs a lookup key to inspect the candidate.
				// Reconcile must never receive it as a decision.
				fmt.Fprintln(os.Stdout, r.Identity().Digest)
				cut("staged")
				return nil
			}}
		}
		engine.Sink = evidenceSinkFunc(func(ctx context.Context, r model.DrillResult) error {
			cut("before-report")
			if err := (report.JSONFileSink{Path: root + ".json"}).Write(ctx, r); err != nil {
				return err
			}
			cut("report")
			return nil
		})
		engine.EventSink = EventSinkFunc(func(ctx context.Context, e model.RunEvent) error {
			if err := (history.DirectoryStore{Path: root + ".history"}).WriteEvent(ctx, e); err != nil {
				return err
			}
			if e.Type == model.RunEventFinished {
				cut("terminal")
			}
			return nil
		})
		result, err := engine.Run(t.Context(), req)
		t.Fatalf("missed crash point: %s %v", result.Status, err)
	}
	for _, tc := range []struct {
		cut   string
		phase model.ExecutionPhase
		stage model.DrillStage
	}{
		{"claimed/", model.ExecutionClaimed, ""},
		{"stage_running/target_preparation", model.ExecutionRunning, model.DrillStageTargetPreparation},
		{"stage_completed/restore_execution", model.ExecutionCompleted, model.DrillStageRestoreExecution},
		{"stage_running/target_cleanup", model.ExecutionRunning, model.DrillStageTargetCleanup},
		{"stage_completed/target_cleanup", model.ExecutionCompleted, model.DrillStageTargetCleanup},
		{"publishing/policy_evaluation", model.ExecutionPublishing, model.DrillStagePolicyEvaluation},
		{"staged", model.ExecutionPublishing, model.DrillStagePolicyEvaluation},
		{"decided/policy_evaluation", model.ExecutionDecided, model.DrillStagePolicyEvaluation},
		{"before-report", model.ExecutionDecided, model.DrillStagePolicyEvaluation},
		{"report", model.ExecutionDecided, model.DrillStagePolicyEvaluation},
		{"reported/policy_evaluation", model.ExecutionReported, model.DrillStagePolicyEvaluation},
		{"terminal", model.ExecutionReported, model.DrillStagePolicyEvaluation},
		{"finished/policy_evaluation", model.ExecutionFinished, model.DrillStagePolicyEvaluation},
	} {
		t.Run(tc.cut, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			root := filepath.Join(t.TempDir(), "store")
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestExecutionProcessExit$")
			cmd.Env = append(os.Environ(), rootKey+"="+root, cutKey+"="+tc.cut)
			// Stdout carries only the lookup key. Runtime diagnostics on
			// stderr must not become part of the digest.
			out, err := cmd.Output()
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatalf("expected child exit %d, got %v: %s", exitCode, err, out)
			}
			if exit.ExitCode() != exitCode {
				t.Fatalf("%v: %s%s", err, out, exit.Stderr)
			}
			target := &fakeTarget{}
			engine, req, provider := nativeAssuranceFixture(target)
			req.ID = "crash-run"
			req.AttemptID = "crash-attempt"
			store := checkpoint.DirectoryStore{Path: root}
			engine.Checkpoints = store
			id := model.AttemptIdentity{RunID: req.ID, AttemptID: req.AttemptID, SpecDigest: req.Spec.Digest()}
			visible := tc.cut == "report" || tc.phase == model.ExecutionReported || tc.phase == model.ExecutionFinished
			if visible {
				r, err := report.ReadJSONFile(root + ".json")
				if err != nil || r.Status != model.DrillStatusPassed || r.AttemptID != id.AttemptID || r.ID != id.RunID || r.SpecDigest != id.SpecDigest {
					t.Fatalf("durable report: %s %v", r.Status, err)
				}
			} else if _, err := os.Stat(root + ".json"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected report: %v", err)
			}
			if tc.phase != model.ExecutionClaimed {
				h, err := (history.DirectoryStore{Path: root + ".history"}).ShowAttempt(ctx, id.RunID, id.AttemptID)
				if err != nil || len(h.Attempts) != 1 || len(h.Attempts[0].Events) == 0 {
					t.Fatalf("history: %v", err)
				}
				// The engine exits before the CLI can save the history copy,
				// even at the last cut after the finished transition.
				if h.Attempts[0].Report != nil {
					t.Fatal("history report present before CLI persistence")
				}
				events := h.Attempts[0].Events
				if (events[len(events)-1].Type == model.RunEventFinished) != (tc.cut == "terminal" || tc.phase == model.ExecutionFinished) {
					t.Fatal("unexpected terminal event")
				}
			}
			state, err := store.Execution(ctx, id)
			if err != nil || state.Phase != tc.phase || state.Stage != tc.stage {
				t.Fatalf("cursor=%+v err=%v", state, err)
			}
			if tc.cut == "staged" || tc.cut == "before-report" {
				digest := state.ReportDigest
				if tc.cut == "staged" {
					if digest != "" {
						t.Fatal("staging selected a report before the decision")
					}
					digest = strings.TrimSpace(string(out))
				}
				candidate, err := store.StagedReport(ctx, id, digest)
				if err != nil || candidate.Status != model.DrillStatusPassed {
					t.Fatalf("private candidate after process exit: %s (%v)", candidate.Status, err)
				}
			}
			if (state.Status == model.DrillStatusPassed) != (tc.phase == model.ExecutionDecided || tc.phase == model.ExecutionReported || tc.phase == model.ExecutionFinished) {
				t.Fatalf("verdict %q", state.Status)
			}
			if err := checkRecoveryCursor(ctx, store, id); (err != nil) != (tc.stage == model.DrillStagePolicyEvaluation) {
				t.Fatalf("recovery: %v", err)
			}
			request := publication.Request{RunID: id.RunID, AttemptID: id.AttemptID, ReportPath: root + ".json", HistoryPath: root + ".history", CheckpointPath: root}
			plan, planErr := publication.Reconcile(ctx, request, "")
			if tc.phase == model.ExecutionDecided || tc.phase == model.ExecutionReported || tc.phase == model.ExecutionFinished {
				wantTerminal := tc.phase == model.ExecutionDecided || tc.cut == "reported/policy_evaluation"
				if planErr != nil || plan.RestoreReport == visible || plan.AppendTerminal != wantTerminal ||
					!plan.SaveReport || plan.Finish != (tc.phase != model.ExecutionFinished) {
					t.Fatalf("publication plan: %+v %v", plan, planErr)
				}
				if _, err := publication.Reconcile(ctx, request, "stale"); err == nil {
					t.Fatal("accepted stale plan")
				}
				release, err := store.AcquireAttempt(id)
				if err != nil {
					t.Fatal(err)
				}
				_, err = publication.Reconcile(ctx, request, plan.Digest)
				release()
				if !errors.Is(err, checkpoint.ErrAttemptBusy) {
					t.Fatalf("concurrent recovery: %v", err)
				}
				done, err := publication.Reconcile(ctx, request, plan.Digest)
				if err != nil || done.RestoreReport || done.Finish || done.AppendTerminal || done.SaveReport {
					t.Fatalf("publication apply: %+v %v", done, err)
				}
				if _, err := publication.Reconcile(ctx, request, plan.Digest); err == nil {
					t.Fatal("reused old confirmation")
				}
				again, err := publication.Reconcile(ctx, request, done.Digest)
				if err != nil || again != done {
					t.Fatalf("unstable reconciliation: %v", err)
				}
				assertRepairedDecision(t, ctx, request, state)
			} else if planErr == nil {
				t.Fatal("accepted unconfirmed publication")
			}
			engine.EventSink = EventSinkFunc(func(context.Context, model.RunEvent) error { t.Fatal("replayed event"); return nil })
			if _, err := engine.Run(ctx, req); err == nil || errors.Is(err, checkpoint.ErrAttemptBusy) || len(target.calls)+len(provider.calls) != 0 {
				t.Fatalf("replay: %v", err)
			}
		})
	}
}

// Read each destination independently of the plan returned by Reconcile.
// A self-consistent set of copies of a different report must also fail.
func assertRepairedDecision(t *testing.T, ctx context.Context, req publication.Request, original model.Execution) {
	t.Helper()
	want := original
	want.Phase = model.ExecutionFinished
	cursor, err := (checkpoint.DirectoryStore{Path: req.CheckpointPath}).Execution(ctx, original.Identity)
	if err != nil || cursor != want {
		t.Fatalf("journal after repair: got %+v, want %+v (%v)", cursor, want, err)
	}

	body, err := os.ReadFile(req.ReportPath)
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(body))
	if digest != original.ReportDigest || int64(len(body)) != original.ReportSizeBytes {
		t.Fatalf("public report differs from decision: %s (%d bytes)", digest, len(body))
	}

	h, err := (history.DirectoryStore{Path: req.HistoryPath}).ShowAttempt(ctx, req.RunID, req.AttemptID)
	if err != nil || len(h.Attempts) != 1 || h.Attempts[0].Report == nil {
		t.Fatalf("missing history report after repair: %v", err)
	}
	attempt := h.Attempts[0]
	id, err := report.IdentifyProduced(*attempt.Report)
	if err != nil || id.Digest != original.ReportDigest || id.SizeBytes != original.ReportSizeBytes {
		t.Fatalf("history report differs from decision: %+v (%v)", id, err)
	}
	event, err := original.TerminalEvent()
	if err != nil || len(attempt.Events) == 0 || !reflect.DeepEqual(attempt.Events[len(attempt.Events)-1], event) {
		t.Fatalf("terminal event differs from decision: %v", err)
	}
}

func TestCursorWriteFailureStillCleansOwnedTarget(t *testing.T) {
	target := &fakeTarget{}
	engine, req, _ := nativeAssuranceFixture(target)
	lost := errors.New("lost acknowledgement after preparation")
	engine.Checkpoints = interceptJournal{engine.Checkpoints, func(e model.Execution) error {
		if e.Phase == model.ExecutionCompleted && e.Stage == model.DrillStageTargetPreparation {
			return lost
		}
		return nil
	}}
	engine.Sink = evidenceSinkFunc(func(context.Context, model.DrillResult) error { t.Fatal("published despite uncertainty"); return nil })
	result, err := engine.Run(t.Context(), req)
	if !errors.Is(err, lost) || result.Status == model.DrillStatusPassed || !slices.Contains(target.calls, "destroy") {
		t.Fatalf("result=%s calls=%v err=%v", result.Status, target.calls, err)
	}
}

func TestTerminalPublicationBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name              string
		failAt            model.ExecutionPhase
		eventError        bool
		expected          model.ExecutionPhase
		reports, terminal int
	}{
		{"before report", model.ExecutionPublishing, false, model.ExecutionPublishing, 0, 0},
		{"decision ack lost", model.ExecutionDecided, false, model.ExecutionDecided, 0, 0},
		{"after report", model.ExecutionReported, false, model.ExecutionReported, 1, 0},
		{"terminal ack missing", "", true, model.ExecutionReported, 1, 3},
		{"success", "", false, model.ExecutionFinished, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, req, _ := nativeAssuranceFixture(&fakeTarget{})
			req.ID = "publication"
			req.AttemptID = "one"
			store := checkpoint.NewMemoryStore()
			lost := errors.New("lost acknowledgement")
			reports, terminal := 0, 0
			var original model.RunEvent
			engine.Checkpoints = interceptJournal{store, func(e model.Execution) error {
				if e.Phase == tc.failAt {
					return lost
				}
				return nil
			}}
			engine.Sink = evidenceSinkFunc(func(context.Context, model.DrillResult) error { reports++; return nil })
			engine.EventSink = EventSinkFunc(func(_ context.Context, e model.RunEvent) error {
				if e.Type == model.RunEventFinished {
					if terminal == 0 {
						original = e
					} else if !reflect.DeepEqual(original, e) {
						t.Fatal("terminal retry changed payload")
					}
					terminal++
					if tc.eventError {
						return lost
					}
				}
				return nil
			})
			result, err := engine.Run(t.Context(), req)
			if tc.eventError || tc.failAt != "" {
				if !errors.Is(err, lost) {
					t.Fatalf("expected publication error, got %v", err)
				}
			} else if err != nil || result.Status != model.DrillStatusPassed {
				t.Fatalf("result=%s err=%v", result.Status, err)
			}
			id := model.AttemptIdentity{RunID: req.ID, AttemptID: req.AttemptID, SpecDigest: req.Spec.Digest()}
			state, err := store.Execution(t.Context(), id)
			if err != nil || state.Phase != tc.expected || reports != tc.reports || terminal != tc.terminal {
				t.Fatalf("state=%+v reports=%d terminal=%d err=%v", state, reports, terminal, err)
			}
		})
	}
}
