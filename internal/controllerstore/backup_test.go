package controllerstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/durablefs"
)

const testBuildIdentity = "pgdrill v0.3.0-test (0123456789abcdef0123456789abcdef01234567, 2026-08-26T09:00:00Z)"

func TestBackupCreatesVerifiableConsistentArtifact(t *testing.T) {
	parent := t.TempDir()
	store, err := open(context.Background(), filepath.Join(parent, "state"), deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck

	if _, err := store.database.Exec(`CREATE TABLE backup_probe (value INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.database.Exec(`INSERT INTO backup_probe VALUES (1), (2)`); err != nil {
		t.Fatal(err)
	}
	backupTime := testTime.Add(time.Hour)
	artifact, err := store.backup(
		context.Background(),
		filepath.Join(parent, "backups"),
		backupOptions{
			now:             func() time.Time { return backupTime },
			random:          bytes.NewReader([]byte{0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17}),
			controllerBuild: testBuildIdentity,
		},
	)
	if err != nil {
		t.Fatalf("Backup() error = %v", err)
	}

	if artifact.Manifest.Schema != BackupManifestSchema {
		t.Errorf("manifest schema = %q, want %q", artifact.Manifest.Schema, BackupManifestSchema)
	}
	if artifact.Manifest.ControllerBuild != testBuildIdentity {
		t.Errorf("controller build = %q, want %q", artifact.Manifest.ControllerBuild, testBuildIdentity)
	}
	if artifact.Manifest.SQLiteVersion != "3.53.4" {
		t.Errorf("SQLite version = %q, want 3.53.4", artifact.Manifest.SQLiteVersion)
	}
	if artifact.Manifest.CreatedAt != backupTime.Format(time.RFC3339Nano) {
		t.Errorf("created_at = %q, want %q", artifact.Manifest.CreatedAt, backupTime.Format(time.RFC3339Nano))
	}
	if artifact.Manifest.DatabaseFile != filepath.Base(artifact.DatabasePath) {
		t.Errorf("database_file = %q, path = %q", artifact.Manifest.DatabaseFile, artifact.DatabasePath)
	}
	if artifact.Manifest.SizeBytes <= 0 || !strings.HasPrefix(artifact.Manifest.SHA256, "sha256:") {
		t.Errorf("invalid size or digest: %#v", artifact.Manifest)
	}
	if artifact.Manifest.Integrity != "ok" {
		t.Errorf("integrity = %q, want ok", artifact.Manifest.Integrity)
	}

	verified, err := VerifyBackup(context.Background(), artifact.ManifestPath)
	if err != nil {
		t.Fatalf("VerifyBackup() error = %v", err)
	}
	if verified != artifact.Manifest {
		t.Errorf("verified manifest = %#v, want %#v", verified, artifact.Manifest)
	}

	if _, err := store.database.Exec(`INSERT INTO backup_probe VALUES (3)`); err != nil {
		t.Fatal(err)
	}
	snapshot, err := openDatabase(artifact.DatabasePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Close() //nolint:errcheck
	var count int
	if err := snapshot.QueryRow(`SELECT count(*) FROM backup_probe`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Errorf("snapshot row count = %d, want 2", count)
	}

	entries, err := os.ReadDir(filepath.Dir(artifact.ManifestPath))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("backup directory entries = %d, want 2", len(entries))
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") || strings.HasSuffix(entry.Name(), ".tmp") {
			t.Errorf("incomplete backup file was published: %s", entry.Name())
		}
	}
}

func TestBackupExportedAPI(t *testing.T) {
	parent := t.TempDir()
	store, err := Open(context.Background(), filepath.Join(parent, "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck
	artifact, err := store.Backup(context.Background(), filepath.Join(parent, "backups"))
	if err != nil {
		t.Fatalf("Backup() error = %v", err)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatalf("VerifyBackup() error = %v", err)
	}
}

func TestBackupRejectsInvalidInputsWithoutPublishing(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name    string
		ctx     context.Context
		dest    string
		options backupOptions
		want    string
	}{
		{
			name: "nil context", dest: filepath.Join(parent, "nil-context"),
			options: deterministicBackupOptions(), want: "context is required",
		},
		{
			name: "canceled context", ctx: canceled, dest: filepath.Join(parent, "canceled"),
			options: deterministicBackupOptions(), want: context.Canceled.Error(),
		},
		{
			name: "invalid build", ctx: context.Background(), dest: filepath.Join(parent, "invalid-build"),
			options: backupOptions{now: func() time.Time { return testTime }, random: bytes.NewReader(make([]byte, 8)), controllerBuild: "dev"}, want: "build identity",
		},
		{
			name: "relative destination", ctx: context.Background(), dest: "backups",
			options: deterministicBackupOptions(), want: "must be absolute",
		},
		{
			name: "inside state", ctx: context.Background(), dest: filepath.Join(root, "backups"),
			options: deterministicBackupOptions(), want: "outside the controller state directory",
		},
		{
			name: "missing clock", ctx: context.Background(), dest: filepath.Join(parent, "missing-clock"),
			options: backupOptions{random: bytes.NewReader(make([]byte, 8)), controllerBuild: testBuildIdentity}, want: "clock is required",
		},
		{
			name: "missing random", ctx: context.Background(), dest: filepath.Join(parent, "missing-random"),
			options: backupOptions{now: func() time.Time { return testTime }, controllerBuild: testBuildIdentity}, want: "random source is required",
		},
		{
			name: "zero creation time", ctx: context.Background(), dest: filepath.Join(parent, "zero-time"),
			options: backupOptions{now: func() time.Time { return time.Time{} }, random: bytes.NewReader(make([]byte, 8)), controllerBuild: testBuildIdentity}, want: "creation time is required",
		},
		{
			name: "random failure", ctx: context.Background(), dest: filepath.Join(parent, "random-failure"),
			options: backupOptions{now: func() time.Time { return testTime }, random: errorReader{}, controllerBuild: testBuildIdentity}, want: "generate controller backup identity",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := store.backup(test.ctx, test.dest, test.options); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Backup() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestBackupRejectsClosedOrNilStore(t *testing.T) {
	parent := t.TempDir()
	store, err := open(context.Background(), filepath.Join(parent, "state"), deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.backup(context.Background(), filepath.Join(parent, "closed"), deterministicBackupOptions()); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed Backup() error = %v, want ErrClosed", err)
	}
	var nilStore *Store
	if _, err := nilStore.backup(context.Background(), filepath.Join(parent, "nil"), deterministicBackupOptions()); !errors.Is(err, ErrClosed) {
		t.Fatalf("nil Backup() error = %v, want ErrClosed", err)
	}
}

func TestBackupDoesNotOverwriteExistingArtifact(t *testing.T) {
	parent := t.TempDir()
	store, err := open(context.Background(), filepath.Join(parent, "state"), deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck
	diagnostics, err := store.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(parent, "backups")
	if err := os.Mkdir(destination, 0o700); err != nil {
		t.Fatal(err)
	}
	options := deterministicBackupOptions()
	baseName := "controller-" + diagnostics.DatabaseID + "-" +
		options.now().UTC().Format("20060102T150405.000000000Z") + "-2021222324252627"
	existingPath := filepath.Join(destination, baseName+".db")
	existing := []byte("keep")
	if err := os.WriteFile(existingPath, existing, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.backup(context.Background(), destination, options); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("Backup() error = %v, want destination collision", err)
	}
	payload, err := os.ReadFile(existingPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(payload, existing) {
		t.Fatalf("existing artifact was modified: %q", payload)
	}
}

func TestBackupDoesNotOverwriteArtifactCreatedDuringPublication(t *testing.T) {
	for _, suffix := range []string{".db", ".json"} {
		t.Run(suffix, func(t *testing.T) {
			parent := t.TempDir()
			store, err := open(context.Background(), filepath.Join(parent, "state"), deterministicOptions())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close() //nolint:errcheck
			diagnostics, err := store.Diagnostics(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			destination := filepath.Join(parent, "backups")
			options := deterministicBackupOptions()
			baseName := "controller-" + diagnostics.DatabaseID + "-" +
				options.now().UTC().Format("20060102T150405.000000000Z") + "-2021222324252627"
			collidingPath := filepath.Join(destination, baseName+suffix)
			existing := []byte("keep")
			options.fileOperations.link = func(source, target string) error {
				if filepath.Base(target) == filepath.Base(collidingPath) {
					if err := os.WriteFile(target, existing, 0o600); err != nil {
						return err
					}
				}
				return os.Link(source, target)
			}
			if _, err := store.backup(context.Background(), destination, options); err == nil {
				t.Fatal("Backup() succeeded after a publication collision")
			}
			payload, err := os.ReadFile(collidingPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(payload, existing) {
				t.Fatalf("concurrent artifact was modified: %q", payload)
			}
			entries, err := os.ReadDir(destination)
			if err != nil {
				t.Fatal(err)
			}
			if got := entryNames(entries); len(got) != 1 || got[0] != filepath.Base(collidingPath) {
				t.Fatalf("backup entries = %v, want only %s", got, filepath.Base(collidingPath))
			}
		})
	}
}

func TestBackupRejectsDestinationAliasedInsideStore(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck

	alias := filepath.Join(parent, "state-alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	if _, err := store.backup(
		context.Background(),
		filepath.Join(alias, "backups"),
		deterministicBackupOptions(),
	); err == nil || !strings.Contains(err.Error(), "outside the controller state directory") {
		t.Fatalf("Backup() error = %v, want physical state-directory rejection", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "backups")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rejected backup destination was created: %v", err)
	}
}

func TestBackupPublicationFailuresRemoveIncompleteArtifacts(t *testing.T) {
	tests := []struct {
		name     string
		failLink int
		failSync int
	}{
		{name: "database link", failLink: 1},
		{name: "database directory sync", failSync: 1},
		{name: "manifest link", failLink: 2},
		{name: "manifest directory sync", failSync: 2},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			parent := t.TempDir()
			store, err := open(context.Background(), filepath.Join(parent, "state"), deterministicOptions())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close() //nolint:errcheck
			destination := filepath.Join(parent, "backups")
			options := deterministicBackupOptions()
			options.fileOperations = failingBackupFileOperations(test.failLink, test.failSync, false)
			if _, err := store.backup(context.Background(), destination, options); err == nil || !strings.Contains(err.Error(), "injected publication failure") {
				t.Fatalf("Backup() error = %v, want injected failure", err)
			}
			entries, err := os.ReadDir(destination)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("incomplete backup entries = %v, want none", entryNames(entries))
			}
		})
	}
}

func TestBackupKeepsConsistentPairWhenCommitMarkerCannotBeRemoved(t *testing.T) {
	parent := t.TempDir()
	store, err := open(context.Background(), filepath.Join(parent, "state"), deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck
	destination := filepath.Join(parent, "backups")
	options := deterministicBackupOptions()
	options.fileOperations = failingBackupFileOperations(0, 2, true)
	if _, err := store.backup(context.Background(), destination, options); err == nil ||
		!strings.Contains(err.Error(), "injected manifest removal failure") {
		t.Fatalf("Backup() error = %v, want observable manifest removal failure", err)
	}
	entries, err := os.ReadDir(destination)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("backup entries = %v, want a consistent database/manifest pair", entryNames(entries))
	}
	var manifestPath string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			manifestPath = filepath.Join(destination, entry.Name())
		}
	}
	if manifestPath == "" {
		t.Fatal("published manifest not found")
	}
	if _, err := VerifyBackup(context.Background(), manifestPath); err != nil {
		t.Fatalf("retained backup pair is inconsistent: %v", err)
	}
}

func TestVerifyBackupRejectsTampering(t *testing.T) {
	t.Run("database", func(t *testing.T) {
		artifact := createBackup(t)
		file, err := os.OpenFile(artifact.DatabasePath, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write([]byte("tamper")); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); !errors.Is(err, ErrInvalidBackup) {
			t.Fatalf("VerifyBackup() error = %v, want ErrInvalidBackup", err)
		}
	})

	t.Run("unknown manifest field", func(t *testing.T) {
		artifact := createBackup(t)
		payload, err := os.ReadFile(artifact.ManifestPath)
		if err != nil {
			t.Fatal(err)
		}
		payload = bytes.Replace(payload, []byte("\n}\n"), []byte(",\n  \"unknown\": true\n}\n"), 1)
		if err := os.WriteFile(artifact.ManifestPath, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); !errors.Is(err, ErrInvalidBackup) {
			t.Fatalf("VerifyBackup() error = %v, want ErrInvalidBackup", err)
		}
	})

	t.Run("path traversal", func(t *testing.T) {
		artifact := createBackup(t)
		manifest := artifact.Manifest
		manifest.DatabaseFile = "../controller.db"
		writeManifestForTest(t, artifact.ManifestPath, manifest)
		if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); !errors.Is(err, ErrInvalidBackup) {
			t.Fatalf("VerifyBackup() error = %v, want ErrInvalidBackup", err)
		}
	})
}

func TestVerifyBackupValidatesInputs(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, test := range []struct {
		name string
		ctx  context.Context
		path string
		want string
	}{
		{name: "nil context", path: "/backup.json", want: "context is required"},
		{name: "canceled context", ctx: canceled, path: "/backup.json", want: context.Canceled.Error()},
		{name: "empty path", ctx: context.Background(), want: "path is required"},
		{name: "relative path", ctx: context.Background(), path: "backup.json", want: "must be absolute"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := VerifyBackup(test.ctx, test.path); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("VerifyBackup() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateBackupManifest(t *testing.T) {
	valid := BackupManifest{
		Schema:          BackupManifestSchema,
		DatabaseFile:    "controller.db",
		DatabaseID:      "000102030405060708090a0b0c0d0e0f",
		SchemaVersion:   currentSchema,
		ControllerBuild: testBuildIdentity,
		SQLiteVersion:   "3.53.4",
		CreatedAt:       testTime.Format(time.RFC3339Nano),
		SizeBytes:       4096,
		SHA256:          "sha256:" + strings.Repeat("a", 64),
		Integrity:       "ok",
	}
	if err := validateBackupManifest(valid); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	tests := []struct {
		name   string
		mutate func(*BackupManifest)
	}{
		{name: "schema", mutate: func(value *BackupManifest) { value.Schema = "v2" }},
		{name: "database file", mutate: func(value *BackupManifest) { value.DatabaseFile = "../state.db" }},
		{name: "database id", mutate: func(value *BackupManifest) { value.DatabaseID = "INVALID" }},
		{name: "schema version", mutate: func(value *BackupManifest) { value.SchemaVersion++ }},
		{name: "build", mutate: func(value *BackupManifest) { value.ControllerBuild = "dev" }},
		{name: "sqlite version", mutate: func(value *BackupManifest) { value.SQLiteVersion = "" }},
		{name: "creation time", mutate: func(value *BackupManifest) { value.CreatedAt = "yesterday" }},
		{name: "size", mutate: func(value *BackupManifest) { value.SizeBytes = 0 }},
		{name: "digest", mutate: func(value *BackupManifest) { value.SHA256 = strings.Repeat("a", 64) }},
		{name: "integrity", mutate: func(value *BackupManifest) { value.Integrity = "unknown" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			value := valid
			test.mutate(&value)
			if err := validateBackupManifest(value); !errors.Is(err, ErrInvalidBackup) {
				t.Fatalf("validateBackupManifest() error = %v, want ErrInvalidBackup", err)
			}
		})
	}
}

func TestContextReaderStopsAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reader := &contextReader{ctx: ctx, reader: strings.NewReader("content")}
	if _, err := reader.Read(make([]byte, 8)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Read() error = %v, want context canceled", err)
	}
}

func deterministicBackupOptions() backupOptions {
	return backupOptions{
		now: func() time.Time { return testTime.Add(2 * time.Hour) },
		random: bytes.NewReader([]byte{
			0x20, 0x21, 0x22, 0x23, 0x24, 0x25, 0x26, 0x27,
		}),
		controllerBuild: testBuildIdentity,
	}
}

func failingBackupFileOperations(failLink, failSync int, failManifestRemoval bool) backupFileOperations {
	linkCalls := 0
	syncCalls := 0
	return backupFileOperations{
		link: func(source, target string) error {
			linkCalls++
			if linkCalls == failLink {
				return errors.New("injected publication failure")
			}
			return os.Link(source, target)
		},
		syncDirectory: func(path string) error {
			syncCalls++
			if syncCalls == failSync {
				return errors.New("injected publication failure")
			}
			return durablefs.SyncDirectory(path)
		},
		remove: func(path string) error {
			if failManifestRemoval && strings.HasSuffix(path, ".json") && !strings.HasSuffix(path, ".tmp") {
				return errors.New("injected manifest removal failure")
			}
			return durablefs.Remove(path)
		},
	}
}

func entryNames(entries []os.DirEntry) []string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func createBackup(t *testing.T) BackupArtifact {
	t.Helper()
	parent := t.TempDir()
	store, err := open(context.Background(), filepath.Join(parent, "state"), deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	artifact, err := store.backup(
		context.Background(),
		filepath.Join(parent, "backups"),
		deterministicBackupOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	return artifact
}

func writeManifestForTest(t *testing.T, path string, manifest BackupManifest) {
	t.Helper()
	payload, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	payload = append(payload, '\n')
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
}

var _ io.Reader = (*contextReader)(nil)
