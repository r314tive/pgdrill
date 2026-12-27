package checkpoint

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

func TestExecutionCompareAndReplace(t *testing.T) {
	ctx := t.Context()
	id := admissionIntent(t).Operation.Identity
	initial := model.Execution{Schema: model.ExecutionSchema, Mode: model.DrillModeNative, Identity: id, Phase: model.ExecutionClaimed}
	for _, s := range []decisionStore{NewMemoryStore(), DirectoryStore{Path: privateCheckpointRoot(t)}} {
		release, err := s.AcquireAttempt(id)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		results := make(chan error, 2)
		for range 2 {
			go func() { results <- s.Advance(ctx, model.Execution{}, initial) }()
		}
		a, b := <-results, <-results
		if (a == nil) == (b == nil) {
			t.Fatalf("admission: %v / %v", a, b)
		}
		got, err := s.Execution(ctx, id)
		if err != nil || got != initial {
			t.Fatalf("state=%+v err=%v", got, err)
		}
	}
}

func TestCorruptExecutionCannotBeReplaced(t *testing.T) {
	id := admissionIntent(t).Operation.Identity
	s := DirectoryStore{Path: privateCheckpointRoot(t)}
	release, err := s.AcquireAttempt(id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	path := filepath.Join(s.ownerPath(id), "execution.json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	initial := model.Execution{Schema: model.ExecutionSchema, Mode: model.DrillModeNative, Identity: id, Phase: model.ExecutionClaimed}
	if err := s.Advance(t.Context(), model.Execution{}, initial); err == nil {
		t.Fatal("overwrote incomplete cursor")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "{" {
		t.Fatalf("changed cursor %q: %v", b, err)
	}
}

type decisionStore interface {
	deliveryStore
	Advance(context.Context, model.Execution, model.Execution) error
	Decide(context.Context, model.Execution, model.Execution, report.Candidate) error
	Execution(context.Context, model.AttemptIdentity) (model.Execution, error)
}

func pendingDecision(t *testing.T, store decisionStore, c report.Candidate, mode model.DrillMode) (model.Execution, model.Execution) {
	t.Helper()
	ctx := t.Context()
	id := c.Attempt()
	release, err := store.AcquireAttempt(id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	claimed := model.Execution{Schema: model.ExecutionSchema, Mode: mode, Identity: id, Phase: model.ExecutionClaimed}
	if err := store.Advance(ctx, model.Execution{}, claimed); err != nil {
		t.Fatal(err)
	}
	publishing := claimed
	publishing.Phase, publishing.Failed = model.ExecutionPublishing, true
	if err := store.Advance(ctx, claimed, publishing); err != nil {
		t.Fatal(err)
	}
	decision := publishing
	decision.Phase, decision.Status = model.ExecutionDecided, c.Status()
	decision.FailureJournalDigest, err = model.FailureJournalDigest(nil)
	if err != nil {
		t.Fatal(err)
	}
	identity := c.Identity()
	decision.ReportDigest, decision.ReportSizeBytes = identity.Digest, identity.SizeBytes
	return publishing, decision
}

func TestDecisionRequiresSelectedCandidate(t *testing.T) {
	for _, fault := range []string{"missing", "corrupt", "size", "status", "mode", "empty", "wrong candidate", "generic advance"} {
		for name, store := range map[string]decisionStore{"memory": NewMemoryStore(), "directory": DirectoryStore{Path: privateCheckpointRoot(t)}} {
			t.Run(fault+"/"+name, func(t *testing.T) {
				ctx := t.Context()
				r, k := deliveryFixture(t)
				mode := r.Spec.Mode
				if fault == "mode" {
					mode = model.DrillModeManaged
				}
				selected := mustPrepare(t, r)
				prev, next := pendingDecision(t, store, selected, mode)
				staged := selected
				if fault == "missing" {
					// A valid but unselected candidate must not authorize this decision.
					r.FinishedAt = r.FinishedAt.Add(1)
					staged = mustPrepare(t, r)
				}
				if err := store.StageReport(ctx, staged); err != nil {
					t.Fatal(err)
				}
				switch fault {
				case "empty":
					selected = report.Candidate{}
				case "wrong candidate":
					r.FinishedAt = r.FinishedAt.Add(1)
					selected = mustPrepare(t, r)
					if err := store.StageReport(ctx, selected); err != nil {
						t.Fatal(err)
					}
				case "size":
					next.ReportSizeBytes++
				case "status":
					next.Status = model.DrillStatusAborted
				case "corrupt":
					// Preserve the length and name while changing the bytes.
					bad := make([]byte, next.ReportSizeBytes)
					switch s := store.(type) {
					case DirectoryStore:
						if err := os.WriteFile(k.path(s.Path), bad, 0600); err != nil {
							t.Fatal(err)
						}
					case *MemoryStore:
						s.reports[k] = bad
					}
				}
				if err := next.ValidateAfter(prev); err != nil {
					t.Fatal(err)
				}
				var err error
				if fault == "generic advance" {
					err = store.Advance(ctx, prev, next)
				} else {
					err = store.Decide(ctx, prev, next, selected)
				}
				if err == nil {
					t.Fatal("committed without a matching candidate")
				}
				if got, err := store.Execution(ctx, k.id); err != nil || got != prev {
					t.Fatalf("cursor changed: %+v %v", got, err)
				}
			})
		}
	}
}

func TestHistoricalCandidateCannotAuthorizeNewDecision(t *testing.T) {
	r, err := report.ReadJSONFile("../../examples/pitr-report.json")
	if err != nil {
		t.Fatal(err)
	}
	old, err := report.IdentifyDecided(r)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../examples/pitr-report.json")
	if err != nil {
		t.Fatal(err)
	}
	key := reportKey{reportAttempt(r), old.Digest}
	if _, err := key.decode(raw); err != nil {
		t.Fatalf("cannot replay historical decision: %v", err)
	}
	decision := model.Execution{Identity: key.id, Mode: r.Spec.Mode, Status: r.Status,
		Publication: model.Publication{ReportDigest: key.digest, ReportSizeBytes: old.SizeBytes}}
	c, err := report.DecodeCandidate(raw, old.Digest)
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range []decisionStore{NewMemoryStore(), DirectoryStore{Path: privateCheckpointRoot(t)}} {
		release, err := store.AcquireAttempt(key.id)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if err := store.StageReport(t.Context(), c); err == nil {
			t.Fatal("staged historical candidate for new decision")
		}
	}
	if err := checkDecisionCandidate(decision, c, raw); err == nil || !strings.Contains(err.Error(), "current report schema") {
		t.Fatalf("expected historical schema rejection, got %v", err)
	}
}

func TestDecisionSelectsOneCandidate(t *testing.T) {
	for name, store := range map[string]decisionStore{"memory": NewMemoryStore(), "directory": DirectoryStore{Path: privateCheckpointRoot(t)}} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			r, k := deliveryFixture(t)
			aReport := mustPrepare(t, r)
			publishing, first := pendingDecision(t, store, aReport, r.Spec.Mode)
			if err := store.StageReport(ctx, aReport); err != nil {
				t.Fatal(err)
			}
			r.FinishedAt = r.FinishedAt.Add(1)
			bReport := mustPrepare(t, r)
			if err := store.StageReport(ctx, bReport); err != nil {
				t.Fatal(err)
			}
			identity := bReport.Identity()
			second := first
			second.ReportDigest, second.ReportSizeBytes = identity.Digest, identity.SizeBytes
			results := make(chan error, 2)
			go func() { results <- store.Decide(ctx, publishing, first, aReport) }()
			go func() { results <- store.Decide(ctx, publishing, second, bReport) }()
			a, b := <-results, <-results
			if (a == nil) == (b == nil) {
				t.Fatalf("expected one winner: %v / %v", a, b)
			}
			got, err := store.Execution(ctx, k.id)
			if err != nil || got != first && got != second {
				t.Fatalf("wrong decision: %+v %v", got, err)
			}
		})
	}
}

func TestDecisionRequiresDirectoryBarriers(t *testing.T) {
	ctx := t.Context()
	r, k := deliveryFixture(t)
	id := k.id
	store := DirectoryStore{Path: privateCheckpointRoot(t)}
	candidate := mustPrepare(t, r)
	publishing, decision := pendingDecision(t, store, candidate, r.Spec.Mode)
	if err := store.StageReport(ctx, candidate); err != nil {
		t.Fatal(err)
	}
	owner := store.ownerPath(id)
	original := syncDirectory
	t.Cleanup(func() { syncDirectory = original })
	fault := errors.New("directory sync failure")
	block := filepath.Dir(k.path(store.Path))
	syncDirectory = func(path string) error {
		if path == block {
			return fault
		}
		return original(path)
	}
	if err := store.Decide(ctx, publishing, decision, candidate); !errors.Is(err, fault) {
		t.Fatalf("delivery fault: %v", err)
	}
	if got, err := store.Execution(ctx, id); err != nil || got != publishing {
		t.Fatalf("decision preceded delivery sync: %+v %v", got, err)
	}
	block = filepath.Join(store.Path, attemptDirectoryName(id))
	if err := store.Decide(ctx, publishing, decision, candidate); !errors.Is(err, fault) {
		t.Fatalf("journal fault: %v", err)
	}
	if got, err := store.Execution(ctx, id); err != nil || got != publishing {
		t.Fatalf("decision preceded journal sync: %+v %v", got, err)
	}
	block = owner
	if err := store.Decide(ctx, publishing, decision, candidate); !errors.Is(err, fault) {
		t.Fatalf("owner fault: %v", err)
	}
	if got, err := store.Execution(ctx, id); err != nil || got != decision {
		t.Fatalf("missing visible decision: %+v %v", got, err)
	}
	if err := store.ConfirmDecision(ctx, decision); !errors.Is(err, fault) {
		t.Fatalf("acknowledged without owner sync: %v", err)
	}
	block = ""
	if err := store.ConfirmDecision(ctx, decision); err != nil {
		t.Fatal(err)
	}
	decision.ReportSizeBytes++
	if err := store.ConfirmDecision(ctx, decision); err == nil {
		t.Fatal("confirmed a different decision")
	}
}

func TestDecideScopesCandidateToOneTransition(t *testing.T) {
	for name, store := range map[string]decisionStore{"memory": NewMemoryStore(), "directory": DirectoryStore{Path: privateCheckpointRoot(t)}} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			r, key := deliveryFixture(t)
			c := mustPrepare(t, r)
			publishing, decision := pendingDecision(t, store, c, r.Spec.Mode)
			if err := store.StageReport(ctx, c); err != nil {
				t.Fatal(err)
			}
			// A consumer can mutate both views without changing this decision.
			r.Spec.Cluster = "changed"
			clear(c.Bytes())
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			if err := store.Decide(cancelled, publishing, decision, c); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled decision: %v", err)
			}
			if err := store.Decide(ctx, publishing, decision, c); err != nil {
				t.Fatal(err)
			}
			reported := decision
			reported.Phase = model.ExecutionReported
			if err := store.Decide(ctx, decision, reported, c); err == nil {
				t.Fatal("Decide acknowledged delivery")
			}
			if err := store.Advance(ctx, decision, reported); err != nil {
				t.Fatal(err)
			}
			if dir, ok := store.(DirectoryStore); ok {
				got, err := dir.StagedCandidate(ctx, key.id, key.digest)
				if err != nil || !got.Matches(c.Bytes()) {
					t.Fatalf("candidate changed on replay: %v", err)
				}
			}
		})
	}
}
