package checkpoint

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/r314tive/pgdrill/internal/durablefs"
	"github.com/r314tive/pgdrill/internal/filelock"
	"github.com/r314tive/pgdrill/internal/model"
)

var ErrAttemptBusy = errors.New("attempt already has an active executor or recovery owner")

// AcquireAttempt coordinates the whole mutation lifecycle. Unlike the
// checkpoint read/write lock, it never prevents inspection of a live attempt.
// Release is idempotent and a stale release cannot unlock a later owner.
func (s *MemoryStore) AcquireAttempt(id model.AttemptIdentity) (func(), error) {
	if s == nil {
		return nil, errors.New("memory checkpoint store is required")
	}
	if err := id.Validate(); err != nil {
		return nil, err
	}
	if _, busy := s.owners.LoadOrStore(id, struct{}{}); busy {
		return nil, ErrAttemptBusy
	}
	return sync.OnceFunc(func() { s.owners.Delete(id) }), nil
}

func (s DirectoryStore) AcquireAttempt(id model.AttemptIdentity) (func(), error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(s.Path) == "" {
		return nil, errors.New("checkpoint store path is required")
	}
	root := filepath.Clean(s.Path)
	if err := durablefs.MkdirAll(root, 0700); err != nil {
		return nil, fmt.Errorf("create journal root: %w", err)
	}
	if err := ensureRealCheckpointDirectory(root); err != nil {
		return nil, err
	}
	// A stable sibling avoids extending the v1 attempt directory format.
	// Never unlink the inode on release: another process may have opened it.
	owner := s.ownerPath(id)
	if err := durablefs.MkdirAll(owner, 0700); err != nil {
		return nil, fmt.Errorf("create attempt owner directory: %w", err)
	}
	if err := ensureRealCheckpointDirectory(owner); err != nil {
		return nil, err
	}
	f, err := openAttemptLock(filepath.Join(owner, ".lock"), true)
	if err != nil {
		return nil, err
	}
	ok, err := filelock.TryLock(f, filelock.Exclusive)
	if err != nil || !ok {
		_ = f.Close()
		if err != nil {
			return nil, fmt.Errorf("lock attempt owner: %w", err)
		}
		return nil, ErrAttemptBusy
	}
	return sync.OnceFunc(func() { _ = filelock.Unlock(f); _ = f.Close() }), nil
}
