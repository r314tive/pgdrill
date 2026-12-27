package controllerstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateRestoreMarker(t *testing.T) {
	valid := validRestoreMarker(t)
	if err := validateRestoreMarker(valid); err != nil {
		t.Fatalf("validateRestoreMarker(valid) error = %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*restoreMarker)
	}{
		{name: "schema", mutate: func(marker *restoreMarker) { marker.Schema = "other" }},
		{name: "restore identity", mutate: func(marker *restoreMarker) { marker.RestoreID = "ABC" }},
		{name: "database identity", mutate: func(marker *restoreMarker) { marker.DatabaseID = "invalid" }},
		{name: "schema version", mutate: func(marker *restoreMarker) { marker.SchemaVersion++ }},
		{name: "creation time", mutate: func(marker *restoreMarker) { marker.CreatedAt = "yesterday" }},
		{name: "source path", mutate: func(marker *restoreMarker) { marker.SourceManifest = "relative.json" }},
		{name: "rollback path", mutate: func(marker *restoreMarker) { marker.RollbackManifest = "" }},
		{name: "source size", mutate: func(marker *restoreMarker) { marker.SourceSizeBytes = 0 }},
		{name: "rollback size", mutate: func(marker *restoreMarker) { marker.RollbackSizeBytes = 0 }},
		{name: "previous size", mutate: func(marker *restoreMarker) { marker.PreviousSizeBytes = 0 }},
		{name: "source digest", mutate: func(marker *restoreMarker) { marker.SourceSHA256 = "sha256:bad" }},
		{name: "rollback digest", mutate: func(marker *restoreMarker) { marker.RollbackSHA256 = "sha256:bad" }},
		{name: "previous digest", mutate: func(marker *restoreMarker) { marker.PreviousSHA256 = "sha256:bad" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			marker := valid
			test.mutate(&marker)
			if err := validateRestoreMarker(marker); !errors.Is(err, ErrInvalidRestoreMarker) {
				t.Fatalf("validateRestoreMarker() error = %v, want ErrInvalidRestoreMarker", err)
			}
		})
	}
}

func TestReadRestoreMarkerRejectsUnknownFields(t *testing.T) {
	root := t.TempDir()
	payload := `{
  "schema": "pgdrill.controller-restore/v1",
  "unexpected": true
}`
	if err := os.WriteFile(restoreMarkerPath(root), []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readRestoreMarker(context.Background(), root); !errors.Is(err, ErrInvalidRestoreMarker) {
		t.Fatalf("readRestoreMarker() error = %v, want ErrInvalidRestoreMarker", err)
	}
}

func TestWriteRestoreMarkerRejectsOversizedPayloadBeforeCreatingFiles(t *testing.T) {
	root := t.TempDir()
	marker := validRestoreMarker(t)
	marker.SourceManifest = filepath.Join(string(filepath.Separator), strings.Repeat("a", maxRestoreMarkerSize))
	if err := writeRestoreMarker(root, marker, (restoreFileOperations{}).withDefaults()); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("writeRestoreMarker() error = %v, want size rejection", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("oversized marker created files: %v", entries)
	}
}

func validRestoreMarker(t *testing.T) restoreMarker {
	t.Helper()
	root := t.TempDir()
	return restoreMarker{
		Schema:            restoreMarkerSchema,
		RestoreID:         strings.Repeat("a", 16),
		DatabaseID:        strings.Repeat("b", databaseIdentityLen*2),
		SchemaVersion:     currentSchema,
		CreatedAt:         testTime.UTC().Format("2006-01-02T15:04:05Z"),
		SourceManifest:    filepath.Join(root, "source.json"),
		SourceSizeBytes:   1,
		SourceSHA256:      "sha256:" + strings.Repeat("c", 64),
		RollbackManifest:  filepath.Join(root, "rollback.json"),
		RollbackSizeBytes: 1,
		RollbackSHA256:    "sha256:" + strings.Repeat("d", 64),
		PreviousSizeBytes: 1,
		PreviousSHA256:    "sha256:" + strings.Repeat("e", 64),
	}
}
