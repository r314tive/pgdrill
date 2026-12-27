package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestArchiveCLI(t *testing.T) {
	src := t.TempDir()
	dest := filepath.Join(t.TempDir(), "snapshot")
	if err := os.WriteFile(filepath.Join(src, "object"), []byte("WAL"), 0600); err != nil {
		t.Fatal(err)
	}
	invoke := func(code int, args ...string) string {
		t.Helper()
		var out, diagnostic bytes.Buffer
		if got := runContext(t.Context(), args, &out, &diagnostic); got != code {
			t.Fatalf("%v exit %d: %s", args, got, diagnostic.String())
		}
		if code != 0 && out.Len() != 0 {
			t.Fatal("failed command emitted digest")
		}
		return strings.TrimSpace(out.String())
	}
	pin := invoke(0, "archive", "digest", "-source", src)
	if !model.IsSHA256Digest(pin) {
		t.Fatalf("digest %q", pin)
	}
	args := []string{"archive", "snapshot", "-source", src, "-destination", dest, "-digest", pin, "-max-bytes"}
	invoke(1, append(args, "2")...)
	if invoke(0, append(args, "3")...) != pin {
		t.Fatal("snapshot digest changed")
	}
	invoke(1, append(args, "3")...)
	invoke(2, "archive", "snapshot", "-source", src)
	invoke(2, "report", "archive", "-digest", "invalid", "report.json")
	invoke(2, "report", "archive", "-digest", pin, "report.json")
	invoke(1, "report", "archive", "-report-digest", pin, "-digest", pin, "../../internal/freshness/testdata/archived.json")
}
