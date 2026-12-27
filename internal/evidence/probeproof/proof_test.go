package probeproof

import (
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestReadinessRequiresSuccessfulTerminalAttempt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(c *model.Check, first, last *model.EvidenceRecord)
	}{
		{"reversed times", func(_ *model.Check, a, b *model.EvidenceRecord) {
			a.Command.StartedAt, b.Command.StartedAt = b.Command.StartedAt, a.Command.StartedAt
			a.Command.FinishedAt, b.Command.FinishedAt = b.Command.FinishedAt, a.Command.FinishedAt
		}},
		{"nonretryable", func(_ *model.Check, a, _ *model.EvidenceRecord) { a.Command.ExitStatus.ExitCode = 3 }},
		{"earlier success", func(_ *model.Check, a, b *model.EvidenceRecord) { a.Command.ExitStatus = b.Command.ExitStatus }},
		{"last failed", func(_ *model.Check, a, b *model.EvidenceRecord) { b.Command.ExitStatus = a.Command.ExitStatus }},
		{"swapped", func(c *model.Check, _, _ *model.EvidenceRecord) { c.EvidenceIDs = []string{"b", "a"} }},
		{"wrong ordinal", func(_ *model.Check, _, b *model.EvidenceRecord) { b.Attributes["attempt"] = "3" }},
		{"unrelated command", func(_ *model.Check, _, b *model.EvidenceRecord) { b.Source = "sql" }},
		{"missing final", func(c *model.Check, _, _ *model.EvidenceRecord) { c.EvidenceIDs = c.EvidenceIDs[:1] }},
		{"unexplained truncation", func(c *model.Check, _, _ *model.EvidenceRecord) {
			c.Attributes["attempt_count"] = "3"
			c.Attributes["attempt_evidence_truncated"] = "true"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := model.Check{Name: "ready", Probe: model.ProbePGIsReady, Status: model.CheckStatusPassed, EvidenceIDs: []string{"a", "b"}, Attributes: map[string]string{"attempt_count": "2", "retained_attempt_evidence": "2"}}
			a := model.EvidenceRecord{ID: "a", Kind: model.EvidenceCommand, Source: "pg_isready", Attributes: map[string]string{"operation": "run", "attempt": "1"}, Command: &model.CommandEvidence{ExitStatus: model.ExitStatus{Started: true, Exited: true, ExitCode: 2}}}
			b := model.EvidenceRecord{ID: "b", Kind: model.EvidenceCommand, Source: "pg_isready", Attributes: map[string]string{"operation": "run", "attempt": "2"}, Command: &model.CommandEvidence{ExitStatus: model.ExitStatus{Started: true, Exited: true, Success: true}}}
			start := time.Unix(100, 0)
			a.Command.StartedAt, a.Command.FinishedAt = start, start.Add(time.Second)
			b.Command.StartedAt, b.Command.FinishedAt = a.Command.FinishedAt, start.Add(2*time.Second)
			validate := func() error {
				return ValidatePassed(model.RestoreTargetLocal, c, map[string]model.EvidenceRecord{"a": a, "b": b})
			}
			if err := validate(); err != nil {
				t.Fatal(err)
			}
			tc.mutate(&c, &a, &b)
			if err := validate(); err == nil {
				t.Fatal("accepted inconsistent readiness evidence")
			}
		})
	}
}
