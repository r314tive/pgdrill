package sqlproof

import (
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestBoolV1Evidence(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*model.Check, *model.EvidenceRecord)
	}{
		{"wrong assertion", func(c *model.Check, _ *model.EvidenceRecord) { c.Attributes[AssertionAttribute] = "nonempty" }},
		{"missing assertion", func(c *model.Check, _ *model.EvidenceRecord) { delete(c.Attributes, AssertionAttribute) }},
		{"unsupported format", func(c *model.Check, e *model.EvidenceRecord) {
			c.Attributes[FormatAttribute] = "v99"
			e.Attributes[FormatAttribute] = "v99"
		}},
		{"check downgrade", func(c *model.Check, _ *model.EvidenceRecord) { delete(c.Attributes, FormatAttribute) }},
		{"evidence downgrade", func(_ *model.Check, e *model.EvidenceRecord) { delete(e.Attributes, FormatAttribute) }},
		{"extra evidence", func(c *model.Check, _ *model.EvidenceRecord) { c.EvidenceIDs = append(c.EvidenceIDs, "other") }},
		{"unrelated record", func(_ *model.Check, e *model.EvidenceRecord) { e.ID = "other" }},
		{"wrong source", func(_ *model.Check, e *model.EvidenceRecord) { e.Source = "pg_dump" }},
		{"wrong operation", func(_ *model.Check, e *model.EvidenceRecord) { e.Attributes["operation"] = "version" }},
		{"not command", func(_ *model.Check, e *model.EvidenceRecord) { e.Kind = model.EvidenceCheck; e.Command = nil }},
		{"missing command", func(_ *model.Check, e *model.EvidenceRecord) { e.Command = nil }},
		{"failed command", func(_ *model.Check, e *model.EvidenceRecord) {
			e.Command.ExitStatus.Success = false
			e.Command.ExitStatus.ExitCode = 3
		}},
		{"retained stdout", func(_ *model.Check, e *model.EvidenceRecord) { e.Command.Stdout = "16|t\n" }},
		{"truncation", func(_ *model.Check, e *model.EvidenceRecord) { e.Command.StdoutTruncated = true }},
		{"wrong length", func(_ *model.Check, e *model.EvidenceRecord) { e.Command.StdoutBytes = 2 }},
		{"missing policy", func(_ *model.Check, e *model.EvidenceRecord) { delete(e.Attributes, StdoutPolicyAttribute) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, e := boolProof()
			if err := ValidatePassed(c, e); err != nil {
				t.Fatalf("valid control: %v", err)
			}
			tt.mutate(&c, &e)
			if err := ValidatePassed(c, e); err == nil {
				t.Fatal("accepted inconsistent SQL proof")
			}
		})
	}
}

func boolProof() (model.Check, model.EvidenceRecord) {
	c := model.Check{Name: "sentinel", Probe: model.ProbeSQL, Status: model.CheckStatusPassed, EvidenceIDs: []string{"cmd"},
		Attributes: map[string]string{"assertion": "boolean_true", "assertion_format": "bool-v1"}}
	e := model.EvidenceRecord{ID: "cmd", Kind: model.EvidenceCommand, Source: "sql",
		Attributes: map[string]string{"operation": "run", "stdout_policy": "assertion_value_not_retained", "assertion_format": "bool-v1"},
		Command:    &model.CommandEvidence{StdoutBytes: 5, ExitStatus: model.ExitStatus{Started: true, Exited: true, Success: true}}}
	return c, e
}

func TestSQLCommandScope(t *testing.T) {
	c, e := boolProof()
	delete(c.Attributes, FormatAttribute)
	delete(e.Attributes, FormatAttribute)
	e.Command.StdoutBytes = 2
	if err := ValidatePassed(c, e); err != nil {
		t.Fatalf("legacy assertion: %v", err)
	}
	e.Command.ExitStatus = model.ExitStatus{Started: true, Exited: true, ExitCode: 3}
	if err := ValidatePassed(c, e); err == nil {
		t.Fatal("accepted unsuccessful legacy SQL assertion")
	}
	delete(c.Attributes, AssertionAttribute)
	if err := ValidatePassed(c, e); err == nil {
		t.Fatal("accepted unsuccessful SQL smoke check")
	}
	c.Status = model.CheckStatusFailed
	if err := ValidatePassed(c, e); err != nil {
		t.Fatalf("failed SQL check: %v", err)
	}
	c.Status = model.CheckStatusPassed
	c.Probe = model.ProbePGIsReady
	if err := ValidatePassed(c, e); err != nil {
		t.Fatalf("readiness retry: %v", err)
	}
}

func TestTimestampGuardWithRedactedBody(t *testing.T) {
	c, r := boolProof()
	r.Attributes[TimestampStartKey] = "launch"
	body := "SELECT [REDACTED]\n) AS q(value)"
	r.Command.Args = []string{"-c", body + PauseGuard + " LIMIT 2"}
	if err := ValidatePassed(c, r); err != nil {
		t.Fatal(err)
	}
	r.Command.Args[1] = body + " LIMIT 2"
	if err := ValidatePassed(c, r); err == nil {
		t.Fatal("missing pause guard accepted")
	}
}

func TestCurrentBooleanCommandProtocol(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*model.Check, *model.EvidenceRecord)
	}{
		{"missing argv", func(_ *model.Check, r *model.EvidenceRecord) { r.Command.Args = nil }},
		{"plain query", func(_ *model.Check, r *model.EvidenceRecord) { r.Command.Args[11] = "select false" }},
		{"missing separator", func(_ *model.Check, r *model.EvidenceRecord) { r.Command.Args[5] = "," }},
		{"empty query", func(_ *model.Check, r *model.EvidenceRecord) { r.Command.Args[11] = AssertionQuery("", false) }},
		{"hidden format", func(c *model.Check, r *model.EvidenceRecord) {
			delete(c.Attributes, FormatAttribute)
			delete(r.Attributes, FormatAttribute)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, e := boolProof()
			e.Command.Args = AssertionArgs("select true", model.RunningPostgres{ConnString: "[REDACTED]"})
			if err := ValidateCurrentPassed(model.RestoreTargetLocal, c, e); err != nil {
				t.Fatal(err)
			}
			tc.edit(&c, &e)
			if err := ValidatePassed(c, e); err != nil {
				t.Fatalf("historical contract drifted: %v", err)
			}
			if err := ValidateCurrentPassed(model.RestoreTargetLocal, c, e); err == nil {
				t.Fatal("contradictory assertion accepted")
			}
		})
	}
	for _, key := range []string{"", "start"} {
		c, e := boolProof()
		if key != "" {
			e.Attributes[TimestampStartKey] = key
		}
		e.Command.Args = AssertionArgs("select [REDACTED]", model.RunningPostgres{ConnString: "[REDACTED]", TimestampStartKey: key})
		if err := ValidateCurrentPassed(model.RestoreTargetLocal, c, e); err != nil {
			t.Fatal(err)
		}
		e.Command.Args[11] = "[REDACTED]"
		if err := ValidateCurrentPassed(model.RestoreTargetLocal, c, e); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPodAssertionEnvelopeIsTargetSpecific(t *testing.T) {
	c, e := boolProof()
	inner := AssertionArgs("select true", model.RunningPostgres{ConnString: "[REDACTED]"})
	prefix := []string{"--kubeconfig", "k", "--context", "ctx", "-n", "ns", "exec", "pg-1", "-c", "postgres", "--", "/usr/bin/psql"}
	e.Command.Args = append(prefix, inner...)
	if err := ValidateCurrentPassed(model.RestoreTargetKubernetes, c, e); err != nil {
		t.Fatal(err)
	}
	if err := ValidateCurrentPassed(model.RestoreTargetLocal, c, e); err == nil {
		t.Fatal("local accepted pod transport")
	}
	for _, index := range []int{0, 6, 8, 9, 10, len(prefix)} {
		args := append([]string{}, e.Command.Args...)
		args[index] = "wrong"
		bad := *e.Command
		bad.Args = args
		record := e
		record.Command = &bad
		if err := ValidateCurrentPassed(model.RestoreTargetKubernetes, c, record); err == nil {
			t.Fatalf("accepted modified argv[%d]", index)
		}
	}
}
