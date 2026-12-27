package report

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestIdentifyProducedMatchesCurrentWriterBytes(t *testing.T) {
	result := validTestResult()
	identity, err := IdentifyProduced(result)
	if err != nil {
		t.Fatal(err)
	}
	var payload bytes.Buffer
	if err := WriteJSON(&payload, result); err != nil {
		t.Fatal(err)
	}
	wantDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(payload.Bytes()))
	if identity.Digest != wantDigest || identity.SizeBytes != int64(payload.Len()) {
		t.Fatalf("IdentifyProduced() = %+v, want digest %s size %d", identity, wantDigest, payload.Len())
	}
	again, err := IdentifyProduced(result)
	if err != nil || again != identity {
		t.Fatalf("IdentifyProduced() retry = %+v, %v, want %+v", again, err, identity)
	}
}

func TestIdentifyProducedRejectsNonProducerReport(t *testing.T) {
	result := validTestResult()
	for _, schema := range []string{"", model.ReportSchemaV5, model.ReportSchemaV4, model.ReportSchemaV3, model.ReportSchemaV2, model.PriorReportSchemaVersion, model.LegacyReportSchemaVersion} {
		result.SchemaVersion = schema
		if _, err := IdentifyProduced(result); err == nil {
			t.Errorf("new decision accepted schema %q", schema)
		}
		if schema != model.ReportSchemaV5 && schema != model.ReportSchemaV4 && schema != model.ReportSchemaV3 {
			if _, err := IdentifyDecided(result); err == nil {
				t.Errorf("redelivery accepted schema %q", schema)
			}
		}
	}
}

func TestDecisionRequiresOriginalCanonicalBytes(t *testing.T) {
	var b bytes.Buffer
	if err := WriteJSON(&b, validTestResult()); err != nil {
		t.Fatal(err)
	}
	payload := b.Bytes()
	digest := func(data []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(data)) }
	expected := digest(payload)
	if _, err := DecodeDecision(payload, expected); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeDecision(payload, ""); err == nil {
		t.Fatal("missing decision reference")
	}
	for _, changed := range [][]byte{
		append(bytes.Clone(payload), ' '),
		bytes.TrimSuffix(payload, []byte("\n")),
		bytes.Replace(payload, []byte("{"), []byte(`{"unexpected":true,`), 1),
	} {
		if _, err := ReadJSON(bytes.NewReader(changed)); err != nil {
			t.Fatalf("compatible inspection failed: %v", err)
		}
		for _, pin := range []string{expected, digest(changed)} {
			if _, err := DecodeDecision(changed, pin); err == nil {
				t.Fatalf("accepted modified decision with pin %s", pin)
			}
		}
	}
}
