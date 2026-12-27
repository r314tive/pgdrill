package controllerstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/durablefs"
)

const restoreTestTable = "controller_restore_test"

const (
	restoreCrashBeforeMarker   = "before-marker"
	restoreCrashAfterReplace   = "after-replace"
	restoreCrashDuringRollback = "during-rollback"
)

type restoreFixture struct {
	parent      string
	state       string
	source      BackupArtifact
	rollbackDir string
}

func TestRestoreReplacesStateAndPreservesRollbackPoint(t *testing.T) {
	fixture := newRestoreFixture(t)
	result, err := restore(
		context.Background(),
		fixture.state,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
		deterministicRestoreOptions(),
	)
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	if result.DatabaseID != fixture.source.Manifest.DatabaseID {
		t.Errorf("DatabaseID = %q, want %q", result.DatabaseID, fixture.source.Manifest.DatabaseID)
	}
	if result.Reconciliation.Generation != 1 || result.Reconciliation.CompletedAt != nil ||
		len(result.Reconciliation.Requirements) != len(reconciliationRequirements) {
		t.Fatalf("Reconciliation = %+v, want pending generation 1", result.Reconciliation)
	}
	if _, err := VerifyBackup(context.Background(), result.Rollback.ManifestPath); err != nil {
		t.Fatalf("rollback backup is invalid: %v", err)
	}
	assertRestoreValue(t, fixture.state, "backup")
	assertNoRestoreMarker(t, fixture.state)
	assertNoRestoreTemporary(t, fixture.state)
	restored, err := open(context.Background(), fixture.state, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restored.ClaimNextAttempt(
		context.Background(),
		claimRequestForTest(t, restored, testClaimA, "executor-a", time.Minute),
	); !errors.Is(err, ErrAssignmentBlocked) {
		t.Fatalf("ClaimNextAttempt() error = %v, want ErrAssignmentBlocked", err)
	}
	if err := restored.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := restore(
		context.Background(),
		fixture.state,
		result.Rollback.ManifestPath,
		filepath.Join(fixture.parent, "second-rollback"),
		deterministicRestoreOptions(),
	); err != nil {
		t.Fatalf("restore explicit rollback point: %v", err)
	}
	assertRestoreValue(t, fixture.state, "current")
}

func TestRestorePublicEntryPoint(t *testing.T) {
	fixture := newRestoreFixture(t)
	result, err := Restore(
		context.Background(),
		fixture.state,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
	)
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	if result.DatabaseID != fixture.source.Manifest.DatabaseID {
		t.Fatalf("DatabaseID = %q, want %q", result.DatabaseID, fixture.source.Manifest.DatabaseID)
	}
	assertRestoreValue(t, fixture.state, "backup")
}

func TestRestoreRejectsWrongDatabaseWithoutMutation(t *testing.T) {
	fixture := newRestoreFixture(t)
	otherRoot := filepath.Join(fixture.parent, "other-state")
	options := deterministicOptions()
	options.random = bytes.NewReader(bytes.Repeat([]byte{0xff}, databaseIdentityLen))
	other, err := open(context.Background(), otherRoot, options)
	if err != nil {
		t.Fatal(err)
	}
	otherBackup, err := other.backup(
		context.Background(),
		filepath.Join(fixture.parent, "other-backups"),
		deterministicBackupOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}

	rollbackDir := filepath.Join(fixture.parent, "wrong-database-rollback")
	if _, err := restore(
		context.Background(),
		fixture.state,
		otherBackup.ManifestPath,
		rollbackDir,
		deterministicRestoreOptions(),
	); !errors.Is(err, ErrInvalidBackup) {
		t.Fatalf("Restore() error = %v, want ErrInvalidBackup", err)
	}
	assertRestoreValue(t, fixture.state, "current")
	assertNoRestoreMarker(t, fixture.state)
	assertNoReconciliationGate(t, fixture.state)
	assertNoRestoreTemporary(t, fixture.state)
	if _, err := os.Lstat(rollbackDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wrong-database restore created rollback directory: %v", err)
	}
}

func TestRestoreRequiresExclusiveOfflineOwnership(t *testing.T) {
	fixture := newRestoreFixture(t)
	store, err := open(context.Background(), fixture.state, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := restore(
		ctx,
		fixture.state,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
		deterministicRestoreOptions(),
	); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Restore() error = %v, want context deadline", err)
	}
}

func TestRestoreReplaceFailureKeepsCurrentState(t *testing.T) {
	fixture := newRestoreFixture(t)
	options := deterministicRestoreOptions()
	options.files.replace = func(string, string) error {
		return errors.New("injected replace failure")
	}
	result, err := restore(
		context.Background(),
		fixture.state,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
		options,
	)
	if err == nil || !strings.Contains(err.Error(), "injected replace failure") {
		t.Fatalf("Restore() error = %v, want injected failure", err)
	}
	if _, err := VerifyBackup(context.Background(), result.Rollback.ManifestPath); err != nil {
		t.Fatalf("rollback backup is invalid: %v", err)
	}
	assertRestoreValue(t, fixture.state, "current")
	assertNoRestoreMarker(t, fixture.state)
}

func TestRestoreRollsBackWhenReplaceReportsFailureAfterMutation(t *testing.T) {
	fixture := newRestoreFixture(t)
	options := deterministicRestoreOptions()
	replaceCalls := 0
	options.files.replace = func(source, target string) error {
		replaceCalls++
		if err := replaceDatabaseFile(source, target); err != nil {
			return err
		}
		if replaceCalls == 1 {
			return errors.New("injected uncertain replace failure")
		}
		return nil
	}
	result, err := restore(
		context.Background(),
		fixture.state,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
		options,
	)
	if err == nil || !strings.Contains(err.Error(), "injected uncertain replace failure") {
		t.Fatalf("Restore() error = %v, want uncertain replace failure", err)
	}
	if _, err := VerifyBackup(context.Background(), result.Rollback.ManifestPath); err != nil {
		t.Fatalf("rollback backup is invalid: %v", err)
	}
	assertRestoreValue(t, fixture.state, "current")
	assertNoRestoreMarker(t, fixture.state)
}

func TestRestoreRollsBackAfterPostReplaceFailure(t *testing.T) {
	fixture := newRestoreFixture(t)
	options := deterministicRestoreOptions()
	syncCalls := 0
	options.files.syncRename = func(source, target string) error {
		syncCalls++
		if syncCalls == 1 {
			return errors.New("injected source sync failure")
		}
		return durablefs.SyncRename(source, target)
	}
	result, err := restore(
		context.Background(),
		fixture.state,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
		options,
	)
	if err == nil || !strings.Contains(err.Error(), "injected source sync failure") {
		t.Fatalf("Restore() error = %v, want source sync failure", err)
	}
	if _, err := VerifyBackup(context.Background(), result.Rollback.ManifestPath); err != nil {
		t.Fatalf("rollback backup is invalid: %v", err)
	}
	assertRestoreValue(t, fixture.state, "current")
	assertNoRestoreMarker(t, fixture.state)
}

func TestRestoreLeavesBarrierWhenAutomaticRollbackIsUncertain(t *testing.T) {
	fixture := newRestoreFixture(t)
	options := deterministicRestoreOptions()
	options.files.syncRename = func(string, string) error {
		return errors.New("injected sync failure")
	}
	_, err := restore(
		context.Background(),
		fixture.state,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
		options,
	)
	if !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Restore() error = %v, want ErrRestorePending", err)
	}
	if _, err := open(context.Background(), fixture.state, deterministicOptions()); !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Open() error = %v, want ErrRestorePending", err)
	}
	if err := RecoverRestore(context.Background(), fixture.state, RestoreRollback); err != nil {
		t.Fatalf("RecoverRestore(rollback) error = %v", err)
	}
	assertRestoreValue(t, fixture.state, "current")
	assertNoRestoreMarker(t, fixture.state)
}

func TestRestoreRecoversAfterProcessExitFollowingReplacement(t *testing.T) {
	fixture := newRestoreFixture(t)
	runRestoreCrashProcess(t, fixture, restoreCrashAfterReplace, 77)

	if _, err := open(context.Background(), fixture.state, deterministicOptions()); !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Open() error = %v, want ErrRestorePending", err)
	}
	if err := RecoverRestore(context.Background(), fixture.state, RestoreCommit); err != nil {
		t.Fatalf("RecoverRestore(commit) error = %v", err)
	}
	assertRestoreValue(t, fixture.state, "backup")
	assertNoRestoreMarker(t, fixture.state)
	assertNoRestoreTemporary(t, fixture.state)
}

func TestRestoreCleansMarkerTemporaryAfterProcessExitBeforeMutation(t *testing.T) {
	fixture := newRestoreFixture(t)
	runRestoreCrashProcess(t, fixture, restoreCrashBeforeMarker, 76)
	assertRestoreMarkerTemporaryCount(t, fixture.state, 1)

	assertRestoreValue(t, fixture.state, "current")
	if _, err := Restore(
		context.Background(),
		fixture.state,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
	); err != nil {
		t.Fatalf("Restore() after interrupted marker publication error = %v", err)
	}
	assertRestoreValue(t, fixture.state, "backup")
	assertRestoreMarkerTemporaryCount(t, fixture.state, 0)
}

func TestRestoreRecoversAfterProcessExitDuringAutomaticRollback(t *testing.T) {
	fixture := newRestoreFixture(t)
	runRestoreCrashProcess(t, fixture, restoreCrashDuringRollback, 78)
	assertRestoreTemporaryCount(t, fixture.state, 1)

	if _, err := open(context.Background(), fixture.state, deterministicOptions()); !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Open() error = %v, want ErrRestorePending", err)
	}
	if err := RecoverRestore(context.Background(), fixture.state, RestoreRollback); err != nil {
		t.Fatalf("RecoverRestore(rollback) error = %v", err)
	}
	assertRestoreValue(t, fixture.state, "current")
	assertNoRestoreMarker(t, fixture.state)
	assertNoRestoreTemporary(t, fixture.state)
	assertNoReconciliationGate(t, fixture.state)
}

func TestRestoreCrashProcess(t *testing.T) {
	mode := os.Getenv("PGDRILL_TEST_RESTORE_CRASH")
	if mode == "" {
		return
	}
	options := deterministicRestoreOptions()
	switch mode {
	case restoreCrashBeforeMarker:
		options.files.link = func(string, string) error {
			os.Exit(76)
			return nil
		}
	case restoreCrashAfterReplace:
		options.files.syncRename = func(string, string) error {
			os.Exit(77)
			return nil
		}
	case restoreCrashDuringRollback:
		replaceCalls := 0
		options.files.replace = func(source, target string) error {
			replaceCalls++
			if replaceCalls == 2 {
				os.Exit(78)
			}
			return replaceDatabaseFile(source, target)
		}
		options.files.syncRename = func(string, string) error {
			return errors.New("trigger automatic rollback")
		}
	default:
		t.Fatalf("unknown restore crash mode %q", mode)
	}
	_, err := restore(
		context.Background(),
		os.Getenv("PGDRILL_TEST_RESTORE_STATE"),
		os.Getenv("PGDRILL_TEST_RESTORE_SOURCE"),
		os.Getenv("PGDRILL_TEST_RESTORE_ROLLBACK"),
		options,
	)
	t.Fatalf("restore returned instead of terminating the process: %v", err)
}

func TestRecoverRestoreCommitsAlreadyReplacedState(t *testing.T) {
	fixture := newRestoreFixture(t)
	options := deterministicRestoreOptions()
	defaultRemove := durablefs.Remove
	options.files.remove = func(path string) error {
		if filepath.Base(path) == restoreMarkerFileName {
			return errors.New("injected marker removal failure")
		}
		return defaultRemove(path)
	}
	_, err := restore(
		context.Background(),
		fixture.state,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
		options,
	)
	if !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Restore() error = %v, want ErrRestorePending", err)
	}
	if err := RecoverRestore(context.Background(), fixture.state, RestoreCommit); err != nil {
		t.Fatalf("RecoverRestore(commit) error = %v", err)
	}
	assertRestoreValue(t, fixture.state, "backup")
	assertNoRestoreMarker(t, fixture.state)
}

func TestRecoverRestoreCommitsWithoutOriginalSourceAfterReplacement(t *testing.T) {
	fixture := newRestoreFixture(t)
	options := deterministicRestoreOptions()
	options.files.remove = func(path string) error {
		if filepath.Base(path) == restoreMarkerFileName {
			return errors.New("injected marker removal failure")
		}
		return durablefs.Remove(path)
	}
	_, err := restore(
		context.Background(),
		fixture.state,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
		options,
	)
	if !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Restore() error = %v, want ErrRestorePending", err)
	}
	if err := durablefs.RemoveAll(filepath.Dir(fixture.source.ManifestPath)); err != nil {
		t.Fatal(err)
	}
	if err := durablefs.RemoveAll(fixture.rollbackDir); err != nil {
		t.Fatal(err)
	}

	if err := RecoverRestore(context.Background(), fixture.state, RestoreCommit); err != nil {
		t.Fatalf("RecoverRestore(commit) error = %v", err)
	}
	assertRestoreValue(t, fixture.state, "backup")
	assertNoRestoreMarker(t, fixture.state)
}

func TestRecoverRestorePreservesPreparedStateErrorWhenSourceIsUnavailable(t *testing.T) {
	fixture := newRestoreFixture(t)
	options := deterministicRestoreOptions()
	options.files.remove = func(path string) error {
		if filepath.Base(path) == restoreMarkerFileName {
			return errors.New("injected marker removal failure")
		}
		return durablefs.Remove(path)
	}
	_, err := restore(
		context.Background(), fixture.state, fixture.source.ManifestPath, fixture.rollbackDir, options,
	)
	if !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Restore() error = %v, want ErrRestorePending", err)
	}
	mutateDatabase(t, filepath.Join(fixture.state, databaseFileName), `
DELETE FROM controller_reconciliation_requirements
WHERE requirement = 'owned_resources'
`)
	if err := durablefs.RemoveAll(filepath.Dir(fixture.source.ManifestPath)); err != nil {
		t.Fatal(err)
	}

	err = RecoverRestore(context.Background(), fixture.state, RestoreCommit)
	if !errors.Is(err, ErrReconciliationCorrupt) || !errors.Is(err, ErrRestorePending) {
		t.Fatalf("RecoverRestore(commit) error = %v, want corrupt prepared state and pending restore", err)
	}
}

func TestRecoverRestoreReappliesSourceWhenCurrentDatabaseIsMissing(t *testing.T) {
	fixture := newRestoreFixture(t)
	options := deterministicRestoreOptions()
	options.files.remove = func(path string) error {
		if filepath.Base(path) == restoreMarkerFileName {
			return errors.New("injected marker removal failure")
		}
		return durablefs.Remove(path)
	}
	_, err := restore(
		context.Background(),
		fixture.state,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
		options,
	)
	if !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Restore() error = %v, want ErrRestorePending", err)
	}
	if err := durablefs.Remove(filepath.Join(fixture.state, databaseFileName)); err != nil {
		t.Fatal(err)
	}

	if err := RecoverRestore(context.Background(), fixture.state, RestoreCommit); err != nil {
		t.Fatalf("RecoverRestore(commit) error = %v", err)
	}
	assertRestoreValue(t, fixture.state, "backup")
	assertNoRestoreMarker(t, fixture.state)
}

func TestRecoverRestoreRollsBackBeforeReplacement(t *testing.T) {
	fixture := newRestoreFixture(t)
	options := deterministicRestoreOptions()
	options.files.replace = func(string, string) error {
		return errors.New("injected replace failure")
	}
	options.files.remove = func(path string) error {
		if filepath.Base(path) == restoreMarkerFileName {
			return errors.New("injected marker removal failure")
		}
		return durablefs.Remove(path)
	}
	_, err := restore(
		context.Background(),
		fixture.state,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
		options,
	)
	if !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Restore() error = %v, want ErrRestorePending", err)
	}
	if err := RecoverRestore(context.Background(), fixture.state, RestoreRollback); err != nil {
		t.Fatalf("RecoverRestore(rollback) error = %v", err)
	}
	assertRestoreValue(t, fixture.state, "current")
	assertNoReconciliationGate(t, fixture.state)
}

func TestRestoreDetectsSourceChangeAfterMarkerPublication(t *testing.T) {
	fixture := newRestoreFixture(t)
	options := deterministicRestoreOptions()
	options.files.link = func(source, target string) error {
		if err := os.Link(source, target); err != nil {
			return err
		}
		if filepath.Base(target) == restoreMarkerFileName {
			file, err := os.OpenFile(fixture.source.DatabasePath, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			if _, err := file.Write([]byte("changed")); err != nil {
				_ = file.Close()
				return err
			}
			return file.Close()
		}
		return nil
	}
	_, err := restore(
		context.Background(),
		fixture.state,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
		options,
	)
	if !errors.Is(err, ErrInvalidBackup) {
		t.Fatalf("Restore() error = %v, want ErrInvalidBackup", err)
	}
	assertRestoreValue(t, fixture.state, "current")
	assertNoRestoreMarker(t, fixture.state)
}

func TestRestoreRejectsArtifactsInsideStateDirectory(t *testing.T) {
	fixture := newRestoreFixture(t)
	inside := filepath.Join(fixture.state, "restore-source")
	if err := os.Mkdir(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	insideDatabase := filepath.Join(inside, filepath.Base(fixture.source.DatabasePath))
	insideManifest := filepath.Join(inside, filepath.Base(fixture.source.ManifestPath))
	copyTestFile(t, fixture.source.DatabasePath, insideDatabase)
	copyTestFile(t, fixture.source.ManifestPath, insideManifest)

	if _, err := restore(
		context.Background(),
		fixture.state,
		insideManifest,
		fixture.rollbackDir,
		deterministicRestoreOptions(),
	); err == nil || !strings.Contains(err.Error(), "outside the controller state directory") {
		t.Fatalf("Restore() error = %v, want state-directory rejection", err)
	}
	assertRestoreValue(t, fixture.state, "current")
	assertNoRestoreMarker(t, fixture.state)
}

func TestCopyVerifiedRestoreDatabaseRemovesInvalidSnapshot(t *testing.T) {
	root := t.TempDir()
	data := []byte("not a sqlite database")
	source := filepath.Join(root, "source.db")
	if err := os.WriteFile(source, data, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	manifest := BackupManifest{
		DatabaseFile:  filepath.Base(source),
		DatabaseID:    strings.Repeat("a", databaseIdentityLen*2),
		SchemaVersion: currentSchema,
		SizeBytes:     int64(len(data)),
		SHA256:        "sha256:" + hex.EncodeToString(digest[:]),
	}
	destination := filepath.Join(root, "destination.db")
	if err := copyVerifiedRestoreDatabase(
		context.Background(),
		filepath.Join(root, "source.manifest.json"),
		manifest,
		destination,
	); err == nil {
		t.Fatal("copyVerifiedRestoreDatabase() accepted an invalid SQLite snapshot")
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid restore temporary file remains: %v", err)
	}
}

func TestRestoreValidatesInputs(t *testing.T) {
	fixture := newRestoreFixture(t)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, test := range []struct {
		name    string
		ctx     context.Context
		state   string
		options restoreOptions
		want    string
	}{
		{name: "nil context", state: fixture.state, options: deterministicRestoreOptions(), want: "context is required"},
		{name: "canceled context", ctx: canceled, state: fixture.state, options: deterministicRestoreOptions(), want: context.Canceled.Error()},
		{name: "relative state", ctx: context.Background(), state: "state", options: deterministicRestoreOptions(), want: "must be absolute"},
		{name: "missing clock", ctx: context.Background(), state: fixture.state, options: restoreOptions{random: bytes.NewReader(make([]byte, 64)), controllerBuild: testBuildIdentity}, want: "clock is required"},
		{name: "missing random", ctx: context.Background(), state: fixture.state, options: restoreOptions{now: func() time.Time { return testTime }, controllerBuild: testBuildIdentity}, want: "random source is required"},
		{name: "invalid build", ctx: context.Background(), state: fixture.state, options: restoreOptions{now: func() time.Time { return testTime }, random: bytes.NewReader(make([]byte, 64)), controllerBuild: "dev"}, want: "build identity"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := restore(
				test.ctx,
				test.state,
				fixture.source.ManifestPath,
				fixture.rollbackDir,
				test.options,
			); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Restore() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestRecoverRestoreValidatesDecisionAndMarker(t *testing.T) {
	fixture := newRestoreFixture(t)
	if err := RecoverRestore(context.Background(), fixture.state, "later"); err == nil || !strings.Contains(err.Error(), "decision") {
		t.Fatalf("RecoverRestore() error = %v, want decision error", err)
	}
	if err := RecoverRestore(context.Background(), fixture.state, RestoreCommit); !errors.Is(err, ErrInvalidRestoreMarker) {
		t.Fatalf("RecoverRestore() error = %v, want ErrInvalidRestoreMarker", err)
	} else if errors.Is(err, ErrRestorePending) {
		t.Fatalf("RecoverRestore() error = %v, did not expect ErrRestorePending without a marker", err)
	}
}

func TestOpenFailsClosedForMalformedRestoreMarker(t *testing.T) {
	fixture := newRestoreFixture(t)
	if err := os.WriteFile(restoreMarkerPath(fixture.state), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := open(context.Background(), fixture.state, deterministicOptions()); !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Open() error = %v, want ErrRestorePending", err)
	}
	if err := RecoverRestore(context.Background(), fixture.state, RestoreCommit); !errors.Is(err, ErrInvalidRestoreMarker) || !errors.Is(err, ErrRestorePending) {
		t.Fatalf("RecoverRestore() error = %v, want invalid and pending restore errors", err)
	}
}

func newRestoreFixture(t *testing.T) restoreFixture {
	t.Helper()
	parent := t.TempDir()
	state := filepath.Join(parent, "state")
	store, err := open(context.Background(), state, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.database.ExecContext(context.Background(), `
CREATE TABLE controller_restore_test (value TEXT NOT NULL) STRICT;
INSERT INTO controller_restore_test (value) VALUES ('backup');
`); err != nil {
		t.Fatal(err)
	}
	source, err := store.backup(
		context.Background(),
		filepath.Join(parent, "source"),
		deterministicBackupOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.database.ExecContext(
		context.Background(),
		`UPDATE controller_restore_test SET value = 'current'`,
	); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return restoreFixture{
		parent:      parent,
		state:       state,
		source:      source,
		rollbackDir: filepath.Join(parent, "rollback"),
	}
}

func deterministicRestoreOptions() restoreOptions {
	return restoreOptions{
		now:             func() time.Time { return testTime.Add(4 * time.Hour) },
		random:          bytes.NewReader(bytes.Repeat([]byte{0x51}, 128)),
		controllerBuild: testBuildIdentity,
	}
}

func assertRestoreValue(t *testing.T, state, want string) {
	t.Helper()
	store, err := open(context.Background(), state, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck
	var got string
	if err := store.database.QueryRowContext(
		context.Background(),
		`SELECT value FROM `+restoreTestTable,
	).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("restored value = %q, want %q", got, want)
	}
}

func assertNoReconciliationGate(t *testing.T, state string) {
	t.Helper()
	store, err := open(context.Background(), state, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck
	gate, found, err := store.CurrentReconciliationGate(context.Background())
	if err != nil || found {
		t.Fatalf("CurrentReconciliationGate() = %+v, found=%v, err=%v", gate, found, err)
	}
}

func assertNoRestoreMarker(t *testing.T, state string) {
	t.Helper()
	if _, err := os.Lstat(restoreMarkerPath(state)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restore marker remains: %v", err)
	}
}

func assertNoRestoreTemporary(t *testing.T, state string) {
	t.Helper()
	assertRestoreTemporaryCount(t, state, 0)
}

func assertRestoreTemporaryCount(t *testing.T, state string, want int) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(state, ".controller.restore-*.db.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != want {
		t.Fatalf("restore temporary file count = %d, want %d: %v", len(matches), want, matches)
	}
}

func assertRestoreMarkerTemporaryCount(t *testing.T, state string, want int) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(state, restoreMarkerFileName+".tmp-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != want {
		t.Fatalf("restore marker temporary count = %d, want %d: %v", len(matches), want, matches)
	}
}

func copyTestFile(t *testing.T, source, destination string) {
	t.Helper()
	payload, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, payload, 0o600); err != nil {
		t.Fatal(err)
	}
}

func runRestoreCrashProcess(t *testing.T, fixture restoreFixture, mode string, wantExit int) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(executable, "-test.run=^TestRestoreCrashProcess$")
	command.Env = append(
		os.Environ(),
		"PGDRILL_TEST_RESTORE_CRASH="+mode,
		"PGDRILL_TEST_RESTORE_STATE="+fixture.state,
		"PGDRILL_TEST_RESTORE_SOURCE="+fixture.source.ManifestPath,
		"PGDRILL_TEST_RESTORE_ROLLBACK="+fixture.rollbackDir,
	)
	err = command.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != wantExit {
		t.Fatalf("restore crash process error = %v, want exit code %d", err, wantExit)
	}
}

func TestRestoreIdentityGenerationFailureLeavesStateUntouched(t *testing.T) {
	fixture := newRestoreFixture(t)
	options := deterministicRestoreOptions()
	options.random = io.MultiReader(bytes.NewReader(make([]byte, 8)), errorReader{})
	result, err := restore(
		context.Background(),
		fixture.state,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
		options,
	)
	if err == nil || !strings.Contains(err.Error(), "restore identity") {
		t.Fatalf("Restore() error = %v, want identity generation failure", err)
	}
	if _, err := VerifyBackup(context.Background(), result.Rollback.ManifestPath); err != nil {
		t.Fatalf("rollback backup is invalid: %v", err)
	}
	assertRestoreValue(t, fixture.state, "current")
	assertNoRestoreMarker(t, fixture.state)
}
