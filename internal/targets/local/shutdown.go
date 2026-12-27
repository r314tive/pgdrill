package local

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/r314tive/pgdrill/internal/model"
)

// BindRecoveryStart fixes the expected launch identity before any recovery
// callback. Even a completed start checkpoint can leave a running server.
func (t *Target) BindRecoveryStart(start *model.Operation) error {
	if t.recoveryBound || t.prepared || t.postgres != nil || t.recovered != nil || t.ownerID == "" {
		return fmt.Errorf("postgres recovery requires a fresh attempt binding")
	}
	if start != nil {
		if err := start.Validate(); err != nil {
			return fmt.Errorf("validate postgres start operation: %w", err)
		}
		if start.Kind != model.OperationPostgresStart || start.Identity != t.attempt.Identity {
			return fmt.Errorf("postgres start operation differs from recovery attempt")
		}
		t.recoveryStartKey = start.Key
	}
	t.recoveryBound = true
	return nil
}

// Without a receipt the recovered target has no safe process handle. A log
// also witnesses a possible launch when only the target is being inspected.
func (t *Target) checkMissingStartReceipt() error {
	if t.recoveryStartKey != "" {
		return fmt.Errorf("missing postgres start receipt for operation %s", t.recoveryStartKey)
	}
	// All built-in native adapters restore into work_dir/data. A server
	// outside our journal is a conflict, never an invitation to signal it.
	path := filepath.Join(t.workDir, "data", "postmaster.pid")
	if err := t.ensurePathHasNoSymlinks(path); err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("postmaster.pid exists without a postgres start receipt")
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect postmaster.pid: %w", err)
	}
	if !t.launchFailed {
		if _, err := os.Lstat(filepath.Join(t.workDir, "postgres.log")); err == nil {
			return fmt.Errorf("postgres log exists without a postgres start receipt")
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect postgres log: %w", err)
		}
	}
	return nil
}

// A successful wait on the parent alone cannot authorize removal. A server
// lock file or a surviving group member both veto cleanup. Never use a pid
// from a lock file to deliver a signal.
func verifyPostgresStopped(dataDirectory string, pid int) error {
	if _, err := os.Lstat(filepath.Join(dataDirectory, "postmaster.pid")); err == nil {
		return fmt.Errorf("postmaster.pid remains after postgres exit, preserving work directory")
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("verify postmaster.pid removal: %w", err)
	}
	return verifyPostgresGroupGone(pid)
}

// A directory name is not proof that the previous executor completed
// shutdown. Recheck evidence at the quarantine path without signalling.
func (t *Target) verifyQuarantinedShutdown() error {
	moved := *t
	moved.workDir = t.cleanupQuarantinePath()
	active, err := moved.findRecoveredPostgresFrom(t.workDir)
	if err != nil {
		return fmt.Errorf("verify quarantined postgres shutdown: %w", err)
	}
	if active != nil {
		return fmt.Errorf("quarantined postgres is still running")
	}
	return nil
}
