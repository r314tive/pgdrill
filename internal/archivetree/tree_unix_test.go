//go:build unix

package archivetree_test

import (
	"path/filepath"
	"syscall"
	"testing"

	"github.com/r314tive/pgdrill/internal/archivetree"
)

func TestFIFORejected(t *testing.T) {
	src := fixture(t)
	require(t, syscall.Mkfifo(filepath.Join(src, "pipe"), 0600))
	if _, err := archivetree.Digest(t.Context(), src); err == nil {
		t.Fatal("accepted FIFO")
	}
}
