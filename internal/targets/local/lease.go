package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/durablefs"
	"github.com/r314tive/pgdrill/internal/filelock"
	"github.com/r314tive/pgdrill/internal/model"
)

// AcquireTarget serializes all attempts using this workspace, independent
// of their journal location. Never unlink the sibling, even during cleanup.
func (*Target) AcquireTarget(ctx context.Context, spec model.TargetSpec) (context.Context, func(), error) {
	return acquireWorkspace(ctx, spec.WorkDir, durablefs.MkdirAll)
}

// AcquireRecoveryTarget must not create missing workspace directories.
func (*Target) AcquireRecoveryTarget(ctx context.Context, spec model.TargetSpec) (func(), error) {
	_, release, err := acquireWorkspace(ctx, spec.WorkDir, nil)
	return release, err
}

func acquireWorkspace(ctx context.Context, work string, mkdir func(string, os.FileMode) error) (context.Context, func(), error) {
	dir := filepath.Clean(work)
	if ctx == nil || dir == "." || dir == filepath.Dir(dir) {
		return nil, nil, fmt.Errorf("invalid local target lease scope")
	}
	if err := durablefs.ValidatePath(work); err != nil {
		return nil, nil, err
	}
	// Admission must still record an already cancelled run as aborted.
	// The lock is nonblocking and does not consume cancellation.

	// If preparation never created the parent, serialize on the first
	// missing component. Check again under the lock: another owner may
	// already have advanced to a deeper component.
	var missing []string
	scope := dir
	for {
		parent := filepath.Dir(scope)
		if _, err := os.Lstat(parent); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) || parent == scope {
			return nil, nil, err
		}
		missing = append(missing, parent)
		scope = parent
	}
	if err := durablefs.MkdirAll(filepath.Dir(scope), 0700); err != nil {
		return nil, nil, err
	}
	// An observer may acquire the next component as soon as its parent
	// becomes visible. Never skip a lock by creating several levels at once.
	for i := len(missing) - 1; i >= 0; i-- {
		scope := missing[i]
		guard, err := lockWorkspace(scope)
		if err != nil {
			return nil, nil, err
		}

		if _, err := os.Lstat(scope); !errors.Is(err, os.ErrNotExist) {
			_ = guard.Close()
			return nil, nil, fmt.Errorf("local target parent changed during acquisition: %s", scope)
		}
		if mkdir == nil {
			// Keep the guard until recovery has verified absence.
			return ctx, sync.OnceFunc(func() { _ = guard.Close() }), nil
		}
		err = mkdir(scope, 0700)
		_ = guard.Close()
		if err != nil {
			return nil, nil, err
		}
	}
	f, err := lockWorkspace(dir)
	if err != nil {
		return nil, nil, err
	}
	// LOCK_UN would also drop the flock held by every inherited descriptor.
	return command.WithProcessLease(ctx, f), sync.OnceFunc(func() { _ = f.Close() }), nil
}

func lockWorkspace(dir string) (*os.File, error) {
	f, err := filelock.OpenPrivate(filelock.TargetPath(dir), os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, fmt.Errorf("open local target lock: %w", err)
	}
	ok, err := filelock.TryLock(f, filelock.Exclusive)
	if err != nil || !ok {
		_ = f.Close()
		if err != nil {
			return nil, fmt.Errorf("lock local target: %w", err)
		}
		return nil, fmt.Errorf("local target busy: executor, child process or recovery still holds %s", dir)
	}
	return f, nil
}
