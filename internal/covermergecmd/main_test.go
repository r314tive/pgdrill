package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCanonicalProfileMergesDuplicateAtomicBlocks(t *testing.T) {
	payload := []byte("mode: atomic\n" +
		"example/a.go:1.1,1.2 1 0\n" +
		"example/a.go:3.1,3.2 2 1\n" +
		"example/a.go:1.1,1.2 1 2\n" +
		"example/b.go:2.1,2.2 3 4\n")

	actual, blocks, err := canonicalProfile(payload)
	if err != nil {
		t.Fatalf("canonicalProfile() error = %v", err)
	}
	if blocks != 3 {
		t.Fatalf("canonicalProfile() blocks = %d, want 3", blocks)
	}
	const want = "mode: atomic\n" +
		"example/a.go:1.1,1.2 1 2\n" +
		"example/a.go:3.1,3.2 2 1\n" +
		"example/b.go:2.1,2.2 3 4\n"
	if string(actual) != want {
		t.Fatalf("canonicalProfile() =\n%s\nwant:\n%s", actual, want)
	}
}

func TestCanonicalProfileMergesSetCoverageAsBoolean(t *testing.T) {
	payload := []byte("mode: set\n" +
		"example/a.go:1.1,1.2 1 1\n" +
		"example/a.go:1.1,1.2 1 0\n")

	actual, blocks, err := canonicalProfile(payload)
	if err != nil {
		t.Fatalf("canonicalProfile() error = %v", err)
	}
	if blocks != 1 {
		t.Fatalf("canonicalProfile() blocks = %d, want 1", blocks)
	}
	const want = "mode: set\nexample/a.go:1.1,1.2 1 1\n"
	if string(actual) != want {
		t.Fatalf("canonicalProfile() = %q, want %q", actual, want)
	}
}

func TestCanonicalProfileRejectsMalformedInput(t *testing.T) {
	for _, payload := range [][]byte{
		nil,
		[]byte("mode: \n"),
		[]byte("mode: unsupported\n"),
		[]byte("mode: atomic\nmalformed\n"),
	} {
		if _, _, err := canonicalProfile(payload); err == nil {
			t.Fatalf("canonicalProfile(%q) succeeded", payload)
		}
	}
}

func TestRunCanonicalizesProfile(t *testing.T) {
	directory := t.TempDir()
	inputPath := filepath.Join(directory, "raw.out")
	outputPath := filepath.Join(directory, "canonical.out")
	writeTestFile(t, inputPath, "mode: atomic\nexample/a.go:1.1,1.2 1 1\nexample/a.go:1.1,1.2 1 2\n")

	var stdout, stderr bytes.Buffer
	if code := run([]string{"-input", inputPath, "-output", outputPath}, &stdout, &stderr); code != 0 {
		t.Fatalf("run() code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
	if stdout.String() != "canonicalized 1 coverage blocks\n" {
		t.Fatalf("run() stdout = %q", stdout.String())
	}
	payload, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("read canonical profile: %v", err)
	}
	const want = "mode: atomic\nexample/a.go:1.1,1.2 1 3\n"
	if string(payload) != want {
		t.Fatalf("canonical profile = %q, want %q", payload, want)
	}
}

func TestRunRejectsBadInput(t *testing.T) {
	directory := t.TempDir()
	inputPath := filepath.Join(directory, "raw.out")
	outputPath := filepath.Join(directory, "canonical.out")
	writeTestFile(t, inputPath, "mode: atomic\ninvalid\n")

	for _, args := range [][]string{
		nil,
		{"unexpected"},
		{"-input", inputPath},
		{"-input", filepath.Join(directory, "missing.out"), "-output", outputPath},
		{"-input", inputPath, "-output", outputPath},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code == 0 {
			t.Fatalf("run(%q) succeeded, stdout = %q, stderr = %q", args, stdout.String(), stderr.String())
		}
	}
}

func TestWriteFileAtomicallyReplacesOutput(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "output.out")
	writeTestFile(t, path, "old\n")
	if err := writeFileAtomically(path, []byte("new\n")); err != nil {
		t.Fatalf("writeFileAtomically() error = %v", err)
	}
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	if string(payload) != "new\n" {
		t.Fatalf("output = %q", payload)
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatalf("read directory: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".pgdrill-covermerge-") {
			t.Fatalf("temporary file was not removed: %s", entry.Name())
		}
	}
}

func writeTestFile(t *testing.T, path, payload string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(payload), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
