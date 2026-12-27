package freshness

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

func TestMarkerAge(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 100, time.UTC)
	for _, tc := range []struct {
		name             string
		age, limit, skew time.Duration
		ok               bool
	}{
		{"exact", 9 * time.Second, 10 * time.Second, time.Second, true},
		{"over", 9*time.Second + 1, 10 * time.Second, time.Second, false},
		{"future", -1, time.Second, 0, false},
		{"negative skew", 0, time.Second, -1, false},
		{"excess skew", 0, time.Second, 2 * time.Second, false},
		{"no limit", 0, 0, 0, false},
		{"overflow", 1<<63 - 1, 1<<63 - 1, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateAge(start.Add(-tc.age), start, tc.limit, tc.skew); (err == nil) != tc.ok {
				t.Fatalf("validateAge: %v", err)
			}
		})
	}
	if validateAge(time.Time{}, start, 1<<63-1, 0) == nil {
		t.Fatal("saturated age accepted")
	}
}

// The fixture is a local development build from the WAL-G standby lab.
// It contains two committed markers, only one of which the SQL probe checked.
func TestMarkerProof(t *testing.T) {
	data, err := os.ReadFile("testdata/first.receipt")
	if err != nil {
		t.Fatal(err)
	}
	r, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	result, err := report.ReadJSONFile("testdata/archived.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(r, time.Minute, time.Second, result); err == nil {
		t.Fatal("historical report issued a new freshness proof")
	}
	// The File selectors in this lab are unchanged. Exercise the new writer
	// contract on the same observations without rewriting the archived bytes.
	result.SchemaVersion = model.CurrentReportSchemaVersion
	proof, err := Verify(r, time.Minute, time.Second, result)
	if err != nil {
		t.Fatal(err)
	}
	if proof.Age != 4606290344 || proof.AgeBound != 5606290344 || proof.ReportDigest != "sha256:7e8e3f27c0d62705abb54ed18d73b6a79e830e6db60893237ef6810ee26268b8" {
		t.Fatalf("unexpected proof %#v", proof)
	}
	for _, change := range []func(*Receipt){
		func(m *Receipt) { m.SystemIdentifier = "1" },
		func(m *Receipt) { m.Token = "e61b3350-41fb-46d4-b0f0-05bd8a61b32e" },
		func(m *Receipt) { m.MarkedAt = m.MarkedAt.Add(time.Microsecond) },
		func(m *Receipt) { m.Database = "other" },
	} {
		other := r
		change(&other)
		if _, err := Verify(other, time.Minute, 0, result); err == nil {
			t.Fatal("accepted different receipt")
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*model.CommandEvidence)
	}{
		{"query", func(c *model.CommandEvidence) { c.Args[len(c.Args)-1] = "SELECT true" }},
		{"redacted", func(c *model.CommandEvidence) { c.Args[len(c.Args)-1] = "[REDACTED]" }},
		{"binary", func(c *model.CommandEvidence) { c.ResolvedPath = "/other/psql" }},
		{"server", func(c *model.CommandEvidence) {
			i := len(c.Args) - 1
			c.Args[i] = strings.Replace(c.Args[i], "inet_server_port()", "5432", 1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			modified, err := report.ReadJSONFile("testdata/archived.json")
			if err != nil {
				t.Fatal(err)
			}
			modified.SchemaVersion = model.CurrentReportSchemaVersion
			for _, e := range modified.Evidence {
				if e.ID == proof.EvidenceID {
					tc.mutate(e.Command)
				}
			}
			if _, err := Verify(r, time.Minute, 0, modified); err == nil {
				t.Fatal("accepted mismatched command")
			}
		})
	}
}

func TestDatabaseNameIsData(t *testing.T) {
	r, err := Parse([]byte(receiptJSON))
	if err != nil {
		t.Fatal(err)
	}
	r.Database = "a'b"
	q, err := r.Query()
	if err != nil || strings.Contains(q, r.Database) || !strings.Contains(q, "612762") {
		t.Fatalf("%v %s", err, q)
	}
}
