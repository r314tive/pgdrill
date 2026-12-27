package report

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/r314tive/pgdrill/internal/durablefs"
	"github.com/r314tive/pgdrill/internal/jsonutil"
	"github.com/r314tive/pgdrill/internal/model"
)

const MaxJSONBytes int64 = 64 << 20

var makeReportDirectories = durablefs.MkdirAll

type JSONFileSink struct {
	Path string
}

func (s JSONFileSink) Write(ctx context.Context, result model.DrillResult) error {
	if err := s.checkWrite(ctx); err != nil {
		return err
	}
	if err := normalizeSchemaVersion(&result); err != nil {
		return err
	}
	c, err := PrepareCandidate(result)
	if err != nil {
		return err
	}
	return s.publish(ctx, c)
}

// WriteCandidate publishes the selected bytes without a second encoding.
func (s JSONFileSink) WriteCandidate(ctx context.Context, c Candidate) error {
	if err := s.checkWrite(ctx); err != nil {
		return err
	}
	return s.publish(ctx, c)
}

func (s JSONFileSink) checkWrite(ctx context.Context) error {
	if s.Path == "" {
		return fmt.Errorf("report path is required")
	}
	if err := durablefs.ValidatePath(s.Path); err != nil {
		return err
	}
	if ctx == nil {
		return fmt.Errorf("report context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

func (s JSONFileSink) publish(ctx context.Context, c Candidate) error {
	if !c.Valid() || c.SchemaVersion() != model.CurrentReportSchemaVersion {
		return fmt.Errorf("current report candidate required")
	}

	dir := filepath.Dir(s.Path)
	if err := makeReportDirectories(dir, 0o700); err != nil {
		return fmt.Errorf("create report directory %s: %w", dir, err)
	}

	file, err := os.CreateTemp(dir, "."+filepath.Base(s.Path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary report file: %w", err)
	}

	tmpPath := file.Name()
	keepTemp := false
	defer func() {
		if !keepTemp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := c.WriteTo(file); err != nil {
		_ = file.Close()
		return fmt.Errorf("write report json: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync report file: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close report file: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, s.Path); err != nil {
		return fmt.Errorf("replace report file %s: %w", s.Path, err)
	}
	keepTemp = true
	if err := durablefs.SyncDirectory(dir); err != nil {
		return fmt.Errorf("sync report directory %s: %w", dir, err)
	}
	return nil
}

func ReadJSONFile(path string) (model.DrillResult, error) {
	if path == "" {
		return model.DrillResult{}, fmt.Errorf("report path is required")
	}

	file, err := os.Open(path)
	if err != nil {
		return model.DrillResult{}, fmt.Errorf("open report file %s: %w", path, err)
	}
	defer file.Close()

	result, err := ReadJSON(file)
	if err != nil {
		return model.DrillResult{}, fmt.Errorf("read report file %s: %w", path, err)
	}
	return result, nil
}

func ReadJSON(reader io.Reader) (model.DrillResult, error) {
	return readJSON(reader, MaxJSONBytes)
}

func readJSON(reader io.Reader, maxBytes int64) (model.DrillResult, error) {
	if reader == nil {
		return model.DrillResult{}, fmt.Errorf("report JSON input is required")
	}
	payload, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil {
		return model.DrillResult{}, fmt.Errorf("read report json: %w", err)
	}
	if int64(len(payload)) > maxBytes {
		return model.DrillResult{}, fmt.Errorf("report JSON exceeds %d bytes", maxBytes)
	}

	var result model.DrillResult
	if err := jsonutil.DecodeOne(payload, &result); err != nil {
		return model.DrillResult{}, fmt.Errorf("parse report json: %w", err)
	}
	if err := normalizeReadSchemaVersion(&result); err != nil {
		return model.DrillResult{}, err
	}
	if err := ValidateReaderContract(result); err != nil {
		return model.DrillResult{}, fmt.Errorf("validate report: %w", err)
	}
	return result, nil
}

func WriteJSON(writer io.Writer, result model.DrillResult) error {
	return writeJSON(writer, result, MaxJSONBytes)
}

// WriteCompatibleJSON re-encodes a report already accepted by the reader
// contract. History import and redelivery preserve the original schema.
// Current report producers use WriteJSON and cannot emit legacy schemas.
func WriteCompatibleJSON(writer io.Writer, result model.DrillResult) error {
	return writeCompatibleJSON(writer, result, MaxJSONBytes)
}

func writeJSON(writer io.Writer, result model.DrillResult, maxBytes int64) error {
	return writeJSONMode(writer, result, maxBytes, true)
}

func writeCompatibleJSON(writer io.Writer, result model.DrillResult, maxBytes int64) error {
	return writeJSONMode(writer, result, maxBytes, false)
}

func writeJSONMode(
	writer io.Writer,
	result model.DrillResult,
	maxBytes int64,
	produced bool,
) error {
	if writer == nil {
		return fmt.Errorf("report JSON output is required")
	}
	payload, err := marshalReport(result, maxBytes, produced)
	if err != nil {
		return err
	}
	written, err := writer.Write(payload)
	if err != nil {
		return fmt.Errorf("write report json: %w", err)
	}
	if written != len(payload) {
		return fmt.Errorf("write report json: %w", io.ErrShortWrite)
	}
	return nil
}

func marshalReport(result model.DrillResult, maxBytes int64, produced bool) ([]byte, error) {
	if err := normalizeSchemaVersion(&result); err != nil {
		return nil, err
	}
	validate := ValidateReaderContract
	if produced {
		validate = ValidateProduced
	}
	if err := validate(result); err != nil {
		return nil, fmt.Errorf("validate report: %w", err)
	}
	payload, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode report json: %w", err)
	}
	payload = append(payload, '\n')
	if int64(len(payload)) > maxBytes {
		return nil, fmt.Errorf("report JSON exceeds %d bytes", maxBytes)
	}
	return payload, nil
}

func normalizeSchemaVersion(result *model.DrillResult) error {
	if result.SchemaVersion == "" {
		result.SchemaVersion = model.CurrentReportSchemaVersion
	}
	return validateSchemaVersion(result.SchemaVersion)
}

func validateSchemaVersion(schema string) error {
	switch schema {
	case model.CurrentReportSchemaVersion,
		model.ReportSchemaV5,
		model.ReportSchemaV4,
		model.ReportSchemaV3,
		model.ReportSchemaV2,
		model.PriorReportSchemaVersion,
		model.LegacyReportSchemaVersion:
		return nil
	default:
		return fmt.Errorf("unsupported report schema_version %q", schema)
	}
}

func normalizeReadSchemaVersion(result *model.DrillResult) error {
	if result.SchemaVersion == "" {
		result.SchemaVersion = model.LegacyReportSchemaVersion
		return nil
	}
	return normalizeSchemaVersion(result)
}
