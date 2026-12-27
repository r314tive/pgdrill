package history

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/r314tive/pgdrill/internal/durablefs"
)

// A single private staging directory suffices under the exclusive store lock.
// It sits outside both enumerated namespaces, so a process exit at any point
// before rename leaves no partial entry visible to readers or retention.
const identityStage = ".pending-identity"

func publishIdentity(ctx context.Context, root, dest string, payload []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	exists, err := privateDirectoryExists(dest)
	if err != nil {
		return err
	}
	if exists {
		// A prior rename may have succeeded without a durability acknowledgement.
		// Never synthesize a lost binding over existing events, reports or a spec.
		if _, found, err := privateRegularFileSize(filepath.Join(dest, "identity.json"), MaxIdentityBytes); err != nil {
			return err
		} else if !found {
			return fmt.Errorf("history identity missing from %s", dest)
		}
		if err := writeImmutable(ctx, dest, filepath.Join(dest, "identity.json"), payload, MaxIdentityBytes); err != nil {
			return err
		}
		return syncDirectory(filepath.Dir(dest))
	}
	stage := filepath.Join(root, identityStage)
	if err := os.Mkdir(stage, 0700); err != nil {
		return fmt.Errorf("create history identity stage: %w", err)
	}
	if err := writeImmutable(ctx, stage, filepath.Join(stage, "identity.json"), payload, MaxIdentityBytes); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(stage, dest); err != nil {
		return fmt.Errorf("publish history identity: %w", err)
	}
	return durablefs.SyncRename(stage, dest)
}

// A crash can leave identity.json and its link source. Never walk or delete a
// tree. Validate every name and file before removing even one of them.
func discardUnpublishedIdentity(path string, staged bool) error {
	entries, err := durablefs.ReadDirBounded(path, maxHistoryTemporaryFilesPerDirectory+1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !(staged && entry.Name() == "identity.json") && !isHistoryTemporaryFileName(entry.Name()) {
			return fmt.Errorf("unexpected entry %q in unpublished history directory %s", entry.Name(), path)
		}
		if _, ok, err := privateRegularFileSize(filepath.Join(path, entry.Name()), MaxIdentityBytes); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("unpublished history entry disappeared")
		}
	}
	for _, entry := range entries {
		if err := os.Remove(filepath.Join(path, entry.Name())); err != nil {
			return err
		}
	}
	return durablefs.Remove(path)
}

// Older writers created the final directory before linking identity.json.
// During new-attempt admission recover only their empty or temporary-only
// directories. Never treat missing identity with retained data as a crash.
func recoverIdentityDirectories(parent string, limit int) ([]string, error) {
	exists, err := privateDirectoryExists(parent)
	if err != nil || !exists {
		return nil, err
	}
	entries, err := durablefs.ReadDirBounded(parent, limit)
	if err != nil {
		return nil, err
	}
	dirs := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !validHashDirectory(entry.Name()) {
			return nil, fmt.Errorf("unexpected history entry %q", entry.Name())
		}
		dir := filepath.Join(parent, entry.Name())
		if err := requireDirectory(dir); err != nil {
			return nil, err
		}
		if _, found, err := privateRegularFileSize(filepath.Join(dir, "identity.json"), MaxIdentityBytes); err != nil {
			return nil, err
		} else if found {
			dirs = append(dirs, dir)
		} else if err := discardUnpublishedIdentity(dir, false); err != nil {
			return nil, err
		}
	}
	return dirs, nil
}
