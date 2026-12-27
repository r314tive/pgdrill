package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/r314tive/pgdrill/internal/durablefs"
	"github.com/r314tive/pgdrill/internal/filelock"
	"golang.org/x/text/unicode/norm"
)

// ValidateTargetLayout also reserves the lock inode against replacement
// by atomic report, receipt or store writes.
func ValidateTargetLayout(workDir string, paths ...string) error {
	if workDir == "" {
		return ValidateStorageLayout(paths...)
	}
	reserved := []string{workDir, filelock.TargetPath(workDir)}
	// Recovery of a never-created workspace also locks the first missing
	// component. Reserve each possible intermediate lock before admission.
	for dir := filepath.Dir(workDir); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if _, err := os.Lstat(dir); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		reserved = append(reserved, filelock.TargetPath(dir))
	}
	return ValidateStorageLayout(append(reserved, paths...)...)
}

// ValidateStorageLayout keeps each projection and store in a separate
// namespace. Call before admission or repair. The caller must control parent
// directories for the duration of the operation.
func ValidateStorageLayout(paths ...string) error {
	resolved := make([]string, 0, len(paths))
	for _, path := range paths {
		if path == "" {
			continue
		}
		if err := durablefs.ValidatePath(path); err != nil {
			return err
		}
		canonical, err := canonicalExistingPrefix(path)
		if err != nil {
			return fmt.Errorf("resolve storage path: %w", err)
		}
		for _, other := range resolved {
			for _, pair := range [][2]string{{other, canonical}, {canonical, other}} {
				overlaps, err := containsStoragePath(pair[0], pair[1])
				if err != nil {
					return err
				}
				if overlaps {
					return fmt.Errorf("storage paths must not overlap: %s and %s", other, canonical)
				}
			}
		}
		resolved = append(resolved, canonical)
	}
	return nil
}

// Filesystems can give multiple spellings to the same directory (including
// composed and decomposed Unicode). Compare existing ancestors by identity.
func containsStoragePath(root, path string) (bool, error) {
	info, err := os.Stat(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	// No inode exists for a new store. Reject canonically equivalent
	// names even on hosts that currently distinguish them. Keep the
	// original spelling for filesystem access.
	rootName := norm.NFD.String(root)
	for {
		name := norm.NFD.String(path)
		if name == rootName || ((runtime.GOOS == "darwin" || runtime.GOOS == "windows") && strings.EqualFold(name, rootName)) {
			return true, nil
		}
		if info != nil {
			other, err := os.Stat(path)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return false, err
			}
			if err == nil && os.SameFile(info, other) {
				return true, nil
			}
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false, nil
		}
		path = parent
	}
}
