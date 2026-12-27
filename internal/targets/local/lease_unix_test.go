//go:build unix

package local

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/model"
)

func TestLeaseSurvivesExecutorClose(t *testing.T) {
	spec := model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: filepath.Join(t.TempDir(), "restore")}
	ctx, release, err := new(Target).AcquireTarget(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	child := exec.CommandContext(t.Context(), "/bin/cat")
	child.Stdin = reader
	command.InheritProcessLease(ctx, child)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	release()
	_, busy := new(Target).AcquireRecoveryTarget(t.Context(), spec)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	if busy == nil {
		t.Fatal("recovery entered while child still owned the target")
	}
	free, err := new(Target).AcquireRecoveryTarget(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	free()
}
