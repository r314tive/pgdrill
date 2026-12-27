package executor

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"path/filepath"
)

func inspectRestoreBackupClaimStream(
	ctx context.Context,
	manifestPath string,
	manifest BackupManifest,
) (journalMetadata, claimStreamState, error) {
	databasePath := filepath.Join(filepath.Dir(manifestPath), manifest.DatabaseFile)
	expected := journalMetadata{
		journalID: manifest.JournalID, executorID: manifest.ExecutorID, schema: manifest.SchemaVersion,
	}
	metadata, err := inspectBackupSnapshot(ctx, databasePath, expected)
	if err != nil {
		return journalMetadata{}, claimStreamState{}, err
	}
	database, err := openReadOnlyBackupDatabase(databasePath)
	if err != nil {
		return journalMetadata{}, claimStreamState{}, err
	}
	defer database.Close() //nolint:errcheck
	if err := database.PingContext(ctx); err != nil {
		return journalMetadata{}, claimStreamState{}, err
	}
	state, err := loadClaimStreamState(ctx, database)
	if err != nil {
		return journalMetadata{}, claimStreamState{}, err
	}
	return metadata, state, nil
}

func selectRestoreClaimStreamTarget(
	currentMetadata journalMetadata,
	current claimStreamState,
	sourceMetadata journalMetadata,
	source claimStreamState,
) (claimStreamState, error) {
	if currentMetadata.journalID != sourceMetadata.journalID ||
		currentMetadata.executorID != sourceMetadata.executorID ||
		!currentMetadata.createdAt.Equal(sourceMetadata.createdAt) ||
		current.streamID != currentMetadata.journalID ||
		source.streamID != sourceMetadata.journalID ||
		current.streamID != source.streamID {
		return claimStreamState{}, fmt.Errorf("%w: restore source has divergent claim stream lineage", ErrInvalidBackup)
	}
	if current.lastSequence > source.lastSequence {
		if current.lastPreparedAt.Before(source.lastPreparedAt) {
			return claimStreamState{}, fmt.Errorf("%w: claim stream time regresses at the current head", ErrInvalidBackup)
		}
		target := source
		target.lastSequence = current.lastSequence
		target.preservedThrough = current.lastSequence
		target.lastPreparedAt = current.lastPreparedAt
		return target, nil
	}
	if source.lastSequence > current.lastSequence {
		if source.lastPreparedAt.Before(current.lastPreparedAt) {
			return claimStreamState{}, fmt.Errorf("%w: claim stream time regresses at the source head", ErrInvalidBackup)
		}
		return source, nil
	}
	if !current.lastPreparedAt.Equal(source.lastPreparedAt) {
		return claimStreamState{}, fmt.Errorf("%w: equal claim stream heads have different preparation times", ErrInvalidBackup)
	}
	return source, nil
}

func prepareRestoreClaimStreamTarget(
	ctx context.Context,
	root string,
	manifestPath string,
	manifest BackupManifest,
	expected journalMetadata,
	target claimStreamState,
	operations restoreFileOperations,
	random io.Reader,
) (size int64, digest string, returnErr error) {
	suffix, err := backupSuffix(random)
	if err != nil {
		return 0, "", err
	}
	temporary := filepath.Join(root, ".executor.restore-"+suffix+".db.tmp")
	defer func() {
		returnErr = errors.Join(returnErr, operations.remove(temporary))
	}()
	if err := copyVerifiedRestoreJournal(ctx, manifestPath, manifest, temporary); err != nil {
		return 0, "", err
	}
	if err := applyRestoreClaimStreamTarget(ctx, temporary, expected, target); err != nil {
		return 0, "", err
	}
	size, digest, err = hashPrivateBackupFile(ctx, temporary)
	if err != nil {
		return 0, "", err
	}
	return size, digest, nil
}

func applyRestoreClaimStreamTarget(
	ctx context.Context,
	path string,
	expected journalMetadata,
	target claimStreamState,
) (returnErr error) {
	database, err := openDatabase(path)
	if err != nil {
		return err
	}
	defer func() {
		if database != nil {
			returnErr = errors.Join(returnErr, database.Close())
		}
	}()
	if err := database.PingContext(ctx); err != nil {
		return err
	}
	if _, err := validateDatabaseSettings(ctx, database, false); err != nil {
		return err
	}
	tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	metadata, err := verifyJournalTransaction(ctx, tx, expected)
	if err != nil {
		return err
	}
	state, err := loadClaimStreamState(ctx, tx)
	if err != nil {
		return err
	}
	if state.streamID != target.streamID || target.streamID != metadata.journalID ||
		target.lastSequence < state.lastSequence ||
		target.preservedThrough < state.preservedThrough ||
		target.preservedThrough > target.lastSequence ||
		(target.lastSequence == state.lastSequence &&
			(!target.lastPreparedAt.Equal(state.lastPreparedAt) ||
				target.preservedThrough != state.preservedThrough)) ||
		(target.lastSequence > state.lastSequence &&
			(target.lastPreparedAt.IsZero() ||
				(!state.lastPreparedAt.IsZero() && target.lastPreparedAt.Before(state.lastPreparedAt)))) {
		return fmt.Errorf("%w: invalid claim stream restore target", ErrInvalidRestoreMarker)
	}
	if target.lastSequence > state.lastSequence {
		if err := compareAndSwapClaimStreamState(ctx, tx, state, target); err != nil {
			return err
		}
	}
	if _, err := verifyJournalTransaction(ctx, tx, expected); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := database.Close(); err != nil {
		return err
	}
	database = nil
	return syncPrivateBackupFile(path)
}

func restoreTargetStateMatches(
	ctx context.Context,
	path string,
	expected journalMetadata,
	target claimStreamState,
	size int64,
	digest string,
) (bool, error) {
	matches, err := verifiedRestoreStateMatches(ctx, path, expected, size, digest)
	if err != nil || !matches {
		return false, err
	}
	database, err := openReadOnlyBackupDatabase(path)
	if err != nil {
		return false, err
	}
	defer database.Close() //nolint:errcheck
	state, err := loadClaimStreamState(ctx, database)
	if err != nil {
		return false, err
	}
	return state.streamID == target.streamID && state.lastSequence == target.lastSequence &&
		state.preservedThrough == target.preservedThrough &&
		state.lastPreparedAt.Equal(target.lastPreparedAt), nil
}
