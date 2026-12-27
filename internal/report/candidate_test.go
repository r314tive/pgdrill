package report

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/policy"
)

func TestCandidateOwnsCanonicalBytes(t *testing.T) {
	r := validTestResult()
	var want bytes.Buffer
	if err := WriteJSON(&want, r); err != nil {
		t.Fatal(err)
	}
	c, err := PrepareCandidate(r)
	if err != nil {
		t.Fatal(err)
	}
	digest := c.Identity().Digest
	raw := c.Bytes()
	replay, err := DecodeCandidate(raw, digest)
	if err != nil {
		t.Fatal(err)
	}
	raw[0] = '?'
	r.Spec.Mode = ""
	r.Evidence[0].Attributes["injected"] = "original"
	r.Checks[0].EvidenceIDs[0] = "changed"
	for _, value := range []Candidate{c, replay} {
		view, err := value.Result()
		if err != nil {
			t.Fatal(err)
		}
		view.Evidence[0].Attributes["injected"] = "view"
		view.Spec.Mode = ""
		if _, err := value.WriteTo(overwritingWriter{}); err != nil {
			t.Fatal(err)
		}
		if !value.Matches(want.Bytes()) || value.Identity() != c.Identity() {
			t.Fatal("mutable candidate")
		}
		got, err := value.Result()
		if err != nil || got.Spec.Mode != model.DrillModeNative || got.Evidence[0].Attributes["injected"] != "" || got.Checks[0].EvidenceIDs[0] == "changed" {
			t.Fatalf("shared result: %v", err)
		}
	}
	if _, err := DecodeCandidate(raw, digest); err == nil {
		t.Fatal("accepted altered bytes")
	}
	if _, err := c.WriteTo(shortCandidateWriter{}); !errors.Is(err, io.ErrShortWrite) {
		t.Fatal(err)
	}
	if _, err := (Candidate{}).WriteTo(io.Discard); err == nil {
		t.Fatal("wrote zero candidate")
	}
}

type overwritingWriter struct{}

func (overwritingWriter) Write(b []byte) (int, error) { clear(b); return len(b), nil }

type shortCandidateWriter struct{}

func (shortCandidateWriter) Write(b []byte) (int, error) { return len(b) - 1, nil }

func TestCandidateRejectsLossyJSON(t *testing.T) {
	for _, mode := range []string{"utf8", "offset"} {
		t.Run(mode, func(t *testing.T) {
			r := validTestResult()
			r.Status = model.DrillStatusFailed
			r.Failure = model.NewDrillFailure(model.DrillStagePreflight, errors.New("failure"), nil)
			r.Checks = nil
			r.Evidence = nil
			r.Operations = nil
			eval, err := policy.Evaluate(r.Spec.Policy, r.RecoveryTarget, policy.Facts{StartedAt: r.StartedAt, EvaluatedAt: r.FinishedAt, Backup: r.Backup})
			if err != nil {
				t.Fatal(err)
			}
			r.PolicyEvaluation = &eval
			switch mode {
			case "utf8":
				r.PGDrillVersion = string([]byte{0xff})
			case "offset":
				start := r.StartedAt.In(time.FixedZone("seconds", 30))
				finish := r.StartedAt.Add(time.Second)
				r.Backup.StartedAt = &start
				r.Backup.FinishedAt = &finish
			}
			if err := ValidateProduced(r); err != nil {
				t.Fatalf("fixture fails before encoding: %v", err)
			}
			if c, err := PrepareCandidate(r); err == nil {
				_, err = DecodeDecision(c.Bytes(), c.Identity().Digest)
				t.Fatalf("accepted lossy candidate, replay error: %v", err)
			}
		})
	}
}

func TestCandidateHistoricalRoundTrip(t *testing.T) {
	for _, schema := range []string{model.ReportSchemaV3, model.ReportSchemaV4, model.ReportSchemaV5, model.CurrentReportSchemaVersion} {
		t.Run(schema, func(t *testing.T) {
			r := validTestResult()
			r.SchemaVersion = schema
			c, err := PrepareDecidedCandidate(r)
			if err != nil {
				t.Fatal(err)
			}
			replay, err := DecodeCandidate(c.Bytes(), c.Identity().Digest)
			if err != nil || replay.SchemaVersion() != schema || !replay.Matches(c.Bytes()) {
				t.Fatalf("historical replay: %v", err)
			}
			if _, err := PrepareCandidate(r); (err == nil) != (schema == model.CurrentReportSchemaVersion) {
				t.Fatalf("unexpected producer admission: %v", err)
			}
		})
	}
}
