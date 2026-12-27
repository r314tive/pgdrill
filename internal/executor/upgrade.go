package executor

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/r314tive/pgdrill/internal/filelock"
	buildversion "github.com/r314tive/pgdrill/internal/version"
)

// ErrNoJournalUpgradeRequired identifies a journal that already uses the
// current schema. No backup or database mutation is performed in this case.
var ErrNoJournalUpgradeRequired = errors.New("executor journal is already current")

type upgradeOptions struct {
	now           func() time.Time
	random        io.Reader
	executorBuild string
	files         backupFileOperations
	fault         func(string)
}

// Upgrade creates and verifies a pre-upgrade backup, then transactionally
// migrates one supported older executor journal to the current schema.
func Upgrade(
	ctx context.Context,
	root string,
	backupDirectory string,
) (BackupArtifact, error) {
	return upgrade(ctx, root, backupDirectory, upgradeOptions{
		now:           time.Now,
		random:        rand.Reader,
		executorBuild: buildversion.String(),
	})
}

func upgrade(
	ctx context.Context,
	root string,
	backupDirectory string,
	options upgradeOptions,
) (_ BackupArtifact, returnErr error) {
	if ctx == nil {
		return BackupArtifact{}, fmt.Errorf("executor journal upgrade context is required")
	}
	if err := ctx.Err(); err != nil {
		return BackupArtifact{}, err
	}
	if options.now == nil {
		return BackupArtifact{}, fmt.Errorf("executor journal upgrade clock is required")
	}
	if options.random == nil {
		return BackupArtifact{}, fmt.Errorf("executor journal upgrade random source is required")
	}
	if err := buildversion.ValidateBuildIdentity(options.executorBuild); err != nil {
		return BackupArtifact{}, fmt.Errorf("validate executor build identity: %w", err)
	}
	if strings.TrimSpace(root) == "" {
		return BackupArtifact{}, fmt.Errorf("executor journal directory is required")
	}
	root = filepath.Clean(root)
	if !filepath.IsAbs(root) || filepath.Dir(root) == root {
		return BackupArtifact{}, fmt.Errorf(
			"executor journal directory must be an absolute non-root path: %s",
			root,
		)
	}
	if err := requirePrivateDirectory(root); err != nil {
		return BackupArtifact{}, fmt.Errorf("validate executor journal directory: %w", err)
	}
	canonicalRoot, err := canonicalDirectory(root)
	if err != nil {
		return BackupArtifact{}, fmt.Errorf("resolve executor journal directory: %w", err)
	}
	if err := requirePrivateDirectory(canonicalRoot); err != nil {
		return BackupArtifact{}, fmt.Errorf("validate resolved executor journal directory: %w", err)
	}
	root = canonicalRoot

	lock, err := filelock.OpenPrivate(filepath.Join(root, lockFileName), os.O_CREATE|os.O_RDWR)
	if err != nil {
		return BackupArtifact{}, fmt.Errorf("open executor journal lock: %w", err)
	}
	lockOwnedByJournal := false
	defer func() {
		if returnErr != nil && !lockOwnedByJournal {
			returnErr = errors.Join(returnErr, lock.Close())
		}
	}()
	if err := filelock.Lock(ctx, lock, filelock.Exclusive); err != nil {
		return BackupArtifact{}, fmt.Errorf("lock executor journal: %w", err)
	}
	defer func() {
		if returnErr != nil && !lockOwnedByJournal {
			returnErr = errors.Join(returnErr, filelock.Unlock(lock))
		}
	}()
	if err := rejectPendingRestore(root); err != nil {
		return BackupArtifact{}, err
	}

	path := filepath.Join(root, journalFileName)
	if err := requirePrivateFile(path); err != nil {
		return BackupArtifact{}, fmt.Errorf("open executor journal file: %w", err)
	}
	database, err := openDatabase(path)
	if err != nil {
		return BackupArtifact{}, fmt.Errorf("open executor journal database: %w", err)
	}
	journal := &Journal{
		database: database,
		lock:     lock,
		root:     root,
		path:     path,
		now:      options.now,
		random:   options.random,
	}
	lockOwnedByJournal = true
	defer func() {
		returnErr = errors.Join(returnErr, journal.Close())
	}()

	if err := database.PingContext(ctx); err != nil {
		return BackupArtifact{}, fmt.Errorf("connect to executor journal: %w", err)
	}
	if _, err := validateDatabaseSettings(ctx, database, false); err != nil {
		return BackupArtifact{}, fmt.Errorf("validate executor journal settings: %w", err)
	}
	identity, err := readSchemaIdentity(ctx, database)
	if err != nil {
		return BackupArtifact{}, fmt.Errorf("read executor journal identity: %w", err)
	}
	if identity.applicationID != executorApplicationID {
		return BackupArtifact{}, fmt.Errorf(
			"%w: application_id is %d",
			ErrWrongJournal,
			identity.applicationID,
		)
	}
	if identity.version < oldestSchema || identity.version > currentSchema {
		return BackupArtifact{}, fmt.Errorf(
			"%w: schema version is %d, supported range is %d-%d",
			ErrUnsupportedJournalSchema,
			identity.version,
			oldestSchema,
			currentSchema,
		)
	}
	metadata, err := validateSchemaMetadata(ctx, database, identity.version)
	if err != nil {
		return BackupArtifact{}, err
	}
	journal.journalID = metadata.journalID
	journal.executorID = metadata.executorID
	if identity.version == currentSchema {
		if err := verifyJournalMode(ctx, database, metadata, false); err != nil {
			return BackupArtifact{}, err
		}
		return BackupArtifact{}, ErrNoJournalUpgradeRequired
	}

	artifact, err := journal.backup(ctx, backupDirectory, backupOptions{
		now:            options.now,
		random:         options.random,
		executorBuild:  options.executorBuild,
		expectedSchema: identity.version,
		files:          options.files,
	})
	if err != nil {
		return BackupArtifact{}, fmt.Errorf("create pre-upgrade executor journal backup: %w", err)
	}
	if options.fault != nil {
		options.fault("after-backup")
	}
	verified, err := VerifyBackup(ctx, artifact.ManifestPath)
	if err != nil {
		return artifact, fmt.Errorf("verify published pre-upgrade executor journal backup: %w", err)
	}
	if verified != artifact.Manifest {
		return artifact, fmt.Errorf(
			"verify published pre-upgrade executor journal backup: manifest changed after publication",
		)
	}
	if err := ctx.Err(); err != nil {
		return artifact, err
	}
	appliedAt := options.now().UTC()
	if appliedAt.IsZero() {
		return artifact, fmt.Errorf("executor journal migration time is required")
	}
	latest, err := latestMigrationTime(ctx, database)
	if err != nil {
		return artifact, err
	}
	if appliedAt.Before(metadata.createdAt) || appliedAt.Before(latest) {
		return artifact, fmt.Errorf("executor journal migration time precedes existing journal state")
	}
	if err := applyPendingMigrations(
		ctx,
		database,
		identity.version,
		appliedAt,
		options.fault,
	); err != nil {
		return artifact, fmt.Errorf("migrate executor journal: %w", err)
	}
	currentMetadata := metadata
	currentMetadata.schema = currentSchema
	if err := verifyJournalMode(ctx, database, currentMetadata, false); err != nil {
		return artifact, fmt.Errorf("verify migrated executor journal: %w", err)
	}
	return artifact, nil
}

func latestMigrationTime(ctx context.Context, queryer schemaQueryer) (time.Time, error) {
	var value string
	if err := queryer.QueryRowContext(ctx, `
SELECT applied_at
FROM executor_schema_migrations
ORDER BY version DESC
LIMIT 1
`).Scan(&value); err != nil {
		return time.Time{}, fmt.Errorf("read latest executor journal migration time: %w", err)
	}
	parsed, err := parseCanonicalTime(value)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse latest executor journal migration time: %w", err)
	}
	return parsed, nil
}

func applyPendingMigrations(
	ctx context.Context,
	database *sql.DB,
	fromVersion int,
	appliedAt time.Time,
	fault func(string),
) error {
	tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck

	identity, err := readSchemaIdentity(ctx, tx)
	if err != nil {
		return err
	}
	if identity.applicationID != executorApplicationID || identity.version != fromVersion {
		return fmt.Errorf("%w: executor journal identity changed before migration", ErrWrongJournal)
	}
	if _, err := validateSchemaMetadata(ctx, tx, fromVersion); err != nil {
		return err
	}
	canonicalAppliedAt := appliedAt.Format(time.RFC3339Nano)
	for _, migration := range schemaMigrations {
		if migration.version <= fromVersion {
			continue
		}
		if _, err := tx.ExecContext(ctx, migration.statement); err != nil {
			return fmt.Errorf(
				"apply migration %d (%s): %w",
				migration.version,
				migration.name,
				err,
			)
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO executor_schema_migrations (
    version, name, checksum, applied_at
) VALUES (?, ?, ?, ?)
`, migration.version, migration.name, migrationChecksum(migration.statement), canonicalAppliedAt); err != nil {
			return err
		}
	}
	if fromVersion < 5 {
		var legacyPending int
		if err := tx.QueryRowContext(ctx, `
SELECT count(*)
FROM executor_assignment_claims
WHERE resolution_kind IS NULL AND
      (controller_id IS NULL OR assignment_epoch IS NULL)
`).Scan(&legacyPending); err != nil {
			return err
		}
		if legacyPending != 0 {
			return fmt.Errorf(
				"%w: resolve or replace the legacy pending journal before upgrade",
				ErrAssignmentClaimEpochRequired,
			)
		}
	}
	if fromVersion < 6 {
		var pendingWithoutSequence int
		if err := tx.QueryRowContext(ctx, `
SELECT count(*)
FROM executor_assignment_claims
WHERE resolution_kind IS NULL AND
      (claim_stream_id IS NULL OR claim_sequence IS NULL)
`).Scan(&pendingWithoutSequence); err != nil {
			return err
		}
		if pendingWithoutSequence != 0 {
			return fmt.Errorf(
				"%w: resolve or replace the pending journal before upgrade",
				ErrAssignmentClaimSequenceRequired,
			)
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO executor_claim_stream_state (
    singleton, stream_id, last_sequence, preserved_through_sequence,
    last_prepared_at
)
SELECT 1, journal_id, 0, 0, NULL
FROM executor_metadata
WHERE singleton = 1
`); err != nil {
			return err
		}
	}
	metadataUpdate, err := tx.ExecContext(ctx, `
UPDATE executor_metadata
SET schema_version = ?
WHERE singleton = 1 AND schema_version = ?
`, currentSchema, fromVersion)
	if err != nil {
		return err
	}
	changed, err := metadataUpdate.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return fmt.Errorf("%w: executor journal metadata changed before migration", ErrWrongJournal)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version=%d`, currentSchema)); err != nil {
		return err
	}
	if _, err := validateSchemaMetadata(ctx, tx, currentSchema); err != nil {
		return err
	}
	if fault != nil {
		fault("before-migration-commit")
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if fault != nil {
		fault("after-migration-commit")
	}
	return nil
}
