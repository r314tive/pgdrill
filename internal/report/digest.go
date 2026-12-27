package report

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"

	"github.com/r314tive/pgdrill/internal/jsonutil"
	"github.com/r314tive/pgdrill/internal/model"
)

// ProducedReportIdentity is the content identity of the deterministic JSON
// representation emitted for one engine report.
type ProducedReportIdentity struct {
	Digest    string
	SizeBytes int64
}

// IdentifyProduced validates a current producer report and hashes the exact
// JSON representation used by current report writers.
func IdentifyProduced(result model.DrillResult) (ProducedReportIdentity, error) {
	if result.SchemaVersion != model.CurrentReportSchemaVersion {
		return ProducedReportIdentity{}, fmt.Errorf("schema_version must be %q", model.CurrentReportSchemaVersion)
	}
	return IdentifyDecided(result)
}

// ValidateDecisionSchema limits publication to generations that could have
// produced a digest-bound decision. Reader compatibility alone is insufficient.
func ValidateDecisionSchema(schema string) error {
	switch schema {
	case model.CurrentReportSchemaVersion, model.ReportSchemaV5, model.ReportSchemaV4, model.ReportSchemaV3:
		return nil
	default:
		return fmt.Errorf("unsupported terminal decision report schema %q", schema)
	}
}

// IdentifyDecided verifies an existing decision against the original writer's
// schema and canonical bytes. New decisions must use IdentifyProduced.
func IdentifyDecided(result model.DrillResult) (ProducedReportIdentity, error) {
	if err := ValidateDecisionSchema(result.SchemaVersion); err != nil {
		return ProducedReportIdentity{}, err
	}
	payload, err := marshalReport(result, MaxJSONBytes, false)
	if err != nil {
		return ProducedReportIdentity{}, fmt.Errorf("encode produced report identity: %w", err)
	}
	digest := sha256.Sum256(payload)
	return ProducedReportIdentity{
		Digest:    fmt.Sprintf("sha256:%x", digest),
		SizeBytes: int64(len(payload)),
	}, nil
}

// DecodeDecision binds the original bytes to a trusted decision before decoding.
// The writer must also reproduce those bytes under the recorded schema.
func DecodeDecision(payload []byte, expected string) (model.DrillResult, error) {
	var r model.DrillResult
	if int64(len(payload)) > MaxJSONBytes {
		return r, fmt.Errorf("report exceeds %d bytes", MaxJSONBytes)
	}
	if !model.IsSHA256Digest(expected) || fmt.Sprintf("sha256:%x", sha256.Sum256(payload)) != expected {
		return r, fmt.Errorf("report digest mismatch")
	}
	if err := jsonutil.DecodeOneStrict(payload, &r); err != nil {
		return model.DrillResult{}, fmt.Errorf("decode decided report: %w", err)
	}
	id, err := IdentifyDecided(r)
	if err != nil {
		return model.DrillResult{}, err
	}
	if id.Digest != expected || id.SizeBytes != int64(len(payload)) {
		return model.DrillResult{}, fmt.Errorf("noncanonical decision report")
	}
	return r, nil
}

// ReadEvidenceFile requires a current decision. Compatibility readers remain
// available for inspection but cannot establish a proof.
func ReadEvidenceFile(path, expected string) (model.DrillResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return model.DrillResult{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxJSONBytes+1))
	if err != nil {
		return model.DrillResult{}, err
	}
	r, err := DecodeDecision(data, expected)
	if err != nil {
		return model.DrillResult{}, err
	}
	if r.SchemaVersion != model.CurrentReportSchemaVersion {
		return model.DrillResult{}, fmt.Errorf("proof requires a current report")
	}
	return r, nil
}
