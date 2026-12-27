package executor

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/r314tive/pgdrill/internal/durablefs"
)

func ensurePrivateDirectory(path string) error {
	parent := filepath.Dir(path)
	if err := durablefs.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	created := false
	if err := os.Mkdir(path, 0o700); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
	} else {
		created = true
	}
	if created {
		if err := protectCreatedDirectory(path); err != nil {
			return errors.Join(err, durablefs.Remove(path))
		}
	}
	if err := requirePrivateDirectory(path); err != nil {
		return err
	}
	if err := durablefs.SyncDirectory(parent); err != nil {
		return fmt.Errorf("sync executor journal parent directory: %w", err)
	}
	return nil
}

func canonicalDirectory(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return filepath.Clean(resolved), nil
}

// canonicalPath resolves the longest existing prefix so physical containment
// can be checked before a destination is created.
func canonicalPath(path string) (string, error) {
	path = filepath.Clean(path)
	current := path
	missing := make([]string, 0, 2)
	for {
		if _, err := os.Lstat(current); err == nil {
			resolved, err := filepath.EvalSymlinks(current)
			if err != nil {
				return "", err
			}
			parts := append([]string{resolved}, missing...)
			return filepath.Clean(filepath.Join(parts...)), nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", fmt.Errorf("resolve existing path prefix for %s", path)
		}
		missing = append([]string{filepath.Base(current)}, missing...)
		current = parent
	}
}

func pathWithin(root, candidate string) (bool, error) {
	root = filepath.Clean(root)
	candidate = filepath.Clean(candidate)
	if runtime.GOOS == "windows" {
		if !strings.EqualFold(filepath.VolumeName(root), filepath.VolumeName(candidate)) {
			return false, nil
		}
		root = strings.ToLower(root)
		candidate = strings.ToLower(candidate)
	}
	relative, err := filepath.Rel(root, candidate)
	if err != nil {
		return false, err
	}
	return relative == "." ||
		(relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))), nil
}
