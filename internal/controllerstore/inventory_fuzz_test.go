package controllerstore

import (
	"bytes"
	"encoding/json"
	"testing"
)

func FuzzPrepareInventoryResource(f *testing.F) {
	for _, seed := range [][]byte{
		[]byte(`{}`),
		[]byte(`{"driver":"wal-g","labels":{"environment":"test"}}`),
		[]byte(`{"number":1,"array":[true,false,null]}`),
		[]byte(`{"duplicate":1,"duplicate":2}`),
		[]byte(`null`),
		[]byte(`[]`),
		[]byte(`{"unterminated":`),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, payload []byte) {
		input, revision, err := PrepareInventoryResource(
			"backup-source",
			"source-a",
			"",
			json.RawMessage(payload),
		)
		if err != nil {
			return
		}
		if !validInventoryRevision(revision) {
			t.Fatalf("revision = %q, want valid digest", revision)
		}
		second, secondRevision, err := PrepareInventoryResource(
			input.Kind,
			input.ID,
			"",
			input.Payload,
		)
		if err != nil {
			t.Fatalf("canonical payload was rejected: %v", err)
		}
		if secondRevision != revision || !bytes.Equal(second.Payload, input.Payload) {
			t.Fatalf("canonicalization is not deterministic")
		}
	})
}
