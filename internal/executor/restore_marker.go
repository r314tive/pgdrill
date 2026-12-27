package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/r314tive/pgdrill/internal/filelock"
	"github.com/r314tive/pgdrill/internal/jsonutil"
)

const (
	restoreMarkerFileName = ".executor.restore.pending.json"
	restoreMarkerSchemaV1 = "pgdrill.executor-journal-restore/v1"
	restoreMarkerSchema   = "pgdrill.executor-journal-restore/v2"
	maxRestoreMarkerSize  = 64 << 10
)

var (
	// ErrRestorePending prevents normal journal startup until an interrupted
	// offline restore is explicitly committed or rolled back.
	ErrRestorePending = errors.New("executor journal restore requires recovery")
	// ErrInvalidRestoreMarker identifies malformed or inconsistent recovery
	// metadata.
	ErrInvalidRestoreMarker = errors.New("invalid executor journal restore marker")
)

type restoreMarker struct {
	Schema                         string `json:"schema"`
	RestoreID                      string `json:"restore_id"`
	JournalID                      string `json:"journal_id"`
	ExecutorID                     string `json:"executor_id"`
	SchemaVersion                  int    `json:"schema_version"`
	CreatedAt                      string `json:"created_at"`
	SourceManifest                 string `json:"source_manifest"`
	SourceSizeBytes                int64  `json:"source_size_bytes"`
	SourceSHA256                   string `json:"source_sha256"`
	RollbackManifest               string `json:"rollback_manifest"`
	RollbackSizeBytes              int64  `json:"rollback_size_bytes"`
	RollbackSHA256                 string `json:"rollback_sha256"`
	PreviousSizeBytes              int64  `json:"previous_size_bytes"`
	PreviousSHA256                 string `json:"previous_sha256"`
	TargetStreamID                 string `json:"target_stream_id,omitempty"`
	TargetLastSequence             int64  `json:"target_last_sequence,omitempty"`
	TargetPreservedThroughSequence int64  `json:"target_preserved_through_sequence,omitempty"`
	TargetLastPreparedAt           string `json:"target_last_prepared_at,omitempty"`
	TargetSizeBytes                int64  `json:"target_size_bytes,omitempty"`
	TargetSHA256                   string `json:"target_sha256,omitempty"`
}

func restoreMarkerPath(root string) string {
	return filepath.Join(root, restoreMarkerFileName)
}

func rejectPendingRestore(root string) error {
	path := restoreMarkerPath(root)
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("%w: %s", ErrRestorePending, path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.Join(fmt.Errorf("inspect executor restore marker: %w", err), ErrRestorePending)
	}
	return nil
}

func writeRestoreMarker(
	root string,
	marker restoreMarker,
	operations restoreFileOperations,
) (returnErr error) {
	if err := validateRestoreMarker(marker); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(marker, "", "  ")
	if err != nil {
		return fmt.Errorf("encode executor restore marker: %w", err)
	}
	payload = append(payload, '\n')
	if len(payload) > maxRestoreMarkerSize {
		return fmt.Errorf("executor restore marker exceeds %d bytes", maxRestoreMarkerSize)
	}

	final := restoreMarkerPath(root)
	temporary := final + ".tmp-" + marker.RestoreID
	if err := reservePrivateBackupFile(temporary, final); err != nil {
		return fmt.Errorf("reserve executor restore marker: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			returnErr = errors.Join(returnErr, operations.remove(temporary))
		}
	}()
	file, err := filelock.OpenPrivate(temporary, os.O_WRONLY)
	if err != nil {
		return fmt.Errorf("open executor restore marker: %w", err)
	}
	_, writeErr := file.Write(payload)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return fmt.Errorf("write executor restore marker: %w", err)
	}

	created, err := publishBackupFile(temporary, final, backupFileOperations{
		link:          operations.link,
		syncDirectory: operations.syncDirectory,
		remove:        operations.remove,
	})
	if err != nil {
		if created {
			return fmt.Errorf("persist executor restore marker: %w", err)
		}
		return fmt.Errorf("publish executor restore marker: %w", err)
	}
	cleanup = false
	return nil
}

func readRestoreMarker(ctx context.Context, root string) (restoreMarker, error) {
	if ctx == nil {
		return restoreMarker{}, fmt.Errorf("executor journal restore context is required")
	}
	if err := ctx.Err(); err != nil {
		return restoreMarker{}, err
	}
	payload, err := readPrivateBackupFile(restoreMarkerPath(root), maxRestoreMarkerSize)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return restoreMarker{}, fmt.Errorf("%w: marker does not exist", ErrInvalidRestoreMarker)
		}
		return restoreMarker{}, fmt.Errorf("read executor restore marker: %w", err)
	}
	var marker restoreMarker
	if err := jsonutil.DecodeOneStrict(payload, &marker); err != nil {
		return restoreMarker{}, fmt.Errorf("%w: decode marker: %v", ErrInvalidRestoreMarker, err)
	}
	if err := validateRestoreMarker(marker); err != nil {
		return restoreMarker{}, err
	}
	return marker, nil
}

func validateRestoreMarker(marker restoreMarker) error {
	if marker.Schema != restoreMarkerSchemaV1 && marker.Schema != restoreMarkerSchema {
		return fmt.Errorf("%w: schema is %q", ErrInvalidRestoreMarker, marker.Schema)
	}
	if !validLowerHex(marker.RestoreID, 8) {
		return fmt.Errorf("%w: invalid restore identity", ErrInvalidRestoreMarker)
	}
	if !validLowerHex(marker.JournalID, journalIdentityBytes) {
		return fmt.Errorf("%w: invalid journal identity", ErrInvalidRestoreMarker)
	}
	if !executorIDPattern.MatchString(marker.ExecutorID) {
		return fmt.Errorf("%w: invalid executor identity", ErrInvalidRestoreMarker)
	}
	if marker.Schema == restoreMarkerSchemaV1 &&
		(marker.SchemaVersion < oldestSchema || marker.SchemaVersion >= 6) {
		return fmt.Errorf("%w: unsupported legacy schema version %d", ErrInvalidRestoreMarker, marker.SchemaVersion)
	}
	if marker.Schema == restoreMarkerSchema && marker.SchemaVersion != currentSchema {
		return fmt.Errorf("%w: unsupported schema version %d", ErrInvalidRestoreMarker, marker.SchemaVersion)
	}
	if _, err := parseCanonicalTime(marker.CreatedAt); err != nil {
		return fmt.Errorf("%w: invalid creation time: %v", ErrInvalidRestoreMarker, err)
	}
	if !validMarkerPath(marker.SourceManifest) || !validMarkerPath(marker.RollbackManifest) {
		return fmt.Errorf("%w: invalid backup manifest path", ErrInvalidRestoreMarker)
	}
	if marker.SourceSizeBytes <= 0 || marker.RollbackSizeBytes <= 0 || marker.PreviousSizeBytes <= 0 {
		return fmt.Errorf("%w: invalid database size", ErrInvalidRestoreMarker)
	}
	if !validSHA256(marker.SourceSHA256) || !validSHA256(marker.RollbackSHA256) ||
		!validSHA256(marker.PreviousSHA256) {
		return fmt.Errorf("%w: invalid database digest", ErrInvalidRestoreMarker)
	}
	if marker.Schema == restoreMarkerSchemaV1 {
		if marker.TargetStreamID != "" || marker.TargetLastSequence != 0 ||
			marker.TargetPreservedThroughSequence != 0 ||
			marker.TargetLastPreparedAt != "" || marker.TargetSizeBytes != 0 ||
			marker.TargetSHA256 != "" {
			return fmt.Errorf("%w: legacy marker contains target state", ErrInvalidRestoreMarker)
		}
		return nil
	}
	if !validLowerHex(marker.TargetStreamID, journalIdentityBytes) ||
		marker.TargetLastSequence < 0 || marker.TargetPreservedThroughSequence < 0 ||
		marker.TargetPreservedThroughSequence > marker.TargetLastSequence ||
		marker.TargetSizeBytes <= 0 ||
		!validSHA256(marker.TargetSHA256) {
		return fmt.Errorf("%w: invalid restore target state", ErrInvalidRestoreMarker)
	}
	if marker.TargetLastSequence == 0 && marker.TargetLastPreparedAt != "" {
		return fmt.Errorf("%w: empty restore target has a preparation time", ErrInvalidRestoreMarker)
	}
	if marker.TargetLastSequence > 0 {
		if _, err := parseCanonicalTime(marker.TargetLastPreparedAt); err != nil {
			return fmt.Errorf("%w: invalid restore target preparation time", ErrInvalidRestoreMarker)
		}
	}
	return nil
}

func validMarkerPath(path string) bool {
	return strings.TrimSpace(path) != "" && filepath.IsAbs(path) && filepath.Clean(path) == path
}

func validLowerHex(value string, byteLength int) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == byteLength && value == strings.ToLower(value)
}

func validSHA256(value string) bool {
	const prefix = "sha256:"
	digest := strings.TrimPrefix(value, prefix)
	decoded, err := hex.DecodeString(digest)
	return strings.HasPrefix(value, prefix) && err == nil && len(decoded) == sha256.Size &&
		digest == strings.ToLower(digest)
}

func clearRestoreMarker(root string, operations restoreFileOperations) error {
	if err := operations.remove(restoreMarkerPath(root)); err != nil {
		return errors.Join(fmt.Errorf("remove executor restore marker: %w", err), ErrRestorePending)
	}
	return nil
}

func newRestoreMarker(
	now time.Time,
	restoreID string,
	metadata journalMetadata,
	sourcePath string,
	source BackupManifest,
	rollback BackupArtifact,
	previousSize int64,
	previousDigest string,
	target claimStreamState,
	targetSize int64,
	targetDigest string,
) restoreMarker {
	var targetPreparedAt string
	if !target.lastPreparedAt.IsZero() {
		targetPreparedAt = target.lastPreparedAt.UTC().Format(time.RFC3339Nano)
	}
	return restoreMarker{
		Schema:                         restoreMarkerSchema,
		RestoreID:                      restoreID,
		JournalID:                      metadata.journalID,
		ExecutorID:                     metadata.executorID,
		SchemaVersion:                  currentSchema,
		CreatedAt:                      now.UTC().Format(time.RFC3339Nano),
		SourceManifest:                 sourcePath,
		SourceSizeBytes:                source.SizeBytes,
		SourceSHA256:                   source.SHA256,
		RollbackManifest:               rollback.ManifestPath,
		RollbackSizeBytes:              rollback.Manifest.SizeBytes,
		RollbackSHA256:                 rollback.Manifest.SHA256,
		PreviousSizeBytes:              previousSize,
		PreviousSHA256:                 "sha256:" + previousDigest,
		TargetStreamID:                 target.streamID,
		TargetLastSequence:             target.lastSequence,
		TargetPreservedThroughSequence: target.preservedThrough,
		TargetLastPreparedAt:           targetPreparedAt,
		TargetSizeBytes:                targetSize,
		TargetSHA256:                   "sha256:" + targetDigest,
	}
}

func (marker restoreMarker) targetClaimStreamState() (claimStreamState, error) {
	if marker.Schema != restoreMarkerSchema {
		return claimStreamState{}, fmt.Errorf("%w: marker has no claim stream target", ErrInvalidRestoreMarker)
	}
	state := claimStreamState{
		streamID:         marker.TargetStreamID,
		lastSequence:     marker.TargetLastSequence,
		preservedThrough: marker.TargetPreservedThroughSequence,
	}
	if marker.TargetLastPreparedAt != "" {
		parsed, err := parseCanonicalTime(marker.TargetLastPreparedAt)
		if err != nil {
			return claimStreamState{}, fmt.Errorf("%w: invalid target preparation time", ErrInvalidRestoreMarker)
		}
		state.lastPreparedAt = parsed
	}
	return state, nil
}
