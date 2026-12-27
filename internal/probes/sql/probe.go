package sql

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/evidence/sqlproof"
	"github.com/r314tive/pgdrill/internal/model"
)

const (
	defaultBinary           = "psql"
	maxAssertionOutputBytes = 1 << 20
)

type Config struct {
	Name         string
	Binary       string
	Query        string
	ExpectTrue   bool
	Timeout      time.Duration
	RedactValues []string
}

type Probe struct {
	cfg    Config
	runner command.Runner
}

func New(cfg Config, runner command.Runner) *Probe {
	if runner == nil {
		runner = command.NewRunner(command.Options{DefaultTimeout: cfg.Timeout})
	}
	return &Probe{
		cfg:    cfg,
		runner: runner,
	}
}

func ValidateConfig(cfg Config) error {
	if strings.TrimSpace(cfg.Query) == "" {
		return fmt.Errorf("sql probe query is required")
	}
	return nil
}

func (p *Probe) Type() model.ProbeType {
	return model.ProbeSQL
}

func (p *Probe) Descriptor() model.ProbeDescriptor {
	name := strings.TrimSpace(p.cfg.Name)
	if name == "" {
		name = model.DefaultProbeName(p.Type())
	}
	return model.ProbeDescriptor{Type: p.Type(), Name: name}
}

func (p *Probe) Run(ctx context.Context, pg model.RunningPostgres) (model.CheckReport, error) {
	if strings.TrimSpace(p.cfg.Query) == "" {
		return model.CheckReport{Checks: []model.Check{p.check(model.CheckStatusFailed, "sql probe query is required", nil)}}, nil
	}
	if pg.ConnString == "" {
		return model.CheckReport{Checks: []model.Check{p.check(model.CheckStatusFailed, "running postgres conn_string is required", nil)}}, nil
	}

	invocation := command.Invocation{
		Path:         p.binary(),
		Args:         p.args(pg),
		Timeout:      p.cfg.Timeout,
		RedactValues: append(append([]string{}, p.cfg.RedactValues...), pg.ConnString),
	}
	if p.cfg.ExpectTrue {
		invocation.MaxOutputBytes = maxAssertionOutputBytes
	}
	result, err := p.runner.Run(ctx, invocation)
	evidence := commandEvidence(result.Evidence)
	if p.cfg.ExpectTrue {
		suppressAssertionOutput(&evidence)
	}
	evidenceIDs := []string{evidence.ID}
	if err != nil {
		check := p.check(model.CheckStatusFailed, "psql could not be executed: "+err.Error(), evidenceIDs)
		return model.CheckReport{Checks: []model.Check{check}, Evidence: []model.EvidenceRecord{evidence}}, nil
	}
	if !result.Evidence.ExitStatus.Success {
		message := result.Evidence.ExitStatus.Summary()
		if stderr := strings.TrimSpace(result.Evidence.Stderr); stderr != "" {
			message += ": " + stderr
		}
		check := p.check(model.CheckStatusFailed, message, evidenceIDs)
		return model.CheckReport{Checks: []model.Check{check}, Evidence: []model.EvidenceRecord{evidence}}, nil
	}
	if p.cfg.ExpectTrue {
		if result.Raw.StdoutTruncated || result.Evidence.StdoutTruncated {
			check := p.check(model.CheckStatusFailed, "SQL boolean assertion output was truncated", evidenceIDs)
			return model.CheckReport{Checks: []model.Check{check}, Evidence: []model.EvidenceRecord{evidence}}, nil
		}
		if string(result.Raw.Stdout) != sqlproof.BoolV1Result {
			check := p.check(model.CheckStatusFailed, "SQL boolean assertion did not return exactly one true value", evidenceIDs)
			return model.CheckReport{Checks: []model.Check{check}, Evidence: []model.EvidenceRecord{evidence}}, nil
		}

		check := p.check(model.CheckStatusPassed, "SQL boolean assertion passed", evidenceIDs)
		check.Attributes[sqlproof.FormatAttribute] = sqlproof.BoolV1
		evidence.Attributes[sqlproof.FormatAttribute] = sqlproof.BoolV1
		if pg.TimestampStartKey != "" {
			evidence.Attributes[sqlproof.TimestampStartKey] = pg.TimestampStartKey
		}
		return model.CheckReport{Checks: []model.Check{check}, Evidence: []model.EvidenceRecord{evidence}}, nil
	}

	check := p.check(model.CheckStatusPassed, "SQL probe passed", evidenceIDs)
	return model.CheckReport{Checks: []model.Check{check}, Evidence: []model.EvidenceRecord{evidence}}, nil
}

func (p *Probe) args(pg model.RunningPostgres) []string {
	if p.cfg.ExpectTrue {
		return sqlproof.AssertionArgs(p.cfg.Query, pg)
	}
	return []string{"-X", "-v", "ON_ERROR_STOP=1", "-d", pg.ConnString, "-c", p.cfg.Query}
}

func (p *Probe) binary() string {
	if p.cfg.Binary != "" {
		return p.cfg.Binary
	}
	return defaultBinary
}

func (p *Probe) check(status model.CheckStatus, message string, evidenceIDs []string) model.Check {
	name := p.cfg.Name
	if name == "" {
		name = "sql"
	}
	check := model.Check{
		Name:        name,
		Probe:       model.ProbeSQL,
		Status:      status,
		Message:     message,
		EvidenceIDs: evidenceIDs,
	}
	if p.cfg.ExpectTrue {
		check.Attributes = map[string]string{sqlproof.AssertionAttribute: sqlproof.BooleanTrue}
	}
	return check
}

func suppressAssertionOutput(evidence *model.EvidenceRecord) {
	if evidence == nil || evidence.Command == nil {
		return
	}
	evidence.Command.Stdout = ""
	if evidence.Attributes == nil {
		evidence.Attributes = map[string]string{}
	}
	evidence.Attributes[sqlproof.StdoutPolicyAttribute] = sqlproof.AssertionValueNotRetained
}

func commandEvidence(evidence model.CommandEvidence) model.EvidenceRecord {
	collectedAt := evidence.FinishedAt
	if collectedAt.IsZero() {
		collectedAt = time.Now().UTC()
	}
	return model.EvidenceRecord{
		ID:          fmt.Sprintf("sql:run:%s", collectedAt.Format(time.RFC3339Nano)),
		Kind:        model.EvidenceCommand,
		Source:      string(model.ProbeSQL),
		CollectedAt: collectedAt,
		Command:     &evidence,
		Attributes: map[string]string{
			"operation": "run",
		},
	}
}
