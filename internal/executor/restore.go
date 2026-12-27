package executor

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/r314tive/pgdrill/internal/durablefs"
	"github.com/r314tive/pgdrill/internal/filelock"
	buildversion "github.com/r314tive/pgdrill/internal/version"
)

// RestoreDecision selects the desired state when recovering an interrupted
// offline executor journal restore.
type RestoreDecision string

const (
	RestoreCommit   RestoreDecision = "commit"
	RestoreRollback RestoreDecision = "rollback"
)

// RestoreResult records the selected source and the verified rollback point
// created before journal replacement.
type RestoreResult struct {
	JournalID      string
	ExecutorID     string
	SourceManifest BackupManifest
	Rollback       BackupArtifact
}

type restoreOptions struct {
	now           func() time.Time
	random        io.Reader
	executorBuild string
	files         restoreFileOperations
}

type restoreFileOperations struct {
	replace       func(string, string) error
	link          func(string, string) error
	syncRename    func(string, string) error
	syncDirectory func(string) error
	remove        func(string) error
}

func (operations restoreFileOperations) withDefaults() restoreFileOperations {
	if operations.replace == nil {
		operations.replace = replaceJournalFile
	}
	if operations.link == nil {
		operations.link = os.Link
	}
	if operations.syncRename == nil {
		operations.syncRename = durablefs.SyncRename
	}
	if operations.syncDirectory == nil {
		operations.syncDirectory = durablefs.SyncDirectory
	}
	if operations.remove == nil {
		operations.remove = durablefs.Remove
	}
	return operations
}

// Restore performs an offline restore for one explicitly configured executor.
// It creates a verified rollback backup before publishing a durable recovery
// marker and replacing the journal.
func Restore(
	ctx context.Context,
	stateDirectory string,
	config Config,
	sourceManifest string,
	rollbackDirectory string,
) (RestoreResult, error) {
	return restore(ctx, stateDirectory, config, sourceManifest, rollbackDirectory, restoreOptions{
		now:           time.Now,
		random:        rand.Reader,
		executorBuild: buildversion.String(),
	})
}

func restore(
	ctx context.Context,
	stateDirectory string,
	config Config,
	sourceManifestPath string,
	rollbackDirectory string,
	options restoreOptions,
) (result RestoreResult, returnErr error) {
	if ctx == nil {
		return RestoreResult{}, fmt.Errorf("executor journal restore context is required")
	}
	if err := ctx.Err(); err != nil {
		return RestoreResult{}, err
	}
	if !executorIDPattern.MatchString(config.ExecutorID) {
		return RestoreResult{}, fmt.Errorf("executor id %q is invalid", config.ExecutorID)
	}
	if options.now == nil {
		return RestoreResult{}, fmt.Errorf("executor journal restore clock is required")
	}
	if options.random == nil {
		return RestoreResult{}, fmt.Errorf("executor journal restore random source is required")
	}
	if err := buildversion.ValidateBuildIdentity(options.executorBuild); err != nil {
		return RestoreResult{}, fmt.Errorf("validate executor build identity: %w", err)
	}
	operations := options.files.withDefaults()

	root, lock, err := lockOfflineJournal(ctx, stateDirectory)
	if err != nil {
		return RestoreResult{}, err
	}
	defer func() {
		returnErr = errors.Join(returnErr, unlockOfflineJournal(lock))
	}()
	if err := rejectPendingRestore(root); err != nil {
		return RestoreResult{}, err
	}
	if err := cleanupRestoreTemporaries(root, operations); err != nil {
		return RestoreResult{}, err
	}

	sourceManifestPath, source, err := verifyRestoreBackup(ctx, sourceManifestPath, currentSchema)
	if err != nil {
		return RestoreResult{}, fmt.Errorf("verify executor restore source: %w", err)
	}
	if err := requireRestoreArtifactsOutsideJournal(root, sourceManifestPath); err != nil {
		return RestoreResult{}, err
	}
	currentPath := filepath.Join(root, journalFileName)
	database, metadata, err := openVerifiedCurrentJournal(ctx, currentPath, config.ExecutorID)
	if err != nil {
		return RestoreResult{}, err
	}
	databaseOpen := true
	defer func() {
		if databaseOpen {
			returnErr = errors.Join(returnErr, database.Close())
		}
	}()
	if source.JournalID != metadata.journalID || source.ExecutorID != metadata.executorID {
		return RestoreResult{}, fmt.Errorf(
			"%w: source journal %s for executor %s does not match current journal %s for executor %s",
			ErrInvalidBackup,
			source.JournalID,
			source.ExecutorID,
			metadata.journalID,
			metadata.executorID,
		)
	}
	currentStream, err := loadClaimStreamState(ctx, database)
	if err != nil {
		return RestoreResult{}, err
	}
	sourceMetadata, sourceStream, err := inspectRestoreBackupClaimStream(
		ctx, sourceManifestPath, source,
	)
	if err != nil {
		return RestoreResult{}, fmt.Errorf("inspect executor restore source claim stream: %w", err)
	}
	targetStream, err := selectRestoreClaimStreamTarget(
		metadata, currentStream, sourceMetadata, sourceStream,
	)
	if err != nil {
		return RestoreResult{}, err
	}

	rollbackJournal := &Journal{
		database: database, root: root, path: currentPath,
		journalID: metadata.journalID, executorID: metadata.executorID,
	}
	rollback, err := rollbackJournal.backup(ctx, rollbackDirectory, backupOptions{
		now:           options.now,
		random:        options.random,
		executorBuild: options.executorBuild,
	})
	if err != nil {
		return RestoreResult{}, fmt.Errorf("create pre-restore executor journal backup: %w", err)
	}
	result = RestoreResult{
		JournalID:      metadata.journalID,
		ExecutorID:     metadata.executorID,
		SourceManifest: source,
		Rollback:       rollback,
	}
	if err := database.Close(); err != nil {
		return result, fmt.Errorf("close executor journal before restore: %w", err)
	}
	databaseOpen = false
	if err := requireNoSQLiteSidecars(currentPath); err != nil {
		return result, err
	}
	previousSize, previousDigest, err := hashPrivateBackupFile(ctx, currentPath)
	if err != nil {
		return result, fmt.Errorf("hash current executor journal: %w", err)
	}
	restoreID, err := backupSuffix(options.random)
	if err != nil {
		return result, fmt.Errorf("generate executor restore identity: %w", err)
	}
	createdAt := options.now().UTC()
	if createdAt.IsZero() {
		return result, fmt.Errorf("executor restore creation time is required")
	}
	targetSize, targetDigest, err := prepareRestoreClaimStreamTarget(
		ctx,
		root,
		sourceManifestPath,
		source,
		metadata,
		targetStream,
		operations,
		options.random,
	)
	if err != nil {
		return result, fmt.Errorf("prepare executor restore target: %w", err)
	}
	marker := newRestoreMarker(
		createdAt,
		restoreID,
		metadata,
		sourceManifestPath,
		source,
		rollback,
		previousSize,
		previousDigest,
		targetStream,
		targetSize,
		targetDigest,
	)
	if err := writeRestoreMarker(root, marker, operations); err != nil {
		if _, markerErr := os.Lstat(restoreMarkerPath(root)); markerErr == nil {
			return result, errors.Join(err, ErrRestorePending)
		}
		return result, err
	}

	mutationAttempted, err := applyRestoreBackup(
		ctx,
		root,
		currentPath,
		sourceManifestPath,
		metadata,
		operations,
		options.random,
		&targetStream,
		targetSize,
		"sha256:"+targetDigest,
	)
	if err != nil {
		applyErr := fmt.Errorf("apply executor restore source: %w", err)
		if !mutationAttempted {
			return result, errors.Join(applyErr, clearRestoreMarker(root, operations))
		}
		previousIntact, previousErr := verifiedRestoreStateMatches(
			ctx,
			currentPath,
			metadata,
			previousSize,
			"sha256:"+previousDigest,
		)
		if previousErr == nil && previousIntact {
			return result, errors.Join(applyErr, clearRestoreMarker(root, operations))
		}
		_, rollbackErr := applyRestoreBackup(
			ctx,
			root,
			currentPath,
			rollback.ManifestPath,
			metadata,
			operations,
			options.random,
			nil,
			rollback.Manifest.SizeBytes,
			rollback.Manifest.SHA256,
		)
		if rollbackErr != nil {
			return result, errors.Join(
				applyErr,
				previousErr,
				fmt.Errorf("roll back failed executor restore: %w", rollbackErr),
				ErrRestorePending,
			)
		}
		return result, errors.Join(applyErr, previousErr, clearRestoreMarker(root, operations))
	}
	if err := clearRestoreMarker(root, operations); err != nil {
		return result, errors.Join(err, ErrRestorePending)
	}
	return result, nil
}

// RecoverRestore completes or rolls back an interrupted offline restore. The
// marker remains present after every unsuccessful recovery attempt.
func RecoverRestore(
	ctx context.Context,
	stateDirectory string,
	config Config,
	decision RestoreDecision,
) (returnErr error) {
	if ctx == nil {
		return fmt.Errorf("executor journal restore context is required")
	}
	if !executorIDPattern.MatchString(config.ExecutorID) {
		return fmt.Errorf("executor id %q is invalid", config.ExecutorID)
	}
	if decision != RestoreCommit && decision != RestoreRollback {
		return fmt.Errorf("executor restore decision must be %q or %q", RestoreCommit, RestoreRollback)
	}
	root, lock, err := lockOfflineJournal(ctx, stateDirectory)
	if err != nil {
		return err
	}
	defer func() {
		returnErr = errors.Join(returnErr, unlockOfflineJournal(lock))
	}()
	marker, err := readRestoreMarker(ctx, root)
	if err != nil {
		if markerErr := pendingRestoreMarkerError(root); markerErr != nil {
			return errors.Join(err, markerErr)
		}
		return err
	}
	defer func() {
		if returnErr != nil {
			returnErr = errors.Join(returnErr, pendingRestoreMarkerError(root))
		}
	}()
	if marker.ExecutorID != config.ExecutorID {
		return fmt.Errorf(
			"%w: marker belongs to executor %q, not %q",
			ErrInvalidRestoreMarker,
			marker.ExecutorID,
			config.ExecutorID,
		)
	}
	operations := (restoreFileOperations{}).withDefaults()
	if err := cleanupRestoreTemporaries(root, operations); err != nil {
		return err
	}
	currentPath := filepath.Join(root, journalFileName)
	expected := journalMetadata{
		journalID: marker.JournalID, executorID: marker.ExecutorID, schema: marker.SchemaVersion,
	}

	if decision == RestoreRollback {
		matches, err := verifiedRestoreStateMatches(
			ctx,
			currentPath,
			expected,
			marker.PreviousSizeBytes,
			marker.PreviousSHA256,
		)
		if err != nil {
			return err
		}
		if matches {
			return clearRestoreMarker(root, operations)
		}
	}

	manifestPath := marker.SourceManifest
	wantSize := marker.SourceSizeBytes
	wantDigest := marker.SourceSHA256
	var target *claimStreamState
	if marker.Schema == restoreMarkerSchema && decision == RestoreCommit {
		stream, err := marker.targetClaimStreamState()
		if err != nil {
			return err
		}
		matches, err := restoreTargetStateMatches(
			ctx, currentPath, expected, stream, marker.TargetSizeBytes, marker.TargetSHA256,
		)
		if err != nil {
			return err
		}
		if matches {
			return clearRestoreMarker(root, operations)
		}
		target = &stream
		wantSize = marker.TargetSizeBytes
		wantDigest = marker.TargetSHA256
	}
	if decision == RestoreRollback {
		manifestPath = marker.RollbackManifest
		wantSize = marker.RollbackSizeBytes
		wantDigest = marker.RollbackSHA256
		target = nil
	}
	if target == nil {
		matches, err := verifiedRestoreStateMatches(ctx, currentPath, expected, wantSize, wantDigest)
		if err != nil {
			return err
		}
		if matches {
			return clearRestoreMarker(root, operations)
		}
	}
	if err := requireRestoreArtifactsOutsideJournal(root, manifestPath); err != nil {
		return err
	}
	manifestPath, manifest, err := verifyRestoreBackup(ctx, manifestPath, expected.schema)
	if err != nil {
		return err
	}
	if manifest.JournalID != marker.JournalID || manifest.ExecutorID != marker.ExecutorID ||
		(target == nil && (manifest.SizeBytes != wantSize || manifest.SHA256 != wantDigest)) {
		return fmt.Errorf("%w: selected backup does not match restore marker", ErrInvalidRestoreMarker)
	}
	if _, err := applyRestoreBackup(
		ctx,
		root,
		currentPath,
		manifestPath,
		expected,
		operations,
		rand.Reader,
		target,
		wantSize,
		wantDigest,
	); err != nil {
		return err
	}
	return clearRestoreMarker(root, operations)
}

func pendingRestoreMarkerError(root string) error {
	if _, err := os.Lstat(restoreMarkerPath(root)); err == nil {
		return ErrRestorePending
	} else if errors.Is(err, os.ErrNotExist) {
		return nil
	} else {
		return errors.Join(fmt.Errorf("inspect executor restore marker: %w", err), ErrRestorePending)
	}
}

func lockOfflineJournal(ctx context.Context, stateDirectory string) (string, *os.File, error) {
	if ctx == nil {
		return "", nil, fmt.Errorf("executor journal restore context is required")
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(stateDirectory) == "" {
		return "", nil, fmt.Errorf("executor journal directory is required")
	}
	root := filepath.Clean(stateDirectory)
	if !filepath.IsAbs(root) || filepath.Dir(root) == root {
		return "", nil, fmt.Errorf("executor journal directory must be an absolute non-root path: %s", root)
	}
	if err := requirePrivateDirectory(root); err != nil {
		return "", nil, fmt.Errorf("validate executor journal directory: %w", err)
	}
	root, err := canonicalDirectory(root)
	if err != nil {
		return "", nil, fmt.Errorf("resolve executor journal directory: %w", err)
	}
	lock, err := filelock.OpenPrivate(filepath.Join(root, lockFileName), os.O_CREATE|os.O_RDWR)
	if err != nil {
		return "", nil, fmt.Errorf("open executor journal lock: %w", err)
	}
	if err := filelock.Lock(ctx, lock, filelock.Exclusive); err != nil {
		_ = lock.Close()
		return "", nil, fmt.Errorf("lock executor journal: %w", err)
	}
	return root, lock, nil
}

func unlockOfflineJournal(lock *os.File) error {
	if lock == nil {
		return nil
	}
	return errors.Join(filelock.Unlock(lock), lock.Close())
}

func openVerifiedCurrentJournal(
	ctx context.Context,
	path string,
	executorID string,
) (*sql.DB, journalMetadata, error) {
	if err := requirePrivateFile(path); err != nil {
		return nil, journalMetadata{}, fmt.Errorf("validate current executor journal: %w", err)
	}
	database, err := openDatabase(path)
	if err != nil {
		return nil, journalMetadata{}, fmt.Errorf("open current executor journal: %w", err)
	}
	fail := func(err error) (*sql.DB, journalMetadata, error) {
		return nil, journalMetadata{}, errors.Join(err, database.Close())
	}
	if err := database.PingContext(ctx); err != nil {
		return fail(err)
	}
	if _, err := validateDatabaseSettings(ctx, database, false); err != nil {
		return fail(err)
	}
	metadata, err := validateSchemaMetadata(ctx, database, currentSchema)
	if err != nil {
		return fail(err)
	}
	if metadata.executorID != executorID {
		return fail(fmt.Errorf(
			"%w: journal belongs to executor %q, not %q",
			ErrWrongJournal,
			metadata.executorID,
			executorID,
		))
	}
	if err := verifyJournal(ctx, database, metadata); err != nil {
		return fail(err)
	}
	return database, metadata, nil
}

func verifyRestoreBackup(
	ctx context.Context,
	path string,
	requiredSchema int,
) (string, BackupManifest, error) {
	manifest, err := VerifyBackup(ctx, path)
	if err != nil {
		return "", BackupManifest{}, err
	}
	if manifest.SchemaVersion != requiredSchema {
		return "", BackupManifest{}, fmt.Errorf(
			"%w: restore requires schema version %d, backup has version %d",
			ErrInvalidBackup,
			requiredSchema,
			manifest.SchemaVersion,
		)
	}
	canonical, err := canonicalPath(filepath.Clean(path))
	if err != nil {
		return "", BackupManifest{}, err
	}
	return canonical, manifest, nil
}

func requireRestoreArtifactsOutsideJournal(root string, paths ...string) error {
	for _, path := range paths {
		canonical, err := canonicalPath(filepath.Clean(path))
		if err != nil {
			return err
		}
		inside, err := pathWithin(root, canonical)
		if err != nil {
			return err
		}
		if inside {
			return fmt.Errorf("executor restore artifacts must be stored outside the journal directory")
		}
	}
	return nil
}

func applyRestoreBackup(
	ctx context.Context,
	root string,
	currentPath string,
	manifestPath string,
	expected journalMetadata,
	operations restoreFileOperations,
	random io.Reader,
	claimStreamTarget *claimStreamState,
	wantSize int64,
	wantDigest string,
) (mutationAttempted bool, returnErr error) {
	manifestPath, manifest, err := verifyRestoreBackup(ctx, manifestPath, expected.schema)
	if err != nil {
		return false, err
	}
	if manifest.JournalID != expected.journalID || manifest.ExecutorID != expected.executorID {
		return false, fmt.Errorf("%w: selected backup belongs to another executor journal", ErrInvalidBackup)
	}
	suffix, err := backupSuffix(random)
	if err != nil {
		return false, err
	}
	temporary := filepath.Join(root, ".executor.restore-"+suffix+".db.tmp")
	if err := copyVerifiedRestoreJournal(ctx, manifestPath, manifest, temporary); err != nil {
		return false, err
	}
	if claimStreamTarget != nil {
		if err := applyRestoreClaimStreamTarget(ctx, temporary, expected, *claimStreamTarget); err != nil {
			return false, err
		}
	}
	preparedSize, preparedDigest, err := hashPrivateBackupFile(ctx, temporary)
	if err != nil {
		return false, err
	}
	if preparedSize != wantSize || "sha256:"+preparedDigest != wantDigest {
		return false, fmt.Errorf("%w: prepared restore target changed", ErrInvalidBackup)
	}
	defer func() {
		returnErr = errors.Join(returnErr, operations.remove(temporary))
	}()
	if err := requireNoSQLiteSidecars(currentPath); err != nil {
		return false, err
	}
	mutationAttempted = true
	if err := operations.replace(temporary, currentPath); err != nil {
		return true, err
	}
	if err := operations.syncRename(temporary, currentPath); err != nil {
		return true, err
	}
	if err := inspectCurrentRestoreJournal(ctx, currentPath, expected); err != nil {
		return true, err
	}
	matches, err := matchesRestoreDigest(ctx, currentPath, wantSize, wantDigest)
	if err != nil {
		return true, err
	}
	if !matches {
		return true, fmt.Errorf("%w: restored journal digest changed", ErrInvalidBackup)
	}
	return true, nil
}

func copyVerifiedRestoreJournal(
	ctx context.Context,
	manifestPath string,
	manifest BackupManifest,
	destination string,
) (returnErr error) {
	source := filepath.Join(filepath.Dir(manifestPath), manifest.DatabaseFile)
	input, err := filelock.OpenPrivate(source, os.O_RDONLY)
	if err != nil {
		return err
	}
	defer func() {
		returnErr = errors.Join(returnErr, input.Close())
	}()
	output, err := filelock.OpenPrivate(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	if err != nil {
		return err
	}
	removeDestination := true
	defer func() {
		var closeErr error
		if output != nil {
			closeErr = output.Close()
		}
		if removeDestination {
			returnErr = errors.Join(returnErr, closeErr, durablefs.Remove(destination))
		} else {
			returnErr = errors.Join(returnErr, closeErr)
		}
	}()

	written, digest, err := copyAndHash(ctx, output, input)
	if err != nil {
		return err
	}
	if err := output.Sync(); err != nil {
		return err
	}
	if written != manifest.SizeBytes || "sha256:"+digest != manifest.SHA256 {
		return fmt.Errorf("%w: backup changed while preparing restore", ErrInvalidBackup)
	}
	if err := output.Close(); err != nil {
		return err
	}
	output = nil
	expected := journalMetadata{
		journalID: manifest.JournalID, executorID: manifest.ExecutorID, schema: manifest.SchemaVersion,
	}
	snapshot, err := inspectBackupSnapshot(ctx, destination, expected)
	if err != nil {
		return err
	}
	if snapshot.journalID != expected.journalID || snapshot.executorID != expected.executorID ||
		snapshot.schema != expected.schema {
		return fmt.Errorf("%w: copied restore journal identity changed", ErrInvalidBackup)
	}
	removeDestination = false
	return nil
}

func copyAndHash(ctx context.Context, destination io.Writer, source io.Reader) (int64, string, error) {
	hasher := sha256.New()
	written, err := io.CopyBuffer(
		io.MultiWriter(destination, hasher),
		&backupContextReader{ctx: ctx, reader: source},
		make([]byte, 32<<10),
	)
	if err != nil {
		return 0, "", err
	}
	return written, hex.EncodeToString(hasher.Sum(nil)), nil
}

func requireNoSQLiteSidecars(path string) error {
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		sidecar := path + suffix
		if _, err := os.Lstat(sidecar); err == nil {
			return fmt.Errorf("executor journal sidecar must be absent during restore: %s", sidecar)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func cleanupRestoreTemporaries(root string, operations restoreFileOperations) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("list executor restore temporary files: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !ownedRestoreTemporaryName(name) {
			continue
		}
		path := filepath.Join(root, name)
		info, err := os.Lstat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("inspect executor restore temporary file: %w", err)
		}
		if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("executor restore temporary path is not a file: %s", path)
		}
		if err := operations.remove(path); err != nil {
			return fmt.Errorf("remove executor restore temporary file: %w", err)
		}
	}
	return nil
}

func ownedRestoreTemporaryName(name string) bool {
	const (
		databasePrefix = ".executor.restore-"
		databaseSuffix = ".db.tmp"
		markerPrefix   = restoreMarkerFileName + ".tmp-"
	)
	if strings.HasPrefix(name, databasePrefix) && strings.HasSuffix(name, databaseSuffix) {
		identity := strings.TrimSuffix(strings.TrimPrefix(name, databasePrefix), databaseSuffix)
		return validLowerHex(identity, 8)
	}
	if strings.HasPrefix(name, markerPrefix) {
		return validLowerHex(strings.TrimPrefix(name, markerPrefix), 8)
	}
	return false
}

func inspectCurrentRestoreJournal(ctx context.Context, path string, expected journalMetadata) error {
	snapshot, err := inspectBackupSnapshot(ctx, path, expected)
	if err != nil {
		return err
	}
	if snapshot.journalID != expected.journalID || snapshot.executorID != expected.executorID ||
		snapshot.schema != expected.schema {
		return fmt.Errorf("%w: restored executor journal identity is unsupported", ErrWrongJournal)
	}
	return nil
}

func matchesRestoreDigest(ctx context.Context, path string, size int64, digest string) (bool, error) {
	actualSize, actualDigest, err := hashPrivateBackupFile(ctx, path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return actualSize == size && "sha256:"+actualDigest == digest, nil
}

func verifiedRestoreStateMatches(
	ctx context.Context,
	path string,
	expected journalMetadata,
	size int64,
	digest string,
) (bool, error) {
	matches, err := matchesRestoreDigest(ctx, path, size, digest)
	if err != nil || !matches {
		return false, err
	}
	if err := inspectCurrentRestoreJournal(ctx, path, expected); err != nil {
		return false, err
	}
	return true, nil
}
