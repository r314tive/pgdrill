package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/durablefs"
)

const (
	executorRestoreCrashEnvironment  = "PGDRILL_EXECUTOR_RESTORE_CRASH"
	executorRestoreCrashBeforeMarker = "before-marker"
	executorRestoreCrashAfterReplace = "after-replace"
	executorRestoreCrashRollback     = "during-rollback"
)

var testExecutorRestoreTime = time.Date(2026, 8, 29, 4, 5, 6, 7, time.UTC)

type executorRestoreFixture struct {
	parent      string
	state       string
	config      Config
	claimID     string
	source      BackupArtifact
	rollbackDir string
}

func TestExecutorRestoreReplacesStateAndPreservesRollbackPoint(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	result, err := restore(
		context.Background(),
		fixture.state,
		fixture.config,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
		deterministicExecutorRestoreOptions(),
	)
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	if result.JournalID != fixture.source.Manifest.JournalID ||
		result.ExecutorID != fixture.config.ExecutorID ||
		result.SourceManifest != fixture.source.Manifest {
		t.Fatalf("Restore() result = %+v", result)
	}
	if _, err := VerifyBackup(context.Background(), result.Rollback.ManifestPath); err != nil {
		t.Fatalf("rollback backup is invalid: %v", err)
	}
	assertExecutorAssignment(t, fixture, false)
	assertNoExecutorRestoreMarker(t, fixture.state)
	assertNoExecutorRestoreTemporary(t, fixture.state)

	if _, err := restore(
		context.Background(),
		fixture.state,
		fixture.config,
		result.Rollback.ManifestPath,
		filepath.Join(fixture.parent, "second-rollback"),
		deterministicExecutorRestoreOptions(),
	); err != nil {
		t.Fatalf("restore explicit rollback point: %v", err)
	}
	assertExecutorAssignment(t, fixture, true)
}

func TestExecutorRestorePreservesNewerClaimSequenceHighWater(t *testing.T) {
	fixture, prior := newExecutorRestoreClaimStreamFixture(t)
	result, err := restore(
		context.Background(),
		fixture.state,
		fixture.config,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
		deterministicExecutorRestoreOptions(),
	)
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	if _, err := VerifyBackup(context.Background(), result.Rollback.ManifestPath); err != nil {
		t.Fatalf("rollback backup is invalid: %v", err)
	}

	journal, err := Open(context.Background(), fixture.state, fixture.config)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	diagnostics, err := journal.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if diagnostics.ClaimStreamID != prior.StreamID ||
		diagnostics.LastClaimSequence != prior.Sequence ||
		diagnostics.PreservedClaimSequence != prior.Sequence ||
		!diagnostics.LastClaimPreparedAt.Equal(prior.PreparedAt) ||
		diagnostics.AssignmentClaimCount != 0 {
		t.Fatalf("restored claim stream diagnostics = %+v, prior claim = %+v", diagnostics, prior)
	}
	next, err := journal.PrepareAssignmentClaim(
		context.Background(), testAssignmentEpochIdentity, 5*time.Minute,
	)
	if err != nil {
		t.Fatal(err)
	}
	if next.Claim.StreamID != prior.StreamID || next.Claim.Sequence != prior.Sequence+1 {
		t.Fatalf("next claim stream position = %s/%d", next.Claim.StreamID, next.Claim.Sequence)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() after first post-restore claim error = %v", err)
	}
	after, err := journal.Diagnostics(context.Background())
	if err != nil || after.LastClaimSequence != prior.Sequence+1 ||
		after.PreservedClaimSequence != prior.Sequence {
		t.Fatalf("post-restore claim diagnostics = %+v, err=%v", after, err)
	}
}

func TestExecutorRestorePreservesHighWaterAcrossRepeatedOlderRestores(t *testing.T) {
	fixture, first := newExecutorRestoreClaimStreamFixture(t)
	if _, err := restore(
		context.Background(), fixture.state, fixture.config,
		fixture.source.ManifestPath, fixture.rollbackDir,
		deterministicExecutorRestoreOptions(),
	); err != nil {
		t.Fatalf("first Restore() error = %v", err)
	}

	journal, err := Open(context.Background(), fixture.state, fixture.config)
	if err != nil {
		t.Fatal(err)
	}
	second, err := journal.PrepareAssignmentClaim(
		context.Background(), testAssignmentEpochIdentity, 5*time.Minute,
	)
	if err != nil {
		_ = journal.Close()
		t.Fatal(err)
	}
	if second.Claim.Sequence != first.Sequence+1 {
		_ = journal.Close()
		t.Fatalf("second claim sequence = %d, want %d", second.Claim.Sequence, first.Sequence+1)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := restore(
		context.Background(), fixture.state, fixture.config,
		fixture.source.ManifestPath, filepath.Join(fixture.parent, "second-rollback"),
		deterministicExecutorRestoreOptions(),
	); err != nil {
		t.Fatalf("second Restore() error = %v", err)
	}
	journal, err = Open(context.Background(), fixture.state, fixture.config)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	diagnostics, err := journal.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if diagnostics.LastClaimSequence != second.Claim.Sequence ||
		diagnostics.PreservedClaimSequence != second.Claim.Sequence ||
		diagnostics.AssignmentClaimCount != 0 {
		t.Fatalf("repeated-restore claim stream diagnostics = %+v", diagnostics)
	}
	third, err := journal.PrepareAssignmentClaim(
		context.Background(), testAssignmentEpochIdentity, 5*time.Minute,
	)
	if err != nil {
		t.Fatal(err)
	}
	if third.Claim.Sequence != second.Claim.Sequence+1 {
		t.Fatalf("third claim sequence = %d, want %d", third.Claim.Sequence, second.Claim.Sequence+1)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() after repeated restore error = %v", err)
	}
}

func TestExecutorRestoreRecoversTransformedTargetWithoutSourceArtifacts(t *testing.T) {
	fixture, prior := newExecutorRestoreClaimStreamFixture(t)
	runExecutorRestoreCrashProcess(t, fixture, executorRestoreCrashAfterReplace, 77)
	if err := durablefs.RemoveAll(filepath.Dir(fixture.source.ManifestPath)); err != nil {
		t.Fatal(err)
	}
	if err := durablefs.RemoveAll(fixture.rollbackDir); err != nil {
		t.Fatal(err)
	}
	if err := RecoverRestore(
		context.Background(), fixture.state, fixture.config, RestoreCommit,
	); err != nil {
		t.Fatalf("RecoverRestore(commit) error = %v", err)
	}
	journal, err := Open(context.Background(), fixture.state, fixture.config)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	diagnostics, err := journal.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if diagnostics.LastClaimSequence != prior.Sequence ||
		diagnostics.PreservedClaimSequence != prior.Sequence ||
		!diagnostics.LastClaimPreparedAt.Equal(prior.PreparedAt) ||
		diagnostics.AssignmentClaimCount != 0 {
		t.Fatalf("recovered transformed target = %+v, prior claim = %+v", diagnostics, prior)
	}
}

func TestExecutorRecoverRestoreRollsBackAlreadyTransformedTarget(t *testing.T) {
	fixture, prior := newExecutorRestoreClaimStreamFixture(t)
	runExecutorRestoreCrashProcess(t, fixture, executorRestoreCrashAfterReplace, 77)

	if err := RecoverRestore(
		context.Background(), fixture.state, fixture.config, RestoreRollback,
	); err != nil {
		t.Fatalf("RecoverRestore(rollback) error = %v", err)
	}
	journal, err := Open(context.Background(), fixture.state, fixture.config)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	pending, found, err := journal.PendingAssignmentClaim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !found || pending != prior {
		t.Fatalf("restored pending claim = %+v, found = %v, want %+v", pending, found, prior)
	}
	diagnostics, err := journal.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if diagnostics.LastClaimSequence != prior.Sequence ||
		diagnostics.PreservedClaimSequence != 0 ||
		diagnostics.AssignmentClaimCount != 1 {
		t.Fatalf("rolled-back claim stream diagnostics = %+v, prior claim = %+v", diagnostics, prior)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() after rollback error = %v", err)
	}
	assertNoExecutorRestoreMarker(t, fixture.state)
}

func TestExecutorRecoverRestoreSupportsLegacyMarker(t *testing.T) {
	parent := t.TempDir()
	state := filepath.Join(parent, "executor")
	metadata := createEmptyExecutorJournalAtSchema(t, state, 5)
	path := filepath.Join(state, journalFileName)
	database, err := openDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	journal := &Journal{
		database:   database,
		root:       state,
		path:       path,
		journalID:  metadata.journalID,
		executorID: metadata.executorID,
	}
	backupOptions := deterministicExecutorBackupOptions()
	backupOptions.expectedSchema = 5
	source, err := journal.backup(
		context.Background(), filepath.Join(parent, "source"), backupOptions,
	)
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	previousSize, previousDigest, err := hashPrivateBackupFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	marker := restoreMarker{
		Schema:            restoreMarkerSchemaV1,
		RestoreID:         "0123456789abcdef",
		JournalID:         metadata.journalID,
		ExecutorID:        metadata.executorID,
		SchemaVersion:     5,
		CreatedAt:         testExecutorRestoreTime.Format(time.RFC3339Nano),
		SourceManifest:    source.ManifestPath,
		SourceSizeBytes:   source.Manifest.SizeBytes,
		SourceSHA256:      source.Manifest.SHA256,
		RollbackManifest:  source.ManifestPath,
		RollbackSizeBytes: source.Manifest.SizeBytes,
		RollbackSHA256:    source.Manifest.SHA256,
		PreviousSizeBytes: previousSize,
		PreviousSHA256:    "sha256:" + previousDigest,
	}
	if err := writeRestoreMarker(state, marker, (restoreFileOperations{}).withDefaults()); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte{0}); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	if err := RecoverRestore(
		context.Background(), state, Config{ExecutorID: metadata.executorID}, RestoreCommit,
	); err != nil {
		t.Fatalf("RecoverRestore(v1 commit) error = %v", err)
	}
	assertNoExecutorRestoreMarker(t, state)
	actualSize, actualDigest, err := hashPrivateBackupFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if actualSize != source.Manifest.SizeBytes || "sha256:"+actualDigest != source.Manifest.SHA256 {
		t.Fatalf("recovered legacy journal digest = %d/sha256:%s", actualSize, actualDigest)
	}
	database, err = openDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	identity, err := readSchemaIdentity(context.Background(), database)
	if err != nil || identity.version != 5 {
		t.Fatalf("recovered legacy journal identity = %+v, err=%v", identity, err)
	}
}

func TestExecutorRestorePublicEntryPoint(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	result, err := Restore(
		context.Background(),
		fixture.state,
		fixture.config,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
	)
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	if result.JournalID != fixture.source.Manifest.JournalID {
		t.Fatalf("JournalID = %q, want %q", result.JournalID, fixture.source.Manifest.JournalID)
	}
	assertExecutorAssignment(t, fixture, false)
}

func TestExecutorRestoreRejectsWrongJournalWithoutMutation(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	otherRoot := filepath.Join(fixture.parent, "other-state")
	other, err := Open(context.Background(), otherRoot, fixture.config)
	if err != nil {
		t.Fatal(err)
	}
	otherBackup, err := other.backup(
		context.Background(),
		filepath.Join(fixture.parent, "other-backups"),
		deterministicExecutorBackupOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}

	rollbackDir := filepath.Join(fixture.parent, "wrong-journal-rollback")
	if _, err := restore(
		context.Background(),
		fixture.state,
		fixture.config,
		otherBackup.ManifestPath,
		rollbackDir,
		deterministicExecutorRestoreOptions(),
	); !errors.Is(err, ErrInvalidBackup) {
		t.Fatalf("Restore() error = %v, want ErrInvalidBackup", err)
	}
	assertExecutorAssignment(t, fixture, true)
	assertNoExecutorRestoreMarker(t, fixture.state)
	if _, err := os.Lstat(rollbackDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wrong-journal restore created rollback directory: %v", err)
	}
}

func TestExecutorRestoreRejectsWrongConfiguredExecutor(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	if _, err := restore(
		context.Background(),
		fixture.state,
		Config{ExecutorID: "executor-2"},
		fixture.source.ManifestPath,
		fixture.rollbackDir,
		deterministicExecutorRestoreOptions(),
	); !errors.Is(err, ErrWrongJournal) {
		t.Fatalf("Restore() error = %v, want ErrWrongJournal", err)
	}
	assertExecutorAssignment(t, fixture, true)
}

func TestExecutorRestoreRequiresExclusiveOfflineOwnership(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	journal, err := Open(context.Background(), fixture.state, fixture.config)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := Restore(
		ctx,
		fixture.state,
		fixture.config,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
	); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Restore() error = %v, want context deadline", err)
	}
}

func TestExecutorRestoreReplaceFailureKeepsCurrentState(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	options := deterministicExecutorRestoreOptions()
	options.files.replace = func(string, string) error {
		return errors.New("injected replace failure")
	}
	result, err := restore(
		context.Background(),
		fixture.state,
		fixture.config,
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
	assertExecutorAssignment(t, fixture, true)
	assertNoExecutorRestoreMarker(t, fixture.state)
}

func TestExecutorRestoreRollsBackWhenReplaceReportsFailureAfterMutation(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	options := deterministicExecutorRestoreOptions()
	replaceCalls := 0
	options.files.replace = func(source, target string) error {
		replaceCalls++
		if err := replaceJournalFile(source, target); err != nil {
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
		fixture.config,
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
	assertExecutorAssignment(t, fixture, true)
	assertNoExecutorRestoreMarker(t, fixture.state)
}

func TestExecutorRestoreLeavesBarrierWhenAutomaticRollbackIsUncertain(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	options := deterministicExecutorRestoreOptions()
	options.files.syncRename = func(string, string) error {
		return errors.New("injected sync failure")
	}
	_, err := restore(
		context.Background(),
		fixture.state,
		fixture.config,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
		options,
	)
	if !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Restore() error = %v, want ErrRestorePending", err)
	}
	if _, err := Open(context.Background(), fixture.state, fixture.config); !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Open() error = %v, want ErrRestorePending", err)
	}
	if err := RecoverRestore(
		context.Background(), fixture.state, fixture.config, RestoreRollback,
	); err != nil {
		t.Fatalf("RecoverRestore(rollback) error = %v", err)
	}
	assertExecutorAssignment(t, fixture, true)
	assertNoExecutorRestoreMarker(t, fixture.state)
}

func TestExecutorRestoreRecoversAfterProcessExitFollowingReplacement(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	runExecutorRestoreCrashProcess(t, fixture, executorRestoreCrashAfterReplace, 77)

	if _, err := Open(context.Background(), fixture.state, fixture.config); !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Open() error = %v, want ErrRestorePending", err)
	}
	if err := RecoverRestore(
		context.Background(), fixture.state, fixture.config, RestoreCommit,
	); err != nil {
		t.Fatalf("RecoverRestore(commit) error = %v", err)
	}
	assertExecutorAssignment(t, fixture, false)
	assertNoExecutorRestoreMarker(t, fixture.state)
	assertNoExecutorRestoreTemporary(t, fixture.state)
}

func TestExecutorRestoreCleansMarkerTemporaryAfterProcessExitBeforeMutation(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	runExecutorRestoreCrashProcess(t, fixture, executorRestoreCrashBeforeMarker, 76)
	assertExecutorRestoreTemporaryCount(t, fixture.state, 1)
	assertExecutorAssignment(t, fixture, true)

	if _, err := Restore(
		context.Background(),
		fixture.state,
		fixture.config,
		fixture.source.ManifestPath,
		fixture.rollbackDir,
	); err != nil {
		t.Fatalf("Restore() after interrupted marker publication error = %v", err)
	}
	assertExecutorAssignment(t, fixture, false)
	assertNoExecutorRestoreTemporary(t, fixture.state)
}

func TestExecutorRestoreRecoversAfterProcessExitDuringRollback(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	runExecutorRestoreCrashProcess(t, fixture, executorRestoreCrashRollback, 78)

	if _, err := Open(context.Background(), fixture.state, fixture.config); !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Open() error = %v, want ErrRestorePending", err)
	}
	if err := RecoverRestore(
		context.Background(), fixture.state, fixture.config, RestoreRollback,
	); err != nil {
		t.Fatalf("RecoverRestore(rollback) error = %v", err)
	}
	assertExecutorAssignment(t, fixture, true)
	assertNoExecutorRestoreMarker(t, fixture.state)
	assertNoExecutorRestoreTemporary(t, fixture.state)
}

func TestExecutorRecoverRestoreCommitsAlreadyReplacedState(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	options := deterministicExecutorRestoreOptions()
	options.files.remove = failExecutorRestoreMarkerRemoval
	_, err := restore(
		context.Background(), fixture.state, fixture.config,
		fixture.source.ManifestPath, fixture.rollbackDir, options,
	)
	if !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Restore() error = %v, want ErrRestorePending", err)
	}
	if err := RecoverRestore(
		context.Background(), fixture.state, fixture.config, RestoreCommit,
	); err != nil {
		t.Fatalf("RecoverRestore(commit) error = %v", err)
	}
	assertExecutorAssignment(t, fixture, false)
	assertNoExecutorRestoreMarker(t, fixture.state)
}

func TestExecutorRecoverRestoreCommitsWithoutSourceArtifactsAfterReplacement(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	options := deterministicExecutorRestoreOptions()
	options.files.remove = failExecutorRestoreMarkerRemoval
	_, err := restore(
		context.Background(), fixture.state, fixture.config,
		fixture.source.ManifestPath, fixture.rollbackDir, options,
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
	if err := RecoverRestore(
		context.Background(), fixture.state, fixture.config, RestoreCommit,
	); err != nil {
		t.Fatalf("RecoverRestore(commit) error = %v", err)
	}
	assertExecutorAssignment(t, fixture, false)
}

func TestExecutorRecoverRestoreReappliesSourceWhenCurrentJournalIsMissing(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	options := deterministicExecutorRestoreOptions()
	options.files.remove = failExecutorRestoreMarkerRemoval
	_, err := restore(
		context.Background(), fixture.state, fixture.config,
		fixture.source.ManifestPath, fixture.rollbackDir, options,
	)
	if !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Restore() error = %v, want ErrRestorePending", err)
	}
	if err := durablefs.Remove(filepath.Join(fixture.state, journalFileName)); err != nil {
		t.Fatal(err)
	}
	if err := RecoverRestore(
		context.Background(), fixture.state, fixture.config, RestoreCommit,
	); err != nil {
		t.Fatalf("RecoverRestore(commit) error = %v", err)
	}
	assertExecutorAssignment(t, fixture, false)
}

func TestExecutorRecoverRestoreRollsBackBeforeReplacement(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	options := deterministicExecutorRestoreOptions()
	options.files.replace = func(string, string) error {
		return errors.New("injected replace failure")
	}
	options.files.remove = failExecutorRestoreMarkerRemoval
	_, err := restore(
		context.Background(), fixture.state, fixture.config,
		fixture.source.ManifestPath, fixture.rollbackDir, options,
	)
	if !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Restore() error = %v, want ErrRestorePending", err)
	}
	if err := RecoverRestore(
		context.Background(), fixture.state, fixture.config, RestoreRollback,
	); err != nil {
		t.Fatalf("RecoverRestore(rollback) error = %v", err)
	}
	assertExecutorAssignment(t, fixture, true)
}

func TestExecutorRestoreDetectsSourceChangeAfterMarkerPublication(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	options := deterministicExecutorRestoreOptions()
	options.files.link = func(source, target string) error {
		if err := os.Link(source, target); err != nil {
			return err
		}
		if filepath.Base(target) != restoreMarkerFileName {
			return nil
		}
		file, err := os.OpenFile(fixture.source.DatabasePath, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		_, writeErr := file.Write([]byte("changed"))
		return errors.Join(writeErr, file.Close())
	}
	_, err := restore(
		context.Background(), fixture.state, fixture.config,
		fixture.source.ManifestPath, fixture.rollbackDir, options,
	)
	if !errors.Is(err, ErrInvalidBackup) {
		t.Fatalf("Restore() error = %v, want ErrInvalidBackup", err)
	}
	assertExecutorAssignment(t, fixture, true)
	assertNoExecutorRestoreMarker(t, fixture.state)
}

func TestExecutorRestoreRejectsArtifactsInsideJournalDirectory(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	inside := filepath.Join(fixture.state, "restore-source")
	if err := os.Mkdir(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	insideDatabase := filepath.Join(inside, filepath.Base(fixture.source.DatabasePath))
	insideManifest := filepath.Join(inside, filepath.Base(fixture.source.ManifestPath))
	copyExecutorRestoreTestFile(t, fixture.source.DatabasePath, insideDatabase)
	copyExecutorRestoreTestFile(t, fixture.source.ManifestPath, insideManifest)

	if _, err := restore(
		context.Background(), fixture.state, fixture.config,
		insideManifest, fixture.rollbackDir, deterministicExecutorRestoreOptions(),
	); err == nil || !strings.Contains(err.Error(), "outside the journal directory") {
		t.Fatalf("Restore() error = %v, want journal-directory rejection", err)
	}
	assertExecutorAssignment(t, fixture, true)
	assertNoExecutorRestoreMarker(t, fixture.state)
}

func TestCopyVerifiedRestoreJournalRemovesInvalidSnapshot(t *testing.T) {
	root := t.TempDir()
	data := []byte("not a sqlite database")
	source := filepath.Join(root, "source.db")
	if err := os.WriteFile(source, data, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	manifest := BackupManifest{
		DatabaseFile:  filepath.Base(source),
		JournalID:     strings.Repeat("a", journalIdentityBytes*2),
		ExecutorID:    "executor-1",
		SchemaVersion: currentSchema,
		SizeBytes:     int64(len(data)),
		SHA256:        "sha256:" + hex.EncodeToString(digest[:]),
	}
	destination := filepath.Join(root, "destination.db")
	if err := copyVerifiedRestoreJournal(
		context.Background(), filepath.Join(root, "source.json"), manifest, destination,
	); err == nil {
		t.Fatal("copyVerifiedRestoreJournal() accepted invalid SQLite")
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid restore temporary remains: %v", err)
	}
}

func TestExecutorRestoreMalformedMarkerBlocksStartupAndRecovery(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	if err := os.WriteFile(restoreMarkerPath(fixture.state), []byte("{\"schema\":true}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), fixture.state, fixture.config); !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Open() error = %v, want ErrRestorePending", err)
	}
	err := RecoverRestore(context.Background(), fixture.state, fixture.config, RestoreCommit)
	if !errors.Is(err, ErrInvalidRestoreMarker) || !errors.Is(err, ErrRestorePending) {
		t.Fatalf("RecoverRestore() error = %v, want invalid and pending marker", err)
	}
}

func TestExecutorReadRestoreMarkerRejectsUnknownFields(t *testing.T) {
	root := t.TempDir()
	payload := `{
  "schema": "pgdrill.executor-journal-restore/v1",
  "unexpected": true
}`
	if err := os.WriteFile(restoreMarkerPath(root), []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readRestoreMarker(context.Background(), root); !errors.Is(err, ErrInvalidRestoreMarker) {
		t.Fatalf("readRestoreMarker() error = %v, want ErrInvalidRestoreMarker", err)
	}
}

func TestExecutorWriteRestoreMarkerRejectsOversizedPayloadBeforeCreatingFiles(t *testing.T) {
	root := t.TempDir()
	marker := validExecutorRestoreMarker(t)
	marker.SourceManifest = filepath.Join(string(filepath.Separator), strings.Repeat("a", maxRestoreMarkerSize))
	if err := writeRestoreMarker(root, marker, (restoreFileOperations{}).withDefaults()); err == nil ||
		!strings.Contains(err.Error(), "exceeds") {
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

func TestExecutorRecoverRestoreRejectsWrongExecutorAndDecision(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	options := deterministicExecutorRestoreOptions()
	options.files.syncRename = func(string, string) error { return errors.New("injected sync failure") }
	if _, err := restore(
		context.Background(), fixture.state, fixture.config,
		fixture.source.ManifestPath, fixture.rollbackDir, options,
	); !errors.Is(err, ErrRestorePending) {
		t.Fatalf("prepare pending restore error = %v", err)
	}
	if err := RecoverRestore(
		context.Background(), fixture.state, Config{ExecutorID: "executor-2"}, RestoreRollback,
	); !errors.Is(err, ErrInvalidRestoreMarker) || !errors.Is(err, ErrRestorePending) {
		t.Fatalf("wrong executor recovery error = %v", err)
	}
	if err := RecoverRestore(
		context.Background(), fixture.state, fixture.config, RestoreDecision("guess"),
	); err == nil || !strings.Contains(err.Error(), "must be") {
		t.Fatalf("invalid decision error = %v", err)
	}
	if err := RecoverRestore(
		context.Background(), fixture.state, fixture.config, RestoreRollback,
	); err != nil {
		t.Fatal(err)
	}
}

func TestExecutorRestoreRejectsInvalidInputsWithoutMutation(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name    string
		ctx     context.Context
		state   string
		config  Config
		source  string
		options restoreOptions
		want    string
	}{
		{name: "nil context", state: fixture.state, config: fixture.config, source: fixture.source.ManifestPath, options: deterministicExecutorRestoreOptions(), want: "context is required"},
		{name: "canceled context", ctx: canceled, state: fixture.state, config: fixture.config, source: fixture.source.ManifestPath, options: deterministicExecutorRestoreOptions(), want: context.Canceled.Error()},
		{name: "invalid executor", ctx: context.Background(), state: fixture.state, config: Config{ExecutorID: "bad id"}, source: fixture.source.ManifestPath, options: deterministicExecutorRestoreOptions(), want: "executor id"},
		{name: "relative state", ctx: context.Background(), state: "executor", config: fixture.config, source: fixture.source.ManifestPath, options: deterministicExecutorRestoreOptions(), want: "absolute non-root"},
		{name: "missing clock", ctx: context.Background(), state: fixture.state, config: fixture.config, source: fixture.source.ManifestPath, options: restoreOptions{random: deterministicReader(), executorBuild: testExecutorBuild}, want: "clock is required"},
		{name: "missing random", ctx: context.Background(), state: fixture.state, config: fixture.config, source: fixture.source.ManifestPath, options: restoreOptions{now: func() time.Time { return testExecutorRestoreTime }, executorBuild: testExecutorBuild}, want: "random source is required"},
		{name: "invalid build", ctx: context.Background(), state: fixture.state, config: fixture.config, source: fixture.source.ManifestPath, options: restoreOptions{now: func() time.Time { return testExecutorRestoreTime }, random: deterministicReader(), executorBuild: "dev"}, want: "build identity"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := restore(
				test.ctx,
				test.state,
				test.config,
				test.source,
				filepath.Join(fixture.parent, "invalid-"+strings.ReplaceAll(test.name, " ", "-")),
				test.options,
			); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Restore() error = %v, want %q", err, test.want)
			}
		})
	}
	assertExecutorAssignment(t, fixture, true)
}

func TestExecutorRestoreCrashHelper(t *testing.T) {
	mode := os.Getenv(executorRestoreCrashEnvironment)
	if mode == "" {
		t.Skip("helper process")
	}
	state := os.Getenv("PGDRILL_EXECUTOR_RESTORE_STATE")
	source := os.Getenv("PGDRILL_EXECUTOR_RESTORE_SOURCE")
	rollback := os.Getenv("PGDRILL_EXECUTOR_RESTORE_ROLLBACK")
	options := deterministicExecutorRestoreOptions()
	switch mode {
	case executorRestoreCrashBeforeMarker:
		options.files.link = func(source, target string) error {
			if filepath.Base(target) == restoreMarkerFileName {
				os.Exit(76)
			}
			return os.Link(source, target)
		}
	case executorRestoreCrashAfterReplace:
		options.files.syncRename = func(string, string) error {
			os.Exit(77)
			return nil
		}
	case executorRestoreCrashRollback:
		syncCalls := 0
		options.files.syncRename = func(source, target string) error {
			syncCalls++
			if syncCalls == 1 {
				return errors.New("injected source sync failure")
			}
			os.Exit(78)
			return nil
		}
	default:
		t.Fatalf("unknown helper mode %q", mode)
	}
	_, err := restore(
		context.Background(),
		state,
		Config{ExecutorID: "executor-1"},
		source,
		rollback,
		options,
	)
	t.Fatalf("restore helper did not exit: %v", err)
}

func newExecutorRestoreFixture(t *testing.T) executorRestoreFixture {
	t.Helper()
	_, _, snapshot := controllerAssignmentFixture(t)
	assignment, err := snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	state := filepath.Join(parent, "executor")
	journal := openFixtureJournal(t, state, snapshot)
	source, err := journal.backup(
		context.Background(),
		filepath.Join(parent, "source"),
		deterministicExecutorBackupOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AdmitAssignment(context.Background(), snapshot); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	return executorRestoreFixture{
		parent:      parent,
		state:       state,
		config:      Config{ExecutorID: assignment.Proof.HolderID},
		claimID:     assignment.Proof.ClaimID,
		source:      source,
		rollbackDir: filepath.Join(parent, "rollback"),
	}
}

func newExecutorRestoreClaimStreamFixture(
	t *testing.T,
) (executorRestoreFixture, AssignmentClaim) {
	t.Helper()
	parent := t.TempDir()
	state := filepath.Join(parent, "executor")
	journal := openAssignmentClaimJournal(t, state)
	source, err := journal.backup(
		context.Background(),
		filepath.Join(parent, "source"),
		deterministicExecutorBackupOptions(),
	)
	if err != nil {
		_ = journal.Close()
		t.Fatal(err)
	}
	prepared, err := journal.PrepareAssignmentClaim(
		context.Background(), testAssignmentEpochIdentity, 5*time.Minute,
	)
	if err != nil {
		_ = journal.Close()
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	return executorRestoreFixture{
		parent:      parent,
		state:       state,
		config:      Config{ExecutorID: "executor-1"},
		source:      source,
		rollbackDir: filepath.Join(parent, "rollback"),
	}, prepared.Claim
}

func deterministicExecutorRestoreOptions() restoreOptions {
	return restoreOptions{
		now:           func() time.Time { return testExecutorRestoreTime },
		random:        deterministicReader(),
		executorBuild: testExecutorBuild,
	}
}

func assertExecutorAssignment(t *testing.T, fixture executorRestoreFixture, want bool) {
	t.Helper()
	journal, err := Open(context.Background(), fixture.state, fixture.config)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	_, found, err := journal.Assignment(context.Background(), fixture.claimID)
	if err != nil {
		t.Fatal(err)
	}
	if found != want {
		t.Fatalf("assignment found = %v, want %v", found, want)
	}
}

func assertNoExecutorRestoreMarker(t *testing.T, state string) {
	t.Helper()
	if _, err := os.Lstat(restoreMarkerPath(state)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restore marker remains: %v", err)
	}
}

func assertNoExecutorRestoreTemporary(t *testing.T, state string) {
	t.Helper()
	assertExecutorRestoreTemporaryCount(t, state, 0)
}

func assertExecutorRestoreTemporaryCount(t *testing.T, state string, want int) {
	t.Helper()
	entries, err := os.ReadDir(state)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		if ownedRestoreTemporaryName(entry.Name()) {
			count++
		}
	}
	if count != want {
		t.Fatalf("restore temporary count = %d, want %d", count, want)
	}
}

func runExecutorRestoreCrashProcess(
	t *testing.T,
	fixture executorRestoreFixture,
	mode string,
	wantExit int,
) {
	t.Helper()
	command := exec.Command(os.Args[0], "-test.run=^TestExecutorRestoreCrashHelper$")
	command.Env = append(
		os.Environ(),
		executorRestoreCrashEnvironment+"="+mode,
		"PGDRILL_EXECUTOR_RESTORE_STATE="+fixture.state,
		"PGDRILL_EXECUTOR_RESTORE_SOURCE="+fixture.source.ManifestPath,
		"PGDRILL_EXECUTOR_RESTORE_ROLLBACK="+fixture.rollbackDir,
	)
	output, err := command.CombinedOutput()
	var exitError *exec.ExitError
	if !errors.As(err, &exitError) || exitError.ExitCode() != wantExit {
		t.Fatalf("restore helper error = %v, output = %s", err, output)
	}
}

func TestExecutorRestoreMarkerPublicationFailureBeforeLinkLeavesNoBarrier(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	options := deterministicExecutorRestoreOptions()
	options.files.link = func(string, string) error {
		return errors.New("injected marker publication failure")
	}
	_, err := restore(
		context.Background(), fixture.state, fixture.config,
		fixture.source.ManifestPath, fixture.rollbackDir, options,
	)
	if err == nil || errors.Is(err, ErrRestorePending) {
		t.Fatalf("Restore() error = %v, want non-pending publication failure", err)
	}
	assertExecutorAssignment(t, fixture, true)
	assertNoExecutorRestoreMarker(t, fixture.state)
}

func TestExecutorRestoreMarkerSyncFailureLeavesBarrier(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	options := deterministicExecutorRestoreOptions()
	options.files.syncDirectory = func(string) error {
		return errors.New("injected marker sync failure")
	}
	_, err := restore(
		context.Background(), fixture.state, fixture.config,
		fixture.source.ManifestPath, fixture.rollbackDir, options,
	)
	if !errors.Is(err, ErrRestorePending) {
		t.Fatalf("Restore() error = %v, want ErrRestorePending", err)
	}
	if err := RecoverRestore(
		context.Background(), fixture.state, fixture.config, RestoreRollback,
	); err != nil {
		t.Fatal(err)
	}
}

func TestExecutorRestoreMarkerValidation(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	options := deterministicExecutorRestoreOptions()
	result, err := restore(
		context.Background(), fixture.state, fixture.config,
		fixture.source.ManifestPath, fixture.rollbackDir, options,
	)
	if err != nil {
		t.Fatal(err)
	}
	if result.Rollback.Manifest.JournalID != result.JournalID {
		t.Fatal("rollback identity changed")
	}

	marker := newRestoreMarker(
		testExecutorRestoreTime,
		strings.Repeat("a", 16),
		journalMetadata{journalID: result.JournalID, executorID: result.ExecutorID, schema: currentSchema},
		fixture.source.ManifestPath,
		fixture.source.Manifest,
		result.Rollback,
		result.Rollback.Manifest.SizeBytes,
		strings.Repeat("b", 64),
		claimStreamState{streamID: result.JournalID},
		result.Rollback.Manifest.SizeBytes,
		strings.Repeat("f", 64),
	)
	if err := validateRestoreMarker(marker); err != nil {
		t.Fatalf("valid marker error = %v", err)
	}
	tests := []struct {
		name   string
		change func(*restoreMarker)
	}{
		{name: "schema", change: func(value *restoreMarker) { value.Schema = "unknown" }},
		{name: "restore id", change: func(value *restoreMarker) { value.RestoreID = "A" }},
		{name: "journal id", change: func(value *restoreMarker) { value.JournalID = "bad" }},
		{name: "executor id", change: func(value *restoreMarker) { value.ExecutorID = "bad id" }},
		{name: "version", change: func(value *restoreMarker) { value.SchemaVersion++ }},
		{name: "time", change: func(value *restoreMarker) { value.CreatedAt = "yesterday" }},
		{name: "source path", change: func(value *restoreMarker) { value.SourceManifest = "relative" }},
		{name: "rollback path", change: func(value *restoreMarker) { value.RollbackManifest = "relative" }},
		{name: "source size", change: func(value *restoreMarker) { value.SourceSizeBytes = 0 }},
		{name: "rollback size", change: func(value *restoreMarker) { value.RollbackSizeBytes = 0 }},
		{name: "previous size", change: func(value *restoreMarker) { value.PreviousSizeBytes = 0 }},
		{name: "source digest", change: func(value *restoreMarker) { value.SourceSHA256 = "sha256:bad" }},
		{name: "rollback digest", change: func(value *restoreMarker) { value.RollbackSHA256 = "sha256:bad" }},
		{name: "previous digest", change: func(value *restoreMarker) { value.PreviousSHA256 = "sha256:bad" }},
		{name: "preserved sequence", change: func(value *restoreMarker) {
			value.TargetPreservedThroughSequence = value.TargetLastSequence + 1
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			changed := marker
			test.change(&changed)
			if err := validateRestoreMarker(changed); !errors.Is(err, ErrInvalidRestoreMarker) {
				t.Fatalf("validateRestoreMarker() error = %v", err)
			}
		})
	}
}

func validExecutorRestoreMarker(t *testing.T) restoreMarker {
	t.Helper()
	root := t.TempDir()
	return restoreMarker{
		Schema:            restoreMarkerSchema,
		RestoreID:         strings.Repeat("a", 16),
		JournalID:         strings.Repeat("b", journalIdentityBytes*2),
		ExecutorID:        "executor-1",
		SchemaVersion:     currentSchema,
		CreatedAt:         testExecutorRestoreTime.Format(time.RFC3339Nano),
		SourceManifest:    filepath.Join(root, "source.json"),
		SourceSizeBytes:   1,
		SourceSHA256:      "sha256:" + strings.Repeat("c", 64),
		RollbackManifest:  filepath.Join(root, "rollback.json"),
		RollbackSizeBytes: 1,
		RollbackSHA256:    "sha256:" + strings.Repeat("d", 64),
		PreviousSizeBytes: 1,
		PreviousSHA256:    "sha256:" + strings.Repeat("e", 64),
		TargetStreamID:    strings.Repeat("b", journalIdentityBytes*2),
		TargetSizeBytes:   1,
		TargetSHA256:      "sha256:" + strings.Repeat("f", 64),
	}
}

func TestExecutorRestoreRandomFailureDoesNotMutate(t *testing.T) {
	fixture := newExecutorRestoreFixture(t)
	options := deterministicExecutorRestoreOptions()
	options.random = bytes.NewReader(make([]byte, 8))
	_, err := restore(
		context.Background(), fixture.state, fixture.config,
		fixture.source.ManifestPath, fixture.rollbackDir, options,
	)
	if err == nil || !strings.Contains(err.Error(), "restore identity") {
		t.Fatalf("Restore() error = %v", err)
	}
	assertExecutorAssignment(t, fixture, true)
	assertNoExecutorRestoreMarker(t, fixture.state)
}

func failExecutorRestoreMarkerRemoval(path string) error {
	if filepath.Base(path) == restoreMarkerFileName {
		return errors.New("injected marker removal failure")
	}
	return durablefs.Remove(path)
}

func copyExecutorRestoreTestFile(t *testing.T, source, destination string) {
	t.Helper()
	payload, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, payload, 0o600); err != nil {
		t.Fatal(err)
	}
}
