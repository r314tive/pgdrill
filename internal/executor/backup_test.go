package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/durablefs"
)

const testExecutorBuild = "pgdrill v0.3.0-test (0123456789abcdef0123456789abcdef01234567, 2026-08-29T00:00:00Z)"

var testExecutorBackupTime = time.Date(2026, 8, 29, 1, 2, 3, 4, time.UTC)

func TestJournalBackupCreatesVerifiableConsistentArtifact(t *testing.T) {
	_, intake, snapshot := controllerAssignmentFixture(t)
	parent := t.TempDir()
	journal := openFixtureJournal(t, filepath.Join(parent, "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil {
		t.Fatal(err)
	}

	artifact, err := journal.backup(
		context.Background(),
		filepath.Join(parent, "backups"),
		deterministicExecutorBackupOptions(),
	)
	if err != nil {
		t.Fatalf("Backup() error = %v", err)
	}
	manifest := artifact.Manifest
	if manifest.Schema != BackupManifestSchema || manifest.JournalID != journal.journalID ||
		manifest.ExecutorID != journal.executorID || manifest.SchemaVersion != currentSchema ||
		manifest.ExecutorBuild != testExecutorBuild || manifest.SQLiteVersion == "" ||
		manifest.CreatedAt != testExecutorBackupTime.Format(time.RFC3339Nano) ||
		manifest.DatabaseFile != filepath.Base(artifact.DatabasePath) ||
		manifest.SizeBytes <= 0 || !strings.HasPrefix(manifest.SHA256, "sha256:") ||
		manifest.Integrity != "ok" {
		t.Fatalf("unexpected backup manifest: %+v", manifest)
	}
	verified, err := VerifyBackup(context.Background(), artifact.ManifestPath)
	if err != nil {
		t.Fatalf("VerifyBackup() error = %v", err)
	}
	if verified != manifest {
		t.Fatalf("verified manifest = %+v, want %+v", verified, manifest)
	}

	accepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(prepared.Heartbeat))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AcknowledgeHeartbeat(context.Background(), accepted.Receipt); err != nil {
		t.Fatal(err)
	}
	backupDatabase, err := openReadOnlyBackupDatabase(artifact.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer backupDatabase.Close() //nolint:errcheck
	var pending int
	if err := backupDatabase.QueryRow(
		`SELECT count(*) FROM executor_heartbeats WHERE acknowledged_at IS NULL`,
	).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatalf("snapshot pending heartbeat count = %d, want 1", pending)
	}

	entries, err := os.ReadDir(filepath.Dir(artifact.ManifestPath))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("backup directory entries = %v, want two files", backupEntryNames(entries))
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") || strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("incomplete backup file was published: %s", entry.Name())
		}
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("backup file %s permissions = %o", entry.Name(), info.Mode().Perm())
		}
	}
}

func TestJournalBackupRetainsPendingAssignmentClaim(t *testing.T) {
	parent := t.TempDir()
	journal := openAssignmentClaimJournal(t, filepath.Join(parent, "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	prepared, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := journal.backup(
		context.Background(),
		filepath.Join(parent, "backups"),
		deterministicExecutorBackupOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatal(err)
	}
	backupDatabase, err := openReadOnlyBackupDatabase(artifact.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer backupDatabase.Close() //nolint:errcheck
	var claimID string
	if err := backupDatabase.QueryRow(`
SELECT claim_id
FROM executor_assignment_claims
WHERE assignment_digest IS NULL
`).Scan(&claimID); err != nil {
		t.Fatal(err)
	}
	if claimID != prepared.Claim.ClaimID {
		t.Fatalf("backup claim_id = %q, want %q", claimID, prepared.Claim.ClaimID)
	}
}

func TestJournalBackupExportedAPI(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	parent := t.TempDir()
	journal := openFixtureJournal(t, filepath.Join(parent, "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	artifact, err := journal.Backup(context.Background(), filepath.Join(parent, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatal(err)
	}
}

func TestJournalBackupDoesNotMonopolizeJournalPool(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	parent := t.TempDir()
	journal := openFixtureJournal(t, filepath.Join(parent, "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}

	copied := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	options := deterministicExecutorBackupOptions()
	options.snapshot = func(ctx context.Context, source, destination string) error {
		if err := onlineBackupFromPath(ctx, source, destination); err != nil {
			return err
		}
		close(copied)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	backupResult := make(chan BackupArtifact, 1)
	backupErrors := make(chan error, 1)
	go func() {
		artifact, err := journal.backup(
			context.Background(), filepath.Join(parent, "backups"), options,
		)
		if err != nil {
			backupErrors <- err
			return
		}
		backupResult <- artifact
	}()
	select {
	case <-copied:
	case err := <-backupErrors:
		t.Fatalf("Backup() before snapshot barrier error = %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("Backup() did not reach snapshot barrier")
	}

	operationContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	prepared, operationErr := journal.PrepareHeartbeat(operationContext, admitted.Assignment.ClaimID)
	cancel()
	close(release)
	if operationErr != nil {
		t.Fatalf("PrepareHeartbeat() while backup is publishing error = %v", operationErr)
	}
	if !prepared.Created {
		t.Fatal("PrepareHeartbeat() did not commit while backup was publishing")
	}
	select {
	case artifact := <-backupResult:
		if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
			t.Fatalf("VerifyBackup() error = %v", err)
		}
	case err := <-backupErrors:
		t.Fatalf("Backup() error = %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("Backup() did not finish after snapshot barrier release")
	}
}

func TestJournalBackupRejectsInvalidInputsWithoutPublishing(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	parent := t.TempDir()
	root := filepath.Join(parent, "executor")
	journal := openFixtureJournal(t, root, snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name    string
		ctx     context.Context
		dest    string
		options backupOptions
		want    string
	}{
		{name: "nil context", dest: filepath.Join(parent, "nil"), options: deterministicExecutorBackupOptions(), want: "context is required"},
		{name: "canceled context", ctx: canceled, dest: filepath.Join(parent, "canceled"), options: deterministicExecutorBackupOptions(), want: context.Canceled.Error()},
		{name: "empty destination", ctx: context.Background(), options: deterministicExecutorBackupOptions(), want: "directory is required"},
		{name: "relative destination", ctx: context.Background(), dest: "backups", options: deterministicExecutorBackupOptions(), want: "absolute non-root"},
		{name: "filesystem root", ctx: context.Background(), dest: string(filepath.Separator), options: deterministicExecutorBackupOptions(), want: "absolute non-root"},
		{name: "inside journal", ctx: context.Background(), dest: filepath.Join(root, "backups"), options: deterministicExecutorBackupOptions(), want: "outside the journal directory"},
		{name: "missing clock", ctx: context.Background(), dest: filepath.Join(parent, "clock"), options: backupOptions{random: bytes.NewReader(make([]byte, 8)), executorBuild: testExecutorBuild}, want: "clock is required"},
		{name: "missing random", ctx: context.Background(), dest: filepath.Join(parent, "random"), options: backupOptions{now: func() time.Time { return testExecutorBackupTime }, executorBuild: testExecutorBuild}, want: "random source is required"},
		{name: "invalid build", ctx: context.Background(), dest: filepath.Join(parent, "build"), options: backupOptions{now: func() time.Time { return testExecutorBackupTime }, random: bytes.NewReader(make([]byte, 8)), executorBuild: "dev"}, want: "build identity"},
		{name: "zero time", ctx: context.Background(), dest: filepath.Join(parent, "time"), options: backupOptions{now: func() time.Time { return time.Time{} }, random: bytes.NewReader(make([]byte, 8)), executorBuild: testExecutorBuild}, want: "creation time is required"},
		{name: "random failure", ctx: context.Background(), dest: filepath.Join(parent, "failure"), options: backupOptions{now: func() time.Time { return testExecutorBackupTime }, random: executorBackupErrorReader{}, executorBuild: testExecutorBuild}, want: "generate executor journal backup identity"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := journal.backup(test.ctx, test.dest, test.options); err == nil ||
				!strings.Contains(err.Error(), test.want) {
				t.Fatalf("Backup() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestJournalBackupRejectsClosedNilAndAliasedDestination(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	parent := t.TempDir()
	root := filepath.Join(parent, "executor")
	journal := openFixtureJournal(t, root, snapshot)
	alias := filepath.Join(parent, "executor-alias")
	if err := os.Symlink(root, alias); err == nil {
		if _, err := journal.backup(
			context.Background(),
			filepath.Join(alias, "backups"),
			deterministicExecutorBackupOptions(),
		); err == nil || !strings.Contains(err.Error(), "outside the journal directory") {
			t.Fatalf("Backup(alias) error = %v", err)
		}
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.backup(
		context.Background(), filepath.Join(parent, "closed"), deterministicExecutorBackupOptions(),
	); !errors.Is(err, ErrClosed) {
		t.Fatalf("Backup(closed) error = %v", err)
	}
	var nilJournal *Journal
	if _, err := nilJournal.backup(
		context.Background(), filepath.Join(parent, "nil"), deterministicExecutorBackupOptions(),
	); !errors.Is(err, ErrClosed) {
		t.Fatalf("Backup(nil) error = %v", err)
	}
}

func TestJournalBackupDoesNotOverwriteExistingArtifact(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	parent := t.TempDir()
	journal := openFixtureJournal(t, filepath.Join(parent, "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	destination := filepath.Join(parent, "backups")
	if err := os.Mkdir(destination, 0o700); err != nil {
		t.Fatal(err)
	}
	options := deterministicExecutorBackupOptions()
	baseName := "executor-" + journal.journalID + "-" +
		testExecutorBackupTime.Format("20060102T150405.000000000Z") + "-2021222324252627"
	existingPath := filepath.Join(destination, baseName+".db")
	existing := []byte("keep")
	if err := os.WriteFile(existingPath, existing, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.backup(context.Background(), destination, options); err == nil ||
		!strings.Contains(err.Error(), "already exists") {
		t.Fatalf("Backup() error = %v", err)
	}
	payload, err := os.ReadFile(existingPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(payload, existing) {
		t.Fatalf("existing artifact was modified: %q", payload)
	}
}

func TestJournalBackupDoesNotOverwritePublicationCollision(t *testing.T) {
	for _, suffix := range []string{".db", ".json"} {
		t.Run(suffix, func(t *testing.T) {
			_, _, snapshot := controllerAssignmentFixture(t)
			parent := t.TempDir()
			journal := openFixtureJournal(t, filepath.Join(parent, "executor"), snapshot)
			t.Cleanup(func() { _ = journal.Close() })
			destination := filepath.Join(parent, "backups")
			options := deterministicExecutorBackupOptions()
			baseName := "executor-" + journal.journalID + "-" +
				testExecutorBackupTime.Format("20060102T150405.000000000Z") + "-2021222324252627"
			collision := filepath.Join(destination, baseName+suffix)
			existing := []byte("keep")
			options.files.link = func(source, target string) error {
				if filepath.Base(target) == filepath.Base(collision) {
					if err := os.WriteFile(target, existing, 0o600); err != nil {
						return err
					}
				}
				return os.Link(source, target)
			}
			if _, err := journal.backup(context.Background(), destination, options); err == nil {
				t.Fatal("Backup() succeeded after a publication collision")
			}
			payload, err := os.ReadFile(collision)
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
			if names := backupEntryNames(entries); len(names) != 1 || names[0] != filepath.Base(collision) {
				t.Fatalf("backup entries = %v, want only collision", names)
			}
		})
	}
}

func TestJournalBackupPublicationFailuresRemoveIncompleteArtifacts(t *testing.T) {
	tests := []struct {
		name     string
		failLink int
		failSync int
	}{
		{name: "database link", failLink: 1},
		{name: "database sync", failSync: 1},
		{name: "manifest link", failLink: 2},
		{name: "manifest sync", failSync: 2},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, _, snapshot := controllerAssignmentFixture(t)
			parent := t.TempDir()
			journal := openFixtureJournal(t, filepath.Join(parent, "executor"), snapshot)
			t.Cleanup(func() { _ = journal.Close() })
			destination := filepath.Join(parent, "backups")
			options := deterministicExecutorBackupOptions()
			options.files = failingExecutorBackupOperations(test.failLink, test.failSync)
			if _, err := journal.backup(context.Background(), destination, options); err == nil ||
				!strings.Contains(err.Error(), "injected publication failure") {
				t.Fatalf("Backup() error = %v", err)
			}
			entries, err := os.ReadDir(destination)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("incomplete artifacts remain: %v", backupEntryNames(entries))
			}
		})
	}
}

func TestJournalBackupPreservesPairWhenPublishedManifestCannotBeRolledBack(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	parent := t.TempDir()
	journal := openFixtureJournal(t, filepath.Join(parent, "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	destination := filepath.Join(parent, "backups")
	options := deterministicExecutorBackupOptions()
	syncCalls := 0
	options.files = backupFileOperations{
		link: os.Link,
		syncDirectory: func(path string) error {
			syncCalls++
			if syncCalls == 2 {
				return errors.New("injected manifest sync failure")
			}
			return durablefs.SyncDirectory(path)
		},
		remove: func(path string) error {
			if strings.HasSuffix(path, ".json") && !strings.HasSuffix(path, ".tmp") {
				return errors.New("injected manifest rollback failure")
			}
			return durablefs.Remove(path)
		},
	}
	if _, err := journal.backup(context.Background(), destination, options); err == nil ||
		!strings.Contains(err.Error(), "injected manifest rollback failure") {
		t.Fatalf("Backup() error = %v", err)
	}
	entries, err := os.ReadDir(destination)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("backup entries = %v, want a completed pair", backupEntryNames(entries))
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
		t.Fatalf("retained backup pair is invalid: %v", err)
	}
}

func TestVerifyExecutorBackupRejectsTampering(t *testing.T) {
	t.Run("database", func(t *testing.T) {
		artifact := createExecutorBackup(t)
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
			t.Fatalf("VerifyBackup() error = %v", err)
		}
	})

	t.Run("unknown manifest field", func(t *testing.T) {
		artifact := createExecutorBackup(t)
		payload, err := os.ReadFile(artifact.ManifestPath)
		if err != nil {
			t.Fatal(err)
		}
		payload = bytes.Replace(payload, []byte("\n}\n"), []byte(",\n  \"unknown\": true\n}\n"), 1)
		if err := os.WriteFile(artifact.ManifestPath, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); !errors.Is(err, ErrInvalidBackup) {
			t.Fatalf("VerifyBackup() error = %v", err)
		}
	})

	t.Run("path traversal", func(t *testing.T) {
		artifact := createExecutorBackup(t)
		manifest := artifact.Manifest
		manifest.DatabaseFile = "../executor.db"
		writeExecutorBackupManifestForTest(t, artifact.ManifestPath, manifest)
		if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); !errors.Is(err, ErrInvalidBackup) {
			t.Fatalf("VerifyBackup() error = %v", err)
		}
	})

	t.Run("executor identity", func(t *testing.T) {
		artifact := createExecutorBackup(t)
		manifest := artifact.Manifest
		manifest.ExecutorID = "executor-2"
		writeExecutorBackupManifestForTest(t, artifact.ManifestPath, manifest)
		if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); !errors.Is(err, ErrInvalidBackup) {
			t.Fatalf("VerifyBackup() error = %v", err)
		}
	})
}

func TestVerifyExecutorBackupValidatesInputsAndManifest(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name string
		ctx  context.Context
		path string
		want string
	}{
		{name: "nil context", path: "/backup.json", want: "context is required"},
		{name: "canceled context", ctx: canceled, path: "/backup.json", want: context.Canceled.Error()},
		{name: "empty path", ctx: context.Background(), want: "path is required"},
		{name: "relative path", ctx: context.Background(), path: "backup.json", want: "must be absolute"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := VerifyBackup(test.ctx, test.path); err == nil ||
				!strings.Contains(err.Error(), test.want) {
				t.Fatalf("VerifyBackup() error = %v, want %q", err, test.want)
			}
		})
	}

	valid := BackupManifest{
		Schema:        BackupManifestSchema,
		DatabaseFile:  "executor.db",
		JournalID:     "000102030405060708090a0b0c0d0e0f",
		ExecutorID:    "executor-1",
		SchemaVersion: currentSchema,
		ExecutorBuild: testExecutorBuild,
		SQLiteVersion: "3.53.4",
		CreatedAt:     testExecutorBackupTime.Format(time.RFC3339Nano),
		SizeBytes:     4096,
		SHA256:        "sha256:" + strings.Repeat("a", 64),
		Integrity:     "ok",
	}
	if err := validateBackupManifest(valid); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	mutations := []struct {
		name   string
		change func(*BackupManifest)
	}{
		{name: "schema", change: func(value *BackupManifest) { value.Schema = "v2" }},
		{name: "database file", change: func(value *BackupManifest) { value.DatabaseFile = "../state.db" }},
		{name: "journal id", change: func(value *BackupManifest) { value.JournalID = "invalid" }},
		{name: "executor id", change: func(value *BackupManifest) { value.ExecutorID = " invalid" }},
		{name: "schema version", change: func(value *BackupManifest) { value.SchemaVersion++ }},
		{name: "build", change: func(value *BackupManifest) { value.ExecutorBuild = "dev" }},
		{name: "sqlite version", change: func(value *BackupManifest) { value.SQLiteVersion = "" }},
		{name: "created at", change: func(value *BackupManifest) { value.CreatedAt = "yesterday" }},
		{name: "size", change: func(value *BackupManifest) { value.SizeBytes = 0 }},
		{name: "digest", change: func(value *BackupManifest) { value.SHA256 = strings.Repeat("a", 64) }},
		{name: "integrity", change: func(value *BackupManifest) { value.Integrity = "unknown" }},
	}
	for _, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			candidate := valid
			mutation.change(&candidate)
			if err := validateBackupManifest(candidate); !errors.Is(err, ErrInvalidBackup) {
				t.Fatalf("validateBackupManifest() error = %v", err)
			}
		})
	}
}

func TestVerifyExecutorBackupRejectsUnsafeFilesystemArtifacts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission checks are not applicable")
	}
	t.Run("manifest permissions", func(t *testing.T) {
		artifact := createExecutorBackup(t)
		if err := os.Chmod(artifact.ManifestPath, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err == nil ||
			!strings.Contains(err.Error(), "permissions") {
			t.Fatalf("VerifyBackup() error = %v", err)
		}
	})
	t.Run("directory permissions", func(t *testing.T) {
		artifact := createExecutorBackup(t)
		if err := os.Chmod(filepath.Dir(artifact.ManifestPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err == nil ||
			!strings.Contains(err.Error(), "permissions") {
			t.Fatalf("VerifyBackup() error = %v", err)
		}
	})
	t.Run("oversized manifest", func(t *testing.T) {
		artifact := createExecutorBackup(t)
		if err := os.WriteFile(
			artifact.ManifestPath,
			bytes.Repeat([]byte{'x'}, maxBackupManifestSize+1),
			0o600,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err == nil ||
			!strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("VerifyBackup() error = %v", err)
		}
	})
}

func TestBackupContextReaderStopsAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reader := backupContextReader{ctx: ctx, reader: strings.NewReader("content")}
	if _, err := reader.Read(make([]byte, 8)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Read() error = %v", err)
	}
}

func deterministicExecutorBackupOptions() backupOptions {
	return backupOptions{
		now:           func() time.Time { return testExecutorBackupTime },
		random:        bytes.NewReader([]byte{0x20, 0x21, 0x22, 0x23, 0x24, 0x25, 0x26, 0x27}),
		executorBuild: testExecutorBuild,
	}
}

func failingExecutorBackupOperations(failLink, failSync int) backupFileOperations {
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
	}
}

func createExecutorBackup(t *testing.T) BackupArtifact {
	t.Helper()
	_, _, snapshot := controllerAssignmentFixture(t)
	parent := t.TempDir()
	journal := openFixtureJournal(t, filepath.Join(parent, "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	artifact, err := journal.backup(
		context.Background(), filepath.Join(parent, "backups"), deterministicExecutorBackupOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	return artifact
}

func writeExecutorBackupManifestForTest(t *testing.T, path string, manifest BackupManifest) {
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

func backupEntryNames(entries []os.DirEntry) []string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

type executorBackupErrorReader struct{}

func (executorBackupErrorReader) Read([]byte) (int, error) {
	return 0, io.ErrUnexpectedEOF
}
