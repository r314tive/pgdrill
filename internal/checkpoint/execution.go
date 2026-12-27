package checkpoint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/r314tive/pgdrill/internal/filelock"
	"github.com/r314tive/pgdrill/internal/jsonutil"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

func (s *MemoryStore) Execution(ctx context.Context, id model.AttemptIdentity) (model.Execution, error) {
	if err := id.Validate(); err != nil {
		return model.Execution{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.executions[id], ctx.Err()
}

// Only Decide can enter decided. In particular a candidate cannot be
// supplied to a later acknowledgement as a way to change the decision.
func validateExecutionTransition(prev, next model.Execution, c *report.Candidate) error {
	if (next.Phase == model.ExecutionDecided) != (c != nil) {
		return errors.New("only a decision transition requires a report candidate")
	}
	return next.ValidateAfter(prev)
}

func (s *MemoryStore) Advance(ctx context.Context, prev, next model.Execution) error {
	return s.advance(ctx, prev, next, nil)
}

func (s *MemoryStore) Decide(ctx context.Context, prev, next model.Execution, c report.Candidate) error {
	return s.advance(ctx, prev, next, &c)
}

func (s *MemoryStore) advance(ctx context.Context, prev, next model.Execution, c *report.Candidate) error {
	if err := validateExecutionTransition(prev, next, c); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.executions[next.Identity] != prev {
		return fmt.Errorf("execution cursor changed")
	}
	if c != nil {
		key := reportKey{next.Identity, next.ReportDigest}
		if err := checkDecisionCandidate(next, *c, s.reports[key]); err != nil {
			return fmt.Errorf("decision candidate: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if s.executions == nil {
		s.executions = make(map[model.AttemptIdentity]model.Execution)
	}
	s.executions[next.Identity] = next
	return nil
}

func (s DirectoryStore) ownerPath(id model.AttemptIdentity) string {
	return filepath.Join(s.Path, attemptDirectoryName(id)+".owner")
}

func (s DirectoryStore) Execution(ctx context.Context, id model.AttemptIdentity) (model.Execution, error) {
	if err := id.Validate(); err != nil {
		return model.Execution{}, err
	}
	if err := ctx.Err(); err != nil {
		return model.Execution{}, err
	}
	if strings.TrimSpace(s.Path) == "" {
		return model.Execution{}, fmt.Errorf("checkpoint store path is required")
	}
	dir := s.ownerPath(id)
	for _, path := range []string{filepath.Clean(s.Path), dir} {
		if err := ensureRealCheckpointDirectory(path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return model.Execution{}, nil
			}
			return model.Execution{}, err
		}
	}
	payload, found, err := readPrivateRecord(filepath.Join(dir, "execution.json"))
	if err != nil || !found {
		return model.Execution{}, err
	}
	var e model.Execution
	if err := jsonutil.DecodeOneStrict(payload, &e); err != nil {
		return model.Execution{}, err
	}
	if e.Identity != id {
		return model.Execution{}, fmt.Errorf("execution identity mismatch")
	}
	return e, e.Validate()
}

// Advance serializes compare-and-replace with operation writes. AcquireAttempt
// creates the private owner directory before the first transition.
func (s DirectoryStore) Advance(ctx context.Context, prev, next model.Execution) error {
	return s.advance(ctx, prev, next, nil)
}

func (s DirectoryStore) Decide(ctx context.Context, prev, next model.Execution, c report.Candidate) error {
	return s.advance(ctx, prev, next, &c)
}

func (s DirectoryStore) advance(ctx context.Context, prev, next model.Execution, c *report.Candidate) error {
	if err := validateExecutionTransition(prev, next, c); err != nil {
		return err
	}
	return s.withAttemptLock(ctx, next.Identity, filelock.Exclusive, func(operationsDir string) error {
		current, err := s.Execution(ctx, next.Identity)
		if err != nil {
			return err
		}
		if current != prev {
			return fmt.Errorf("execution cursor changed")
		}
		if c != nil {
			// Validate the selected bytes under the same lock as the CAS.
			// A different staged candidate is never a substitute.
			key := reportKey{next.Identity, next.ReportDigest}
			payload, err := s.readCandidate(key)
			if err != nil {
				return fmt.Errorf("read decision candidate: %w", err)
			}
			if err := checkDecisionCandidate(next, *c, payload); err != nil {
				return fmt.Errorf("decision candidate: %w", err)
			}
			if err := syncDirectory(filepath.Dir(key.path(s.Path))); err != nil {
				return fmt.Errorf("confirm staged report before decision: %w", err)
			}
			// A failed Save may have left a visible operation checkpoint.
			if err := syncDirectory(operationsDir); err != nil {
				return fmt.Errorf("confirm operation journal before decision: %w", err)
			}
		}
		dir := s.ownerPath(next.Identity)
		if err := cleanupCheckpointTemporaryFiles(dir); err != nil {
			return err
		}
		payload, err := json.Marshal(next)
		if err != nil {
			return err
		}
		return replaceFile(ctx, dir, filepath.Join(dir, "execution.json"), payload)
	})
}

// ConfirmDecision rechecks the exact cursor under the journal lock while the
// caller owns the attempt. A previous rename can be visible even when syncing
// its parent failed. No external publication may precede this barrier.
func (s DirectoryStore) ConfirmDecision(ctx context.Context, expected model.Execution) error {
	switch expected.Phase {
	case model.ExecutionDecided, model.ExecutionReported, model.ExecutionFinished:
	default:
		return fmt.Errorf("attempt has no terminal decision")
	}
	return s.withAttemptLock(ctx, expected.Identity, filelock.Exclusive, func(operationsDir string) error {
		current, err := s.Execution(ctx, expected.Identity)
		if err != nil {
			return err
		}
		if current != expected {
			return fmt.Errorf("execution decision changed")
		}
		if err := syncDirectory(operationsDir); err != nil {
			return fmt.Errorf("confirm operation journal: %w", err)
		}
		return syncDirectory(s.ownerPath(expected.Identity))
	})
}
