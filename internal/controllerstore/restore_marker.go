package controllerstore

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
	restoreMarkerFileName = ".controller.restore.pending.json"
	restoreMarkerSchema   = "pgdrill.controller-restore/v1"
	maxRestoreMarkerSize  = 64 << 10
)

var (
	// ErrRestorePending prevents normal controller startup after an interrupted
	// offline restore until an administrator commits or rolls it back.
	ErrRestorePending = errors.New("controller restore requires recovery")
	// ErrInvalidRestoreMarker identifies malformed or inconsistent restore
	// recovery metadata.
	ErrInvalidRestoreMarker = errors.New("invalid controller restore marker")
)

type restoreMarker struct {
	Schema            string `json:"schema"`
	RestoreID         string `json:"restore_id"`
	DatabaseID        string `json:"database_id"`
	SchemaVersion     int    `json:"schema_version"`
	CreatedAt         string `json:"created_at"`
	SourceManifest    string `json:"source_manifest"`
	SourceSizeBytes   int64  `json:"source_size_bytes"`
	SourceSHA256      string `json:"source_sha256"`
	RollbackManifest  string `json:"rollback_manifest"`
	RollbackSizeBytes int64  `json:"rollback_size_bytes"`
	RollbackSHA256    string `json:"rollback_sha256"`
	PreviousSizeBytes int64  `json:"previous_size_bytes"`
	PreviousSHA256    string `json:"previous_sha256"`
}

func restoreMarkerPath(root string) string {
	return filepath.Join(root, restoreMarkerFileName)
}

func rejectPendingRestore(root string) error {
	path := restoreMarkerPath(root)
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("%w: %s", ErrRestorePending, path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect controller restore marker: %w", err)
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
		return fmt.Errorf("encode controller restore marker: %w", err)
	}
	payload = append(payload, '\n')
	if len(payload) > maxRestoreMarkerSize {
		return fmt.Errorf("controller restore marker exceeds %d bytes", maxRestoreMarkerSize)
	}

	final := restoreMarkerPath(root)
	temporary := final + ".tmp-" + marker.RestoreID
	if err := reservePrivateFile(temporary, final); err != nil {
		return fmt.Errorf("reserve controller restore marker: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			returnErr = errors.Join(returnErr, operations.remove(temporary))
		}
	}()
	file, err := filelock.OpenPrivate(temporary, os.O_WRONLY)
	if err != nil {
		return fmt.Errorf("open controller restore marker: %w", err)
	}
	_, writeErr := file.Write(payload)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return fmt.Errorf("write controller restore marker: %w", err)
	}

	created, err := publishBackupFile(temporary, final, backupFileOperations{
		link:          operations.link,
		syncDirectory: operations.syncDirectory,
		remove:        operations.remove,
	})
	if err != nil {
		if created {
			return fmt.Errorf("persist controller restore marker: %w", err)
		}
		return fmt.Errorf("publish controller restore marker: %w", err)
	}
	cleanup = false
	return nil
}

func readRestoreMarker(ctx context.Context, root string) (restoreMarker, error) {
	if ctx == nil {
		return restoreMarker{}, fmt.Errorf("controller restore context is required")
	}
	if err := ctx.Err(); err != nil {
		return restoreMarker{}, err
	}
	payload, err := readPrivateFile(restoreMarkerPath(root), maxRestoreMarkerSize)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return restoreMarker{}, fmt.Errorf("%w: marker does not exist", ErrInvalidRestoreMarker)
		}
		return restoreMarker{}, fmt.Errorf("read controller restore marker: %w", err)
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
	if marker.Schema != restoreMarkerSchema {
		return fmt.Errorf("%w: schema is %q", ErrInvalidRestoreMarker, marker.Schema)
	}
	if !validLowerHex(marker.RestoreID, 8) {
		return fmt.Errorf("%w: invalid restore identity", ErrInvalidRestoreMarker)
	}
	if !validLowerHex(marker.DatabaseID, databaseIdentityLen) {
		return fmt.Errorf("%w: invalid database identity", ErrInvalidRestoreMarker)
	}
	if marker.SchemaVersion != currentSchema {
		return fmt.Errorf("%w: unsupported schema version %d", ErrInvalidRestoreMarker, marker.SchemaVersion)
	}
	if _, err := parseCanonicalTime(marker.CreatedAt); err != nil {
		return fmt.Errorf("%w: invalid creation time: %v", ErrInvalidRestoreMarker, err)
	}
	if !validMarkerPath(marker.SourceManifest) {
		return fmt.Errorf("%w: invalid source manifest path", ErrInvalidRestoreMarker)
	}
	if !validMarkerPath(marker.RollbackManifest) {
		return fmt.Errorf("%w: invalid rollback manifest path", ErrInvalidRestoreMarker)
	}
	if marker.SourceSizeBytes <= 0 {
		return fmt.Errorf("%w: invalid source size %d", ErrInvalidRestoreMarker, marker.SourceSizeBytes)
	}
	if marker.RollbackSizeBytes <= 0 {
		return fmt.Errorf("%w: invalid rollback size %d", ErrInvalidRestoreMarker, marker.RollbackSizeBytes)
	}
	if marker.PreviousSizeBytes <= 0 {
		return fmt.Errorf("%w: invalid previous size %d", ErrInvalidRestoreMarker, marker.PreviousSizeBytes)
	}
	if !validSHA256(marker.SourceSHA256) {
		return fmt.Errorf("%w: invalid source digest", ErrInvalidRestoreMarker)
	}
	if !validSHA256(marker.RollbackSHA256) {
		return fmt.Errorf("%w: invalid rollback digest", ErrInvalidRestoreMarker)
	}
	if !validSHA256(marker.PreviousSHA256) {
		return fmt.Errorf("%w: invalid previous digest", ErrInvalidRestoreMarker)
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
	return strings.HasPrefix(value, prefix) && err == nil && len(decoded) == sha256.Size && digest == strings.ToLower(digest)
}

func clearRestoreMarker(root string, operations restoreFileOperations) error {
	if err := operations.remove(restoreMarkerPath(root)); err != nil {
		return errors.Join(fmt.Errorf("remove controller restore marker: %w", err), ErrRestorePending)
	}
	return nil
}

func newRestoreMarker(
	now time.Time,
	restoreID string,
	databaseID string,
	sourcePath string,
	source BackupManifest,
	rollback BackupArtifact,
	previousSize int64,
	previousDigest string,
) restoreMarker {
	return restoreMarker{
		Schema:            restoreMarkerSchema,
		RestoreID:         restoreID,
		DatabaseID:        databaseID,
		SchemaVersion:     currentSchema,
		CreatedAt:         now.UTC().Format(time.RFC3339Nano),
		SourceManifest:    sourcePath,
		SourceSizeBytes:   source.SizeBytes,
		SourceSHA256:      source.SHA256,
		RollbackManifest:  rollback.ManifestPath,
		RollbackSizeBytes: rollback.Manifest.SizeBytes,
		RollbackSHA256:    rollback.Manifest.SHA256,
		PreviousSizeBytes: previousSize,
		PreviousSHA256:    "sha256:" + previousDigest,
	}
}
