package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/config"
)

func TestObjectStorageSeparation(t *testing.T) {
	dir := t.TempDir()
	var cfg config.Config
	cfg.Report.Path = filepath.Join(dir, "report")
	cfg.Target.WorkDir = filepath.Join(dir, "work")
	history := filepath.Join(dir, "history")
	inv := filepath.Join(dir, "inventory")
	receipt := filepath.Join(dir, "receipt")
	if err := validateRunStorage(cfg, history, inv, receipt); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{cfg.Report.Path, receipt}, {inv, inv}, {inv, filepath.Join(history, "out")}, {filepath.Join(cfg.Target.WorkDir, "inv"), receipt}} {
		if err := validateRunStorage(cfg, history, pair[0], pair[1]); err == nil {
			t.Fatalf("accepted overlapping paths %v", pair)
		}
	}
}

func TestEvidenceReferenceUsage(t *testing.T) {
	pin := "sha256:" + strings.Repeat("a", 64)
	for _, args := range [][]string{
		{"run", "-f", "cfg", "-object-inventory="},
		{"run", "-f", "cfg", "-object-receipt", " "},
		{"run", "-f", "cfg", "-object-inventory", "a", "--object-inventory=b"},
		{"report", "objects", "-inventory", "inv", "report"},
		{"report", "objects", "-inventory", "inv", "-receipt", "", "report"},
		{"report", "objects", "-inventory", "inv", "-receipt", "bad", "-receipt=", "report"},
		{"report", "objects", "-inventory", "inv", "-receipt", "bad", "--receipt=good", "report"},
		{"report", "objects", "-inventory", "inv", "-receipt", "r", "-report-digest", pin, "report"},
		{"report", "objects", "-inventory", "inv", "-report-digest", "bad", "report"},
		{"report", "objects", "-inventory", "inv", "-report-digest", pin, "--report-digest=" + pin, "report"},
		{"report", "objects", "-inventory", "inv", "-inventory", "inv", "-receipt", "r", "report"},
		{"report", "freshness", "-receipt", "r", "-max-age", "1s", "-max-clock-skew", "0s", "report"},
		{"report", "archive", "-digest", pin, "-digest", pin, "-report-digest", pin, "report"},
	} {
		var out, diagnostic bytes.Buffer
		if code := run(args, &out, &diagnostic); code != 2 || out.Len() != 0 {
			t.Errorf("%q: code %d, stdout %q, stderr %q", args, code, out.String(), diagnostic.String())
		}
	}
}
