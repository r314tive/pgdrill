package report

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/r314tive/pgdrill/internal/durablefs"
	"github.com/r314tive/pgdrill/internal/filelock"
	"github.com/r314tive/pgdrill/internal/model"
)

// AttemptDirectoryStore keeps mutable engine reports separate for each complete
// attempt identity. These are working reports, not immutable terminal receipts.
type AttemptDirectoryStore struct {
	Path string
}

// ReportPath derives a local path without inspecting or creating files. Raw
// run/attempt identifiers never become path components.
func (s AttemptDirectoryStore) ReportPath(identity model.AttemptIdentity) (string, error) {
	if !filepath.IsAbs(s.Path) || filepath.Clean(s.Path) != s.Path ||
		filepath.Dir(s.Path) == s.Path || strings.TrimSpace(s.Path) != s.Path {
		return "", fmt.Errorf("attempt report store requires a clean absolute non-root path")
	}
	owner, err := identity.OwnershipID()
	if err != nil {
		return "", err
	}
	return filepath.Join(s.Path, "attempt-"+owner, "report.json"), nil
}

// Write implements the engine's replaceable EvidenceSink contract. An existing
// report must be valid and have the same complete identity before replacement.
func (s AttemptDirectoryStore) Write(ctx context.Context, result model.DrillResult) error {
	if err := normalizeSchemaVersion(&result); err != nil {
		return err
	}
	c, err := PrepareCandidate(result)
	if err != nil {
		return fmt.Errorf("validate attempt report: %w", err)
	}
	return s.WriteCandidate(ctx, c)
}

func (s AttemptDirectoryStore) WriteCandidate(ctx context.Context, c Candidate) error {
	if !c.Valid() || c.SchemaVersion() != model.CurrentReportSchemaVersion {
		return fmt.Errorf("current report candidate required")
	}
	identity := c.Attempt()
	return s.withLock(ctx, identity, true, func(path string) error {
		retained, found, err := readAttemptReport(path, identity)
		if err != nil {
			return err
		}
		if found && retained.SchemaVersion != c.SchemaVersion() {
			return fmt.Errorf("retained attempt report schema %q is read-only", retained.SchemaVersion)
		}
		return (JSONFileSink{Path: path}).WriteCandidate(ctx, c)
	})
}

// Read returns a validated working report without creating a directory or lock.
// It deliberately does not implement the terminal-recovery LoadReport contract:
// even a passed working report can still be rewritten during finalization.
func (s AttemptDirectoryStore) Read(ctx context.Context, identity model.AttemptIdentity) (model.DrillResult, bool, error) {
	var result model.DrillResult
	var found bool
	err := s.withLock(ctx, identity, false, func(path string) error {
		var err error
		result, found, err = readAttemptReport(path, identity)
		return err
	})
	if err != nil {
		return model.DrillResult{}, false, err
	}
	return result, found, nil
}

func (s AttemptDirectoryStore) withLock(
	ctx context.Context,
	identity model.AttemptIdentity,
	write bool,
	operation func(string) error,
) (returnErr error) {
	if ctx == nil {
		return fmt.Errorf("attempt report context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := s.ReportPath(identity)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	rootInfo, err := inspectReportDirectory(s.Path, write)
	if !write && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	dirInfo, err := inspectReportDirectory(dir, write)
	if !write && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	flags, mode := os.O_RDONLY, filelock.Shared
	if write {
		flags, mode = os.O_RDWR|os.O_CREATE, filelock.Exclusive
	}
	lock, err := filelock.OpenPrivate(filepath.Join(dir, ".report.lock"), flags)
	if err != nil {
		return fmt.Errorf("open attempt report lock: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, lock.Close()) }()
	if err := filelock.Lock(ctx, lock, mode); err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, filelock.Unlock(lock)) }()
	check := func() error {
		for _, item := range []struct {
			path string
			info os.FileInfo
		}{{s.Path, rootInfo}, {dir, dirInfo}} {
			current, err := inspectReportDirectory(item.path, false)
			if err != nil {
				return err
			}
			if !os.SameFile(item.info, current) {
				return fmt.Errorf("attempt report directory changed while locked")
			}
		}
		return ctx.Err()
	}
	if err := check(); err != nil {
		return err
	}
	if err := operation(path); err != nil {
		return err
	}
	return check()
}

func inspectReportDirectory(path string, create bool) (os.FileInfo, error) {
	if create {
		if err := durablefs.MkdirAll(path, 0o700); err != nil {
			return nil, err
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("attempt report store requires private real directories")
	}
	return info, nil
}

func readAttemptReport(path string, identity model.AttemptIdentity) (_ model.DrillResult, _ bool, returnErr error) {
	file, err := filelock.OpenPrivate(path, os.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return model.DrillResult{}, false, nil
	}
	if err != nil {
		return model.DrillResult{}, false, err
	}
	defer func() { returnErr = errors.Join(returnErr, file.Close()) }()
	result, err := ReadJSON(file)
	if err != nil {
		return model.DrillResult{}, false, err
	}
	// ReadJSON has validated the original writer's contract. This working
	// store first appeared with v3 and cannot contain older imports.
	if err := ValidateDecisionSchema(result.SchemaVersion); err != nil {
		return model.DrillResult{}, false, fmt.Errorf("unsupported attempt report schema %q", result.SchemaVersion)
	}
	if reportAttemptIdentity(result) != identity {
		return model.DrillResult{}, false, fmt.Errorf("retained attempt report identity does not match its directory")
	}
	return result, true, nil
}

func reportAttemptIdentity(result model.DrillResult) model.AttemptIdentity {
	return model.AttemptIdentity{RunID: result.ID, AttemptID: result.AttemptID, SpecDigest: result.SpecDigest}
}
