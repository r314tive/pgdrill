// Package publication reconciles delivery of a previously decided result.
// It never obtains a provider, restore target or SQL connection.
package publication

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/r314tive/pgdrill/internal/checkpoint"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/durablefs"
	"github.com/r314tive/pgdrill/internal/history"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

type Request struct {
	RunID          string
	AttemptID      string
	ReportPath     string
	HistoryPath    string
	CheckpointPath string
	SpecDigest     string `json:",omitempty"`
}

type Plan struct {
	Schema         string                `json:"schema_version"`
	Identity       model.AttemptIdentity `json:"identity"`
	Phase          model.ExecutionPhase  `json:"phase"`
	Status         model.DrillStatus     `json:"status"`
	ReportDigest   string                `json:"report_digest"`
	RestoreReport  bool                  `json:"restore_report,omitempty"`
	SupersededBy   string                `json:"superseded_by_digest,omitempty"`
	AppendTerminal bool                  `json:"append_terminal"`
	SaveReport     bool                  `json:"save_history_report"`
	RepairSummary  bool                  `json:"repair_history_summary,omitempty"`
	Finish         bool                  `json:"finish_journal"`
	Digest         string                `json:"digest"`
}

type snapshot struct {
	plan      Plan
	cursor    model.Execution
	record    history.AttemptRecord
	terminal  model.RunEvent
	candidate report.Candidate
}

// Reconcile is read-only without confirmation. With confirmation it rebuilds
// the plan under attempt ownership, including all paths and observed actions.
func Reconcile(ctx context.Context, req Request, confirmation string) (Plan, error) {
	if err := config.ValidateStorageLayout(req.ReportPath, req.HistoryPath, req.CheckpointPath); err != nil {
		return Plan{}, err
	}
	for _, p := range []*string{&req.ReportPath, &req.HistoryPath, &req.CheckpointPath} {
		if p == &req.HistoryPath && *p == "" {
			continue
		}
		if strings.TrimSpace(*p) == "" {
			return Plan{}, fmt.Errorf("report and checkpoint paths are required")
		}
		abs, err := filepath.Abs(*p)
		if err != nil {
			return Plan{}, err
		}
		*p = abs
	}
	observed, err := inspect(ctx, req)
	if err != nil {
		return Plan{}, err
	}
	if confirmation == "" {
		return observed.plan, nil
	}
	if confirmation != observed.plan.Digest {
		return Plan{}, fmt.Errorf("stale publication plan")
	}
	store := checkpoint.DirectoryStore{Path: req.CheckpointPath}
	release, err := store.AcquireAttempt(observed.plan.Identity)
	if err != nil {
		return Plan{}, err
	}
	defer release()
	current, err := inspect(ctx, req)
	if err != nil {
		return Plan{}, err
	}
	if current.plan.Digest != confirmation {
		return Plan{}, fmt.Errorf("publication plan changed during admission")
	}
	p := current.plan
	if err := store.ConfirmDecision(ctx, current.cursor); err != nil {
		return Plan{}, fmt.Errorf("confirm journal decision: %w", err)
	}
	if p.RestoreReport {
		if err := restore(ctx, req.ReportPath, current.candidate); err != nil {
			return Plan{}, fmt.Errorf("restore public report: %w", err)
		}
	}
	// A failed previous restore may have linked the file without syncing its
	// directory. Even a finished cursor and an empty plan need acknowledgement.
	if p.SupersededBy == "" {
		if err := confirmProjection(ctx, store, req.ReportPath, current.cursor); err != nil {
			return Plan{}, fmt.Errorf("confirm public report: %w", err)
		}
	}
	if current.cursor.Phase == model.ExecutionDecided && p.Finish {
		next := current.cursor
		next.Phase = model.ExecutionReported
		if err := store.Advance(ctx, current.cursor, next); err != nil {
			return Plan{}, fmt.Errorf("acknowledge public report: %w", err)
		}
		current.cursor = next
	}
	if req.HistoryPath != "" {
		h := history.DirectoryStore{Path: req.HistoryPath}
		if err := h.CompletePublication(ctx, current.record, current.terminal, current.candidate); err != nil {
			return Plan{}, fmt.Errorf("complete terminal history: %w", err)
		}
	}
	if p.Finish {
		next := current.cursor
		next.Phase = model.ExecutionFinished
		if err := store.Advance(ctx, current.cursor, next); err != nil {
			return Plan{}, fmt.Errorf("finish publication: %w", err)
		}
	}
	final, err := inspect(ctx, req)
	if err != nil {
		return Plan{}, fmt.Errorf("verify publication: %w", err)
	}
	if final.plan.RestoreReport || final.plan.SupersededBy != p.SupersededBy || final.plan.AppendTerminal || final.plan.SaveReport || final.plan.RepairSummary || final.plan.Finish || final.plan.Identity != p.Identity || final.plan.ReportDigest != p.ReportDigest {
		return Plan{}, fmt.Errorf("publication changed during verification")
	}
	return final.plan, nil
}

func inspect(ctx context.Context, req Request) (snapshot, error) {
	var s snapshot
	var p Plan
	id := model.AttemptIdentity{RunID: req.RunID, AttemptID: req.AttemptID, SpecDigest: req.SpecDigest}
	if req.HistoryPath != "" {
		h, missingSummary, err := (history.DirectoryStore{Path: req.HistoryPath}).InspectPublication(ctx, req.RunID, req.AttemptID)
		if err != nil {
			return s, err
		}
		if len(h.Attempts) != 1 || (id.SpecDigest != "" && h.SpecDigest != id.SpecDigest) {
			return s, fmt.Errorf("history identity mismatch")
		}
		id.SpecDigest = h.SpecDigest
		s.record = h.Attempts[0]
		p.RepairSummary = missingSummary
	}
	if err := id.Validate(); err != nil {
		return s, err
	}
	store := checkpoint.DirectoryStore{Path: req.CheckpointPath}
	c, err := store.Execution(ctx, id)
	if err != nil {
		return s, err
	}
	if c.Phase != model.ExecutionDecided && c.Phase != model.ExecutionReported && c.Phase != model.ExecutionFinished {
		return s, fmt.Errorf("report publication unconfirmed at %q", c.Phase)
	}
	s.cursor = c
	p.Schema = "pgdrill.publication-plan/v1"
	p.Identity, p.Phase, p.Status = id, c.Phase, c.Status
	p.ReportDigest = c.ReportDigest
	p.Finish = c.Phase != model.ExecutionFinished
	if c.Schema != model.ExecutionSchema || c.PrefixDigest != "" {
		s.terminal, err = c.TerminalEvent()
		if err != nil {
			return s, err
		}
		if req.HistoryPath == "" {
			return s, fmt.Errorf("history store required for committed event prefix")
		}
	} else if req.HistoryPath != "" {
		return s, fmt.Errorf("journal lacks history proof")
	}
	var r model.DrillResult
	if c.Schema == model.ExecutionSchema {
		s.candidate, err = store.StagedCandidate(ctx, id, c.ReportDigest)
		if err != nil {
			return s, fmt.Errorf("load committed report: %w", err)
		}
		identity := s.candidate.Identity()
		if identity.Digest != c.ReportDigest || identity.SizeBytes != c.ReportSizeBytes {
			return s, fmt.Errorf("report disagrees with journal decision")
		}
		r, err = s.candidate.Result()
		if err != nil {
			return s, err
		}
		if err := inspectProjection(req.ReportPath, &p); err != nil {
			return s, err
		}
		if !p.RestoreReport && p.SupersededBy == "" {
			if err := store.CheckProjection(ctx, id, c.ReportDigest, req.ReportPath); err != nil {
				return s, err
			}
		}
	} else {
		// Legacy decisions bind the typed JSON digest rather than the
		// exact file bytes. Preserve that comparison before redelivery.
		r, _, err = readResult(req.ReportPath)
		if err != nil {
			return s, err
		}
		if !matchesLegacyReport(c, r) {
			return s, fmt.Errorf("report disagrees with journal decision")
		}
		s.candidate, err = report.PrepareDecidedCandidate(r)
		if err != nil {
			return s, err
		}
	}
	if r.ID != id.RunID || r.AttemptID != id.AttemptID || r.SpecDigest != id.SpecDigest || r.Status != c.Status || r.Spec == nil || r.Spec.Mode != c.Mode {
		return s, fmt.Errorf("report disagrees with journal decision")
	}
	if r.Target.Type == model.RestoreTargetLocal && r.Target.WorkDir != "" {
		if err := config.ValidateTargetLayout(r.Target.WorkDir, req.ReportPath, req.HistoryPath, req.CheckpointPath); err != nil {
			return s, err
		}
	}
	ops, err := store.List(ctx, id)
	if err != nil {
		return s, err
	}
	if err := checkOperations(c, r, ops); err != nil {
		return s, err
	}
	if req.HistoryPath != "" {
		if s.record.Report != nil && !p.RestoreReport && p.SupersededBy == "" {
			if err := (history.DirectoryStore{Path: req.HistoryPath}).CheckProjection(id, req.ReportPath); err != nil {
				return s, err
			}
		}
		if err := checkHistory(&p, c, s.record, s.terminal); err != nil {
			return s, err
		}
	}
	payload, err := json.Marshal(struct {
		Request Request
		Plan    Plan
		Cursor  model.Execution
	}{req, p, c})
	if err != nil {
		return s, err
	}
	p.Digest = fmt.Sprintf("sha256:%x", sha256.Sum256(payload))
	s.plan = p
	return s, nil
}

func inspectProjection(path string, p *Plan) error {
	public, projection, err := readResult(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		p.RestoreReport = true
	case err != nil:
		return err
	case public.ID != p.Identity.RunID || public.AttemptID != p.Identity.AttemptID:
		p.SupersededBy = projection.Digest
		// A different attempt owns this projection. Its presence says nothing
		// about whether this decision was ever delivered.
		if p.Phase == model.ExecutionDecided {
			p.Finish = false
		}
	case projection.Digest != p.ReportDigest:
		return fmt.Errorf("public report disagrees with journal decision")
	}
	return nil
}

func matchesLegacyReport(c model.Execution, r model.DrillResult) bool {
	digest, err := model.ReportDigest(r)
	return err == nil && digest == c.ReportDigest
}

func checkHistory(p *Plan, c model.Execution, a history.AttemptRecord, terminal model.RunEvent) error {
	count := uint64(len(a.Events))
	if count != terminal.Sequence && count != terminal.Sequence-1 {
		return fmt.Errorf("history is not the committed event prefix")
	}
	missing := count < terminal.Sequence
	if missing && c.Phase == model.ExecutionFinished {
		return fmt.Errorf("finished journal missing previously acknowledged terminal event")
	}
	prefix := ""
	var err error
	for _, event := range a.Events {
		if event.Sequence == terminal.Sequence {
			if !reflect.DeepEqual(event, terminal) {
				return fmt.Errorf("conflicting terminal event")
			}
			break
		}
		prefix, err = model.ExtendEventDigest(prefix, event)
		if err != nil {
			return err
		}
	}
	if prefix != c.PrefixDigest {
		return fmt.Errorf("history event prefix digest mismatch")
	}
	// InspectPublication checks the retained bytes against their terminal
	// digest. The exact event comparison above binds that digest to this
	// decision. Older execution schemas have no digest on the event.
	if a.Report != nil && (missing || (c.Schema != model.ExecutionSchema && !matchesLegacyReport(c, *a.Report))) {
		return fmt.Errorf("conflicting history report")
	}
	p.AppendTerminal = missing
	p.SaveReport = a.Report == nil
	return nil
}

// Retain the identity of the file itself, including any extra whitespace.
func readResult(path string) (model.DrillResult, report.ProducedReportIdentity, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return model.DrillResult{}, report.ProducedReportIdentity{}, err
	}
	if !info.Mode().IsRegular() {
		return model.DrillResult{}, report.ProducedReportIdentity{}, fmt.Errorf("report must be a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return model.DrillResult{}, report.ProducedReportIdentity{}, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return model.DrillResult{}, report.ProducedReportIdentity{}, fmt.Errorf("report changed while opening")
	}
	hash := sha256.New()
	r, err := report.ReadJSON(io.TeeReader(f, hash))
	if err != nil {
		return model.DrillResult{}, report.ProducedReportIdentity{}, err
	}
	return r, report.ProducedReportIdentity{Digest: fmt.Sprintf("sha256:%x", hash.Sum(nil)), SizeBytes: opened.Size()}, report.ValidateDecisionSchema(r.SchemaVersion)
}

// Publish a separate inode. The public file must never alias the staged
// source, and a concurrent publisher must never lose its file.
func restore(ctx context.Context, path string, candidate report.Candidate) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := durablefs.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".pgdrill-report-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, durablefs.Remove(f.Name())) }()
	if _, err = candidate.WriteTo(f); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Link(f.Name(), path)
}

func checkOperations(c model.Execution, r model.DrillResult, ops []model.OperationCheckpoint) error {
	if c.FailureJournalDigest != "" {
		digest, err := model.FailureJournalDigest(ops)
		if err != nil {
			return err
		}
		if digest != c.FailureJournalDigest {
			return fmt.Errorf("operation set differs from failure journal")
		}
		return nil
	}
	if len(ops) != len(r.Operations) {
		return fmt.Errorf("operation set differs from journal")
	}
	byKey := make(map[string]model.OperationCheckpoint, len(ops))
	for _, op := range ops {
		byKey[op.Operation.Key] = op
	}
	for _, op := range r.Operations {
		if stored, ok := byKey[op.Operation.Key]; !ok || !reflect.DeepEqual(stored, op) {
			return fmt.Errorf("operation %q differs from journal", op.Operation.Name)
		}
		delete(byKey, op.Operation.Key)
	}
	return nil
}

// Recheck the file after the durability barrier and before acknowledging it.
// Other attempts can replace this path independently of our owner lock.
func confirmProjection(ctx context.Context, store checkpoint.DirectoryStore, path string, c model.Execution) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.Schema == model.ExecutionSchema {
		if err := store.CheckProjection(ctx, c.Identity, c.ReportDigest, path); err != nil {
			return err
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := durablefs.SyncDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	r, projection, err := readResult(path)
	if err != nil {
		return err
	}
	// The current decision already pins canonical bytes and size through
	// StagedCandidate. Hash the freshly opened projection itself.
	if (c.Schema == model.ExecutionSchema && (projection.Digest != c.ReportDigest || projection.SizeBytes != c.ReportSizeBytes)) ||
		(c.Schema != model.ExecutionSchema && !matchesLegacyReport(c, r)) {
		return fmt.Errorf("public report changed during confirmation")
	}
	return nil
}
