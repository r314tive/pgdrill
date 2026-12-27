package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const (
	publicCLIStartMarker = "<!-- public-cli-surface:start -->"
	publicCLIEndMarker   = "<!-- public-cli-surface:end -->"
)

func TestPublicCLIReferenceMatchesUsage(t *testing.T) {
	t.Parallel()

	groups := map[string]func(io.Writer){
		"archive":  printArchiveUsage,
		"artifact": printArtifactUsage,
		"attempt":  printAttemptUsage,
		"barman":   printBarmanUsage,
		"catalog":  printCatalogUsage,
		"history":  printHistoryUsage,
		"plan":     printPlanUsage,
		"marker":   printMarkerUsage,
		"report":   printReportUsage,
		"state":    printStateUsage,
		"target":   printTargetUsage,
	}
	standalone := map[string]struct{}{
		"doctor":        {},
		"explain":       {},
		"run":           {},
		"sample-config": {},
		"version":       {},
	}

	var topLevel bytes.Buffer
	printUsage(&topLevel)
	var surface []string
	seenGroups := make(map[string]struct{}, len(groups))
	seenStandalone := make(map[string]struct{}, len(standalone))
	for _, command := range commandsFromUsage(t, topLevel.String()) {
		if command == "help" {
			continue
		}
		if printGroup, ok := groups[command]; ok {
			seenGroups[command] = struct{}{}
			var groupUsage bytes.Buffer
			printGroup(&groupUsage)
			for _, subcommand := range commandsFromUsage(t, groupUsage.String()) {
				if subcommand != "help" {
					surface = append(surface, "pgdrill "+command+" "+subcommand)
				}
			}
			continue
		}
		if _, ok := standalone[command]; ok {
			seenStandalone[command] = struct{}{}
			surface = append(surface, "pgdrill "+command)
			continue
		}
		t.Fatalf("top-level usage contains unclassified command %q", command)
	}
	if len(seenGroups) != len(groups) || len(seenStandalone) != len(standalone) {
		t.Fatalf(
			"CLI usage registry is incomplete: groups=%v standalone=%v",
			sortedKeys(seenGroups),
			sortedKeys(seenStandalone),
		)
	}

	want := "```text\n" + strings.Join(surface, "\n") + "\n```"
	root := pgdrillRepositoryRoot(t)
	for _, path := range []string{
		"docs/public/reference/cli.md",
		"docs/public-en/reference/cli.md",
	} {
		payload, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		if got := publicCLISection(t, string(payload)); got != want {
			t.Errorf("%s CLI surface is stale:\n--- got ---\n%s\n--- want ---\n%s", path, got, want)
		}
	}
}

func commandsFromUsage(t *testing.T, usage string) []string {
	t.Helper()

	lines := strings.Split(strings.ReplaceAll(usage, "\r\n", "\n"), "\n")
	inCommands := false
	var commands []string
	for _, line := range lines {
		if line == "Commands:" {
			inCommands = true
			continue
		}
		if !inCommands {
			continue
		}
		if strings.TrimSpace(line) == "" {
			break
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			t.Fatalf("malformed command line in usage: %q", line)
		}
		commands = append(commands, fields[0])
	}
	if len(commands) == 0 {
		t.Fatalf("usage has no Commands section:\n%s", usage)
	}
	return commands
}

func publicCLISection(t *testing.T, body string) string {
	t.Helper()
	if strings.Count(body, publicCLIStartMarker) != 1 || strings.Count(body, publicCLIEndMarker) != 1 {
		t.Fatalf("public CLI reference must contain exactly one marker pair")
	}
	start := strings.Index(body, publicCLIStartMarker) + len(publicCLIStartMarker)
	end := strings.Index(body, publicCLIEndMarker)
	if start > end {
		t.Fatal("public CLI markers are reversed")
	}
	return strings.TrimSpace(body[start:end])
}

func pgdrillRepositoryRoot(t *testing.T) string {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate public documentation test source")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(source), "..", ".."))
}

func sortedKeys(values map[string]struct{}) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
