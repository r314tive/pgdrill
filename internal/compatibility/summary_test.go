package compatibility

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestFieldSummariesAggregateExactObservedCells(t *testing.T) {
	matrix := summaryFixtureMatrix()
	summaries, err := matrix.FieldSummaries()
	if err != nil {
		t.Fatalf("FieldSummaries() error = %v", err)
	}
	if len(summaries) != 2 {
		t.Fatalf("FieldSummaries() count = %d, want 2", len(summaries))
	}

	walG := summaries[0]
	if walG.Implementation != "wal-g" || walG.FieldPoints != 1 {
		t.Fatalf("WAL-G summary = %#v", walG)
	}

	barman := summaries[1]
	if barman.Implementation != "barman" || barman.FieldPoints != 2 || barman.LastObservedAt != "2026-08-02" {
		t.Fatalf("Barman summary = %#v", barman)
	}
	if !reflect.DeepEqual(barman.ImplementationVersions, []string{"3.9.0", "3.10.0"}) {
		t.Fatalf("Barman implementation versions = %#v", barman.ImplementationVersions)
	}
	if !reflect.DeepEqual(barman.PostgreSQLVersions, []string{"17.9", "17.10"}) {
		t.Fatalf("Barman PostgreSQL versions = %#v", barman.PostgreSQLVersions)
	}
	if !reflect.DeepEqual(barman.Platforms, []string{"linux/amd64", "linux/arm64"}) {
		t.Fatalf("Barman platforms = %#v", barman.Platforms)
	}
	if !reflect.DeepEqual(barman.RecoveryTargets, []string{"latest", "timestamp"}) {
		t.Fatalf("Barman recovery targets = %#v", barman.RecoveryTargets)
	}
}

func TestSortedRecoveryTargetsUsesCanonicalOrder(t *testing.T) {
	values := map[string]struct{}{
		"custom":        {},
		"restore_point": {},
		"xid":           {},
		"lsn":           {},
		"timestamp":     {},
		"immediate":     {},
		"latest":        {},
		"another":       {},
	}
	want := []string{"latest", "immediate", "timestamp", "lsn", "xid", "restore_point", "another", "custom"}
	if got := sortedRecoveryTargets(values); !reflect.DeepEqual(got, want) {
		t.Fatalf("sortedRecoveryTargets() = %#v, want %#v", got, want)
	}
}

func TestRenderAndReplaceFieldSummaryMarkdown(t *testing.T) {
	rendered, err := RenderFieldSummaryMarkdown(summaryFixtureMatrix())
	if err != nil {
		t.Fatalf("RenderFieldSummaryMarkdown() error = %v", err)
	}
	for _, fragment := range []string{
		SummaryStartMarker,
		"| WAL-G provider | `3.0.8` | `18.4` | `linux/arm64` | `latest` | 1 | 2026-08-03 |",
		"| Barman provider | `3.9.0`, `3.10.0` | `17.9`, `17.10` | `linux/amd64`, `linux/arm64` | `latest`, `timestamp` | 2 | 2026-08-02 |",
		SummaryEndMarker,
	} {
		if !strings.Contains(rendered, fragment) {
			t.Errorf("rendered summary does not contain %q:\n%s", fragment, rendered)
		}
	}

	document := "before\n" + SummaryStartMarker + "\nstale\n" + SummaryEndMarker + "\nafter\n"
	updated, err := ReplaceFieldSummaryMarkdown(document, rendered)
	if err != nil {
		t.Fatalf("ReplaceFieldSummaryMarkdown() error = %v", err)
	}
	if updated != "before\n"+rendered+"\nafter\n" {
		t.Fatalf("updated document = %q", updated)
	}
}

func TestReplaceFieldSummaryMarkdownRejectsInvalidMarkers(t *testing.T) {
	for _, document := range []string{
		"no markers",
		SummaryStartMarker + "\nmissing end",
		SummaryEndMarker + "\n" + SummaryStartMarker,
		SummaryStartMarker + "\n" + SummaryStartMarker + "\n" + SummaryEndMarker,
	} {
		if _, err := ReplaceFieldSummaryMarkdown(document, "summary"); err == nil {
			t.Fatalf("ReplaceFieldSummaryMarkdown() accepted %q", document)
		}
	}
}

func TestNaturalVersionOrdering(t *testing.T) {
	values := map[string]struct{}{
		"18.10": {},
		"18.9":  {},
		"17.10": {},
		"18.03": {},
		"18.3":  {},
	}
	want := []string{"17.10", "18.03", "18.3", "18.9", "18.10"}
	if got := sortedVersions(values); !reflect.DeepEqual(got, want) {
		t.Fatalf("sortedVersions() = %#v, want %#v", got, want)
	}
}

func TestMarkdownCodeListEscapesTableSyntax(t *testing.T) {
	got := markdownCodeList([]string{"3.19|next", "v`4\npreview"})
	want := "`3.19&#124;next`, `v&#96;4 preview`"
	if got != want {
		t.Fatalf("markdownCodeList() = %q, want %q", got, want)
	}
}

func TestCommittedReadmeCompatibilitySummaryIsCurrent(t *testing.T) {
	root := filepath.Clean(filepath.Join("..", ".."))
	matrixPayload, err := os.ReadFile(filepath.Join(root, "compatibility", "matrix.yaml"))
	if err != nil {
		t.Fatalf("read compatibility matrix: %v", err)
	}
	matrix, err := Parse(matrixPayload)
	if err != nil {
		t.Fatalf("parse compatibility matrix: %v", err)
	}
	rendered, err := RenderFieldSummaryMarkdown(matrix)
	if err != nil {
		t.Fatalf("render compatibility summary: %v", err)
	}
	readmePayload, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatalf("read README: %v", err)
	}
	updated, err := ReplaceFieldSummaryMarkdown(string(readmePayload), rendered)
	if err != nil {
		t.Fatalf("replace README compatibility summary: %v", err)
	}
	if updated != string(readmePayload) {
		t.Fatal("README compatibility summary is stale; run make compatibility-summary")
	}
}

func summaryFixtureMatrix() Matrix {
	return Matrix{
		SchemaVersion: CurrentSchemaVersion,
		UpdatedAt:     "2026-08-03",
		Entries: []Entry{
			summaryFieldEntry(
				"provider.barman.field.1",
				"barman",
				"3.9.0",
				"17.9",
				"linux/amd64",
				model.RecoveryTargetLatest,
				"2026-08-01",
			),
			summaryFieldEntry(
				"provider.barman.field.2",
				"barman",
				"3.10.0",
				"17.10",
				"linux/arm64",
				model.RecoveryTargetTimestamp,
				"2026-08-02",
			),
			{
				ID:              "provider.barman.fixture",
				Component:       ComponentProvider,
				Implementation:  "barman",
				EvidenceLevel:   EvidenceLevelFixture,
				Capabilities:    []string{"catalog_discovery"},
				RecoveryTargets: []model.RecoveryTargetType{model.RecoveryTargetLatest},
				Evidence: []EvidenceRef{{
					Kind: EvidenceKindFixture,
					Ref:  "fixture.json",
				}},
				Limitations: []string{"Fixture only."},
			},
			summaryFieldEntry(
				"provider.wal-g.field",
				"wal-g",
				"3.0.8",
				"18.4",
				"linux/arm64",
				model.RecoveryTargetLatest,
				"2026-08-03",
			),
		},
	}
}

func summaryFieldEntry(
	id string,
	implementation string,
	implementationVersion string,
	postgresqlVersion string,
	platform string,
	recoveryTarget model.RecoveryTargetType,
	observedAt string,
) Entry {
	return Entry{
		ID:                     id,
		Component:              ComponentProvider,
		Implementation:         implementation,
		EvidenceLevel:          EvidenceLevelField,
		Capabilities:           []string{"end_to_end_restore"},
		RecoveryTargets:        []model.RecoveryTargetType{recoveryTarget},
		ImplementationVersions: []string{implementationVersion},
		PGDrillVersions:        []string{"v0.3.0-dev"},
		PGDrillCommits:         []string{strings.Repeat("a", 40)},
		PostgreSQLVersions:     []string{postgresqlVersion},
		Platforms:              []string{platform},
		ObservedAt:             observedAt,
		Evidence: []EvidenceRef{
			{Kind: EvidenceKindDrillReport, Ref: id + "/report.json"},
			{Kind: EvidenceKindFieldNote, Ref: id + "/README.md#scope"},
		},
		Limitations: []string{"One exact field point."},
	}
}
