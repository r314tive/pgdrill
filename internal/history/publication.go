package history

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
	"github.com/r314tive/pgdrill/internal/runspec"
)

type historyLock func(context.Context, func(string) error) error

// InspectPublication checks the immutable files that delivery will acknowledge
// under the same read lock as the attempt. The bool indicates that an existing
// report needs its derived summary rebuilt.
func (s DirectoryStore) InspectPublication(ctx context.Context, runID, attemptID string) (RunRecord, bool, error) {
	return s.inspectAttempt(ctx, runID, attemptID, true)
}

// A semantically identical JSON file can still conflict with writeImmutable.
// Use the writer's byte comparison before proposing any public changes.
func checkPublicationBytes(runDir, attemptDir string, run RunRecord) (bool, error) {
	a := run.Attempts[0]
	verifyIdentity := func(dir string, identity any) error {
		payload, err := marshalJSON(identity, MaxIdentityBytes)
		if err != nil {
			return err
		}
		return requirePublicationBytes(filepath.Join(dir, "identity.json"), payload, MaxIdentityBytes)
	}
	if err := verifyIdentity(runDir, RunIdentity{SchemaVersion: CurrentRunSchemaVersion, RunID: run.RunID, SpecDigest: run.SpecDigest}); err != nil {
		return false, err
	}
	if err := verifyIdentity(attemptDir, AttemptIdentity{SchemaVersion: CurrentAttemptSchemaVersion, RunID: run.RunID, AttemptID: a.AttemptID, SpecDigest: run.SpecDigest}); err != nil {
		return false, err
	}
	if run.Spec != nil {
		spec, err := runspec.NewHistorical(*run.Spec)
		if err != nil {
			return false, err
		}
		if err := requirePublicationBytes(filepath.Join(runDir, "spec.json"), append(spec.CanonicalJSON(), '\n'), MaxSpecBytes); err != nil {
			return false, err
		}
	}
	if err := checkTerminalBytes(attemptDir, a.Events); err != nil {
		return false, err
	}
	summaryPath := filepath.Join(attemptDir, "summary.json")
	if a.Report == nil {
		if _, found, err := privateRegularFileSize(summaryPath, MaxIdentityBytes); err != nil {
			return false, err
		} else if found {
			return false, fmt.Errorf("history summary without report conflicts with publication")
		}
		return false, nil
	}
	index, err := encodeHistorySummary(*a.Report, a.Events)
	if err != nil {
		return false, err
	}
	additional, err := immutableAdditionalBytes(summaryPath, index, MaxIdentityBytes)
	return additional != 0, err
}

// Only the terminal event is replayed by publication. Earlier events are
// covered by the journal's typed prefix digest and never written here.
func checkTerminalBytes(dir string, events []model.RunEvent) error {
	if len(events) == 0 || events[len(events)-1].Type != model.RunEventFinished {
		return nil
	}
	terminal := events[len(events)-1]
	payload, err := marshalJSON(terminal, MaxEventBytes)
	if err != nil {
		return err
	}
	return requirePublicationBytes(filepath.Join(dir, "events", eventFileName(terminal.Sequence)), payload, MaxEventBytes)
}

func requirePublicationBytes(path string, payload []byte, maxBytes int) error {
	additional, err := immutableAdditionalBytes(path, payload, maxBytes)
	if err != nil {
		return err
	}
	if additional != 0 {
		return fmt.Errorf("history file %s disappeared during inspection", path)
	}
	return nil
}

// CompletePublication compares the observed history under the same lock used
// for both appends. A crash between writes leaves a valid, longer prefix.
// Reuse the normal immutable writers, including all their capacity checks.
func (s DirectoryStore) CompletePublication(ctx context.Context, expected AttemptRecord, event model.RunEvent, candidate report.Candidate) error {
	attempt := candidate.Attempt()
	if !candidate.Valid() || event.Type != model.RunEventFinished || event.Status != candidate.Status() ||
		event.RunID != attempt.RunID || event.AttemptID != attempt.AttemptID || event.SpecDigest != attempt.SpecDigest ||
		expected.AttemptID != attempt.AttemptID {
		return fmt.Errorf("terminal event and report do not agree")
	}
	// Reject mismatches before appending an immutable terminal event.
	if err := validateTerminalDigest(event, candidate.SchemaVersion(), candidate.Identity().Digest); err != nil {
		return err
	}
	return s.withWriteLock(ctx, func(root string) error {
		dir := filepath.Join(root, "runs", runDirectoryName(attempt.RunID))
		_, id, err := readRunHeader(dir)
		if err != nil {
			return err
		}
		if id.RunID != attempt.RunID || id.SpecDigest != attempt.SpecDigest {
			return fmt.Errorf("history identity changed")
		}
		attemptDir := filepath.Join(dir, "attempts", attemptDirectoryName(attempt.RunID, attempt.AttemptID))
		current, err := readAttempt(attemptDir, id)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(current, expected) {
			return fmt.Errorf("history changed since inspection")
		}
		if err := checkTerminalBytes(attemptDir, current.Events); err != nil {
			return err
		}
		held := func(_ context.Context, fn func(string) error) error { return fn(root) }
		if err := writeEvent(ctx, event, held); err != nil {
			return err
		}
		return saveReport(ctx, model.DrillResult{}, candidate, held)
	})
}

// Earlier terminal events have no digest. Once present it binds the event
// to the canonical producer bytes, including evidence and operation results.
func validateTerminalDigest(event model.RunEvent, schema, actual string) error {
	digest, present := event.Attributes[model.ReportDigestAttribute]
	if !present {
		return nil
	}
	if err := report.ValidateDecisionSchema(schema); err != nil {
		return fmt.Errorf("identify history terminal report: %w", err)
	}
	if digest != actual {
		return fmt.Errorf("history report digest does not match terminal event for attempt %q", event.AttemptID)
	}
	return nil
}

// CheckProjection protects the immutable history copy from in-place edits
// to an externally supplied public file.
func (s DirectoryStore) CheckProjection(id model.AttemptIdentity, path string) error {
	if err := id.Validate(); err != nil {
		return err
	}
	retained := filepath.Join(s.Path, "runs", runDirectoryName(id.RunID), "attempts", attemptDirectoryName(id.RunID, id.AttemptID), "report.json")
	source, err := os.Lstat(retained)
	if err != nil {
		return err
	}
	dest, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !source.Mode().IsRegular() || !dest.Mode().IsRegular() || os.SameFile(source, dest) {
		return fmt.Errorf("public report must be independent of history report")
	}
	return nil
}
