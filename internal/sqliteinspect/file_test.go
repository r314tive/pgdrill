package sqliteinspect

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/filelock"
)

func inspectionFiles(t *testing.T) (string, []byte) {
	t.Helper()
	root := t.TempDir()
	data := make([]byte, 100)
	copy(data, "SQLite format 3\x00")
	data[18], data[19] = 1, 1
	for name, payload := range map[string][]byte{"state.db": data, ".lock": nil} {
		if err := os.WriteFile(filepath.Join(root, name), payload, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root, data
}

func TestFileDigestAndClose(t *testing.T) {
	root, data := inspectionFiles(t)
	f, err := Open(context.Background(), root, ".lock", "state.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	digest, err := f.Digest(context.Background())
	if want := fmt.Sprintf("sha256:%x", sha256.Sum256(data)); err != nil || digest != want {
		t.Fatalf("digest=%q, err=%v", digest, err)
	}
	var nilContext context.Context
	if _, err := f.Digest(nilContext); err == nil {
		t.Fatal("accepted nil context")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.Digest(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled digest: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Check(); err == nil {
		t.Fatal("accepted closed file")
	}
	var absent *File
	if err := absent.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestFileRejectsUnsafeInputWithoutRepair(t *testing.T) {
	for _, variant := range []string{"missing lock", "missing database", "short header", "foreign header", "wal header", "journal", "wal", "shm", "database symlink", "lock symlink"} {
		t.Run(variant, func(t *testing.T) {
			root, data := inspectionFiles(t)
			path := filepath.Join(root, "state.db")
			var err error
			switch variant {
			case "missing lock":
				err = os.Remove(filepath.Join(root, ".lock"))
			case "missing database":
				err = os.Remove(path)
			case "short header":
				err = os.WriteFile(path, data[:10], 0o600)
			case "foreign header":
				data[0] = 'x'
				err = os.WriteFile(path, data, 0o600)
			case "wal header":
				data[18], data[19] = 2, 2
				err = os.WriteFile(path, data, 0o600)
			case "journal", "wal", "shm":
				err = os.WriteFile(path+"-"+variant, []byte("retained"), 0o600)
			case "lock symlink", "database symlink":
				if variant == "lock symlink" {
					path = filepath.Join(root, ".lock")
				}
				if err = os.Rename(path, path+".original"); err == nil {
					err = os.Symlink(path+".original", path)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if f, err := Open(context.Background(), root, ".lock", "state.db"); err == nil {
				_ = f.Close()
				t.Fatal("accepted unsafe state")
			}
			after, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(after) != len(before) {
				t.Fatal("inspection created or removed files")
			}
			for i := range before {
				if before[i].Name() != after[i].Name() {
					t.Fatal("inspection replaced directory entries")
				}
			}
		})
	}
}

func TestFileLockAndReplacement(t *testing.T) {
	root, _ := inspectionFiles(t)
	owner, err := filelock.OpenPrivate(filepath.Join(root, ".lock"), os.O_RDWR)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close() //nolint:errcheck
	if err := filelock.Lock(context.Background(), owner, filelock.Exclusive); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if f, err := Open(ctx, root, ".lock", "state.db"); !errors.Is(err, context.DeadlineExceeded) {
		if f != nil {
			_ = f.Close()
		}
		t.Fatalf("owner lock: %v", err)
	}
	if err := filelock.Unlock(owner); err != nil {
		t.Fatal(err)
	}
	f, err := Open(context.Background(), root, ".lock", "state.db")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint:errcheck
	if err := os.Rename(f.Path, f.Path+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.Path, make([]byte, 100), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.Check(); err == nil {
		t.Fatal("accepted replaced database")
	}
}

func TestFileRejectsInvalidPathsAndContexts(t *testing.T) {
	root, _ := inspectionFiles(t)
	for _, values := range [][3]string{{"relative", ".lock", "state.db"}, {string(filepath.Separator), ".lock", "state.db"}, {root, "..", "state.db"}, {root, ".lock", "../state.db"}, {root, ".lock", ".lock"}} {
		if f, err := Open(context.Background(), values[0], values[1], values[2]); err == nil {
			_ = f.Close()
			t.Fatal("accepted invalid path")
		}
	}
	var nilContext context.Context
	if _, err := Open(nilContext, root, ".lock", "state.db"); err == nil {
		t.Fatal("accepted nil context")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Open(ctx, root, ".lock", "state.db"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
