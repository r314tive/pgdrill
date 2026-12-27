package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBarmanLegacyHandoffJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".barman-recover.info")
	if err := os.WriteFile(path, []byte("begin_wal=000000010000000A0000000B\n"), 0o600); err != nil {
		t.Fatalf("write recovery info: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := run([]string{"barman", "legacy-handoff", "-recovery-info", path, "-format", "json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("barman legacy-handoff exit = %d, stderr = %q", code, stderr.String())
	}
	var output legacyBarmanHandoffOutput
	if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
		t.Fatalf("decode output: %v\n%s", err, stdout.String())
	}
	if got, want := output.SchemaVersion, legacyBarmanHandoffSchemaVersion; got != want {
		t.Fatalf("schema_version = %q, want %q", got, want)
	}
	if got, want := output.BeginWAL, "000000010000000A0000000B"; got != want {
		t.Fatalf("begin_wal = %q, want %q", got, want)
	}
	if got, want := output.WALArchivePrefix, "000000010000000A"; got != want {
		t.Fatalf("wal_archive_prefix = %q, want %q", got, want)
	}
	if got, want := output.WALArchiveName, "000000010000000A.zip"; got != want {
		t.Fatalf("wal_archive_name = %q, want %q", got, want)
	}
	if got, want := output.Scope, "derived_metadata_only"; got != want {
		t.Fatalf("scope = %q, want %q", got, want)
	}
}

func TestBarmanLegacyHandoffTextStatesBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".barman-recover.info")
	if err := os.WriteFile(path, []byte("begin_wal=000000010000000A0000000B\n"), 0o600); err != nil {
		t.Fatalf("write recovery info: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := run([]string{"barman", "legacy-handoff", "-recovery-info", path}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("barman legacy-handoff exit = %d, stderr = %q", code, stderr.String())
	}
	for _, want := range []string{
		"First ZIP archive:",
		"000000010000000A.zip",
		"Derived metadata only; archive availability and recovery are not verified.",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("text output missing %q:\n%s", want, stdout.String())
		}
	}
}

func TestBarmanLegacyHandoffRejectsUnsafeInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".barman-recover.info")
	if err := os.WriteFile(path, []byte("begin_wal=invalid\n"), 0o600); err != nil {
		t.Fatalf("write recovery info: %v", err)
	}
	tests := []struct {
		name string
		args []string
		code int
		want string
	}{
		{name: "missing path", args: []string{"barman", "legacy-handoff"}, code: 2, want: "requires -recovery-info"},
		{name: "positional", args: []string{"barman", "legacy-handoff", "unexpected", "-recovery-info", path}, code: 2, want: "does not accept positional"},
		{name: "format fails before input", args: []string{"barman", "legacy-handoff", "-recovery-info", filepath.Join(t.TempDir(), "not-read.info"), "-format", "yaml"}, code: 2, want: "unsupported format"},
		{name: "invalid data", args: []string{"barman", "legacy-handoff", "-recovery-info", path}, code: 1, want: "invalid barman-recover.info begin_wal"},
		{name: "unknown command", args: []string{"barman", "unknown"}, code: 2, want: "unknown barman command"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(test.args, &stdout, &stderr)
			if code != test.code || !strings.Contains(stderr.String(), test.want) {
				t.Fatalf("exit = %d stdout = %q stderr = %q, want code %d and %q", code, stdout.String(), stderr.String(), test.code, test.want)
			}
		})
	}
}
