package controllerstore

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
// offline restore.
type RestoreDecision string

const (
	RestoreCommit   RestoreDecision = "commit"
	RestoreRollback RestoreDecision = "rollback"
)

// RestoreResult records the selected source and the verified rollback point
// created before state replacement.
type RestoreResult struct {
	DatabaseID     string
	SourceManifest BackupManifest
	Rollback       BackupArtifact
	Reconciliation ReconciliationGate
}

type restoreOptions struct {
	now             func() time.Time
	random          io.Reader
	controllerBuild string
	files           restoreFileOperations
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
		operations.replace = replaceDatabaseFile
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

// Restore performs an offline controller database restore. It acquires the
// controller process lock, creates a verified rollback backup, and replaces
// state only while a durable recovery marker blocks normal startup.
func Restore(
	ctx context.Context,
	stateDirectory string,
	sourceManifest string,
	rollbackDirectory string,
) (RestoreResult, error) {
	return restore(ctx, stateDirectory, sourceManifest, rollbackDirectory, restoreOptions{
		now:             time.Now,
		random:          rand.Reader,
		controllerBuild: buildversion.String(),
	})
}

func restore(
	ctx context.Context,
	stateDirectory string,
	sourceManifestPath string,
	rollbackDirectory string,
	options restoreOptions,
) (result RestoreResult, returnErr error) {
	if ctx == nil {
		return RestoreResult{}, fmt.Errorf("controller restore context is required")
	}
	if err := ctx.Err(); err != nil {
		return RestoreResult{}, err
	}
	if options.now == nil {
		return RestoreResult{}, fmt.Errorf("controller restore clock is required")
	}
	if options.random == nil {
		return RestoreResult{}, fmt.Errorf("controller restore random source is required")
	}
	if err := buildversion.ValidateBuildIdentity(options.controllerBuild); err != nil {
		return RestoreResult{}, fmt.Errorf("validate controller build identity: %w", err)
	}
	operations := options.files.withDefaults()

	root, lock, err := lockOfflineStore(ctx, stateDirectory)
	if err != nil {
		return RestoreResult{}, err
	}
	defer func() {
		returnErr = errors.Join(returnErr, unlockOfflineStore(lock))
	}()
	if err := rejectPendingRestore(root); err != nil {
		return RestoreResult{}, err
	}
	if err := cleanupRestoreTemporaries(root, operations); err != nil {
		return RestoreResult{}, err
	}

	sourceManifestPath, source, err := verifyRestoreBackup(ctx, sourceManifestPath)
	if err != nil {
		return RestoreResult{}, fmt.Errorf("verify controller restore source: %w", err)
	}
	if err := requireRestoreArtifactsOutsideState(root, sourceManifestPath); err != nil {
		return RestoreResult{}, err
	}
	currentPath := filepath.Join(root, databaseFileName)
	database, metadata, err := openVerifiedCurrentDatabase(ctx, currentPath)
	if err != nil {
		return RestoreResult{}, err
	}
	databaseOpen := true
	defer func() {
		if databaseOpen {
			returnErr = errors.Join(returnErr, database.Close())
		}
	}()
	if source.DatabaseID != metadata.databaseID {
		return RestoreResult{}, fmt.Errorf(
			"%w: source database %s does not match current database %s",
			ErrInvalidBackup,
			source.DatabaseID,
			metadata.databaseID,
		)
	}

	rollbackStore := &Store{root: root, path: currentPath, database: database}
	rollback, err := rollbackStore.backup(ctx, rollbackDirectory, backupOptions{
		now:             options.now,
		random:          options.random,
		controllerBuild: options.controllerBuild,
	})
	if err != nil {
		return RestoreResult{}, fmt.Errorf("create pre-restore controller backup: %w", err)
	}
	result = RestoreResult{
		DatabaseID:     metadata.databaseID,
		SourceManifest: source,
		Rollback:       rollback,
	}
	if err := database.Close(); err != nil {
		return result, fmt.Errorf("close controller database before restore: %w", err)
	}
	databaseOpen = false
	if err := requireNoSQLiteSidecars(currentPath); err != nil {
		return result, err
	}
	previousSize, previousDigest, err := hashPrivateFile(ctx, currentPath)
	if err != nil {
		return result, fmt.Errorf("hash current controller database: %w", err)
	}
	restoreID, err := backupSuffix(options.random)
	if err != nil {
		return result, fmt.Errorf("generate controller restore identity: %w", err)
	}
	createdAt := options.now().UTC()
	if createdAt.IsZero() {
		return result, fmt.Errorf("controller restore creation time is required")
	}
	marker := newRestoreMarker(
		createdAt,
		restoreID,
		metadata.databaseID,
		sourceManifestPath,
		source,
		rollback,
		previousSize,
		previousDigest,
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
		metadata.databaseID,
		operations,
		options.random,
	)
	if err != nil {
		applyErr := fmt.Errorf("apply controller restore source: %w", err)
		if !mutationAttempted {
			return result, errors.Join(applyErr, clearRestoreMarker(root, operations))
		}
		previousIntact, previousErr := verifiedRestoreStateMatches(
			ctx,
			currentPath,
			metadata.databaseID,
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
			metadata.databaseID,
			operations,
			options.random,
		)
		if rollbackErr != nil {
			return result, errors.Join(
				applyErr,
				previousErr,
				fmt.Errorf("roll back failed controller restore: %w", rollbackErr),
				ErrRestorePending,
			)
		}
		return result, errors.Join(applyErr, previousErr, clearRestoreMarker(root, operations))
	}
	result.Reconciliation, err = ensurePostRestoreReconciliation(ctx, currentPath, marker)
	if err != nil {
		return result, errors.Join(err, ErrRestorePending)
	}
	if err := clearRestoreMarker(root, operations); err != nil {
		return result, errors.Join(err, ErrRestorePending)
	}
	return result, nil
}

// RecoverRestore completes or rolls back an interrupted offline restore. The
// pending marker remains in place after every unsuccessful recovery attempt.
func RecoverRestore(
	ctx context.Context,
	stateDirectory string,
	decision RestoreDecision,
) (returnErr error) {
	if ctx == nil {
		return fmt.Errorf("controller restore context is required")
	}
	if decision != RestoreCommit && decision != RestoreRollback {
		return fmt.Errorf("controller restore decision must be %q or %q", RestoreCommit, RestoreRollback)
	}
	root, lock, err := lockOfflineStore(ctx, stateDirectory)
	if err != nil {
		return err
	}
	defer func() {
		returnErr = errors.Join(returnErr, unlockOfflineStore(lock))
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
	operations := (restoreFileOperations{}).withDefaults()
	if err := cleanupRestoreTemporaries(root, operations); err != nil {
		return err
	}
	currentPath := filepath.Join(root, databaseFileName)

	if decision == RestoreRollback {
		matches, err := verifiedRestoreStateMatches(
			ctx,
			currentPath,
			marker.DatabaseID,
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
	if decision == RestoreRollback {
		manifestPath = marker.RollbackManifest
		wantSize = marker.RollbackSizeBytes
		wantDigest = marker.RollbackSHA256
	}
	matches, err := verifiedRestoreStateMatches(
		ctx,
		currentPath,
		marker.DatabaseID,
		wantSize,
		wantDigest,
	)
	if err != nil {
		return err
	}
	if matches {
		if decision == RestoreCommit {
			if _, err := ensurePostRestoreReconciliation(ctx, currentPath, marker); err != nil {
				return errors.Join(err, ErrRestorePending)
			}
		}
		return clearRestoreMarker(root, operations)
	}
	var preparedErr error
	if decision == RestoreCommit {
		var prepared bool
		prepared, preparedErr = postRestoreReconciliationMatches(ctx, currentPath, marker)
		if preparedErr == nil && prepared {
			return clearRestoreMarker(root, operations)
		}
	}
	if err := requireRestoreArtifactsOutsideState(root, manifestPath); err != nil {
		return errors.Join(preparedErr, err)
	}
	manifestPath, manifest, err := verifyRestoreBackup(ctx, manifestPath)
	if err != nil {
		return errors.Join(preparedErr, err)
	}
	if manifest.DatabaseID != marker.DatabaseID || manifest.SizeBytes != wantSize || manifest.SHA256 != wantDigest {
		return errors.Join(preparedErr,
			fmt.Errorf("%w: selected backup does not match restore marker", ErrInvalidRestoreMarker))
	}
	if _, err := applyRestoreBackup(ctx, root, currentPath, manifestPath, marker.DatabaseID, operations, rand.Reader); err != nil {
		return errors.Join(preparedErr, err)
	}
	if decision == RestoreCommit {
		if _, err := ensurePostRestoreReconciliation(ctx, currentPath, marker); err != nil {
			return errors.Join(err, ErrRestorePending)
		}
	}
	return clearRestoreMarker(root, operations)
}

func pendingRestoreMarkerError(root string) error {
	if _, err := os.Lstat(restoreMarkerPath(root)); err == nil {
		return ErrRestorePending
	} else if errors.Is(err, os.ErrNotExist) {
		return nil
	} else {
		return errors.Join(fmt.Errorf("inspect controller restore marker: %w", err), ErrRestorePending)
	}
}

func lockOfflineStore(ctx context.Context, stateDirectory string) (string, *os.File, error) {
	if ctx == nil {
		return "", nil, fmt.Errorf("controller restore context is required")
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	root, err := validateRoot(stateDirectory)
	if err != nil {
		return "", nil, fmt.Errorf("validate controller state directory: %w", err)
	}
	if err := requirePrivateDirectory(root); err != nil {
		return "", nil, fmt.Errorf("validate controller state directory: %w", err)
	}
	root, err = canonicalPath(root)
	if err != nil {
		return "", nil, fmt.Errorf("resolve controller state directory: %w", err)
	}
	lock, err := filelock.OpenPrivate(filepath.Join(root, lockFileName), os.O_CREATE|os.O_RDWR)
	if err != nil {
		return "", nil, fmt.Errorf("open controller store lock: %w", err)
	}
	if err := filelock.Lock(ctx, lock, filelock.Exclusive); err != nil {
		_ = lock.Close()
		return "", nil, fmt.Errorf("lock controller store: %w", err)
	}
	return root, lock, nil
}

func unlockOfflineStore(lock *os.File) error {
	if lock == nil {
		return nil
	}
	return errors.Join(filelock.Unlock(lock), lock.Close())
}

func openVerifiedCurrentDatabase(ctx context.Context, path string) (*sql.DB, metadata, error) {
	if err := requirePrivateFile(path); err != nil {
		return nil, metadata{}, fmt.Errorf("validate current controller database: %w", err)
	}
	database, err := openDatabase(path, false)
	if err != nil {
		return nil, metadata{}, err
	}
	fail := func(err error) (*sql.DB, metadata, error) {
		return nil, metadata{}, errors.Join(err, database.Close())
	}
	if err := database.PingContext(ctx); err != nil {
		return fail(err)
	}
	if _, err := validateConnectionSettings(ctx, database); err != nil {
		return fail(err)
	}
	identity, err := readSchemaIdentity(ctx, database)
	if err != nil {
		return fail(err)
	}
	if identity.applicationID != applicationID || identity.version != currentSchema {
		return fail(fmt.Errorf("%w: current controller database identity is unsupported", ErrWrongDatabase))
	}
	value, err := validateSchemaMetadata(ctx, database, identity.version)
	if err != nil {
		return fail(err)
	}
	if err := verifySQLiteIntegrity(ctx, database); err != nil {
		return fail(err)
	}
	if err := verifyForeignKeys(ctx, database); err != nil {
		return fail(err)
	}
	if err := verifyInventory(ctx, database, currentSchema); err != nil {
		return fail(err)
	}
	if err := verifyAdmittedRuns(ctx, database, currentSchema); err != nil {
		return fail(err)
	}
	if err := verifyAttempts(ctx, database, currentSchema); err != nil {
		return fail(err)
	}
	if err := verifyAttemptClaimResolutions(ctx, database, currentSchema); err != nil {
		return fail(err)
	}
	if err := verifyAttemptHeartbeats(ctx, database, currentSchema); err != nil {
		return fail(err)
	}
	if err := verifyReconciliation(ctx, database, currentSchema); err != nil {
		return fail(err)
	}
	if err := verifyClaimStreams(ctx, database, currentSchema); err != nil {
		return fail(err)
	}
	if err := verifyClaimOutcomeAcknowledgements(ctx, database, value); err != nil {
		return fail(err)
	}
	if err := verifyClaimRetirements(ctx, database, value); err != nil {
		return fail(err)
	}
	return database, value, nil
}

func ensurePostRestoreReconciliation(
	ctx context.Context,
	path string,
	marker restoreMarker,
) (ReconciliationGate, error) {
	database, metadata, err := openVerifiedCurrentDatabase(ctx, path)
	if err != nil {
		return ReconciliationGate{}, fmt.Errorf("open restored controller database for reconciliation: %w", err)
	}
	gate, createErr := createRestoreReconciliation(ctx, database, metadata, marker)
	closeErr := database.Close()
	sidecarErr := requireNoSQLiteSidecars(path)
	if err := errors.Join(createErr, closeErr, sidecarErr); err != nil {
		return ReconciliationGate{}, fmt.Errorf("publish post-restore reconciliation gate: %w", err)
	}
	return gate, nil
}

func postRestoreReconciliationMatches(
	ctx context.Context,
	path string,
	marker restoreMarker,
) (bool, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	database, metadata, err := openVerifiedCurrentDatabase(ctx, path)
	if err != nil {
		return false, err
	}
	gate, found, gateErr := loadCurrentReconciliationGate(ctx, database, metadata.databaseID)
	closeErr := database.Close()
	if err := errors.Join(gateErr, closeErr); err != nil {
		return false, err
	}
	return found && metadata.databaseID == marker.DatabaseID &&
		gate.RestoreID == marker.RestoreID &&
		gate.SourceSHA256 == marker.SourceSHA256, nil
}

func verifyRestoreBackup(ctx context.Context, path string) (string, BackupManifest, error) {
	manifest, err := VerifyBackup(ctx, path)
	if err != nil {
		return "", BackupManifest{}, err
	}
	if manifest.SchemaVersion != currentSchema {
		return "", BackupManifest{}, fmt.Errorf(
			"%w: restore requires schema version %d, backup has version %d",
			ErrInvalidBackup,
			currentSchema,
			manifest.SchemaVersion,
		)
	}
	canonical, err := canonicalPath(filepath.Clean(path))
	if err != nil {
		return "", BackupManifest{}, err
	}
	return canonical, manifest, nil
}

func requireRestoreArtifactsOutsideState(root string, paths ...string) error {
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
			return fmt.Errorf("controller restore artifacts must be stored outside the controller state directory")
		}
	}
	return nil
}

func applyRestoreBackup(
	ctx context.Context,
	root string,
	currentPath string,
	manifestPath string,
	expectedDatabaseID string,
	operations restoreFileOperations,
	random io.Reader,
) (mutationAttempted bool, returnErr error) {
	manifestPath, manifest, err := verifyRestoreBackup(ctx, manifestPath)
	if err != nil {
		return false, err
	}
	if manifest.DatabaseID != expectedDatabaseID {
		return false, fmt.Errorf("%w: selected backup belongs to database %s", ErrInvalidBackup, manifest.DatabaseID)
	}
	suffix, err := backupSuffix(random)
	if err != nil {
		return false, err
	}
	temporary := filepath.Join(root, ".controller.restore-"+suffix+".db.tmp")
	if err := copyVerifiedRestoreDatabase(ctx, manifestPath, manifest, temporary); err != nil {
		return false, err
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
	if err := inspectCurrentRestoreDatabase(ctx, currentPath, expectedDatabaseID); err != nil {
		return true, err
	}
	matches, err := matchesRestoreDigest(ctx, currentPath, manifest.SizeBytes, manifest.SHA256)
	if err != nil {
		return true, err
	}
	if !matches {
		return true, fmt.Errorf("%w: restored database digest changed", ErrInvalidBackup)
	}
	return true, nil
}

func copyVerifiedRestoreDatabase(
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
	snapshot, err := inspectSnapshot(ctx, destination, manifest.SchemaVersion)
	if err != nil {
		return err
	}
	if snapshot.databaseID != manifest.DatabaseID || snapshot.schemaVersion != manifest.SchemaVersion {
		return fmt.Errorf("%w: copied restore database identity changed", ErrInvalidBackup)
	}
	removeDestination = false
	return nil
}

func copyAndHash(ctx context.Context, destination io.Writer, source io.Reader) (int64, string, error) {
	hasher := sha256.New()
	written, err := io.CopyBuffer(
		io.MultiWriter(destination, hasher),
		&contextReader{ctx: ctx, reader: source},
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
			return fmt.Errorf("controller database sidecar must be absent during restore: %s", sidecar)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func cleanupRestoreTemporaries(root string, operations restoreFileOperations) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("list controller restore temporary files: %w", err)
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
			return fmt.Errorf("inspect controller restore temporary file: %w", err)
		}
		if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("controller restore temporary path is not a file: %s", path)
		}
		if err := operations.remove(path); err != nil {
			return fmt.Errorf("remove controller restore temporary file: %w", err)
		}
	}
	return nil
}

func ownedRestoreTemporaryName(name string) bool {
	const (
		databasePrefix = ".controller.restore-"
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

func inspectCurrentRestoreDatabase(ctx context.Context, path, expectedDatabaseID string) error {
	snapshot, err := inspectSnapshot(ctx, path, currentSchema)
	if err != nil {
		return err
	}
	if snapshot.databaseID != expectedDatabaseID || snapshot.schemaVersion != currentSchema {
		return fmt.Errorf("%w: restored controller database identity is unsupported", ErrWrongDatabase)
	}
	return nil
}

func matchesRestoreDigest(ctx context.Context, path string, size int64, digest string) (bool, error) {
	actualSize, actualDigest, err := hashPrivateFile(ctx, path)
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
	expectedDatabaseID string,
	size int64,
	digest string,
) (bool, error) {
	matches, err := matchesRestoreDigest(ctx, path, size, digest)
	if err != nil || !matches {
		return false, err
	}
	if err := inspectCurrentRestoreDatabase(ctx, path, expectedDatabaseID); err != nil {
		return false, err
	}
	return true, nil
}
