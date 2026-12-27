// Package sqliteinspect guards offline reads of existing rollback-journal
// SQLite state. Callers validate their private directory and database schema.
package sqliteinspect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/r314tive/pgdrill/internal/filelock"
)

// File holds the existing process lock in shared mode without creating files.
// It does not establish that database work or child processes have stopped.
type File struct {
	Path     string
	root     string
	rootInfo os.FileInfo
	lockPath string
	lock     *os.File
	database *os.File
}

// Open requires an already validated private directory and existing private
// regular lock/database files. It rejects SQLite sidecars before driver open.
func Open(ctx context.Context, root, lockName, databaseName string) (_ *File, returnErr error) {
	if ctx == nil {
		return nil, fmt.Errorf("state inspection context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(root) || filepath.Dir(root) == root || filepath.Base(lockName) != lockName ||
		filepath.Base(databaseName) != databaseName || lockName == "." || databaseName == "." ||
		lockName == ".." || databaseName == ".." || lockName == "" || databaseName == "" || lockName == databaseName {
		return nil, fmt.Errorf("invalid state inspection paths")
	}
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	if !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("state inspection requires a real directory")
	}
	result := &File{Path: filepath.Join(root, databaseName), root: root, rootInfo: rootInfo, lockPath: filepath.Join(root, lockName)}
	result.lock, err = filelock.OpenPrivate(result.lockPath, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer func() {
		if returnErr != nil {
			returnErr = errors.Join(returnErr, result.Close())
		}
	}()
	if err := filelock.Lock(ctx, result.lock, filelock.Shared); err != nil {
		return nil, fmt.Errorf("wait for offline state lock: %w", err)
	}
	result.database, err = filelock.OpenPrivate(result.Path, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	if err := result.Check(); err != nil {
		return nil, err
	}
	var header [100]byte
	if _, err := result.database.ReadAt(header[:], 0); err != nil {
		return nil, fmt.Errorf("read SQLite header: %w", err)
	}
	if string(header[:16]) != "SQLite format 3\x00" || header[18] != 1 || header[19] != 1 {
		return nil, fmt.Errorf("offline inspection requires rollback-journal SQLite state; no automatic recovery is performed")
	}
	return result, nil
}

// Check rejects path replacement and any rollback/WAL sidecar. The process
// lock coordinates supported owners, not arbitrary writers ignoring it.
func (f *File) Check() error {
	if f == nil || f.database == nil || f.lock == nil {
		return fmt.Errorf("state inspection file is closed")
	}
	currentRoot, err := os.Lstat(f.root)
	if err != nil {
		return err
	}
	if !currentRoot.IsDir() || !os.SameFile(currentRoot, f.rootInfo) {
		return fmt.Errorf("state inspection directory changed")
	}
	for path, descriptor := range map[string]*os.File{f.Path: f.database, f.lockPath: f.lock} {
		pathInfo, pathErr := os.Lstat(path)
		fileInfo, fileErr := descriptor.Stat()
		if err := errors.Join(pathErr, fileErr); err != nil {
			return err
		}
		if !pathInfo.Mode().IsRegular() || !os.SameFile(pathInfo, fileInfo) {
			return fmt.Errorf("state inspection file changed: %s", path)
		}
	}
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		if _, err := os.Lstat(f.Path + suffix); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return err
			}
			return fmt.Errorf("SQLite sidecar %s is present; stop the owner and use its recovery procedure before inspection", suffix)
		}
	}
	return nil
}

// Digest hashes the pinned file while the caller retains a SQLite read
// transaction. A digest identifies bytes; it does not authenticate their owner.
func (f *File) Digest(ctx context.Context) (string, error) {
	if ctx == nil {
		return "", fmt.Errorf("state inspection digest context is required")
	}
	if err := f.Check(); err != nil {
		return "", err
	}
	info, err := f.database.Stat()
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	reader := io.NewSectionReader(f.database, 0, info.Size())
	var buffer [32 << 10]byte
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := reader.Read(buffer[:])
		_, _ = hash.Write(buffer[:n])
		total += int64(n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
	}
	if total != info.Size() {
		return "", fmt.Errorf("state inspection database size changed")
	}
	if err := f.Check(); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(hash.Sum(nil)), nil
}

// Close releases the database descriptor and process lock. It is idempotent.
func (f *File) Close() error {
	if f == nil {
		return nil
	}
	var err error
	if f.database != nil {
		err = f.database.Close()
		f.database = nil
	}
	if f.lock != nil {
		err = errors.Join(err, filelock.Unlock(f.lock), f.lock.Close())
		f.lock = nil
	}
	return err
}
