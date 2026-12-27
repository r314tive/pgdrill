package history

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/policy"
	"github.com/r314tive/pgdrill/internal/report"
)

func TestTerminalEventBindsExactV3Report(t *testing.T) {
	ctx := t.Context()
	s := DirectoryStore{Path: filepath.Join(t.TempDir(), "history")}
	raw, err := os.ReadFile("../../examples/pitr-report.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := report.ReadJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if r.SchemaVersion != model.ReportSchemaV3 {
		t.Fatal("expected historical v3 report")
	}
	events := validEvents(r)
	events[1].Attributes = map[string]string{model.ReportDigestAttribute: fmt.Sprintf("sha256:%x", sha256.Sum256(raw))}
	if err := s.WriteEvent(ctx, events[0]); err != nil {
		t.Fatal(err)
	}
	before, err := s.ShowAttempt(ctx, r.ID, r.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	wrong := r
	wrong.FinishedAt = wrong.FinishedAt.Add(1)
	var alternate bytes.Buffer
	if err := report.WriteCompatibleJSON(&alternate, wrong); err != nil {
		t.Fatal(err)
	}
	requireMismatch := func(err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "report digest does not match") {
			t.Fatalf("expected digest mismatch, got %v", err)
		}
	}
	candidate, err := report.PrepareDecidedCandidate(wrong)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveCandidate(ctx, candidate); err == nil {
		t.Fatal("live history accepted a historical candidate")
	}
	requireMismatch(s.CompletePublication(ctx, before.Attempts[0], events[1], candidate))
	after, err := s.ShowAttempt(ctx, r.ID, r.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Attempts[0].Events) != 1 {
		t.Fatal("mismatch appended a terminal event")
	}
	if err := s.WriteEvent(ctx, events[1]); err != nil {
		t.Fatal(err)
	}
	requireMismatch(s.SaveReport(ctx, wrong))
	if err := s.SaveReport(ctx, r); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ShowAttempt(ctx, r.ID, r.AttemptID); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Path, "runs", runDirectoryName(r.ID), "attempts", attemptDirectoryName(r.ID, r.AttemptID), "report.json")
	if err := os.WriteFile(path, alternate.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = s.ShowAttempt(ctx, r.ID, r.AttemptID)
	requireMismatch(err)
}

func TestSaveCandidatePreservesDecidedBytes(t *testing.T) {
	ctx := t.Context()
	s := DirectoryStore{Path: filepath.Join(t.TempDir(), "history")}
	r := validResult(t, "canonical", "attempt-1", model.DrillStatusFailed)
	r.SchemaVersion = model.CurrentReportSchemaVersion
	r.Failure = model.NewDrillFailure(model.DrillStagePreflight, errors.New("preflight failed"), nil)
	eval, err := policy.Evaluate(r.Spec.Policy, r.RecoveryTarget, policy.Facts{StartedAt: r.StartedAt, EvaluatedAt: r.FinishedAt})
	if err != nil {
		t.Fatal(err)
	}
	r.PolicyEvaluation = &eval
	candidate, err := report.PrepareCandidate(r)
	if err != nil {
		t.Fatal(err)
	}
	events := validEvents(r)
	events[1].Attributes = map[string]string{model.ReportDigestAttribute: candidate.Identity().Digest}
	for _, event := range events {
		if err := s.WriteEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	r.Spec.Cluster = "changed after decision"
	copyBytes := candidate.Bytes()
	copyBytes[0] = '!'
	if err := s.SaveCandidate(ctx, candidate); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Path, "runs", runDirectoryName(r.ID), "attempts", attemptDirectoryName(r.ID, r.AttemptID), "report.json")
	raw, err := os.ReadFile(path)
	if err != nil || !candidate.Matches(raw) {
		t.Fatalf("history changed selected bytes: %v", err)
	}
	if _, _, err := s.InspectPublication(ctx, r.ID, r.AttemptID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, ' '), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.InspectPublication(ctx, r.ID, r.AttemptID); err == nil || !strings.Contains(err.Error(), "different content") {
		t.Fatalf("noncanonical history was not rejected: %v", err)
	}
}
