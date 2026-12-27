package controllerstore

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func FuzzCanonicalizeAdmittedRunInput(f *testing.F) {
	for _, seed := range [][]byte{
		[]byte(`{"ordinal":1,"run_id":"plan-aaaaaaaaaaaaaaaaaaaaaaaa"}`),
		[]byte(` { "run_id" : "plan-aaaaaaaaaaaaaaaaaaaaaaaa", "ordinal" : 1 } `),
		[]byte(`{"duplicate":1,"duplicate":2}`),
		[]byte(`null`),
		[]byte(`[]`),
		[]byte(`{"unterminated":`),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, payload []byte) {
		if len(payload) > maxAdmittedRunPayloadBytes+1 {
			return
		}
		input := AdmittedRunInput{
			RunID:       "plan-aaaaaaaaaaaaaaaaaaaaaaaa",
			InputDigest: "sha256:" + strings.Repeat("1", 64),
			PlanDigest:  "sha256:" + strings.Repeat("2", 64),
			SpecDigest:  "sha256:" + strings.Repeat("3", 64),
			Payload:     json.RawMessage(payload),
		}
		first, err := canonicalizeAdmittedRunInput(input)
		if err != nil {
			return
		}
		input.Payload = append(json.RawMessage(nil), first.payload...)
		second, err := canonicalizeAdmittedRunInput(input)
		if err != nil {
			t.Fatalf("canonical input was rejected: %v", err)
		}
		if first.payloadDigest != second.payloadDigest || !bytes.Equal(first.payload, second.payload) {
			t.Fatal("run admission canonicalization is not deterministic")
		}
	})
}
