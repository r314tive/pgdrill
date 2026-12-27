package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/freshness"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

func TestMarkerCommands(t *testing.T) {
	const base = "../../internal/freshness/testdata/"
	fixture, err := report.ReadJSONFile(base + "archived.json")
	if err != nil {
		t.Fatal(err)
	}
	fixture.SchemaVersion = model.CurrentReportSchemaVersion
	current := report.JSONFileSink{Path: filepath.Join(t.TempDir(), "current.json")}
	if err := current.Write(t.Context(), fixture); err != nil {
		t.Fatal(err)
	}
	id, err := report.IdentifyProduced(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var out, diagnostic bytes.Buffer
	if code := run([]string{"marker", "probe", "-receipt", base + "first.receipt"}, &out, &diagnostic); code != 0 || !strings.Contains(out.String(), "expect_true: true") {
		t.Fatalf("probe: %d %s", code, diagnostic.String())
	}
	for _, tc := range []struct {
		flags string
		code  int
	}{
		{"-max-age 5s", 2},
		{"-max-age 1s --max-age=5s -max-clock-skew 0s", 2},
		{"-max-age 5s -max-clock-skew 1s --max-clock-skew=0s", 2},
		{"-max-age 5s -max-clock-skew 1s", 1},
		{"-max-age 5s -max-clock-skew 100ms", 0},
	} {
		out.Reset()
		diagnostic.Reset()
		args := append([]string{"report", "freshness", "-report-digest", id.Digest, "-receipt", base + "first.receipt"}, strings.Fields(tc.flags)...)
		code := run(append(args, current.Path), &out, &diagnostic)
		if code != tc.code {
			t.Fatalf("%s: %d %s", tc.flags, code, diagnostic.String())
		}
		if code != 0 && out.Len() != 0 {
			t.Fatal("failed verification issued output")
		}
		if code == 0 {
			var proof freshness.Proof
			if err := json.Unmarshal(out.Bytes(), &proof); err != nil || proof.AgeBound != 4706290344 {
				t.Fatalf("proof %v: %s", err, out.String())
			}
		}
	}
}
