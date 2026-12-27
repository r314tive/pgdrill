package controllerstore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	sqlite3driver "github.com/ncruces/go-sqlite3/driver"
	"github.com/r314tive/pgdrill/internal/durablefs"
	"github.com/r314tive/pgdrill/internal/filelock"
	"github.com/r314tive/pgdrill/internal/jsonutil"
	buildversion "github.com/r314tive/pgdrill/internal/version"
)

const (
	BackupManifestSchema  = "pgdrill.controller-backup/v1"
	maxBackupManifestSize = 64 << 10
	backupStepPages       = 256
)

// ErrInvalidBackup identifies a backup that fails manifest, digest, identity,
// or database verification.
var ErrInvalidBackup = errors.New("invalid controller backup")

// BackupManifest is the bounded completion record for one controller snapshot.
type BackupManifest struct {
	Schema          string `json:"schema"`
	DatabaseFile    string `json:"database_file"`
	DatabaseID      string `json:"database_id"`
	SchemaVersion   int    `json:"schema_version"`
	ControllerBuild string `json:"controller_build"`
	SQLiteVersion   string `json:"sqlite_version"`
	CreatedAt       string `json:"created_at"`
	SizeBytes       int64  `json:"size_bytes"`
	SHA256          string `json:"sha256"`
	Integrity       string `json:"integrity"`
}

// BackupArtifact identifies the two files published by a completed backup.
type BackupArtifact struct {
	Manifest     BackupManifest
	DatabasePath string
	ManifestPath string
}

type backupOptions struct {
	now             func() time.Time
	random          io.Reader
	controllerBuild string
	fileOperations  backupFileOperations
}

type backupFileOperations struct {
	link          func(string, string) error
	syncDirectory func(string) error
	remove        func(string) error
}

// Backup creates and verifies a consistent controller database snapshot. The
// manifest is published last and is the completion marker for the artifact.
func (s *Store) Backup(
	ctx context.Context,
	destinationDirectory string,
) (BackupArtifact, error) {
	return s.backup(ctx, destinationDirectory, backupOptions{
		now:             time.Now,
		random:          rand.Reader,
		controllerBuild: buildversion.String(),
	})
}

func (s *Store) backup(
	ctx context.Context,
	destinationDirectory string,
	options backupOptions,
) (BackupArtifact, error) {
	if ctx == nil {
		return BackupArtifact{}, fmt.Errorf("controller backup context is required")
	}
	if err := ctx.Err(); err != nil {
		return BackupArtifact{}, err
	}
	if err := buildversion.ValidateBuildIdentity(options.controllerBuild); err != nil {
		return BackupArtifact{}, fmt.Errorf("validate controller build identity: %w", err)
	}
	if options.now == nil {
		return BackupArtifact{}, fmt.Errorf("controller backup clock is required")
	}
	if options.random == nil {
		return BackupArtifact{}, fmt.Errorf("controller backup random source is required")
	}
	fileOperations := options.fileOperations.withDefaults()
	destinationDirectory, err := validateRoot(destinationDirectory)
	if err != nil {
		return BackupArtifact{}, fmt.Errorf("validate controller backup directory: %w", err)
	}
	canonicalDestination, err := canonicalPath(destinationDirectory)
	if err != nil {
		return BackupArtifact{}, fmt.Errorf("resolve controller backup directory: %w", err)
	}
	if err := s.validateBackupDestination(canonicalDestination); err != nil {
		return BackupArtifact{}, err
	}
	if err := ensurePrivateDirectory(destinationDirectory); err != nil {
		return BackupArtifact{}, fmt.Errorf("create controller backup directory: %w", err)
	}
	canonicalDestination, err = canonicalPath(destinationDirectory)
	if err != nil {
		return BackupArtifact{}, fmt.Errorf("resolve created controller backup directory: %w", err)
	}
	if err := s.validateBackupDestination(canonicalDestination); err != nil {
		return BackupArtifact{}, err
	}
	destinationDirectory = canonicalDestination

	var artifact BackupArtifact
	err = s.withDatabase(func(database *sql.DB) (operationErr error) {
		settings, err := validateConnectionSettings(ctx, database)
		if err != nil {
			return err
		}
		if settings.journalMode != "delete" {
			return fmt.Errorf("unsupported journal mode %q", settings.journalMode)
		}
		identity, err := readSchemaIdentity(ctx, database)
		if err != nil {
			return err
		}
		if identity.applicationID != applicationID ||
			identity.version < oldestSchema ||
			identity.version > currentSchema {
			return fmt.Errorf("%w: controller database identity changed", ErrWrongDatabase)
		}
		metadata, err := validateSchemaMetadata(ctx, database, identity.version)
		if err != nil {
			return err
		}
		var sqliteVersion string
		if err := database.QueryRowContext(ctx, `SELECT sqlite_version()`).Scan(&sqliteVersion); err != nil {
			return err
		}

		createdAt := options.now().UTC()
		if createdAt.IsZero() {
			return fmt.Errorf("controller backup creation time is required")
		}
		suffix, err := backupSuffix(options.random)
		if err != nil {
			return err
		}
		baseName := fmt.Sprintf(
			"controller-%s-%s-%s",
			metadata.databaseID,
			createdAt.Format("20060102T150405.000000000Z"),
			suffix,
		)
		finalDatabase := filepath.Join(destinationDirectory, baseName+".db")
		finalManifest := filepath.Join(destinationDirectory, baseName+".json")
		temporaryDatabase := filepath.Join(destinationDirectory, "."+baseName+".db.tmp")
		temporaryManifest := filepath.Join(destinationDirectory, "."+baseName+".json.tmp")
		if err := reservePrivateFile(temporaryDatabase, finalDatabase); err != nil {
			return err
		}
		if err := reservePrivateFile(temporaryManifest, finalManifest); err != nil {
			return errors.Join(err, fileOperations.remove(temporaryDatabase))
		}
		cleanupReserved := true
		defer func() {
			if operationErr != nil && cleanupReserved {
				operationErr = errors.Join(
					operationErr,
					fileOperations.remove(temporaryDatabase),
					fileOperations.remove(temporaryManifest),
				)
			}
		}()

		if err := onlineBackup(ctx, database, temporaryDatabase); err != nil {
			return fmt.Errorf("create online controller database snapshot: %w", err)
		}
		if err := syncPrivateFile(temporaryDatabase); err != nil {
			return fmt.Errorf("sync controller database snapshot: %w", err)
		}
		snapshot, err := inspectSnapshot(ctx, temporaryDatabase, identity.version)
		if err != nil {
			return fmt.Errorf("verify controller database snapshot: %w", err)
		}
		if snapshot.databaseID != metadata.databaseID || snapshot.schemaVersion != identity.version {
			return fmt.Errorf("%w: snapshot identity does not match source database", ErrInvalidBackup)
		}
		size, digest, err := hashPrivateFile(ctx, temporaryDatabase)
		if err != nil {
			return fmt.Errorf("hash controller database snapshot: %w", err)
		}
		manifest := BackupManifest{
			Schema:          BackupManifestSchema,
			DatabaseFile:    filepath.Base(finalDatabase),
			DatabaseID:      snapshot.databaseID,
			SchemaVersion:   snapshot.schemaVersion,
			ControllerBuild: options.controllerBuild,
			SQLiteVersion:   sqliteVersion,
			CreatedAt:       createdAt.Format(time.RFC3339Nano),
			SizeBytes:       size,
			SHA256:          "sha256:" + digest,
			Integrity:       "ok",
		}
		if err := validateBackupManifest(manifest); err != nil {
			return err
		}
		if err := writeBackupManifest(temporaryManifest, manifest); err != nil {
			return err
		}

		if err := publishBackupFiles(
			temporaryDatabase,
			finalDatabase,
			temporaryManifest,
			finalManifest,
			fileOperations,
		); err != nil {
			return err
		}
		cleanupReserved = false
		artifact = BackupArtifact{
			Manifest:     manifest,
			DatabasePath: finalDatabase,
			ManifestPath: finalManifest,
		}
		return nil
	})
	if err != nil {
		return BackupArtifact{}, fmt.Errorf("back up controller store: %w", err)
	}
	return artifact, nil
}

func (operations backupFileOperations) withDefaults() backupFileOperations {
	if operations.link == nil {
		operations.link = os.Link
	}
	if operations.syncDirectory == nil {
		operations.syncDirectory = durablefs.SyncDirectory
	}
	if operations.remove == nil {
		operations.remove = durablefs.Remove
	}
	return operations
}

func publishBackupFiles(
	temporaryDatabase string,
	finalDatabase string,
	temporaryManifest string,
	finalManifest string,
	operations backupFileOperations,
) error {
	databaseCreated, err := publishBackupFile(temporaryDatabase, finalDatabase, operations)
	if err != nil {
		if !databaseCreated {
			return fmt.Errorf("publish controller database snapshot: %w", err)
		}
		return errors.Join(
			fmt.Errorf("persist controller database snapshot publication: %w", err),
			operations.remove(finalDatabase),
		)
	}
	manifestCreated, err := publishBackupFile(temporaryManifest, finalManifest, operations)
	if err != nil {
		if manifestCreated {
			publicationErr := fmt.Errorf("persist controller backup manifest publication: %w", err)
			if removeManifestErr := operations.remove(finalManifest); removeManifestErr != nil {
				return errors.Join(publicationErr, removeManifestErr)
			}
			return errors.Join(publicationErr, operations.remove(finalDatabase))
		}
		return errors.Join(
			fmt.Errorf("publish controller backup manifest: %w", err),
			operations.remove(finalDatabase),
		)
	}
	return nil
}

func publishBackupFile(source, target string, operations backupFileOperations) (bool, error) {
	if err := operations.link(source, target); err != nil {
		return false, err
	}
	if err := operations.syncDirectory(filepath.Dir(target)); err != nil {
		return true, err
	}
	if err := operations.remove(source); err != nil {
		return true, err
	}
	return true, nil
}

func (s *Store) validateBackupDestination(destination string) error {
	if s == nil {
		return ErrClosed
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return ErrClosed
	}
	inside, err := pathWithin(s.root, destination)
	if err != nil {
		return fmt.Errorf("compare controller store and backup directories: %w", err)
	}
	if inside {
		return fmt.Errorf("controller backups must be stored outside the controller state directory")
	}
	return nil
}

func backupSuffix(random io.Reader) (string, error) {
	buffer := make([]byte, 8)
	if _, err := io.ReadFull(random, buffer); err != nil {
		return "", fmt.Errorf("generate controller backup identity: %w", err)
	}
	return hex.EncodeToString(buffer), nil
}

func reservePrivateFile(temporary, final string) error {
	if _, err := os.Lstat(final); err == nil {
		return fmt.Errorf("controller backup destination already exists: %s", final)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := filelock.OpenPrivate(temporary, os.O_CREATE|os.O_EXCL|os.O_RDWR)
	if err != nil {
		return fmt.Errorf("reserve controller backup file: %w", err)
	}
	return file.Close()
}

func onlineBackup(ctx context.Context, database *sql.DB, destination string) error {
	connection, err := database.Conn(ctx)
	if err != nil {
		return err
	}
	defer connection.Close() //nolint:errcheck
	return connection.Raw(func(raw any) (returnErr error) {
		driverConnection, ok := raw.(sqlite3driver.Conn)
		if !ok {
			return fmt.Errorf("unexpected SQLite driver connection %T", raw)
		}
		backup, err := driverConnection.Raw().BackupInit("main", fileURI(destination))
		if err != nil {
			return err
		}
		defer func() {
			returnErr = errors.Join(returnErr, backup.Close())
		}()
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			done, err := backup.Step(backupStepPages)
			if err != nil {
				return err
			}
			if done {
				return nil
			}
		}
	})
}

func fileURI(path string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
}

type snapshotMetadata struct {
	databaseID    string
	schemaVersion int
}

func inspectSnapshot(ctx context.Context, path string, expectedSchema int) (snapshotMetadata, error) {
	if err := requirePrivateFileReadOnly(path); err != nil {
		return snapshotMetadata{}, err
	}
	database, err := openDatabase(path, true)
	if err != nil {
		return snapshotMetadata{}, err
	}
	defer database.Close() //nolint:errcheck
	tx, err := database.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return snapshotMetadata{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	metadata, err := verifyControllerSchemaSnapshot(ctx, tx, expectedSchema, verifyOptions{})
	if err != nil {
		return snapshotMetadata{}, fmt.Errorf("%w: %w", ErrInvalidBackup, err)
	}
	if err := tx.Commit(); err != nil {
		return snapshotMetadata{}, err
	}
	return snapshotMetadata{databaseID: metadata.databaseID, schemaVersion: metadata.schema}, nil
}

func requirePrivateFileReadOnly(path string) error {
	file, err := filelock.OpenPrivate(path, os.O_RDONLY)
	if err != nil {
		return err
	}
	return file.Close()
}

func syncPrivateFile(path string) error {
	file, err := filelock.OpenPrivate(path, os.O_RDWR)
	if err != nil {
		return err
	}
	syncErr := file.Sync()
	closeErr := file.Close()
	return errors.Join(syncErr, closeErr)
}

func hashPrivateFile(ctx context.Context, path string) (int64, string, error) {
	file, err := filelock.OpenPrivate(path, os.O_RDONLY)
	if err != nil {
		return 0, "", err
	}
	hasher := sha256.New()
	written, copyErr := io.CopyBuffer(hasher, &contextReader{ctx: ctx, reader: file}, make([]byte, 32<<10))
	closeErr := file.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return 0, "", err
	}
	return written, hex.EncodeToString(hasher.Sum(nil)), nil
}

func writeBackupManifest(temporary string, manifest BackupManifest) error {
	payload, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("encode controller backup manifest: %w", err)
	}
	payload = append(payload, '\n')
	if len(payload) > maxBackupManifestSize {
		return fmt.Errorf("controller backup manifest exceeds %d bytes", maxBackupManifestSize)
	}
	file, err := filelock.OpenPrivate(temporary, os.O_WRONLY)
	if err != nil {
		return fmt.Errorf("create controller backup manifest: %w", err)
	}
	_, writeErr := file.Write(payload)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return fmt.Errorf("write controller backup manifest: %w", err)
	}
	return nil
}

func validateBackupManifest(manifest BackupManifest) error {
	if manifest.Schema != BackupManifestSchema {
		return fmt.Errorf("%w: manifest schema is %q", ErrInvalidBackup, manifest.Schema)
	}
	if filepath.Base(manifest.DatabaseFile) != manifest.DatabaseFile ||
		manifest.DatabaseFile == "." ||
		manifest.DatabaseFile == ".." ||
		!strings.HasSuffix(manifest.DatabaseFile, ".db") {
		return fmt.Errorf("%w: invalid database file name", ErrInvalidBackup)
	}
	decodedID, err := hex.DecodeString(manifest.DatabaseID)
	if err != nil || len(decodedID) != databaseIdentityLen || manifest.DatabaseID != strings.ToLower(manifest.DatabaseID) {
		return fmt.Errorf("%w: invalid database identity", ErrInvalidBackup)
	}
	if manifest.SchemaVersion < oldestSchema || manifest.SchemaVersion > currentSchema {
		return fmt.Errorf("%w: unsupported schema version %d", ErrInvalidBackup, manifest.SchemaVersion)
	}
	if err := buildversion.ValidateBuildIdentity(manifest.ControllerBuild); err != nil {
		return fmt.Errorf("%w: invalid controller build identity: %v", ErrInvalidBackup, err)
	}
	if strings.TrimSpace(manifest.SQLiteVersion) == "" || manifest.SQLiteVersion != strings.TrimSpace(manifest.SQLiteVersion) {
		return fmt.Errorf("%w: invalid SQLite version", ErrInvalidBackup)
	}
	if _, err := parseCanonicalTime(manifest.CreatedAt); err != nil {
		return fmt.Errorf("%w: invalid creation time: %v", ErrInvalidBackup, err)
	}
	if manifest.SizeBytes <= 0 {
		return fmt.Errorf("%w: invalid database size %d", ErrInvalidBackup, manifest.SizeBytes)
	}
	const prefix = "sha256:"
	digest := strings.TrimPrefix(manifest.SHA256, prefix)
	decodedDigest, err := hex.DecodeString(digest)
	if !strings.HasPrefix(manifest.SHA256, prefix) || err != nil || len(decodedDigest) != sha256.Size || digest != strings.ToLower(digest) {
		return fmt.Errorf("%w: invalid SHA-256 digest", ErrInvalidBackup)
	}
	if manifest.Integrity != "ok" {
		return fmt.Errorf("%w: integrity status is %q", ErrInvalidBackup, manifest.Integrity)
	}
	return nil
}

// VerifyBackup verifies a completed backup manifest and its database snapshot.
func VerifyBackup(ctx context.Context, manifestPath string) (BackupManifest, error) {
	if ctx == nil {
		return BackupManifest{}, fmt.Errorf("controller backup context is required")
	}
	if err := ctx.Err(); err != nil {
		return BackupManifest{}, err
	}
	if strings.TrimSpace(manifestPath) == "" {
		return BackupManifest{}, fmt.Errorf("controller backup manifest path is required")
	}
	manifestPath = filepath.Clean(manifestPath)
	if !filepath.IsAbs(manifestPath) {
		return BackupManifest{}, fmt.Errorf("controller backup manifest path must be absolute")
	}
	directory := filepath.Dir(manifestPath)
	if err := requirePrivateDirectory(directory); err != nil {
		return BackupManifest{}, fmt.Errorf("validate controller backup directory: %w", err)
	}
	payload, err := readPrivateFile(manifestPath, maxBackupManifestSize)
	if err != nil {
		return BackupManifest{}, fmt.Errorf("read controller backup manifest: %w", err)
	}
	var manifest BackupManifest
	if err := jsonutil.DecodeOneStrict(payload, &manifest); err != nil {
		return BackupManifest{}, fmt.Errorf("%w: parse manifest: %v", ErrInvalidBackup, err)
	}
	if err := validateBackupManifest(manifest); err != nil {
		return BackupManifest{}, err
	}
	databasePath := filepath.Join(directory, manifest.DatabaseFile)
	size, digest, err := hashPrivateFile(ctx, databasePath)
	if err != nil {
		return BackupManifest{}, fmt.Errorf("hash controller backup database: %w", err)
	}
	if size != manifest.SizeBytes || "sha256:"+digest != manifest.SHA256 {
		return BackupManifest{}, fmt.Errorf("%w: database size or digest does not match manifest", ErrInvalidBackup)
	}
	snapshot, err := inspectSnapshot(ctx, databasePath, manifest.SchemaVersion)
	if err != nil {
		return BackupManifest{}, fmt.Errorf("%w: verify database snapshot: %v", ErrInvalidBackup, err)
	}
	if snapshot.databaseID != manifest.DatabaseID || snapshot.schemaVersion != manifest.SchemaVersion {
		return BackupManifest{}, fmt.Errorf("%w: database identity does not match manifest", ErrInvalidBackup)
	}
	secondSize, secondDigest, err := hashPrivateFile(ctx, databasePath)
	if err != nil {
		return BackupManifest{}, fmt.Errorf("rehash controller backup database: %w", err)
	}
	if secondSize != size || secondDigest != digest {
		return BackupManifest{}, fmt.Errorf("%w: database changed during verification", ErrInvalidBackup)
	}
	return manifest, nil
}

func readPrivateFile(path string, maxBytes int) ([]byte, error) {
	file, err := filelock.OpenPrivate(path, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer file.Close() //nolint:errcheck
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > int64(maxBytes) {
		return nil, fmt.Errorf("file exceeds %d bytes", maxBytes)
	}
	payload, err := io.ReadAll(io.LimitReader(file, int64(maxBytes)+1))
	if err != nil {
		return nil, err
	}
	if len(payload) > maxBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxBytes)
	}
	return payload, nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (reader *contextReader) Read(buffer []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	return reader.reader.Read(buffer)
}
