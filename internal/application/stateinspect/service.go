// Package stateinspect composes offline diagnostics without conferring
// execution authority or reconciling controller and executor observations.
package stateinspect

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
)

const SchemaVersion = "pgdrill.state-inspection/v1"

type Options struct {
	ControllerRoot   string
	ExecutorRoot     string
	Acknowledgements executor.InspectionOptions
}

func (o Options) Validate() error {
	if o.ControllerRoot == "" && o.ExecutorRoot == "" {
		return fmt.Errorf("state inspection requires a controller or executor directory")
	}
	for _, root := range []string{o.ControllerRoot, o.ExecutorRoot} {
		if root != "" && (!filepath.IsAbs(root) || filepath.Dir(filepath.Clean(root)) == filepath.Clean(root)) {
			return fmt.Errorf("state inspection requires absolute non-root directories")
		}
	}
	if o.ExecutorRoot != "" {
		return o.Acknowledgements.Validate()
	}
	if o.Acknowledgements != (executor.InspectionOptions{}) {
		return fmt.Errorf("acknowledgement paging requires an executor directory")
	}
	return nil
}

// Report contains separately verified snapshots. Attention codes are stored
// conditions, not target observations; pending delivery is not a failure.
type Report struct {
	SchemaVersion string                      `json:"schema_version"`
	Controller    *controllerstore.Inspection `json:"controller,omitempty"`
	Executor      *executor.Inspection        `json:"executor,omitempty"`
	Attention     []Attention                 `json:"attention"`
}

type Attention struct {
	Scope string `json:"scope"`
	Code  string `json:"code"`
	Count int64  `json:"count"`
}

// Inspect returns no partial report if either requested source is invalid.
// It never opens writable stores or assumes the two databases form one pair.
func Inspect(ctx context.Context, options Options) (Report, error) {
	if ctx == nil {
		return Report{}, fmt.Errorf("state inspection context is required")
	}
	if err := options.Validate(); err != nil {
		return Report{}, err
	}
	result := Report{SchemaVersion: SchemaVersion, Attention: []Attention{}}
	if options.ControllerRoot != "" {
		state, err := controllerstore.Inspect(ctx, options.ControllerRoot)
		if err != nil {
			return Report{}, fmt.Errorf("inspect controller state: %w", err)
		}
		result.Controller = &state
	}
	if options.ExecutorRoot != "" {
		state, err := executor.Inspect(ctx, options.ExecutorRoot, options.Acknowledgements)
		if err != nil {
			return Report{}, fmt.Errorf("inspect executor state: %w", err)
		}
		result.Executor = &state
	}
	result.Attention = storedAttention(result)
	return result, nil
}

func storedAttention(report Report) []Attention {
	result := []Attention{}
	if state := report.Controller; state != nil {
		if state.RestoreGate != nil && state.RestoreGate.CompletedAt == nil {
			result = append(result, Attention{Scope: "controller", Code: "restore_gate_pending", Count: 1})
		}
		if count := state.Attempts[controllerstore.AttemptStateReconciliationRequired]; count > 0 {
			result = append(result, Attention{Scope: "controller", Code: "attempt_reconciliation_required", Count: count})
		}
	}
	if state := report.Executor; state != nil && state.Acknowledgements != nil {
		if count := state.Acknowledgements.UnavailableAfterRestore; count != nil && *count > 0 {
			result = append(result, Attention{Scope: "executor", Code: "outcome_unavailable_after_restore", Count: *count})
		}
	}
	return result
}
