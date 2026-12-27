// Package archivetree binds a WAL-G FILE archive to the bytes of its objects.
//
// Version 1 hashes "pgdrill.archive-tree/v1" followed by NUL and one record
// per regular file in fs.WalkDir order. A record is the byte length of its
// slash-separated relative path, the UTF-8 path, the file size, mtime in Unix
// seconds and nanosecond fraction, then the file bytes. All numbers are
// 64-bit big-endian integers (two's complement for signed seconds). WAL-G
// can use mtimes for selection. Empty directories, ownership and permissions
// are excluded.
package archivetree

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const prefix = "sha256:"

// Valid accepts only the canonical lowercase SHA-256 representation.
func Valid(digest string) bool {
	hex, ok := strings.CutPrefix(digest, prefix)
	return ok && len(hex) == 2*sha256.Size && strings.Trim(hex, "0123456789abcdef") == ""
}

// Digest reads a quiescent archive. A tree walk cannot make a live, writable
// archive immutable. Use a private snapshot for execution.
func Digest(ctx context.Context, root string) (string, error) {
	return scan(ctx, root, nil, 0, false)
}

// VerifyReadOnly requires the entire archive on read-only Linux mounts.
// This excludes accidental writes by the executor. The caller must trust
// the mount namespace, path ancestors and backing storage against changes
// through another mount or a privileged process.
func VerifyReadOnly(ctx context.Context, root, expected string) error {
	if !Valid(expected) {
		return errors.New("invalid archive content digest")
	}
	path, err := cleanDir(root)
	if err != nil {
		return err
	}
	physical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if physical != path {
		return errors.New("archive path must not use symlinks")
	}
	got, err := scan(ctx, path, nil, 0, true)
	if err != nil {
		return err
	}
	if got != expected {
		return errors.New("archive content differs from expected digest")
	}
	return nil
}

func cleanDir(path string) (string, error) {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(path) || (path != clean && path != clean+string(filepath.Separator)) {
		return "", errors.New("archive directory requires a clean absolute path")
	}
	return clean, nil
}

// Snapshot makes a new private copy and checks its contents against an
// independently retained digest. maxBytes bounds the sum of regular file
// sizes, excluding filesystem overhead. The caller must exclusively control
// the destination parent and keep the result isolated until execution ends.
// An interrupted copy is never authoritative. Verify before every use.
func Snapshot(ctx context.Context, source, destination, expected string, maxBytes int64) (err error) {
	if !Valid(expected) || maxBytes <= 0 {
		return errors.New("expected archive digest and positive byte limit required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	source, err = cleanDir(source)
	if err != nil {
		return err
	}
	destination, err = cleanDir(destination)
	if err != nil {
		return err
	}
	dir, name := filepath.Dir(destination), filepath.Base(destination)
	if dir == destination {
		return errors.New("invalid archive destination")
	}
	if err := outsideSource(source, dir); err != nil {
		return err
	}
	parent, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	if err := parent.Mkdir(name, 0700); err != nil {
		return err
	}
	owned, err := parent.Lstat(name)
	if err != nil {
		return err
	}
	defer func() {
		current, statErr := parent.Lstat(name)
		if statErr != nil || !os.SameFile(owned, current) {
			err = errors.Join(err, errors.New("snapshot destination changed during copy"), statErr)
			return
		}
		if err != nil {
			err = errors.Join(err, parent.RemoveAll(name))
		}
	}()
	dst, err := parent.OpenRoot(name)
	if err != nil {
		return err
	}
	defer dst.Close()
	got, err := scan(ctx, source, dst, maxBytes, false)
	if err != nil {
		return err
	}
	if got != expected {
		return errors.New("source archive content differs from expected digest")
	}
	copied, err := Digest(ctx, destination)
	if err != nil {
		return err
	}
	if copied != expected {
		return errors.New("copied archive content differs from expected digest")
	}
	return ctx.Err()
}

// Check real ancestors, including a symlinked destination parent. A destination
// containing the source already exists and will fail exclusive creation.
func outsideSource(source, dir string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("archive source must be a directory without a symlink")
	}
	path, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	for {
		ancestor, err := os.Stat(path)
		if err != nil {
			return err
		}
		if os.SameFile(info, ancestor) {
			return errors.New("archive destination overlaps source")
		}
		next := filepath.Dir(path)
		if path == next {
			return nil
		}
		path = next
	}
}

func scan(ctx context.Context, path string, dst *os.Root, remaining int64, readOnly bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path, err := cleanDir(path)
	if err != nil {
		return "", err
	}
	initial, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !initial.IsDir() {
		return "", errors.New("archive source must be a directory without a symlink")
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := checkIdentity(root, ".", initial); err != nil {
		return "", err
	}
	var snapshot fs.FileInfo
	if dst != nil {
		snapshot, err = dst.Stat(".")
		if err != nil {
			return "", err
		}
	}
	hash := sha256.New()
	io.WriteString(hash, "pgdrill.archive-tree/v1\x00")
	buf := make([]byte, 128<<10)
	anyFile := false
	err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if rel == "." {
			if readOnly {
				return checkDirectory(root, ".")
			}
			return nil
		}
		name, err := filepath.Localize(rel)
		if err != nil {
			return err
		}
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		if d.IsDir() != info.IsDir() || d.Type()&fs.ModeSymlink != 0 {
			return errors.New("unexpected archive entry type")
		}
		if info.IsDir() {
			if readOnly {
				return checkDirectory(root, name)
			}
			if dst != nil {
				// Bind mounts can hide containment from lexical ancestor checks.
				if os.SameFile(info, snapshot) {
					return errors.New("archive destination overlaps source")
				}
				return dst.Mkdir(name, 0700)
			}
			return nil
		}
		if !info.Mode().IsRegular() || info.Size() < 0 {
			return errors.New("archive contains a link or special file")
		}
		if dst != nil {
			if info.Size() > remaining {
				return errors.New("archive exceeds snapshot byte limit")
			}
			remaining -= info.Size()
		}
		anyFile = true
		hash.Write(binary.BigEndian.AppendUint64(nil, uint64(len(rel))))
		io.WriteString(hash, rel)
		hash.Write(binary.BigEndian.AppendUint64(nil, uint64(info.Size())))
		hash.Write(binary.BigEndian.AppendUint64(nil, uint64(info.ModTime().Unix())))
		hash.Write(binary.BigEndian.AppendUint64(nil, uint64(info.ModTime().Nanosecond())))
		return stream(ctx, root, dst, name, info, hash, buf, readOnly)
	})
	if err != nil {
		return "", err
	}
	if !anyFile {
		return "", errors.New("archive contains no files")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s%x", prefix, hash.Sum(nil)), nil
}

func checkDirectory(root *os.Root, name string) error {
	dir, err := root.OpenFile(name, os.O_RDONLY|readFlags, 0)
	if err != nil {
		return err
	}
	defer dir.Close()
	return checkMount(dir)
}

func checkIdentity(root *os.Root, name string, expected fs.FileInfo) error {
	actual, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !os.SameFile(expected, actual) || actual.Size() != expected.Size() || !actual.ModTime().Equal(expected.ModTime()) {
		return errors.New("archive changed while reading")
	}
	return nil
}

func stream(ctx context.Context, src, dst *os.Root, name string, info fs.FileInfo, w io.Writer, buf []byte, readOnly bool) error {
	f, err := src.OpenFile(name, os.O_RDONLY|readFlags, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, opened) {
		return errors.New("archive file replaced before reading")
	}
	if readOnly {
		if err := checkMount(f); err != nil {
			return err
		}
	}
	var out *os.File
	if dst != nil {
		out, err = dst.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0400)
		if err != nil {
			return err
		}
		w = io.MultiWriter(w, out)
	}
	n, err := io.CopyBuffer(w, io.LimitReader(cancelReader{ctx, f}, info.Size()), buf)
	if out != nil {
		err = errors.Join(err, out.Close())
	}
	if err != nil {
		return err
	}
	if n != info.Size() {
		return io.ErrUnexpectedEOF
	}
	if err := checkIdentity(src, name, info); err != nil {
		return err
	}
	if dst != nil {
		return dst.Chtimes(name, info.ModTime(), info.ModTime())
	}
	return nil
}

type cancelReader struct {
	ctx context.Context
	f   *os.File
}

func (r cancelReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.f.Read(p)
}
