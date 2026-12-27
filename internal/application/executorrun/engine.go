// Package executorrun coordinates one controller-authorized assignment with
// the existing recovery engines. It owns no transport, scheduler, or recovery
// state machine.
package executorrun

import (
	"context"
	"errors"
	"fmt"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/cnpgverify"
	"github.com/r314tive/pgdrill/internal/application/nativedrill"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/planner"
	"github.com/r314tive/pgdrill/internal/runspec"
)

var (
	// ErrConfigResolverRequired reports a missing executor-local configuration
	// resolver.
	ErrConfigResolverRequired = errors.New("executor configuration resolver is required")
	// ErrResolutionBinding reports configuration returned for different
	// immutable inventory revisions.
	ErrResolutionBinding = errors.New("resolved configuration does not match assignment references")
	// ErrExecutionMode reports an assignment that no implemented engine preparer
	// can execute.
	ErrExecutionMode = errors.New("assigned execution mode is not supported")
)

// RunReferences identifies every versioned inventory object used to resolve
// executor-local configuration. Values are secret-free.
type RunReferences struct {
	DrillSet   model.ComponentRef `json:"drill_set"`
	Source     model.ComponentRef `json:"source"`
	TargetPool model.ComponentRef `json:"target_pool"`
	Target     model.ComponentRef `json:"target"`
	Policy     model.ComponentRef `json:"policy"`
	Probe      model.ComponentRef `json:"probe"`
}

// ResolvedConfig is full executor-local configuration plus proof of the exact
// immutable inventory references used to select it. Config may contain secret
// values and must not cross the executor boundary.
type ResolvedConfig struct {
	Config     config.Config
	References RunReferences
}

// ConfigResolver resolves full execution configuration from executor-local
// state. It must perform no target mutation.
type ConfigResolver interface {
	Resolve(context.Context, attemptdispatch.Assignment) (ResolvedConfig, error)
}

// PreparedExecution is an existing engine prepared for one exact assignment.
// Run is the first method allowed to invoke recovery tools or mutate a target.
type PreparedExecution interface {
	Spec() runspec.Spec
	Run(context.Context) (model.DrillResult, error)
}

// Preparer resolves and validates one assignment before controller Start.
type Preparer interface {
	Prepare(context.Context, attemptdispatch.Assignment) (PreparedExecution, error)
}

// EnginePreparer binds executor-local configuration to the native and CNPG
// engines already used by the standalone CLI.
type EnginePreparer struct {
	resolver ConfigResolver
	native   nativedrill.Service
	cnpg     cnpgverify.Service
}

// NewEnginePreparer validates the local resolver and captures engine
// dependencies. The supplied services must use executor-local durable stores.
func NewEnginePreparer(
	resolver ConfigResolver,
	native nativedrill.Service,
	cnpg cnpgverify.Service,
) (*EnginePreparer, error) {
	if resolver == nil {
		return nil, ErrConfigResolverRequired
	}
	return &EnginePreparer{resolver: resolver, native: native, cnpg: cnpg}, nil
}

// Prepare resolves exact revisions, checks canonical execution intent, and
// constructs an engine without invoking an external command.
func (p *EnginePreparer) Prepare(
	ctx context.Context,
	assignment attemptdispatch.Assignment,
) (PreparedExecution, error) {
	if p == nil || p.resolver == nil {
		return nil, fmt.Errorf("executor engine preparer is not initialized")
	}
	if ctx == nil {
		return nil, fmt.Errorf("executor engine preparation context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := attemptdispatch.SnapshotAssignment(assignment); err != nil {
		return nil, fmt.Errorf("validate assigned execution: %w", err)
	}
	expectedSpec, err := runspec.New(assignment.Admission.Run.Spec)
	if err != nil {
		return nil, fmt.Errorf("validate assigned drill spec: %w", err)
	}
	if expectedSpec.Digest() != assignment.Attempt.SpecDigest ||
		expectedSpec.Digest() != assignment.Admission.Run.SpecDigest {
		return nil, fmt.Errorf("assigned drill spec digest is inconsistent")
	}

	resolved, err := p.resolver.Resolve(ctx, assignment)
	if err != nil {
		return nil, fmt.Errorf("resolve executor configuration: %w", err)
	}
	expectedReferences := referencesOf(assignment.Admission.Run)
	if resolved.References != expectedReferences {
		return nil, ErrResolutionBinding
	}
	resolved.Config.Normalize()
	document := expectedSpec.Document()

	switch document.Mode {
	case model.DrillModeNative:
		prepared, err := p.native.PrepareAssigned(resolved.Config, nativedrill.Options{
			RunID:           assignment.Attempt.RunID,
			AttemptID:       assignment.Attempt.AttemptID,
			BackupSelection: document.BackupSelection,
		}, expectedSpec)
		if err != nil {
			return nil, fmt.Errorf("prepare native recovery engine: %w", err)
		}
		return prepared, nil
	case model.DrillModeManaged:
		if document.Source.Ref.Driver != "cnpg" || document.Target.Ref.Driver != "cnpg" ||
			document.Target.Spec.Type != model.RestoreTargetKubernetes {
			return nil, fmt.Errorf("%w: managed driver is not CNPG", ErrExecutionMode)
		}
		prepared, err := p.cnpg.PrepareAssigned(resolved.Config, cnpgverify.Options{
			DrillID:       assignment.Attempt.RunID,
			AttemptID:     assignment.Attempt.AttemptID,
			Discover:      document.BackupSelection.Type == model.BackupSelectionLatestAvailable,
			ConfirmCreate: true,
		}, expectedSpec)
		if err != nil {
			return nil, fmt.Errorf("prepare managed CNPG recovery engine: %w", err)
		}
		return prepared, nil
	default:
		return nil, fmt.Errorf("%w: %q", ErrExecutionMode, document.Mode)
	}
}

func referencesOf(run planner.PlannedRun) RunReferences {
	return RunReferences{
		DrillSet:   run.DrillSetRef,
		Source:     run.SourceRef,
		TargetPool: run.TargetPoolRef,
		Target:     run.TargetRef,
		Policy:     run.PolicyRef,
		Probe:      run.ProbeRef,
	}
}
