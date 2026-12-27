// Package reportreconcile verifies every terminal controller reference against
// its immutable engine report before resolving the corresponding restore gate.
package reportreconcile

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

const maxFindingDetailBytes = 1024

var (
	// ErrReportReaderRequired reports a missing immutable report reader.
	ErrReportReaderRequired = errors.New("terminal report reader is required")
	// ErrReportsUnavailable reports that at least one terminal reference could
	// not be proved from the configured report store.
	ErrReportsUnavailable = errors.New("terminal reports are unavailable or divergent")
)

// ReportReader loads one immutable engine report by controller identity.
type ReportReader interface {
	LoadReport(context.Context, string, string) (model.DrillResult, bool, error)
}

// FindingCode classifies a failed terminal reference without changing the
// controller's engine verdict.
type FindingCode string

const (
	FindingMissing          FindingCode = "missing"
	FindingUnreadable       FindingCode = "unreadable"
	FindingIdentityMismatch FindingCode = "identity_mismatch"
	FindingStatusMismatch   FindingCode = "status_mismatch"
	FindingDigestMismatch   FindingCode = "digest_mismatch"
)

// Finding identifies one controller reference that was not proved.
type Finding struct {
	AttemptID string
	RunID     string
	Code      FindingCode
	Detail    string
}

// Result is one bounded audit of the current terminal-reference subject.
type Result struct {
	Gate           controllerstore.ReconciliationGate
	SubjectDigest  string
	EvidenceDigest string
	Scanned        int
	Verified       int
	Findings       []Finding
	Completed      bool
	Created        bool
}

// Service owns the report-store side of post-restore reconciliation. It does
// not reconcile leases, executors, targets, or owned external resources.
type Service struct {
	controller *controllerstore.Store
	reports    ReportReader
}

// New returns a terminal-report reconciliation service.
func New(controller *controllerstore.Store, reports ReportReader) (*Service, error) {
	if controller == nil {
		return nil, fmt.Errorf("controller store is required")
	}
	if reports == nil {
		return nil, ErrReportReaderRequired
	}
	return &Service{controller: controller, reports: reports}, nil
}

// Reconcile verifies a stable snapshot of all terminal report references and
// completes only the terminal_reports requirement for the current restore gate.
func (s *Service) Reconcile(ctx context.Context, actorID, reason string) (Result, error) {
	if s == nil || s.controller == nil || s.reports == nil {
		return Result{}, fmt.Errorf("terminal report reconciliation service is not initialized")
	}
	if ctx == nil {
		return Result{}, fmt.Errorf("terminal report reconciliation context is required")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	gate, found, err := s.controller.CurrentReconciliationGate(ctx)
	if err != nil {
		return Result{}, err
	}
	if !found {
		return Result{}, controllerstore.ErrReconciliationNotFound
	}
	for _, requirement := range gate.Requirements {
		if requirement.Requirement != controllerstore.ReconciliationTerminalReports &&
			requirement.CompletedAt == nil {
			return Result{Gate: gate}, fmt.Errorf(
				"%w: %s", controllerstore.ErrReconciliationPrerequisite, requirement.Requirement,
			)
		}
	}
	snapshot, err := s.controller.TerminalReportSnapshot(ctx)
	if err != nil {
		return Result{Gate: gate}, err
	}
	result := Result{
		Gate:          gate,
		SubjectDigest: snapshot.Digest,
		Scanned:       len(snapshot.References),
		Findings:      []Finding{},
	}
	verified := make([]verifiedReport, 0, len(snapshot.References))
	for _, reference := range snapshot.References {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		value, found, err := s.reports.LoadReport(ctx, reference.RunID, reference.AttemptID)
		if err != nil {
			result.Findings = append(result.Findings, Finding{
				AttemptID: reference.AttemptID, RunID: reference.RunID,
				Code: FindingUnreadable, Detail: boundedFindingDetail(err.Error()),
			})
			continue
		}
		if !found {
			result.Findings = append(result.Findings, Finding{
				AttemptID: reference.AttemptID, RunID: reference.RunID,
				Code: FindingMissing, Detail: "terminal report was not found",
			})
			continue
		}
		identity, err := report.IdentifyDecided(value)
		if err != nil {
			result.Findings = append(result.Findings, Finding{
				AttemptID: reference.AttemptID, RunID: reference.RunID,
				Code: FindingUnreadable, Detail: boundedFindingDetail(err.Error()),
			})
			continue
		}
		if value.ID != reference.RunID || value.AttemptID != reference.AttemptID ||
			value.SpecDigest != reference.SpecDigest {
			result.Findings = append(result.Findings, Finding{
				AttemptID: reference.AttemptID, RunID: reference.RunID,
				Code: FindingIdentityMismatch, Detail: "report run, attempt, or spec does not match controller reference",
			})
			continue
		}
		if string(value.Status) != reference.Status {
			result.Findings = append(result.Findings, Finding{
				AttemptID: reference.AttemptID, RunID: reference.RunID,
				Code: FindingStatusMismatch, Detail: "report status does not match controller terminal status",
			})
			continue
		}
		if identity.Digest != reference.ReportDigest {
			result.Findings = append(result.Findings, Finding{
				AttemptID: reference.AttemptID, RunID: reference.RunID,
				Code: FindingDigestMismatch, Detail: "report content digest does not match controller reference",
			})
			continue
		}
		result.Verified++
		verified = append(verified, verifiedReport{
			AttemptID:    reference.AttemptID,
			RunID:        reference.RunID,
			ReportDigest: identity.Digest,
			SizeBytes:    identity.SizeBytes,
		})
	}
	if len(result.Findings) > 0 {
		return result, fmt.Errorf("%w: verified %d of %d terminal references",
			ErrReportsUnavailable, result.Verified, result.Scanned)
	}
	result.EvidenceDigest, err = reconciliationEvidenceDigest(gate, snapshot.Digest, verified)
	if err != nil {
		return result, err
	}
	completed, err := s.controller.CompleteReconciliationRequirement(
		ctx,
		gate.Identity(),
		controllerstore.ReconciliationTerminalReports,
		snapshot.Digest,
		result.EvidenceDigest,
		actorID,
		reason,
	)
	if err != nil {
		return result, err
	}
	result.Gate = completed.Gate
	result.Completed = true
	result.Created = completed.Created
	return result, nil
}

func boundedFindingDetail(value string) string {
	value = strings.ToValidUTF8(value, "?")
	value = strings.Map(func(character rune) rune {
		if unicode.IsControl(character) {
			return '?'
		}
		return character
	}, value)
	if len(value) <= maxFindingDetailBytes {
		return value
	}
	const suffix = "...[truncated]"
	limit := maxFindingDetailBytes - len(suffix)
	for limit > 0 && !utf8.ValidString(value[:limit]) {
		limit--
	}
	return value[:limit] + suffix
}

type verifiedReport struct {
	AttemptID    string `json:"attempt_id"`
	RunID        string `json:"run_id"`
	ReportDigest string `json:"report_digest"`
	SizeBytes    int64  `json:"size_bytes"`
}

func reconciliationEvidenceDigest(
	gate controllerstore.ReconciliationGate,
	subjectDigest string,
	verified []verifiedReport,
) (string, error) {
	payload, err := json.Marshal(struct {
		Schema         string           `json:"schema"`
		DatabaseID     string           `json:"database_id"`
		GateGeneration int64            `json:"gate_generation"`
		RestoreID      string           `json:"restore_id"`
		SubjectDigest  string           `json:"subject_digest"`
		Verified       []verifiedReport `json:"verified"`
	}{
		Schema:         "pgdrill.controller-terminal-report-reconciliation/v1",
		DatabaseID:     gate.DatabaseID,
		GateGeneration: gate.Generation,
		RestoreID:      gate.RestoreID,
		SubjectDigest:  subjectDigest,
		Verified:       verified,
	})
	if err != nil {
		return "", fmt.Errorf("encode terminal report reconciliation evidence: %w", err)
	}
	digest := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(digest[:]), nil
}
