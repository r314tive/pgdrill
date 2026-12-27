package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/controllerstore"
)

func TestUpgradeRequiresVerifiedBackupAndMigratesLegacyJournal(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	snapshot = legacyAssignmentSnapshot(t, snapshot)
	root := filepath.Join(t.TempDir(), "executor")
	createLegacyExecutorJournal(t, root, snapshot)
	if _, err := Open(
		context.Background(),
		root,
		Config{ExecutorID: "executor-1"},
	); !errors.Is(err, ErrJournalMigrationRequired) {
		t.Fatalf("Open() error = %v, want ErrJournalMigrationRequired", err)
	}

	backupDirectory := filepath.Join(t.TempDir(), "pre-upgrade")
	artifact, err := upgrade(
		context.Background(),
		root,
		backupDirectory,
		deterministicExecutorUpgradeOptions(),
	)
	if err != nil {
		t.Fatalf("Upgrade() error = %v", err)
	}
	if artifact.Manifest.SchemaVersion != 1 {
		t.Fatalf("backup schema = %d, want 1", artifact.Manifest.SchemaVersion)
	}
	verified, err := VerifyBackup(context.Background(), artifact.ManifestPath)
	if err != nil {
		t.Fatalf("VerifyBackup() error = %v", err)
	}
	if verified != artifact.Manifest {
		t.Fatalf("verified backup = %+v, want %+v", verified, artifact.Manifest)
	}

	journal, err := Open(context.Background(), root, Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatalf("Open() after Upgrade error = %v", err)
	}
	defer journal.Close() //nolint:errcheck
	assignment, err := snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	retained, found, err := journal.Assignment(context.Background(), assignment.Proof.ClaimID)
	if err != nil || !found || retained.AssignmentDigest != snapshot.Digest() {
		t.Fatalf("Assignment() = %+v, found=%v, err=%v", retained, found, err)
	}
	diagnostics, err := journal.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if diagnostics.SchemaVersion != currentSchema || diagnostics.JournalID != artifact.Manifest.JournalID {
		t.Fatalf("migrated diagnostics = %+v", diagnostics)
	}
	var phase string
	var generation int64
	if err := journal.database.QueryRow(`
SELECT phase, generation
FROM executor_startup_state
WHERE singleton = 1
`).Scan(&phase, &generation); err != nil {
		t.Fatal(err)
	}
	if phase != "unresolved" || generation != 1 {
		t.Fatalf("startup state = %q/%d, want unresolved/1", phase, generation)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestUpgradeMigratesSchemaTwoJournalToClaimOutbox(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	root := filepath.Join(t.TempDir(), "executor")
	createExecutorJournalAtSchema(t, root, snapshot, 2)
	artifact, err := upgrade(
		context.Background(),
		root,
		filepath.Join(t.TempDir(), "pre-upgrade"),
		deterministicExecutorUpgradeOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Manifest.SchemaVersion != 2 {
		t.Fatalf("backup schema = %d, want 2", artifact.Manifest.SchemaVersion)
	}
	journal, err := Open(context.Background(), root, Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	diagnostics, err := journal.Diagnostics(context.Background())
	if err != nil || diagnostics.SchemaVersion != currentSchema ||
		diagnostics.AssignmentClaimCount != 0 || diagnostics.PendingAssignmentClaimCount != 0 {
		t.Fatalf("migrated diagnostics = %+v, err=%v", diagnostics, err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeMigratesSchemaFiveToSequencedClaimStream(t *testing.T) {
	root := filepath.Join(t.TempDir(), "executor")
	metadata := createEmptyExecutorJournalAtSchema(t, root, 5)
	artifact, err := upgrade(
		context.Background(),
		root,
		filepath.Join(t.TempDir(), "pre-upgrade"),
		deterministicExecutorUpgradeOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Manifest.SchemaVersion != 5 || artifact.Manifest.JournalID != metadata.journalID {
		t.Fatalf("pre-upgrade backup = %+v", artifact.Manifest)
	}
	journal, err := Open(context.Background(), root, Config{ExecutorID: metadata.executorID})
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	diagnostics, err := journal.Diagnostics(context.Background())
	if err != nil || diagnostics.ClaimStreamID != metadata.journalID ||
		diagnostics.LastClaimSequence != 0 || diagnostics.PreservedClaimSequence != 0 ||
		!diagnostics.LastClaimPreparedAt.IsZero() {
		t.Fatalf("migrated claim stream diagnostics = %+v, err=%v", diagnostics, err)
	}
	prepared, err := journal.PrepareAssignmentClaim(
		context.Background(), testAssignmentEpochIdentity, 5*time.Minute,
	)
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Claim.StreamID != metadata.journalID || prepared.Claim.Sequence != 1 {
		t.Fatalf("first migrated claim position = %s/%d", prepared.Claim.StreamID, prepared.Claim.Sequence)
	}
}

func TestUpgradeMigratesSchemaFiveResolvedAssignmentClaim(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	snapshot = assignmentSnapshotV2(t, snapshot)
	assignment, err := snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "executor")
	createExecutorJournalAtSchema(t, root, snapshot, 5)
	database, err := openDatabase(filepath.Join(root, journalFileName))
	if err != nil {
		t.Fatal(err)
	}
	lease := assignment.Attempt.Lease
	if _, err := database.Exec(`
INSERT INTO executor_assignment_claims (
    claim_id, holder_id, lease_duration_ns, prepared_at,
    resolution_kind, assignment_digest, resolved_at,
    claim_protocol, controller_id, assignment_epoch
) VALUES (?, ?, ?, ?, 'assignment', ?, ?, 2, ?, ?)
`,
		lease.ClaimID,
		lease.HolderID,
		int64(lease.ExpiresAt.Sub(lease.IssuedAt)),
		canonicalTime(lease.IssuedAt),
		snapshot.Digest(),
		canonicalTime(lease.IssuedAt),
		assignment.Controller.DatabaseID,
		assignment.Controller.EpochID,
	); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	artifact, err := upgrade(
		context.Background(),
		root,
		filepath.Join(t.TempDir(), "pre-upgrade"),
		deterministicExecutorUpgradeOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Manifest.SchemaVersion != 5 {
		t.Fatalf("pre-upgrade backup schema = %d, want 5", artifact.Manifest.SchemaVersion)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatalf("VerifyBackup() error = %v", err)
	}
	journal, err := Open(context.Background(), root, Config{ExecutorID: lease.HolderID})
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	claim, found, err := loadAssignmentClaimByID(context.Background(), journal.database, lease.ClaimID)
	if err != nil || !found || claim.protocol != 2 ||
		claim.resolutionKind != assignmentClaimResolutionAssignment ||
		claim.assignmentDigest != snapshot.Digest() || claim.StreamID != "" || claim.Sequence != 0 {
		t.Fatalf("migrated claim = %+v, found=%v, err=%v", claim, found, err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeMigratesSchemaFiveResolvedControllerClaim(t *testing.T) {
	root := filepath.Join(t.TempDir(), "executor")
	metadata := createEmptyExecutorJournalAtSchema(t, root, 5)
	claim := AssignmentClaim{
		ClaimID:         "claim-000102030405060708090a0b",
		HolderID:        metadata.executorID,
		ControllerID:    testAssignmentEpochIdentity.DatabaseID,
		AssignmentEpoch: testAssignmentEpochIdentity.EpochID,
		LeaseDuration:   5 * time.Minute,
		PreparedAt:      metadata.createdAt,
	}
	resolution := schemaV2ClaimResolution(t, claim, metadata.createdAt.Add(time.Minute))
	payload, err := resolution.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(payload)
	database, err := openDatabase(filepath.Join(root, journalFileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`
INSERT INTO executor_assignment_claims (
    claim_id, holder_id, lease_duration_ns, prepared_at,
    resolution_kind, resolution_payload, resolution_sha256, resolved_at,
    claim_protocol, controller_id, assignment_epoch
) VALUES (?, ?, ?, ?, 'claim_resolution', ?, ?, ?, 2, ?, ?)
`,
		claim.ClaimID,
		claim.HolderID,
		int64(claim.LeaseDuration),
		canonicalTime(claim.PreparedAt),
		payload,
		hex.EncodeToString(digest[:]),
		canonicalTime(resolution.ResolvedAt),
		claim.ControllerID,
		claim.AssignmentEpoch,
	); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	artifact, err := upgrade(
		context.Background(),
		root,
		filepath.Join(t.TempDir(), "pre-upgrade"),
		deterministicExecutorUpgradeOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Manifest.SchemaVersion != 5 {
		t.Fatalf("pre-upgrade backup schema = %d, want 5", artifact.Manifest.SchemaVersion)
	}
	journal, err := Open(context.Background(), root, Config{ExecutorID: claim.HolderID})
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	row, found, err := loadAssignmentClaimByID(context.Background(), journal.database, claim.ClaimID)
	if err != nil || !found || row.protocol != 2 ||
		row.resolutionKind != assignmentClaimResolutionController || row.resolution == nil ||
		*row.resolution != resolution || row.StreamID != "" || row.Sequence != 0 {
		t.Fatalf("migrated claim resolution = %+v, found=%v, err=%v", row, found, err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeMigratesSchemaFourResolvedControllerClaim(t *testing.T) {
	root := filepath.Join(t.TempDir(), "executor")
	metadata := createEmptyExecutorJournalAtSchema(t, root, 4)
	claim := AssignmentClaim{
		ClaimID:       "claim-000102030405060708090a0b",
		HolderID:      metadata.executorID,
		LeaseDuration: 5 * time.Minute,
		PreparedAt:    metadata.createdAt,
	}
	resolution := schemaV1ClaimResolution(
		t, testAssignmentEpochIdentity.DatabaseID, claim, metadata.createdAt.Add(time.Minute),
	)
	payload, err := resolution.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(payload)
	database, err := openDatabase(filepath.Join(root, journalFileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`
INSERT INTO executor_assignment_claims (
    claim_id, holder_id, lease_duration_ns, prepared_at,
    resolution_kind, resolution_payload, resolution_sha256, resolved_at
) VALUES (?, ?, ?, ?, 'claim_resolution', ?, ?, ?)
`,
		claim.ClaimID,
		claim.HolderID,
		int64(claim.LeaseDuration),
		canonicalTime(claim.PreparedAt),
		payload,
		hex.EncodeToString(digest[:]),
		canonicalTime(resolution.ResolvedAt),
	); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	artifact, err := upgrade(
		context.Background(),
		root,
		filepath.Join(t.TempDir(), "pre-upgrade"),
		deterministicExecutorUpgradeOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Manifest.SchemaVersion != 4 {
		t.Fatalf("pre-upgrade backup schema = %d, want 4", artifact.Manifest.SchemaVersion)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatalf("VerifyBackup() error = %v", err)
	}
	journal, err := Open(context.Background(), root, Config{ExecutorID: claim.HolderID})
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	stored, found, err := loadAssignmentClaimByID(context.Background(), journal.database, claim.ClaimID)
	if err != nil || !found || stored.protocol != 1 ||
		stored.resolutionKind != assignmentClaimResolutionController ||
		stored.resolutionSHA256 != hex.EncodeToString(digest[:]) ||
		stored.StreamID != "" || stored.Sequence != 0 {
		t.Fatalf("migrated claim = %+v, found=%v, err=%v", stored, found, err)
	}
	parsed, err := controllerstore.ParseAttemptClaimResolution(stored.resolutionPayload)
	if err != nil || parsed.ResolutionID != resolution.ResolutionID {
		t.Fatalf("migrated resolution = %+v, err=%v", parsed, err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeRejectsSchemaFivePendingClaimWithoutSequence(t *testing.T) {
	root := filepath.Join(t.TempDir(), "executor")
	metadata := createEmptyExecutorJournalAtSchema(t, root, 5)
	database, err := openDatabase(filepath.Join(root, journalFileName))
	if err != nil {
		t.Fatal(err)
	}
	preparedAt := metadata.createdAt.Add(time.Minute)
	if _, err := database.Exec(`
UPDATE executor_startup_state
SET generation = 1, phase = 'unresolved'
WHERE singleton = 1
`); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	if _, err := database.Exec(`
INSERT INTO executor_assignment_claims (
    claim_id, holder_id, lease_duration_ns, prepared_at, claim_protocol,
    controller_id, assignment_epoch
) VALUES (?, ?, ?, ?, 2, ?, ?)
`,
		"claim-000102030405060708090a0b",
		metadata.executorID,
		int64(5*time.Minute),
		canonicalTime(preparedAt),
		testAssignmentEpochIdentity.DatabaseID,
		testAssignmentEpochIdentity.EpochID,
	); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	artifact, err := upgrade(
		context.Background(),
		root,
		filepath.Join(t.TempDir(), "pre-upgrade"),
		deterministicExecutorUpgradeOptions(),
	)
	if !errors.Is(err, ErrAssignmentClaimSequenceRequired) {
		t.Fatalf("Upgrade() error = %v, want ErrAssignmentClaimSequenceRequired", err)
	}
	if artifact.Manifest.SchemaVersion != 5 {
		t.Fatalf("pre-upgrade backup schema = %d, want 5", artifact.Manifest.SchemaVersion)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatalf("VerifyBackup() error = %v", err)
	}
	database, err = openDatabase(filepath.Join(root, journalFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	identity, err := readSchemaIdentity(context.Background(), database)
	if err != nil || identity.version != 5 {
		t.Fatalf("journal identity after rejected upgrade = %+v, err=%v", identity, err)
	}
}

func TestUpgradeRejectsSchemaThreePendingClaimWithoutControllerEpoch(t *testing.T) {
	root := filepath.Join(t.TempDir(), "executor")
	claim := createSchemaThreeExecutorJournalWithPendingClaim(t, root)
	artifact, err := upgrade(
		context.Background(),
		root,
		filepath.Join(t.TempDir(), "pre-upgrade"),
		deterministicExecutorUpgradeOptions(),
	)
	if !errors.Is(err, ErrAssignmentClaimEpochRequired) {
		t.Fatalf("Upgrade() error = %v, want ErrAssignmentClaimEpochRequired", err)
	}
	if artifact.Manifest.SchemaVersion != 3 {
		t.Fatalf("backup schema = %d, want 3", artifact.Manifest.SchemaVersion)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatalf("VerifyBackup() error = %v", err)
	}
	if _, err := Open(context.Background(), root, Config{ExecutorID: claim.HolderID}); !errors.Is(err, ErrJournalMigrationRequired) {
		t.Fatalf("Open() error = %v, want ErrJournalMigrationRequired", err)
	}
	database, err := openDatabase(filepath.Join(root, journalFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	identity, err := readSchemaIdentity(context.Background(), database)
	if err != nil || identity.version != 3 {
		t.Fatalf("journal identity after rejected upgrade = %+v, err=%v", identity, err)
	}
	pending, found, err := loadAssignmentClaimByIDV3(context.Background(), database, claim.ClaimID)
	if err != nil || !found || pending.AssignmentClaim != claim || pending.resolutionKind != "" {
		t.Fatalf("pending claim after rejected upgrade = %+v, found=%v, err=%v", pending, found, err)
	}
}

func TestUpgradeMigratesSchemaThreeAssignedClaim(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	snapshot = legacyAssignmentSnapshot(t, snapshot)
	assignment, err := snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "executor")
	createExecutorJournalAtSchema(t, root, snapshot, 3)
	database, err := openDatabase(filepath.Join(root, journalFileName))
	if err != nil {
		t.Fatal(err)
	}
	lease := assignment.Attempt.Lease
	if _, err := database.Exec(`
INSERT INTO executor_assignment_claims (
    claim_id, holder_id, lease_duration_ns, prepared_at,
    assignment_digest, resolved_at
) VALUES (?, ?, ?, ?, ?, ?)
`,
		lease.ClaimID,
		lease.HolderID,
		int64(lease.ExpiresAt.Sub(lease.IssuedAt)),
		canonicalTime(lease.IssuedAt),
		snapshot.Digest(),
		canonicalTime(lease.IssuedAt),
	); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := upgrade(
		context.Background(),
		root,
		filepath.Join(t.TempDir(), "pre-upgrade"),
		deterministicExecutorUpgradeOptions(),
	); err != nil {
		t.Fatal(err)
	}
	journal, err := Open(context.Background(), root, Config{ExecutorID: lease.HolderID})
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	claim, found, err := loadAssignmentClaimByID(context.Background(), journal.database, lease.ClaimID)
	if err != nil || !found || claim.resolutionKind != assignmentClaimResolutionAssignment ||
		claim.assignmentDigest != snapshot.Digest() {
		t.Fatalf("migrated claim = %+v, found=%v, err=%v", claim, found, err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestOpenLegacyJournalRejectsWrongExecutorBeforeRequestingUpgrade(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	root := filepath.Join(t.TempDir(), "executor")
	createLegacyExecutorJournal(t, root, snapshot)
	if _, err := Open(
		context.Background(),
		root,
		Config{ExecutorID: "executor-2"},
	); !errors.Is(err, ErrWrongJournal) {
		t.Fatalf("Open() wrong executor error = %v, want ErrWrongJournal", err)
	}
	if _, err := Open(
		context.Background(),
		root,
		Config{ExecutorID: "executor-1"},
	); !errors.Is(err, ErrJournalMigrationRequired) {
		t.Fatalf("Open() current executor error = %v, want ErrJournalMigrationRequired", err)
	}
}

func TestUpgradeCurrentJournalDoesNotPublishBackup(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	root := filepath.Join(t.TempDir(), "executor")
	journal := openFixtureJournal(t, root, snapshot)
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	backupDirectory := filepath.Join(t.TempDir(), "pre-upgrade")
	if _, err := upgrade(
		context.Background(),
		root,
		backupDirectory,
		deterministicExecutorUpgradeOptions(),
	); !errors.Is(err, ErrNoJournalUpgradeRequired) {
		t.Fatalf("Upgrade() error = %v, want ErrNoJournalUpgradeRequired", err)
	}
	if _, err := os.Stat(backupDirectory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup directory error = %v, want not exist", err)
	}
}

func TestUpgradeFailureBeforeCommitLeavesLegacyJournalRetryable(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	root := filepath.Join(t.TempDir(), "executor")
	createLegacyExecutorJournal(t, root, snapshot)
	backupDirectory := filepath.Join(t.TempDir(), "pre-upgrade")
	options := deterministicExecutorUpgradeOptions()
	panicValue := errors.New("stop before commit")
	options.fault = func(point string) {
		if point == "before-migration-commit" {
			panic(panicValue)
		}
	}
	func() {
		defer func() {
			if recovered := recover(); recovered != panicValue {
				t.Fatalf("recovered = %v, want %v", recovered, panicValue)
			}
		}()
		_, _ = upgrade(context.Background(), root, backupDirectory, options)
	}()
	if _, err := Open(
		context.Background(),
		root,
		Config{ExecutorID: "executor-1"},
	); !errors.Is(err, ErrJournalMigrationRequired) {
		t.Fatalf("Open() after rollback error = %v, want ErrJournalMigrationRequired", err)
	}
	entries, err := os.ReadDir(backupDirectory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("published pre-upgrade files = %d, want 2", len(entries))
	}
	if _, err := upgrade(
		context.Background(),
		root,
		filepath.Join(t.TempDir(), "retry"),
		deterministicExecutorUpgradeOptions(),
	); err != nil {
		t.Fatalf("retry Upgrade() error = %v", err)
	}
}

func TestUpgradeSurvivesProcessLossAtCommitBoundary(t *testing.T) {
	const helperEnvironment = "PGDRILL_EXECUTOR_UPGRADE_HELPER"
	if os.Getenv(helperEnvironment) == "1" {
		root := os.Getenv("PGDRILL_EXECUTOR_UPGRADE_ROOT")
		backup := os.Getenv("PGDRILL_EXECUTOR_UPGRADE_BACKUP")
		wantedStage := os.Getenv("PGDRILL_EXECUTOR_UPGRADE_STAGE")
		options := deterministicExecutorUpgradeOptions()
		options.fault = func(stage string) {
			if stage != wantedStage {
				return
			}
			if stage == "before-migration-commit" {
				os.Exit(79)
			}
			os.Exit(81)
		}
		_, _ = upgrade(context.Background(), root, backup, options)
		os.Exit(80)
	}

	tests := []struct {
		name          string
		faultPoint    string
		exitCode      int
		wantCurrent   bool
		wantOpenError error
	}{
		{
			name: "after backup", faultPoint: "after-backup",
			exitCode:      81,
			wantOpenError: ErrJournalMigrationRequired,
		},
		{
			name: "before migration commit", faultPoint: "before-migration-commit",
			exitCode:      79,
			wantOpenError: ErrJournalMigrationRequired,
		},
		{
			name: "after migration commit", faultPoint: "after-migration-commit",
			exitCode: 81, wantCurrent: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, _, snapshot := controllerAssignmentFixture(t)
			root := filepath.Join(t.TempDir(), "executor")
			createLegacyExecutorJournal(t, root, snapshot)
			backupDirectory := filepath.Join(t.TempDir(), "pre-upgrade")
			command := exec.Command(
				os.Args[0],
				"-test.run=^TestUpgradeSurvivesProcessLossAtCommitBoundary$",
			)
			command.Env = append(os.Environ(),
				helperEnvironment+"=1",
				"PGDRILL_EXECUTOR_UPGRADE_ROOT="+root,
				"PGDRILL_EXECUTOR_UPGRADE_BACKUP="+backupDirectory,
				"PGDRILL_EXECUTOR_UPGRADE_STAGE="+test.faultPoint,
			)
			err := command.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != test.exitCode {
				t.Fatalf("helper error = %v, want exit %d", err, test.exitCode)
			}
			entries, err := os.ReadDir(backupDirectory)
			if err != nil || len(entries) != 2 {
				t.Fatalf("published pre-upgrade files = %d, err=%v", len(entries), err)
			}
			journal, err := Open(context.Background(), root, Config{ExecutorID: "executor-1"})
			if !test.wantCurrent {
				if !errors.Is(err, test.wantOpenError) {
					t.Fatalf("Open() error = %v, want %v", err, test.wantOpenError)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer journal.Close() //nolint:errcheck
			if err := journal.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUpgradePublicEntryPointValidatesContext(t *testing.T) {
	var nilContext context.Context
	if _, err := Upgrade(nilContext, "", ""); err == nil {
		t.Fatal("Upgrade(nil) succeeded")
	}
}

func createLegacyExecutorJournal(
	t *testing.T,
	root string,
	snapshot attemptdispatch.AssignmentSnapshot,
) {
	t.Helper()
	createExecutorJournalAtSchema(t, root, snapshot, 1)
}

func createEmptyExecutorJournalAtSchema(
	t *testing.T,
	root string,
	schemaVersion int,
) journalMetadata {
	t.Helper()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, journalFileName)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := openDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	createdAt := time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC)
	if err := initializeSchemaThrough(
		context.Background(),
		database,
		Config{ExecutorID: "executor-1"},
		openOptions{now: func() time.Time { return createdAt }, random: deterministicReader()},
		schemaVersion,
	); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	metadata, err := validateSchemaMetadata(context.Background(), database, schemaVersion)
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	return metadata
}

func createExecutorJournalAtSchema(
	t *testing.T,
	root string,
	snapshot attemptdispatch.AssignmentSnapshot,
	schemaVersion int,
) {
	t.Helper()
	if schemaVersion < 5 {
		snapshot = legacyAssignmentSnapshot(t, snapshot)
	} else if schemaVersion == 5 {
		snapshot = assignmentSnapshotV2(t, snapshot)
	}
	assignment, err := snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, journalFileName)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := openDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	options := openOptions{
		now:    func() time.Time { return assignment.Attempt.Lease.IssuedAt },
		random: deterministicReader(),
	}
	if err := initializeSchemaThrough(
		context.Background(),
		database,
		Config{ExecutorID: assignment.Proof.HolderID},
		options,
		schemaVersion,
	); err != nil {
		t.Fatal(err)
	}
	payload := snapshot.CanonicalJSON()
	payloadDigest := sha256.Sum256(payload)
	lease := assignment.Attempt.Lease
	if _, err := database.Exec(`
INSERT INTO executor_assignments (
    claim_id, assignment_digest, attempt_id, run_id, spec_digest,
    mutation_scope, lease_id, holder_id, lease_generation, fencing_token,
    issued_at, initial_expires_at, known_expires_at, admitted_at,
    payload, payload_sha256
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`,
		lease.ClaimID,
		snapshot.Digest(),
		assignment.Attempt.AttemptID,
		assignment.Attempt.RunID,
		assignment.Attempt.SpecDigest,
		assignment.Attempt.MutationScope,
		lease.LeaseID,
		lease.HolderID,
		lease.Generation,
		lease.FencingToken,
		canonicalTime(lease.IssuedAt),
		canonicalTime(lease.ExpiresAt),
		canonicalTime(lease.ExpiresAt),
		canonicalTime(lease.IssuedAt),
		payload,
		hex.EncodeToString(payloadDigest[:]),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`
INSERT INTO executor_heartbeat_state (
    claim_id, last_sequence, acknowledged_sequence
) VALUES (?, 0, 0)
`, lease.ClaimID); err != nil {
		t.Fatal(err)
	}
}

func legacyAssignmentSnapshot(
	t testing.TB,
	snapshot attemptdispatch.AssignmentSnapshot,
) attemptdispatch.AssignmentSnapshot {
	return unsequencedAssignmentSnapshot(
		t,
		snapshot,
		"pgdrill.controller-assignment/v1",
		false,
	)
}

func assignmentSnapshotV2(
	t testing.TB,
	snapshot attemptdispatch.AssignmentSnapshot,
) attemptdispatch.AssignmentSnapshot {
	return unsequencedAssignmentSnapshot(
		t,
		snapshot,
		"pgdrill.controller-assignment/v2",
		true,
	)
}

func unsequencedAssignmentSnapshot(
	t testing.TB,
	snapshot attemptdispatch.AssignmentSnapshot,
	schemaVersion string,
	retainController bool,
) attemptdispatch.AssignmentSnapshot {
	t.Helper()
	type assignmentParts struct {
		SchemaVersion string          `json:"schema_version"`
		Controller    json.RawMessage `json:"controller,omitempty"`
		Admission     json.RawMessage `json:"admission"`
		Attempt       json.RawMessage `json:"attempt"`
		Lease         json.RawMessage `json:"lease"`
		Run           json.RawMessage `json:"run"`
	}
	var current assignmentParts
	if err := json.Unmarshal(snapshot.CanonicalJSON(), &current); err != nil {
		t.Fatal(err)
	}
	if current.SchemaVersion == schemaVersion {
		return snapshot
	}
	type legacyAssignmentLease struct {
		ClaimID      string    `json:"claim_id"`
		LeaseID      string    `json:"lease_id"`
		HolderID     string    `json:"holder_id"`
		Generation   int64     `json:"generation"`
		FencingToken int64     `json:"fencing_token"`
		IssuedAt     time.Time `json:"issued_at"`
		ExpiresAt    time.Time `json:"expires_at"`
	}
	var legacyLease legacyAssignmentLease
	if err := json.Unmarshal(current.Lease, &legacyLease); err != nil {
		t.Fatal(err)
	}
	legacyLeasePayload, err := json.Marshal(legacyLease)
	if err != nil {
		t.Fatal(err)
	}
	controller := current.Controller
	if !retainController {
		controller = nil
	}
	legacyPayload, err := json.Marshal(assignmentParts{
		SchemaVersion: schemaVersion,
		Controller:    controller,
		Admission:     current.Admission,
		Attempt:       current.Attempt,
		Lease:         legacyLeasePayload,
		Run:           current.Run,
	})
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := attemptdispatch.ParseAssignmentSnapshot(legacyPayload)
	if err != nil {
		t.Fatal(err)
	}
	return legacy
}

func schemaV2ClaimResolution(
	t testing.TB,
	claim AssignmentClaim,
	resolvedAt time.Time,
) controllerstore.AttemptClaimResolution {
	t.Helper()
	return schemaLegacyClaimResolution(
		t,
		"pgdrill.controller-attempt-claim-resolution/v2",
		claim.ControllerID,
		claim.AssignmentEpoch,
		claim.AssignmentEpoch,
		claim,
		resolvedAt,
	)
}

func schemaV1ClaimResolution(
	t testing.TB,
	databaseID string,
	claim AssignmentClaim,
	resolvedAt time.Time,
) controllerstore.AttemptClaimResolution {
	t.Helper()
	return schemaLegacyClaimResolution(
		t,
		"pgdrill.controller-attempt-claim-resolution/v1",
		databaseID,
		"",
		"",
		claim,
		resolvedAt,
	)
}

func schemaLegacyClaimResolution(
	t testing.TB,
	schemaVersion string,
	databaseID string,
	claimEpoch string,
	controllerEpoch string,
	claim AssignmentClaim,
	resolvedAt time.Time,
) controllerstore.AttemptClaimResolution {
	t.Helper()
	type resolutionEnvelope struct {
		SchemaVersion   string                                       `json:"schema_version"`
		DatabaseID      string                                       `json:"database_id"`
		ClaimEpoch      string                                       `json:"claim_epoch,omitempty"`
		ControllerEpoch string                                       `json:"controller_epoch,omitempty"`
		Sequence        int64                                        `json:"sequence"`
		ClaimID         string                                       `json:"claim_id"`
		HolderID        string                                       `json:"holder_id"`
		LeaseDuration   int64                                        `json:"lease_duration_ns"`
		Disposition     controllerstore.AttemptClaimDisposition      `json:"disposition"`
		Lease           *controllerstore.AttemptClaimResolutionLease `json:"lease,omitempty"`
		InactiveEvent   *controllerstore.AttemptClaimResolutionEvent `json:"inactive_event,omitempty"`
		ResolvedAt      string                                       `json:"resolved_at"`
	}
	resolution := controllerstore.AttemptClaimResolution{
		DatabaseID:      databaseID,
		ClaimEpoch:      claimEpoch,
		ControllerEpoch: controllerEpoch,
		Sequence:        1,
		ClaimID:         claim.ClaimID,
		HolderID:        claim.HolderID,
		LeaseDuration:   claim.LeaseDuration,
		Disposition:     controllerstore.AttemptClaimUnassigned,
		ResolvedAt:      resolvedAt,
	}
	envelope, err := json.Marshal(resolutionEnvelope{
		SchemaVersion:   schemaVersion,
		DatabaseID:      resolution.DatabaseID,
		ClaimEpoch:      resolution.ClaimEpoch,
		ControllerEpoch: resolution.ControllerEpoch,
		Sequence:        resolution.Sequence,
		ClaimID:         resolution.ClaimID,
		HolderID:        resolution.HolderID,
		LeaseDuration:   int64(resolution.LeaseDuration),
		Disposition:     resolution.Disposition,
		ResolvedAt:      canonicalTime(resolution.ResolvedAt),
	})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(envelope)
	resolution.ResolutionID = hex.EncodeToString(digest[:])
	if err := resolution.Validate(); err != nil {
		t.Fatal(err)
	}
	return resolution
}

func createSchemaThreeExecutorJournalWithPendingClaim(t *testing.T, root string) AssignmentClaim {
	t.Helper()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, journalFileName)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := openDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	createdAt := time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC)
	if err := initializeSchemaThrough(
		context.Background(),
		database,
		Config{ExecutorID: "executor-1"},
		openOptions{now: func() time.Time { return createdAt }, random: deterministicReader()},
		3,
	); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	claim := AssignmentClaim{
		ClaimID:       "claim-000102030405060708090a0b",
		HolderID:      "executor-1",
		LeaseDuration: 5 * time.Minute,
		PreparedAt:    createdAt,
	}
	if _, err := database.Exec(`
UPDATE executor_startup_state
SET generation = 1, phase = 'unresolved'
WHERE singleton = 1
`); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	if _, err := database.Exec(`
INSERT INTO executor_assignment_claims (
    claim_id, holder_id, lease_duration_ns, prepared_at,
    assignment_digest, resolved_at
) VALUES (?, ?, ?, ?, NULL, NULL)
`, claim.ClaimID, claim.HolderID, int64(claim.LeaseDuration), canonicalTime(claim.PreparedAt)); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	return claim
}

func deterministicExecutorUpgradeOptions() upgradeOptions {
	return upgradeOptions{
		now: func() time.Time {
			return time.Date(2030, 8, 31, 1, 0, 0, 0, time.UTC)
		},
		random:        bytes.NewReader(make([]byte, 128)),
		executorBuild: testExecutorBuild,
	}
}
