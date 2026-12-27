package archivetree_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/archivetree"
)

const golden = "sha256:dc95efdaf7c7b23a7b4d34dbd366291c004292b8f1d1895b3b55f5ad052dc1ae"

func require(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	require(t, os.Mkdir(filepath.Join(root, "a"), 0700))
	require(t, os.Mkdir(filepath.Join(root, "empty"), 0700))
	for name, data := range map[string]string{"a/file": "b\x00x", "a-": "", "z": "w"} {
		path := filepath.Join(root, name)
		require(t, os.WriteFile(path, []byte(data), 0600))
		stamp := time.Unix(1700000000, 123456000)
		require(t, os.Chtimes(path, stamp, stamp))
	}
	return root
}

func TestDigestV1(t *testing.T) {
	src := fixture(t)
	digest, err := archivetree.Digest(t.Context(), src)
	require(t, err)
	if digest != golden || !archivetree.Valid(digest) {
		t.Fatalf("digest %q", digest)
	}
	for _, value := range []string{"", golden[:70], golden + "0", strings.ToUpper(golden), golden[:70] + "G"} {
		if archivetree.Valid(value) {
			t.Errorf("accepted %q", value)
		}
	}
	for name, change := range map[string]func(string) error{
		"path": func(p string) error { return os.Rename(p, p+"2") },
		"time": func(p string) error { return os.Chtimes(p, time.Time{}, time.Unix(1700000000, 123457000)) },
		"same size and time": func(p string) error {
			if err := os.WriteFile(p, []byte("W"), 0600); err != nil {
				return err
			}
			return os.Chtimes(p, time.Time{}, time.Unix(1700000000, 123456000))
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := fixture(t)
			require(t, change(filepath.Join(root, "z")))
			got, err := archivetree.Digest(t.Context(), root)
			require(t, err)
			if got == digest {
				t.Fatal("change did not affect digest")
			}
		})
	}
}

func TestSnapshotIsolation(t *testing.T) {
	src := fixture(t)
	dst := filepath.Join(t.TempDir(), "copy")
	require(t, archivetree.Snapshot(t.Context(), src, dst, golden, 4))
	require(t, os.WriteFile(filepath.Join(src, "z"), []byte("other"), 0600))
	got, err := archivetree.Digest(t.Context(), dst)
	require(t, err)
	if got != golden {
		t.Fatal("snapshot changed with source")
	}
	for _, p := range []string{dst, filepath.Join(dst, "a", "file"), filepath.Join(dst, "empty")} {
		info, err := os.Stat(p)
		require(t, err)
		if info.Mode().Perm()&0077 != 0 {
			t.Errorf("%s is not private", p)
		}
	}
	physical, err := filepath.EvalSymlinks(dst)
	require(t, err)
	if err := archivetree.VerifyReadOnly(t.Context(), physical, golden); err == nil {
		t.Fatal("accepted writable mount with read-only files")
	}
}

func TestSnapshotRefusals(t *testing.T) {
	src := fixture(t)
	dir := t.TempDir()
	dst := filepath.Join(dir, "copy")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		ctx    context.Context
		digest string
		cap    int64
	}{
		{ctx, golden, 4}, {t.Context(), golden, 3}, {t.Context(), golden, 0}, {t.Context(), "", 4}, {t.Context(), "sha256:" + strings.Repeat("a", 64), 4},
	} {
		err := archivetree.Snapshot(tc.ctx, src, dst, tc.digest, tc.cap)
		if err == nil {
			t.Fatal("unexpected success")
		}
		if tc.ctx.Err() != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("lost cancellation: %v", err)
		}
		if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("left partial destination: %v", err)
		}
	}
	for _, bad := range []string{src, filepath.Join(src, "a", "nested"), dir, dir + "/../bad", "relative"} {
		if err := archivetree.Snapshot(t.Context(), src, bad, golden, 4); err == nil {
			t.Fatalf("accepted destination %s", bad)
		}
	}
	after, err := archivetree.Digest(t.Context(), src)
	require(t, err)
	if after != golden {
		t.Fatal("source overwritten")
	}
}

func TestInvalidTree(t *testing.T) {
	root := fixture(t)
	alias := filepath.Join(t.TempDir(), "alias")
	require(t, os.Symlink(root, alias))
	if err := archivetree.Snapshot(t.Context(), root, filepath.Join(alias, "out"), golden, 4); err == nil {
		t.Fatal("overlap via symlink")
	}
	for _, path := range []string{alias, alias + "/", t.TempDir(), "relative", root + "/a/../", filepath.Join(root, "z")} {
		if _, err := archivetree.Digest(t.Context(), path); err == nil {
			t.Fatalf("accepted %s", path)
		}
	}
	require(t, os.Symlink("z", filepath.Join(root, "link")))
	if _, err := archivetree.Digest(t.Context(), root); err == nil {
		t.Fatal("accepted internal symlink")
	}
}
