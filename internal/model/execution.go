package model

import (
	"fmt"
	"slices"
)

const ExecutionSchema = "pgdrill.execution/v3"
const ExecutionSchemaV2 = "pgdrill.execution/v2"
const legacyExecutionSchema = "pgdrill.execution/v1"

type ExecutionPhase string

const (
	ExecutionClaimed    ExecutionPhase = "claimed"
	ExecutionRunning    ExecutionPhase = "stage_running"
	ExecutionCompleted  ExecutionPhase = "stage_completed"
	ExecutionPublishing ExecutionPhase = "publishing"
	ExecutionDecided    ExecutionPhase = "decided"
	ExecutionReported   ExecutionPhase = "reported"
	ExecutionFinished   ExecutionPhase = "finished"
)

// Execution is a durable cursor, independent of the detailed mutation log.
// Failed is sticky across cleanup. Only decided, reported and finished carry a verdict.
type Execution struct {
	Publication
	Schema   string          `json:"schema_version"`
	Identity AttemptIdentity `json:"identity"`
	Mode     DrillMode       `json:"mode"`
	Phase    ExecutionPhase  `json:"phase"`
	Stage    DrillStage      `json:"stage,omitempty"`
	Failed   bool            `json:"failed,omitempty"`
	Status   DrillStatus     `json:"status,omitempty"`
}

func (e Execution) path() []DrillStage {
	if e.Mode == DrillModeManaged {
		return []DrillStage{
			DrillStageRequestValidation,
			DrillStagePreflight,
			DrillStageTargetDiscovery,
			DrillStageTargetStart,
			DrillStageProbeExecution,
			DrillStageTargetCleanup,
			DrillStagePolicyEvaluation,
		}
	}
	return []DrillStage{
		DrillStageRequestValidation,
		DrillStagePreflight,
		DrillStageBackupDiscovery,
		DrillStageBackupSelection,
		DrillStageCatalogValidation,
		DrillStageRestorePlanning,
		DrillStageTargetPreparation,
		DrillStageRestoreExecution,
		DrillStagePostgresStart,
		DrillStageProbeExecution,
		DrillStageTargetCleanup,
		DrillStagePolicyEvaluation,
	}
}

func (e Execution) Validate() error {
	if err := e.Identity.Validate(); err != nil {
		return err
	}
	if (e.Schema != ExecutionSchema && e.Schema != ExecutionSchemaV2 && e.Schema != legacyExecutionSchema) || !e.Mode.IsKnown() {
		return fmt.Errorf("invalid execution schema or mode")
	}
	if e.Stage != "" && !slices.Contains(e.path(), e.Stage) {
		return fmt.Errorf("invalid %s execution stage %q", e.Mode, e.Stage)
	}
	terminal := e.Phase == ExecutionDecided || e.Phase == ExecutionReported || e.Phase == ExecutionFinished
	if e.Schema == ExecutionSchema && terminal {
		if !IsSHA256Digest(e.ReportDigest) || e.ReportSizeBytes <= 0 {
			return fmt.Errorf("missing report identity")
		}
	} else if e.ReportSizeBytes != 0 || e.Phase == ExecutionDecided {
		return fmt.Errorf("invalid report decision")
	}
	if e.Schema == ExecutionSchema && terminal && e.Failed {
		if !IsSHA256Digest(e.FailureJournalDigest) {
			return fmt.Errorf("missing failure journal digest")
		}
	} else if e.FailureJournalDigest != "" {
		return fmt.Errorf("unexpected failure journal digest")
	}
	if e.Publication != (Publication{}) {
		if !terminal || e.Schema == legacyExecutionSchema {
			return fmt.Errorf("unexpected publication proof")
		}
		if e.Schema == ExecutionSchemaV2 || e.Publication != (Publication{FailureJournalDigest: e.FailureJournalDigest, ReportDigest: e.ReportDigest, ReportSizeBytes: e.ReportSizeBytes}) {
			if _, err := e.TerminalEvent(); err != nil {
				return err
			}
		}
	}
	switch e.Phase {
	case ExecutionClaimed:
		if e.Stage != "" || e.Failed {
			return fmt.Errorf("invalid initial execution")
		}
	case ExecutionRunning, ExecutionCompleted:
		if e.Stage == "" || (e.Phase == ExecutionRunning && e.Failed && e.Stage != DrillStageTargetCleanup) {
			return fmt.Errorf("invalid running or completed execution stage")
		}
	case ExecutionPublishing:
		if !e.Failed && e.Stage != DrillStagePolicyEvaluation {
			return fmt.Errorf("successful publication requires completed policy evaluation")
		}
	case ExecutionDecided, ExecutionReported, ExecutionFinished:
		if !e.Status.IsTerminal() || e.Failed != (e.Status != DrillStatusPassed) || (e.Status == DrillStatusPassed && e.Stage != DrillStagePolicyEvaluation) {
			return fmt.Errorf("invalid execution verdict %q", e.Status)
		}
		return nil
	default:
		return fmt.Errorf("unknown execution phase %q", e.Phase)
	}
	if e.Status != "" {
		return fmt.Errorf("premature execution verdict")
	}
	return nil
}

// ValidateAfter checks the edge as well as its destination. The zero value
// denotes absence. No edge leads back into an earlier stage.
func (e Execution) ValidateAfter(prev Execution) error {
	if err := e.Validate(); err != nil {
		return err
	}
	legacyFinish := e.Schema == ExecutionSchemaV2 && prev.Phase == ExecutionReported
	if (!legacyFinish && e.Schema != ExecutionSchema) || (prev.Schema != "" && prev.Schema != e.Schema) {
		return fmt.Errorf("execution schema is read-only or changed")
	}
	if prev == (Execution{}) && e.Phase == ExecutionClaimed {
		return nil
	}
	if err := prev.Validate(); err != nil {
		return fmt.Errorf("invalid previous execution: %w", err)
	}
	if e.Identity != prev.Identity || e.Mode != prev.Mode || prev.Failed && !e.Failed {
		return fmt.Errorf("execution identity, mode or failure changed")
	}
	same := e.Stage == prev.Stage
	switch prev.Phase {
	case ExecutionClaimed, ExecutionCompleted:
		if e.Phase == ExecutionPublishing && same {
			return nil
		}
		if e.Phase == ExecutionRunning && prev.Failed == e.Failed {
			path := e.path()
			i := slices.Index(path, prev.Stage)
			j := slices.Index(path, e.Stage)
			if prev.Failed {
				first := DrillStageTargetPreparation
				if e.Mode == DrillModeManaged {
					first = DrillStageTargetStart
				}
				if e.Stage == DrillStageTargetCleanup && i >= slices.Index(path, first) && i < j {
					return nil
				}
			} else if j == i+1 || (e.Mode == DrillModeManaged && prev.Stage == DrillStageRequestValidation && e.Stage == DrillStageTargetDiscovery) {
				return nil
			}
		}
	case ExecutionRunning:
		if e.Phase == ExecutionCompleted && same {
			return nil
		}
	case ExecutionPublishing:
		if e.Phase == ExecutionDecided && same {
			return nil
		}
	case ExecutionDecided:
		if e.Phase == ExecutionReported && same && e.Status == prev.Status && e.Publication == prev.Publication {
			return nil
		}
	case ExecutionReported:
		if e.Phase == ExecutionFinished && same && e.Status == prev.Status && e.Failed == prev.Failed && e.Publication == prev.Publication {
			return nil
		}
	}
	return fmt.Errorf("invalid execution transition %s/%s -> %s/%s", prev.Phase, prev.Stage, e.Phase, e.Stage)
}
