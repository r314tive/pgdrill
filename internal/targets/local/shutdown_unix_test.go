//go:build linux || darwin

package local

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestDestroyRetriesAbsenceCheckAfterParentFailure(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "parent")
	work := filepath.Join(parent, "restore")
	target := New(Config{RemoveWorkDir: true}, nil)
	if err := prepareTarget(t, target, model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: work}); err != nil {
		t.Fatal(err)
	}
	beginLocalOperation(t, target, model.OperationTargetCleanup, "cleanup", 1)
	// Both names appear absent through a dangling parent, but the removal
	// cannot be verified or synced until the parent chain is valid again.
	if err := os.RemoveAll(parent); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "missing"), parent); err != nil {
		t.Fatal(err)
	}
	if _, err := target.Destroy(t.Context()); err == nil || !target.prepared {
		t.Fatalf("invalid parent: err=%v prepared=%t", err, target.prepared)
	}
	if err := os.Remove(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := target.Destroy(t.Context()); err != nil || target.prepared {
		t.Fatalf("retry: err=%v prepared=%t", err, target.prepared)
	}
}

func TestCancelPreservesTargetUntilPostgresGroupExits(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, "restore")
	binary := filepath.Join(dir, "postgres")
	writeExecutable(t, binary, `#!/bin/sh
data_dir="$2"
trap 'rm -f "$data_dir/postmaster.pid"; exit 0' TERM
printf '%s\n' "$$" "$data_dir" 0 15432 127.0.0.1 127.0.0.1 '0 0' ready > "$data_dir/postmaster.pid"
while true; do sleep 0.1; done
`)
	target := New(Config{RemoveWorkDir: true, PostgresBinary: binary, ShutdownTimeout: 5 * time.Second}, nil)
	if err := prepareTarget(t, target, model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: work}); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(work, "data")
	if err := os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	writePostgresVersion(t, data, "17")
	beginLocalOperation(t, target, model.OperationPostgresStart, "start-postgres", 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer func() {
		if target.postgres != nil {
			_, _ = target.stopPostgres(context.Background())
		}
	}()
	if _, _, err := target.StartPostgres(ctx, model.RuntimeConfig{DataDirectory: data, Port: 15432}); err != nil {
		t.Fatal(err)
	}
	// Join the group from the test process so we can reap the survivor.
	member := exec.Command("sleep", "60")
	member.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: target.postgres.cmd.Process.Pid}
	if err := member.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if member.ProcessState == nil {
			_ = member.Process.Kill()
			_ = member.Wait()
		}
	}()
	cancel()
	beginLocalOperation(t, target, model.OperationTargetCleanup, "cleanup", 2)
	if _, err := target.Destroy(t.Context()); err == nil || !strings.Contains(err.Error(), "group") {
		t.Fatalf("cleanup with surviving group member: %v", err)
	}
	if err := target.VerifyRecoveryOwnership(); err != nil {
		t.Fatal(err)
	}
	if err := member.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = member.Wait()
	if _, err := target.Destroy(t.Context()); err != nil {
		t.Fatalf("cleanup after group exit: %v", err)
	}
	if err := target.VerifyRecoveryAbsence(); err != nil {
		t.Fatal(err)
	}
}
