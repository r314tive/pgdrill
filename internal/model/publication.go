package model

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"
)

// Publication binds a terminal decision to the exact report and the event
// prefix acknowledged before run_finished. Keep the cursor comparable for CAS.
type Publication struct {
	FailureJournalDigest string `json:"failure_journal_digest,omitempty"`
	ReportSizeBytes      int64  `json:"report_size_bytes,omitempty"`
	ReportDigest         string `json:"report_digest,omitempty"`
	PrefixDigest         string `json:"event_prefix_digest,omitempty"`
	TerminalSequence     uint64 `json:"terminal_sequence,omitempty"`
	TerminalTime         string `json:"terminal_time,omitempty"`
	TerminalMessage      string `json:"terminal_message,omitempty"`
}

func ReportDigest(r DrillResult) (string, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(b)), nil
}

// ExtendEventDigest uses the canonical JSON representation of a typed event.
// The previous digest is either empty or a fixed-length SHA-256 identifier.
func ExtendEventDigest(previous string, event RunEvent) (string, error) {
	b, err := json.Marshal(event)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	h.Write([]byte(previous))
	h.Write(b)
	return fmt.Sprintf("sha256:%x", h.Sum(nil)), nil
}

func (e Execution) TerminalEvent() (RunEvent, error) {
	if e.Phase != ExecutionDecided && e.Phase != ExecutionReported && e.Phase != ExecutionFinished {
		return RunEvent{}, fmt.Errorf("report publication unconfirmed at %q", e.Phase)
	}
	if !IsSHA256Digest(e.ReportDigest) || !IsSHA256Digest(e.PrefixDigest) || e.TerminalSequence < 2 {
		return RunEvent{}, fmt.Errorf("execution lacks terminal publication proof")
	}
	at, err := time.Parse(time.RFC3339Nano, e.TerminalTime)
	if err != nil || at.UTC().Format(time.RFC3339Nano) != e.TerminalTime {
		return RunEvent{}, fmt.Errorf("invalid terminal timestamp")
	}
	event := RunEvent{
		SchemaVersion: CurrentRunEventSchemaVersion,
		RunID:         e.Identity.RunID,
		AttemptID:     e.Identity.AttemptID,
		SpecDigest:    e.Identity.SpecDigest,
		Sequence:      e.TerminalSequence,
		OccurredAt:    at,
		Type:          RunEventFinished,
		Status:        e.Status,
		Message:       e.TerminalMessage,
	}
	if e.Schema == ExecutionSchema {
		event.Attributes = map[string]string{ReportDigestAttribute: e.ReportDigest}
	}
	return event, event.Validate()
}

const ReportDigestAttribute = "pgdrill.report_digest"

// FailureJournalDigest binds a non-passing decision to the durable records
// in journal order, including records omitted by a quarantined report.
func FailureJournalDigest(ops []OperationCheckpoint) (string, error) {
	if ops == nil {
		ops = []OperationCheckpoint{}
	}
	data, err := json.Marshal(ops)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data)), nil
}
