package checkpoint

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/policy"
	"github.com/r314tive/pgdrill/internal/report"
)

func deliveryFixture(t *testing.T) (model.DrillResult, reportKey) {
	t.Helper()
	r, err := report.ReadJSONFile("../../examples/pitr-report.json")
	if err != nil {
		t.Fatal(err)
	}
	// Reuse the attempt identity and operations, never the historical pass.
	r.SchemaVersion = model.CurrentReportSchemaVersion
	r.Status = model.DrillStatusFailed
	r.Failure = model.NewDrillFailure(model.DrillStageReportWrite, errors.New("test publication failure"), nil)
	evaluation, err := policy.Evaluate(r.Spec.Policy, r.RecoveryTarget, policy.Facts{
		StartedAt: r.StartedAt, EvaluatedAt: r.FinishedAt, Backup: r.Backup, Operations: r.Operations,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.PolicyEvaluation = &evaluation
	produced, err := report.IdentifyProduced(r)
	if err != nil {
		t.Fatal(err)
	}
	return r, reportKey{reportAttempt(r), produced.Digest}
}

func mustPrepare(t *testing.T, r model.DrillResult) report.Candidate {
	t.Helper()
	c, err := report.PrepareCandidate(r)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type deliveryStore interface {
	AcquireAttempt(model.AttemptIdentity) (func(), error)
	StageReport(context.Context, report.Candidate) error
	StagedReport(context.Context, model.AttemptIdentity, string) (model.DrillResult, error)
}

func TestDeliveryCandidates(t *testing.T) {
	for name, s := range map[string]deliveryStore{"memory": NewMemoryStore(), "directory": DirectoryStore{Path: privateCheckpointRoot(t)}} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			r, k := deliveryFixture(t)
			first := mustPrepare(t, r)
			if err := s.StageReport(ctx, first); err == nil {
				t.Fatal("staged before ownership")
			}
			release, err := s.AcquireAttempt(k.id)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			if _, err := s.StagedReport(ctx, k.id, k.digest); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("missing candidate: %v", err)
			}
			invalid := r
			invalid.Status = ""
			if _, err := report.PrepareCandidate(invalid); err == nil {
				t.Fatal("accepted invalid report")
			}
			invalid = r
			invalid.SchemaVersion = ""
			if _, err := report.PrepareCandidate(invalid); err == nil {
				t.Fatal("accepted implicit schema")
			}
			if err := s.StageReport(ctx, report.Candidate{}); err == nil {
				t.Fatal("accepted empty candidate")
			}
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			if err := s.StageReport(cancelled, first); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled staging: %v", err)
			}
			other := r
			other.FinishedAt = other.FinishedAt.Add(1)
			second := mustPrepare(t, other)
			results := make(chan error, 6)
			for i := range cap(results) {
				candidate := []report.Candidate{first, second}[i%2]
				go func() { results <- s.StageReport(ctx, candidate) }()
			}
			for range cap(results) {
				if err := <-results; err != nil {
					t.Error(err)
				}
			}
			release()
			r.Spec.Cluster = "mutated"
			for _, digest := range []string{k.digest, second.Identity().Digest, k.digest} {
				got, err := s.StagedReport(ctx, k.id, digest)
				if err != nil {
					t.Fatal(err)
				}
				actual, err := report.IdentifyProduced(got)
				if err != nil || actual.Digest != digest {
					t.Fatalf("candidate changed: %v, %v", actual, err)
				}
				got.Spec.Cluster = "mutated again"
			}
			if _, err := s.StagedReport(ctx, k.id, "../invalid"); err == nil {
				t.Fatal("unsafe digest")
			}
		})
	}
}

func TestDeliveryRecoversPendingLink(t *testing.T) {
	ctx := t.Context()
	r, k := deliveryFixture(t)
	s := DirectoryStore{Path: privateCheckpointRoot(t)}
	release, err := s.AcquireAttempt(k.id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := s.StageReport(ctx, mustPrepare(t, r)); err != nil {
		t.Fatal(err)
	}
	path := k.path(s.Path)
	pending := filepath.Join(filepath.Dir(path), "report.pending")
	if err := os.Link(path, pending); err != nil {
		t.Fatal(err)
	}
	other := r
	other.FinishedAt = other.FinishedAt.Add(1)
	if err := s.StageReport(ctx, mustPrepare(t, other)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(pending); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pending remains: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var expected bytes.Buffer
	if err := report.WriteJSON(&expected, r); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, expected.Bytes()) {
		t.Fatal("changed previously published candidate")
	}
}

func TestDeliveryRejectsCorruptOrUnsafeCandidate(t *testing.T) {
	for _, name := range []string{"corrupt", "oversize", "permissions", "symlink", "directory symlink"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			r, k := deliveryFixture(t)
			s := DirectoryStore{Path: privateCheckpointRoot(t)}
			release, err := s.AcquireAttempt(k.id)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			if err := s.StageReport(ctx, mustPrepare(t, r)); err != nil {
				t.Fatal(err)
			}
			path := k.path(s.Path)
			switch name {
			case "corrupt":
				err = os.WriteFile(path, []byte("{}"), 0600)
			case "oversize":
				err = os.Truncate(path, report.MaxJSONBytes+1)
			case "permissions":
				err = os.Chmod(path, 0644)
			default:
				target := path
				if name == "directory symlink" {
					target = filepath.Dir(path)
				}
				if err = os.Rename(target, target+".saved"); err == nil {
					err = os.Symlink(target+".saved", target)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.StagedReport(ctx, k.id, k.digest); err == nil {
				t.Fatal("read unsafe candidate")
			}
			if _, err := s.StagedCandidate(ctx, k.id, k.digest); err == nil {
				t.Fatal("recovered unsafe candidate")
			}
			if err := s.StageReport(ctx, mustPrepare(t, r)); err == nil {
				t.Fatal("overwrote unsafe candidate")
			}
		})
	}
}

func TestDeliveryRejectsCandidateFromAnotherAttempt(t *testing.T) {
	ctx := t.Context()
	r, k := deliveryFixture(t)
	s := DirectoryStore{Path: privateCheckpointRoot(t)}
	release, err := s.AcquireAttempt(k.id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := s.StageReport(ctx, mustPrepare(t, r)); err != nil {
		t.Fatal(err)
	}
	other := k
	other.id.AttemptID = "another-attempt"
	if err := other.id.Validate(); err != nil {
		t.Fatal(err)
	}
	path := other.path(s.Path)
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(k.path(s.Path), path); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StagedCandidate(ctx, other.id, other.digest); err == nil {
		t.Fatal("accepted a valid candidate for another attempt")
	}
	if _, err := s.StagedReport(ctx, other.id, other.digest); err == nil {
		t.Fatal("accepted a valid report for another attempt")
	}
}
