package report

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"testing"

	"github.com/r314tive/pgdrill/internal/testkit"
)

func FuzzReadJSON(f *testing.F) {
	var seed bytes.Buffer
	if err := WriteJSON(&seed, validTestResult()); err != nil {
		f.Fatalf("write fuzz seed: %v", err)
	}
	f.Add(seed.Bytes())
	f.Add([]byte(`{}`))
	f.Add([]byte(`null`))
	f.Add(append(append([]byte(nil), seed.Bytes()...), []byte(` {}`)...))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > testkit.MaxSemanticFuzzInputBytes {
			return
		}
		first, firstErr := ReadJSON(bytes.NewReader(data))
		second, secondErr := ReadJSON(bytes.NewReader(data))
		if (firstErr == nil) != (secondErr == nil) {
			t.Fatalf("ReadJSON() acceptance is not deterministic: first=%v second=%v", firstErr, secondErr)
		}
		if firstErr != nil {
			return
		}
		if err := Validate(first); err != nil {
			t.Fatalf("ReadJSON() returned invalid report: %v", err)
		}
		var canonical bytes.Buffer
		if err := WriteCompatibleJSON(&canonical, first); err != nil {
			t.Fatalf("write accepted report: %v", err)
		}
		reparsed, err := ReadJSON(bytes.NewReader(canonical.Bytes()))
		if err != nil {
			t.Fatalf("read canonical report: %v", err)
		}
		if reparsed.ID != second.ID || reparsed.SpecDigest != second.SpecDigest {
			t.Fatal("canonical report changed identity")
		}
	})
}

func FuzzIdentifyProduced(f *testing.F) {
	var seed bytes.Buffer
	if err := WriteJSON(&seed, validTestResult()); err != nil {
		f.Fatalf("write fuzz seed: %v", err)
	}
	f.Add(seed.Bytes())
	f.Add([]byte(`{}`))
	f.Add([]byte(`null`))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > testkit.MaxSemanticFuzzInputBytes {
			return
		}
		result, err := ReadJSON(bytes.NewReader(data))
		if err != nil {
			return
		}
		first, firstErr := IdentifyProduced(result)
		second, secondErr := IdentifyProduced(result)
		if (firstErr == nil) != (secondErr == nil) || first != second {
			t.Fatalf("IdentifyProduced() is not deterministic: first=%+v/%v second=%+v/%v", first, firstErr, second, secondErr)
		}
		if firstErr != nil {
			return
		}
		var canonical bytes.Buffer
		if err := WriteJSON(&canonical, result); err != nil {
			t.Fatalf("write identified report: %v", err)
		}
		want := fmt.Sprintf("sha256:%x", sha256.Sum256(canonical.Bytes()))
		if first.Digest != want || first.SizeBytes != int64(canonical.Len()) {
			t.Fatalf("IdentifyProduced() = %+v, want digest %q size %d", first, want, canonical.Len())
		}
	})
}
