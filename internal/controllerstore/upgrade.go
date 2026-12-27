package controllerstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/r314tive/pgdrill/internal/filelock"
	buildversion "github.com/r314tive/pgdrill/internal/version"
)

// ErrNoUpgradeRequired identifies a store that already uses the current
// schema. No backup or database mutation is performed in this case.
var ErrNoUpgradeRequired = errors.New("controller database is already current")

type upgradeOptions struct {
	now             func() time.Time
	random          io.Reader
	controllerBuild string
	fileOperations  backupFileOperations
	fault           func(string)
}

// Upgrade creates a verified pre-upgrade backup and transactionally migrates
// one supported older controller database to the current schema. The database
// remains exclusively locked for the complete backup and migration sequence.
func Upgrade(
	ctx context.Context,
	root string,
	backupDirectory string,
) (BackupArtifact, error) {
	return upgrade(ctx, root, backupDirectory, upgradeOptions{
		now:             time.Now,
		random:          rand.Reader,
		controllerBuild: buildversion.String(),
	})
}

func upgrade(
	ctx context.Context,
	root string,
	backupDirectory string,
	options upgradeOptions,
) (_ BackupArtifact, returnErr error) {
	if ctx == nil {
		return BackupArtifact{}, fmt.Errorf("controller upgrade context is required")
	}
	if err := ctx.Err(); err != nil {
		return BackupArtifact{}, err
	}
	if options.now == nil {
		return BackupArtifact{}, fmt.Errorf("controller upgrade clock is required")
	}
	if options.random == nil {
		return BackupArtifact{}, fmt.Errorf("controller upgrade random source is required")
	}
	if err := buildversion.ValidateBuildIdentity(options.controllerBuild); err != nil {
		return BackupArtifact{}, fmt.Errorf("validate controller build identity: %w", err)
	}
	root, err := validateRoot(root)
	if err != nil {
		return BackupArtifact{}, err
	}
	if err := requirePrivateDirectory(root); err != nil {
		return BackupArtifact{}, fmt.Errorf("validate controller store directory: %w", err)
	}
	root, err = canonicalPath(root)
	if err != nil {
		return BackupArtifact{}, fmt.Errorf("resolve controller store directory: %w", err)
	}
	if err := requirePrivateDirectory(root); err != nil {
		return BackupArtifact{}, fmt.Errorf("validate resolved controller store directory: %w", err)
	}

	lock, err := filelock.OpenPrivate(filepath.Join(root, lockFileName), os.O_CREATE|os.O_RDWR)
	if err != nil {
		return BackupArtifact{}, fmt.Errorf("open controller store lock: %w", err)
	}
	lockOwnedByStore := false
	defer func() {
		if returnErr != nil && !lockOwnedByStore {
			returnErr = errors.Join(returnErr, lock.Close())
		}
	}()
	if err := filelock.Lock(ctx, lock, filelock.Exclusive); err != nil {
		return BackupArtifact{}, fmt.Errorf("lock controller store: %w", err)
	}
	defer func() {
		if returnErr != nil && !lockOwnedByStore {
			returnErr = errors.Join(returnErr, filelock.Unlock(lock))
		}
	}()
	if err := rejectPendingRestore(root); err != nil {
		return BackupArtifact{}, err
	}

	path := filepath.Join(root, databaseFileName)
	if err := requirePrivateFile(path); err != nil {
		return BackupArtifact{}, fmt.Errorf("open controller database file: %w", err)
	}
	database, err := openDatabase(path, false)
	if err != nil {
		return BackupArtifact{}, fmt.Errorf("open controller database: %w", err)
	}
	store := &Store{root: root, path: path, database: database, lock: lock}
	lockOwnedByStore = true
	defer func() {
		returnErr = errors.Join(returnErr, store.Close())
	}()

	if err := database.PingContext(ctx); err != nil {
		return BackupArtifact{}, fmt.Errorf("connect to controller database: %w", err)
	}
	if _, err := validateConnectionSettings(ctx, database); err != nil {
		return BackupArtifact{}, fmt.Errorf("validate controller database settings: %w", err)
	}
	identity, err := readSchemaIdentity(ctx, database)
	if err != nil {
		return BackupArtifact{}, fmt.Errorf("read controller database identity: %w", err)
	}
	if identity.applicationID != applicationID {
		return BackupArtifact{}, fmt.Errorf("%w: application_id is %d", ErrWrongDatabase, identity.applicationID)
	}
	if identity.version == currentSchema {
		if err := verifyCurrentDatabase(ctx, database); err != nil {
			return BackupArtifact{}, err
		}
		return BackupArtifact{}, ErrNoUpgradeRequired
	}
	if identity.version < oldestSchema || identity.version > currentSchema {
		return BackupArtifact{}, fmt.Errorf(
			"%w: schema version is %d, supported range is %d-%d",
			ErrUnsupportedSchema,
			identity.version,
			oldestSchema,
			currentSchema,
		)
	}
	metadata, err := validateSchemaMetadata(ctx, database, identity.version)
	if err != nil {
		return BackupArtifact{}, err
	}

	artifact, err := store.backup(ctx, backupDirectory, backupOptions{
		now:             options.now,
		random:          options.random,
		controllerBuild: options.controllerBuild,
		fileOperations:  options.fileOperations,
	})
	if err != nil {
		return BackupArtifact{}, fmt.Errorf("create pre-upgrade controller backup: %w", err)
	}
	if options.fault != nil {
		options.fault("after-backup")
	}
	verifiedManifest, err := VerifyBackup(ctx, artifact.ManifestPath)
	if err != nil {
		return artifact, fmt.Errorf("verify published pre-upgrade controller backup: %w", err)
	}
	if verifiedManifest != artifact.Manifest {
		return artifact, fmt.Errorf("verify published pre-upgrade controller backup: manifest changed after publication")
	}
	if err := ctx.Err(); err != nil {
		return artifact, err
	}
	migrationTime := options.now().UTC()
	if migrationTime.IsZero() {
		return artifact, fmt.Errorf("controller migration time is required")
	}
	latestMigration, err := latestMigrationTime(ctx, database)
	if err != nil {
		return artifact, err
	}
	if migrationTime.Before(metadata.createdAt) || migrationTime.Before(latestMigration) {
		return artifact, fmt.Errorf("controller migration time precedes existing database state")
	}
	if err := applyPendingMigrations(ctx, database, identity.version, migrationTime, options.fault); err != nil {
		return artifact, fmt.Errorf("migrate controller database: %w", err)
	}
	if err := verifyCurrentDatabase(ctx, database); err != nil {
		return artifact, fmt.Errorf("verify migrated controller database: %w", err)
	}
	return artifact, nil
}

func latestMigrationTime(ctx context.Context, queryer schemaQueryer) (time.Time, error) {
	var value string
	if err := queryer.QueryRowContext(ctx, `
SELECT applied_at
FROM controller_schema_migrations
ORDER BY version DESC
LIMIT 1
`).Scan(&value); err != nil {
		return time.Time{}, fmt.Errorf("read latest controller migration time: %w", err)
	}
	parsed, err := parseCanonicalTime(value)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse latest controller migration time: %w", err)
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
	if identity.applicationID != applicationID || identity.version != fromVersion {
		return fmt.Errorf("%w: controller database identity changed before migration", ErrWrongDatabase)
	}
	if _, err := validateSchemaMetadata(ctx, tx, fromVersion); err != nil {
		return err
	}
	canonicalTime := appliedAt.Format(time.RFC3339Nano)
	for _, migration := range schemaMigrations {
		if migration.version <= fromVersion {
			continue
		}
		if _, err := tx.ExecContext(ctx, migration.statement); err != nil {
			return fmt.Errorf("apply migration %d (%s): %w", migration.version, migration.name, err)
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO controller_schema_migrations (
    version,
    name,
    checksum,
    applied_at
) VALUES (?, ?, ?, ?)
`, migration.version, migration.name, migrationChecksum(migration.statement), canonicalTime); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE controller_metadata
SET schema_version = ?
WHERE singleton = 1 AND schema_version = ?
`, currentSchema, fromVersion); err != nil {
		return err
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
