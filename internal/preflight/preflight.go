package preflight

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/r314tive/pgdrill/internal/adapterutil"
	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/toolversion"
)

const (
	CurrentSchemaVersion = "pgdrill.doctor/v1"
	DefaultTimeout       = 15 * time.Second
)

// Failure reasons describe the observed preflight failure, not backup health.
const (
	ReasonCommandNotStarted  = "command_not_started"
	ReasonCommandTimedOut    = "command_timed_out"
	ReasonCommandCanceled    = "command_canceled"
	ReasonCommandOutputLimit = "command_output_limit"
	ReasonCommandFailed      = "command_failed"
	ReasonVersionRejected    = "version_rejected"
)

type Result struct {
	SchemaVersion  string                  `json:"schema_version"`
	PGDrillVersion string                  `json:"pgdrill_version,omitempty"`
	Cluster        string                  `json:"cluster,omitempty"`
	Provider       model.ProviderType      `json:"provider,omitempty"`
	Target         model.RestoreTargetType `json:"target"`
	Status         model.DrillStatus       `json:"status"`
	StartedAt      time.Time               `json:"started_at"`
	FinishedAt     time.Time               `json:"finished_at"`
	Checks         []model.Check           `json:"checks"`
	Evidence       []model.EvidenceRecord  `json:"evidence"`
}

type Checker struct {
	Runner  command.Runner
	Timeout time.Duration
	now     func() time.Time
}

type Suite struct {
	checker      Checker
	requirements []Requirement
}

func NewChecker(runner command.Runner, timeout time.Duration) Checker {
	if runner == nil {
		runner = command.NewRunner(command.Options{})
	}
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	return Checker{Runner: runner, Timeout: timeout, now: time.Now}
}

func NewSuite(requirements []Requirement, runner command.Runner, timeout time.Duration) Suite {
	return Suite{
		checker:      NewChecker(runner, timeout),
		requirements: append([]Requirement{}, requirements...),
	}
}

func (s Suite) Check(ctx context.Context) (model.CheckReport, error) {
	result, err := s.checker.Run(ctx, s.requirements)
	return model.CheckReport{Checks: result.Checks, Evidence: result.Evidence}, err
}

func (c Checker) Run(ctx context.Context, requirements []Requirement) (Result, error) {
	now := c.now
	if now == nil {
		now = time.Now
	}
	startedAt := now().UTC()
	if len(requirements) > model.MaxChecksPerReport {
		result := Result{
			SchemaVersion: CurrentSchemaVersion,
			Status:        model.DrillStatusFailed,
			StartedAt:     startedAt,
			FinishedAt:    now().UTC(),
			Checks:        []model.Check{},
			Evidence:      []model.EvidenceRecord{},
		}
		return result, fmt.Errorf(
			"preflight requirements exceed maximum count %d",
			model.MaxChecksPerReport,
		)
	}
	result := Result{
		SchemaVersion: CurrentSchemaVersion,
		Status:        model.DrillStatusPassed,
		StartedAt:     startedAt,
		Checks:        make([]model.Check, 0, len(requirements)),
		Evidence:      make([]model.EvidenceRecord, 0, len(requirements)),
	}

	for index, requirement := range requirements {
		if err := ctx.Err(); err != nil {
			result.Status = model.DrillStatusAborted
			result.FinishedAt = now().UTC()
			return result, err
		}

		commandResult, runErr := c.Runner.Run(ctx, command.Invocation{
			Path:         requirement.Binary,
			Args:         append([]string{}, requirement.Args...),
			Env:          adapterutil.CloneStringMap(requirement.Env),
			WorkDir:      requirement.WorkDir,
			Timeout:      c.effectiveTimeout(),
			RedactValues: append([]string{}, requirement.RedactValues...),
		})
		evidence := versionEvidence(requirement, index, commandResult.Evidence, now)
		check := versionCheck(requirement, commandResult.Evidence, evidence.ID, runErr)
		result.Evidence = append(result.Evidence, evidence)
		result.Checks = append(result.Checks, check)

		if ctx.Err() != nil || commandResult.Evidence.ExitStatus.Canceled {
			result.Status = model.DrillStatusAborted
			result.FinishedAt = now().UTC()
			if ctx.Err() != nil {
				return result, ctx.Err()
			}
			return result, context.Canceled
		}
		if check.Status == model.CheckStatusFailed {
			result.Status = model.DrillStatusFailed
		}
	}

	result.FinishedAt = now().UTC()
	return result, nil
}

func (c Checker) effectiveTimeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return DefaultTimeout
}

func versionEvidence(requirement Requirement, index int, evidence model.CommandEvidence, now func() time.Time) model.EvidenceRecord {
	collectedAt := evidence.FinishedAt
	if collectedAt.IsZero() {
		collectedAt = now().UTC()
	}
	return model.EvidenceRecord{
		ID:          fmt.Sprintf("doctor:%s:%d:%s", requirement.Tool, index, collectedAt.Format(time.RFC3339Nano)),
		Kind:        model.EvidenceCommand,
		Source:      "doctor",
		CollectedAt: collectedAt,
		Command:     &evidence,
		Attributes: map[string]string{
			"components": strings.Join(requirement.Components, ","),
			"operation":  "version",
			"tool":       string(requirement.Tool),
		},
	}
}

func versionCheck(requirement Requirement, evidence model.CommandEvidence, evidenceID string, runErr error) model.Check {
	logicalBinary := requirement.Binary
	if logicalBinary == "" {
		logicalBinary = evidence.Path
	}
	logicalBinary = command.NewRedactor(requirement.RedactValues...).RedactString(logicalBinary)
	attributes := map[string]string{
		"binary":     logicalBinary,
		"components": strings.Join(requirement.Components, ","),
		"tool":       string(requirement.Tool),
	}
	if len(requirement.BinaryConfigFields) > 0 {
		attributes["binary_config_fields"] = strings.Join(requirement.BinaryConfigFields, ",")
	}
	if evidence.Path != "" && evidence.Path != logicalBinary {
		attributes["transport"] = evidence.Path
		if evidence.ResolvedPath != "" {
			attributes["transport_resolved_path"] = evidence.ResolvedPath
		}
	} else if evidence.ResolvedPath != "" {
		attributes["resolved_path"] = evidence.ResolvedPath
	}
	version := toolversion.Text(requirement.Tool, evidence.Stdout, evidence.Stderr)
	if version != "" {
		attributes["version"] = version
	}
	if requirement.Version != nil {
		attributes["version_profile"] = requirement.Version.Profile
		attributes["version_constraint"] = requirement.Version.String()
	}

	check := model.Check{
		Name:        "tool." + string(requirement.Tool),
		Status:      model.CheckStatusPassed,
		EvidenceIDs: []string{evidenceID},
		Attributes:  attributes,
	}
	if runErr != nil || !evidence.ExitStatus.Success {
		check.Status = model.CheckStatusFailed
		var outputLimit *command.OutputLimitError
		switch {
		case evidence.ExitStatus.Canceled:
			attributes["reason_code"] = ReasonCommandCanceled
		case evidence.ExitStatus.TimedOut:
			attributes["reason_code"] = ReasonCommandTimedOut
		case errors.As(runErr, &outputLimit):
			attributes["reason_code"] = ReasonCommandOutputLimit
		case !evidence.ExitStatus.Started:
			attributes["reason_code"] = ReasonCommandNotStarted
		default:
			attributes["reason_code"] = ReasonCommandFailed
		}
		if runErr != nil {
			check.Message = runErr.Error()
		} else {
			check.Message = evidence.ExitStatus.Summary()
		}
		if detail := toolversion.FirstOutputLine(evidence.Stderr, evidence.Stdout); detail != "" && !strings.Contains(check.Message, detail) {
			check.Message += ": " + detail
		}
		return check
	}
	if requirement.Version != nil {
		normalized, err := requirement.Version.Check(version)
		if normalized != "" {
			check.Attributes["normalized_version"] = normalized
		}
		if err != nil {
			check.Status = model.CheckStatusFailed
			attributes["reason_code"] = ReasonVersionRejected
			check.Message = fmt.Sprintf(
				"%s profile %q version check failed: %v",
				requirement.Tool,
				requirement.Version.Profile,
				err,
			)
			return check
		}
	}
	if version == "" {
		check.Message = "version command succeeded"
	} else {
		check.Message = version
	}
	return check
}

func FailedCount(result Result) int {
	failed := 0
	for _, check := range result.Checks {
		if check.Status == model.CheckStatusFailed {
			failed++
		}
	}
	return failed
}

func IsInterrupted(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
