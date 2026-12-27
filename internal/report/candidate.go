package report

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"reflect"

	"github.com/r314tive/pgdrill/internal/jsonutil"
	"github.com/r314tive/pgdrill/internal/model"
)

// Candidate owns one validated canonical encoding. No reference into the
// producer's mutable graph or a caller's input buffer survives construction.
// Possession is not a decision: the journal still has to select this candidate.
type Candidate struct {
	payload  string
	identity ProducedReportIdentity
	attempt  model.AttemptIdentity
	mode     model.DrillMode
	status   model.DrillStatus
	schema   string
}

// PrepareCandidate accepts only an explicit current writer schema.
func PrepareCandidate(r model.DrillResult) (Candidate, error) {
	if r.SchemaVersion != model.CurrentReportSchemaVersion {
		return Candidate{}, fmt.Errorf("schema_version must be %q", model.CurrentReportSchemaVersion)
	}
	return prepare(r, true)
}

// PrepareDecidedCandidate preserves the schema of a historical decision.
// Its identity must still be compared with the trusted decision on replay.
func PrepareDecidedCandidate(r model.DrillResult) (Candidate, error) {
	if err := ValidateDecisionSchema(r.SchemaVersion); err != nil {
		return Candidate{}, err
	}
	return prepare(r, false)
}

func prepare(r model.DrillResult, produced bool) (Candidate, error) {
	if err := checkRepresentable(reflect.ValueOf(r)); err != nil {
		return Candidate{}, err
	}
	raw, err := marshalReport(r, MaxJSONBytes, produced)
	if err != nil {
		return Candidate{}, err
	}
	// Revalidate the actual wire view. Fields omitted from JSON and time
	// values stripped of monotonic readings must still satisfy the contract.
	var wire model.DrillResult
	if err := jsonutil.DecodeOneStrict(raw, &wire); err != nil {
		return Candidate{}, fmt.Errorf("read prepared report: %w", err)
	}
	if err := ValidateReaderContract(wire); err != nil {
		return Candidate{}, fmt.Errorf("validate prepared report: %w", err)
	}
	return candidate(wire, raw, fmt.Sprintf("sha256:%x", sha256.Sum256(raw))), nil
}

// DecodeCandidate revalidates untrusted storage, including canonical encoding.
func DecodeCandidate(raw []byte, expected string) (Candidate, error) {
	r, err := DecodeDecision(raw, expected)
	if err != nil {
		return Candidate{}, err
	}
	return candidate(r, raw, expected), nil
}

func candidate(r model.DrillResult, raw []byte, digest string) Candidate {
	c := Candidate{
		payload:  string(raw),
		schema:   r.SchemaVersion,
		attempt:  reportAttemptIdentity(r),
		status:   r.Status,
		identity: ProducedReportIdentity{Digest: digest, SizeBytes: int64(len(raw))},
	}
	if r.Spec != nil {
		c.mode = r.Spec.Mode
	}
	return c
}

func (c Candidate) Valid() bool                      { return c.payload != "" }
func (c Candidate) SchemaVersion() string            { return c.schema }
func (c Candidate) Identity() ProducedReportIdentity { return c.identity }
func (c Candidate) Attempt() model.AttemptIdentity   { return c.attempt }
func (c Candidate) Mode() model.DrillMode            { return c.mode }
func (c Candidate) Status() model.DrillStatus        { return c.status }
func (c Candidate) Matches(raw []byte) bool          { return c.Valid() && string(raw) == c.payload }
func (c Candidate) Bytes() []byte                    { return []byte(c.payload) }

// Result returns an independent view, never an alias into the candidate.
func (c Candidate) Result() (model.DrillResult, error) {
	var r model.DrillResult
	if !c.Valid() {
		return r, fmt.Errorf("empty report candidate")
	}
	if err := json.Unmarshal(c.Bytes(), &r); err != nil {
		return model.DrillResult{}, err
	}
	return r, nil
}

func (c Candidate) WriteTo(w io.Writer) (int64, error) {
	if !c.Valid() || w == nil {
		return 0, fmt.Errorf("report candidate and writer are required")
	}
	n, err := io.WriteString(w, c.payload)
	if err == nil && n != len(c.payload) {
		err = io.ErrShortWrite
	}
	return int64(n), err
}
