package executor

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

	"github.com/ncruces/go-sqlite3"
	sqlite3driver "github.com/ncruces/go-sqlite3/driver"
	"github.com/r314tive/pgdrill/internal/durablefs"
	"github.com/r314tive/pgdrill/internal/filelock"
	"github.com/r314tive/pgdrill/internal/jsonutil"
	buildversion "github.com/r314tive/pgdrill/internal/version"
)

const (
	BackupManifestSchema  = "pgdrill.executor-journal-backup/v1"
	maxBackupManifestSize = 64 << 10
	backupStepPages       = 256
)

// ErrInvalidBackup identifies an executor backup whose manifest, digest,
// identity, or journal content cannot be verified.
var ErrInvalidBackup = errors.New("invalid executor journal backup")

// BackupManifest is the bounded completion record for one journal snapshot.
type BackupManifest struct {
	Schema        string `json:"schema"`
	DatabaseFile  string `json:"database_file"`
	JournalID     string `json:"journal_id"`
	ExecutorID    string `json:"executor_id"`
	SchemaVersion int    `json:"schema_version"`
	ExecutorBuild string `json:"executor_build"`
	SQLiteVersion string `json:"sqlite_version"`
	CreatedAt     string `json:"created_at"`
	SizeBytes     int64  `json:"size_bytes"`
	SHA256        string `json:"sha256"`
	Integrity     string `json:"integrity"`
}

// BackupArtifact identifies the snapshot and its manifest.
type BackupArtifact struct {
	Manifest     BackupManifest
	DatabasePath string
	ManifestPath string
}

type backupOptions struct {
	now            func() time.Time
	random         io.Reader
	executorBuild  string
	expectedSchema int
	snapshot       func(context.Context, string, string) error
	files          backupFileOperations
}

type backupFileOperations struct {
	link          func(string, string) error
	syncDirectory func(string) error
	remove        func(string) error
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

// Backup creates and verifies a consistent online snapshot. The manifest is
// published last and is the completion marker for the artifact pair.
func (j *Journal) Backup(
	ctx context.Context,
	destinationDirectory string,
) (BackupArtifact, error) {
	return j.backup(ctx, destinationDirectory, backupOptions{
		now:           time.Now,
		random:        rand.Reader,
		executorBuild: buildversion.String(),
	})
}

func (j *Journal) backup(
	ctx context.Context,
	destinationDirectory string,
	options backupOptions,
) (artifact BackupArtifact, returnErr error) {
	if ctx == nil {
		return BackupArtifact{}, fmt.Errorf("executor journal backup context is required")
	}
	if err := ctx.Err(); err != nil {
		return BackupArtifact{}, err
	}
	if options.now == nil {
		return BackupArtifact{}, fmt.Errorf("executor journal backup clock is required")
	}
	if options.random == nil {
		return BackupArtifact{}, fmt.Errorf("executor journal backup random source is required")
	}
	if err := buildversion.ValidateBuildIdentity(options.executorBuild); err != nil {
		return BackupArtifact{}, fmt.Errorf("validate executor build identity: %w", err)
	}
	destinationDirectory, err := validateBackupDirectory(destinationDirectory)
	if err != nil {
		return BackupArtifact{}, err
	}
	canonicalDestination, err := canonicalPath(destinationDirectory)
	if err != nil {
		return BackupArtifact{}, fmt.Errorf("resolve executor backup directory: %w", err)
	}
	if err := j.validateBackupDestination(canonicalDestination); err != nil {
		return BackupArtifact{}, err
	}
	if err := ensurePrivateDirectory(destinationDirectory); err != nil {
		return BackupArtifact{}, fmt.Errorf("create executor backup directory: %w", err)
	}
	canonicalDestination, err = canonicalPath(destinationDirectory)
	if err != nil {
		return BackupArtifact{}, fmt.Errorf("resolve created executor backup directory: %w", err)
	}
	if err := j.validateBackupDestination(canonicalDestination); err != nil {
		return BackupArtifact{}, err
	}
	destinationDirectory = canonicalDestination
	files := options.files.withDefaults()
	snapshot := options.snapshot
	if snapshot == nil {
		snapshot = onlineBackupFromPath
	}

	err = j.withDatabase(func(database *sql.DB) (operationErr error) {
		if _, err := validateDatabaseSettings(ctx, database, false); err != nil {
			return err
		}
		expectedSchema := options.expectedSchema
		if expectedSchema == 0 {
			expectedSchema = currentSchema
		}
		identity, err := readSchemaIdentity(ctx, database)
		if err != nil {
			return err
		}
		if identity.applicationID != executorApplicationID || identity.version != expectedSchema {
			return fmt.Errorf("%w: executor journal identity changed", ErrWrongJournal)
		}
		metadata, err := validateSchemaMetadata(ctx, database, expectedSchema)
		if err != nil {
			return err
		}
		if err := j.validateMetadata(metadata); err != nil {
			return err
		}
		var sqliteVersion string
		if err := database.QueryRowContext(ctx, `SELECT sqlite_version()`).Scan(&sqliteVersion); err != nil {
			return err
		}
		createdAt := options.now().UTC()
		if createdAt.IsZero() {
			return fmt.Errorf("executor journal backup creation time is required")
		}
		suffix, err := backupSuffix(options.random)
		if err != nil {
			return err
		}
		baseName := fmt.Sprintf(
			"executor-%s-%s-%s",
			metadata.journalID,
			createdAt.Format("20060102T150405.000000000Z"),
			suffix,
		)
		finalDatabase := filepath.Join(destinationDirectory, baseName+".db")
		finalManifest := filepath.Join(destinationDirectory, baseName+".json")
		temporaryDatabase := filepath.Join(destinationDirectory, "."+baseName+".db.tmp")
		temporaryManifest := filepath.Join(destinationDirectory, "."+baseName+".json.tmp")
		if err := reservePrivateBackupFile(temporaryDatabase, finalDatabase); err != nil {
			return err
		}
		if err := reservePrivateBackupFile(temporaryManifest, finalManifest); err != nil {
			return errors.Join(err, files.remove(temporaryDatabase))
		}
		cleanupReserved := true
		defer func() {
			if operationErr != nil && cleanupReserved {
				operationErr = errors.Join(
					operationErr,
					files.remove(temporaryDatabase),
					files.remove(temporaryManifest),
				)
			}
		}()

		if err := snapshot(ctx, j.path, temporaryDatabase); err != nil {
			return fmt.Errorf("create online executor journal snapshot: %w", err)
		}
		if err := syncPrivateBackupFile(temporaryDatabase); err != nil {
			return fmt.Errorf("sync executor journal snapshot: %w", err)
		}
		snapshot, err := inspectBackupSnapshot(ctx, temporaryDatabase, metadata)
		if err != nil {
			return fmt.Errorf("verify executor journal snapshot: %w", err)
		}
		if snapshot.journalID != metadata.journalID || snapshot.executorID != metadata.executorID {
			return fmt.Errorf("%w: snapshot identity does not match source journal", ErrInvalidBackup)
		}
		size, digest, err := hashPrivateBackupFile(ctx, temporaryDatabase)
		if err != nil {
			return fmt.Errorf("hash executor journal snapshot: %w", err)
		}
		manifest := BackupManifest{
			Schema:        BackupManifestSchema,
			DatabaseFile:  filepath.Base(finalDatabase),
			JournalID:     metadata.journalID,
			ExecutorID:    metadata.executorID,
			SchemaVersion: metadata.schema,
			ExecutorBuild: options.executorBuild,
			SQLiteVersion: sqliteVersion,
			CreatedAt:     createdAt.Format(time.RFC3339Nano),
			SizeBytes:     size,
			SHA256:        "sha256:" + digest,
			Integrity:     "ok",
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
			files,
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
		return BackupArtifact{}, fmt.Errorf("back up executor journal: %w", err)
	}
	return artifact, nil
}

func validateBackupDirectory(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("executor journal backup directory is required")
	}
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) || filepath.Dir(path) == path {
		return "", fmt.Errorf("executor journal backup directory must be an absolute non-root path: %s", path)
	}
	return path, nil
}

func (j *Journal) validateBackupDestination(destination string) error {
	if j == nil {
		return ErrClosed
	}
	j.mu.RLock()
	defer j.mu.RUnlock()
	if j.closed || j.database == nil {
		return ErrClosed
	}
	inside, err := pathWithin(j.root, destination)
	if err != nil {
		return fmt.Errorf("compare executor journal and backup directories: %w", err)
	}
	if inside {
		return fmt.Errorf("executor journal backups must be stored outside the journal directory")
	}
	return nil
}

func backupSuffix(random io.Reader) (string, error) {
	buffer := make([]byte, 8)
	if _, err := io.ReadFull(random, buffer); err != nil {
		return "", fmt.Errorf("generate executor journal backup identity: %w", err)
	}
	return hex.EncodeToString(buffer), nil
}

func reservePrivateBackupFile(temporary, final string) error {
	if _, err := os.Lstat(final); err == nil {
		return fmt.Errorf("executor journal backup destination already exists: %s", final)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := filelock.OpenPrivate(temporary, os.O_CREATE|os.O_EXCL|os.O_RDWR)
	if err != nil {
		return fmt.Errorf("reserve executor journal backup file: %w", err)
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
		backup, err := driverConnection.Raw().BackupInit("main", backupFileURI(destination))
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

func onlineBackupFromPath(ctx context.Context, source, destination string) error {
	if err := requirePrivateBackupFile(source); err != nil {
		return err
	}
	database, err := openReadOnlyBackupDatabase(source)
	if err != nil {
		return err
	}
	defer database.Close() //nolint:errcheck
	if err := database.PingContext(ctx); err != nil {
		return err
	}
	if _, err := validateDatabaseSettings(ctx, database, true); err != nil {
		return err
	}
	return onlineBackup(ctx, database, destination)
}

func backupFileURI(path string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
}

func openReadOnlyBackupDatabase(path string) (*sql.DB, error) {
	uri := &url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	query := uri.Query()
	query.Set("mode", "ro")
	uri.RawQuery = query.Encode()
	database, err := sqlite3driver.Open(uri.String(), func(connection *sqlite3.Conn) error {
		if err := connection.BusyTimeout(busyTimeout); err != nil {
			return err
		}
		return connection.Exec(`
PRAGMA foreign_keys=ON;
PRAGMA trusted_schema=OFF;
PRAGMA query_only=ON;
`)
	})
	if err != nil {
		return nil, err
	}
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)
	database.SetConnMaxIdleTime(0)
	database.SetConnMaxLifetime(0)
	return database, nil
}

func inspectBackupSnapshot(
	ctx context.Context,
	path string,
	expected journalMetadata,
) (journalMetadata, error) {
	if err := requirePrivateBackupFile(path); err != nil {
		return journalMetadata{}, err
	}
	database, err := openReadOnlyBackupDatabase(path)
	if err != nil {
		return journalMetadata{}, err
	}
	defer database.Close() //nolint:errcheck
	if err := database.PingContext(ctx); err != nil {
		return journalMetadata{}, err
	}
	if err := verifyJournalMode(ctx, database, expected, true); err != nil {
		return journalMetadata{}, err
	}
	metadata, err := validateSchemaMetadata(ctx, database, expected.schema)
	if err != nil {
		return journalMetadata{}, err
	}
	return metadata, nil
}

func requirePrivateBackupFile(path string) error {
	file, err := filelock.OpenPrivate(path, os.O_RDONLY)
	if err != nil {
		return err
	}
	return file.Close()
}

func syncPrivateBackupFile(path string) error {
	file, err := filelock.OpenPrivate(path, os.O_RDWR)
	if err != nil {
		return err
	}
	syncErr := file.Sync()
	closeErr := file.Close()
	return errors.Join(syncErr, closeErr)
}

func hashPrivateBackupFile(ctx context.Context, path string) (int64, string, error) {
	file, err := filelock.OpenPrivate(path, os.O_RDONLY)
	if err != nil {
		return 0, "", err
	}
	hasher := sha256.New()
	written, copyErr := io.CopyBuffer(
		hasher,
		&backupContextReader{ctx: ctx, reader: file},
		make([]byte, 32<<10),
	)
	closeErr := file.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return 0, "", err
	}
	return written, hex.EncodeToString(hasher.Sum(nil)), nil
}

func writeBackupManifest(path string, manifest BackupManifest) error {
	payload, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("encode executor journal backup manifest: %w", err)
	}
	payload = append(payload, '\n')
	if len(payload) > maxBackupManifestSize {
		return fmt.Errorf("executor journal backup manifest exceeds %d bytes", maxBackupManifestSize)
	}
	file, err := filelock.OpenPrivate(path, os.O_WRONLY)
	if err != nil {
		return fmt.Errorf("open executor journal backup manifest: %w", err)
	}
	_, writeErr := file.Write(payload)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return fmt.Errorf("write executor journal backup manifest: %w", err)
	}
	return nil
}

func validateBackupManifest(manifest BackupManifest) error {
	if manifest.Schema != BackupManifestSchema {
		return fmt.Errorf("%w: manifest schema is %q", ErrInvalidBackup, manifest.Schema)
	}
	if filepath.Base(manifest.DatabaseFile) != manifest.DatabaseFile ||
		manifest.DatabaseFile == "." || manifest.DatabaseFile == ".." ||
		!strings.HasSuffix(manifest.DatabaseFile, ".db") {
		return fmt.Errorf("%w: invalid database file name", ErrInvalidBackup)
	}
	journalID, err := hex.DecodeString(manifest.JournalID)
	if err != nil || len(journalID) != journalIdentityBytes ||
		manifest.JournalID != strings.ToLower(manifest.JournalID) {
		return fmt.Errorf("%w: invalid journal identity", ErrInvalidBackup)
	}
	if !executorIDPattern.MatchString(manifest.ExecutorID) {
		return fmt.Errorf("%w: invalid executor identity", ErrInvalidBackup)
	}
	if manifest.SchemaVersion < oldestSchema || manifest.SchemaVersion > currentSchema {
		return fmt.Errorf("%w: unsupported schema version %d", ErrInvalidBackup, manifest.SchemaVersion)
	}
	if err := buildversion.ValidateBuildIdentity(manifest.ExecutorBuild); err != nil {
		return fmt.Errorf("%w: invalid executor build identity: %v", ErrInvalidBackup, err)
	}
	if strings.TrimSpace(manifest.SQLiteVersion) == "" ||
		manifest.SQLiteVersion != strings.TrimSpace(manifest.SQLiteVersion) {
		return fmt.Errorf("%w: invalid SQLite version", ErrInvalidBackup)
	}
	if _, err := parseCanonicalTime(manifest.CreatedAt); err != nil {
		return fmt.Errorf("%w: invalid creation time: %v", ErrInvalidBackup, err)
	}
	if manifest.SizeBytes <= 0 {
		return fmt.Errorf("%w: invalid database size %d", ErrInvalidBackup, manifest.SizeBytes)
	}
	const digestPrefix = "sha256:"
	digest := strings.TrimPrefix(manifest.SHA256, digestPrefix)
	decodedDigest, err := hex.DecodeString(digest)
	if !strings.HasPrefix(manifest.SHA256, digestPrefix) || err != nil ||
		len(decodedDigest) != sha256.Size || digest != strings.ToLower(digest) {
		return fmt.Errorf("%w: invalid SHA-256 digest", ErrInvalidBackup)
	}
	if manifest.Integrity != "ok" {
		return fmt.Errorf("%w: integrity status is %q", ErrInvalidBackup, manifest.Integrity)
	}
	return nil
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
			return fmt.Errorf("publish executor journal snapshot: %w", err)
		}
		return errors.Join(
			fmt.Errorf("persist executor journal snapshot publication: %w", err),
			operations.remove(finalDatabase),
		)
	}
	manifestCreated, err := publishBackupFile(temporaryManifest, finalManifest, operations)
	if err != nil {
		if manifestCreated {
			publicationErr := fmt.Errorf("persist executor journal backup manifest publication: %w", err)
			if removeErr := operations.remove(finalManifest); removeErr != nil {
				return errors.Join(publicationErr, removeErr)
			}
			return errors.Join(publicationErr, operations.remove(finalDatabase))
		}
		return errors.Join(
			fmt.Errorf("publish executor journal backup manifest: %w", err),
			operations.remove(finalDatabase),
		)
	}
	return nil
}

func publishBackupFile(
	source string,
	target string,
	operations backupFileOperations,
) (bool, error) {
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

// VerifyBackup verifies a completed manifest and its referenced journal file.
func VerifyBackup(ctx context.Context, manifestPath string) (BackupManifest, error) {
	if ctx == nil {
		return BackupManifest{}, fmt.Errorf("executor journal backup context is required")
	}
	if err := ctx.Err(); err != nil {
		return BackupManifest{}, err
	}
	if strings.TrimSpace(manifestPath) == "" {
		return BackupManifest{}, fmt.Errorf("executor journal backup manifest path is required")
	}
	manifestPath = filepath.Clean(manifestPath)
	if !filepath.IsAbs(manifestPath) {
		return BackupManifest{}, fmt.Errorf("executor journal backup manifest path must be absolute")
	}
	directory := filepath.Dir(manifestPath)
	if err := requirePrivateDirectory(directory); err != nil {
		return BackupManifest{}, fmt.Errorf("validate executor backup directory: %w", err)
	}
	payload, err := readPrivateBackupFile(manifestPath, maxBackupManifestSize)
	if err != nil {
		return BackupManifest{}, fmt.Errorf("read executor journal backup manifest: %w", err)
	}
	var manifest BackupManifest
	if err := jsonutil.DecodeOneStrict(payload, &manifest); err != nil {
		return BackupManifest{}, fmt.Errorf("%w: parse manifest: %v", ErrInvalidBackup, err)
	}
	if err := validateBackupManifest(manifest); err != nil {
		return BackupManifest{}, err
	}
	databasePath := filepath.Join(directory, manifest.DatabaseFile)
	size, digest, err := hashPrivateBackupFile(ctx, databasePath)
	if err != nil {
		return BackupManifest{}, fmt.Errorf("hash executor journal backup database: %w", err)
	}
	if size != manifest.SizeBytes || "sha256:"+digest != manifest.SHA256 {
		return BackupManifest{}, fmt.Errorf("%w: database size or digest does not match manifest", ErrInvalidBackup)
	}
	expected := journalMetadata{
		journalID:  manifest.JournalID,
		executorID: manifest.ExecutorID,
		schema:     manifest.SchemaVersion,
	}
	snapshot, err := inspectBackupSnapshot(ctx, databasePath, expected)
	if err != nil {
		return BackupManifest{}, fmt.Errorf("%w: verify journal snapshot: %v", ErrInvalidBackup, err)
	}
	if snapshot.journalID != manifest.JournalID ||
		snapshot.executorID != manifest.ExecutorID ||
		snapshot.schema != manifest.SchemaVersion {
		return BackupManifest{}, fmt.Errorf("%w: journal identity does not match manifest", ErrInvalidBackup)
	}
	secondSize, secondDigest, err := hashPrivateBackupFile(ctx, databasePath)
	if err != nil {
		return BackupManifest{}, fmt.Errorf("rehash executor journal backup database: %w", err)
	}
	if secondSize != size || secondDigest != digest {
		return BackupManifest{}, fmt.Errorf("%w: database changed during verification", ErrInvalidBackup)
	}
	return manifest, nil
}

func readPrivateBackupFile(path string, maxBytes int) ([]byte, error) {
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

type backupContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (reader *backupContextReader) Read(buffer []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	return reader.reader.Read(buffer)
}
