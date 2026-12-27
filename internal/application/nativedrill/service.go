package nativedrill

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/adapters"
	"github.com/r314tive/pgdrill/internal/application/runinput"
	"github.com/r314tive/pgdrill/internal/checkpoint"
	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/core"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/preflight"
	"github.com/r314tive/pgdrill/internal/probes"
	"github.com/r314tive/pgdrill/internal/report"
	"github.com/r314tive/pgdrill/internal/runspec"
	"github.com/r314tive/pgdrill/internal/targets"
	"github.com/r314tive/pgdrill/internal/version"
)

// ErrReportPathRequired reports that default file-backed evidence and
// checkpoint stores cannot be constructed without report.path.
var ErrReportPathRequired = errors.New("native drill requires report.path when durable stores are not supplied")

// Options contains immutable per-attempt inputs that are not part of the
// executor-local configuration.
type Options struct {
	RunID           string
	AttemptID       string
	BackupSelection model.BackupSelection
}

// Service composes one native recovery drill. Presentation layers remain
// responsible for loading configuration, rendering results, and exit codes.
type Service struct {
	ObjectObserver      core.ObjectObserver
	Sink                core.EvidenceSink
	EventSink           core.EventSink
	Checkpoints         core.Journal
	Clock               func() time.Time
	FinalizationTimeout time.Duration
}

// Prepared is a fully constructed native engine that has not crossed its first
// mutation boundary.
type Prepared struct {
	engine  core.Engine
	request core.DrillRequest
}

// Spec returns the immutable spec the engine will place in its report.
func (p Prepared) Spec() runspec.Spec {
	return p.request.Spec
}

// Run invokes the prepared engine.
func (p Prepared) Run(ctx context.Context) (model.DrillResult, error) {
	return p.engine.Run(ctx, p.request)
}

// PreparationError identifies failures that occur before the engine starts an
// attempt and therefore cannot produce a terminal drill result.
type PreparationError struct {
	err error
}

func (e *PreparationError) Error() string {
	return e.err.Error()
}

func (e *PreparationError) Unwrap() error {
	return e.err
}

// IsPreparationError reports whether err occurred before the engine started an
// attempt.
func IsPreparationError(err error) bool {
	var target *PreparationError
	return errors.As(err, &target)
}

// Run prepares and executes one native recovery drill.
func (s Service) Run(ctx context.Context, cfg config.Config, opts Options) (model.DrillResult, error) {
	prepared, err := s.Prepare(cfg, opts)
	if err != nil {
		return model.DrillResult{}, &PreparationError{err: err}
	}
	return prepared.Run(ctx)
}

// Prepare constructs a native engine without running preflight, provider, or
// target commands.
func (s Service) Prepare(cfg config.Config, opts Options) (Prepared, error) {
	return s.prepare(cfg, opts, runspec.Spec{})
}

// PrepareAssigned constructs a native engine whose report is bound to an
// already admitted spec after checking locally resolved execution intent.
func (s Service) PrepareAssigned(
	cfg config.Config,
	opts Options,
	assigned runspec.Spec,
) (Prepared, error) {
	return s.prepare(cfg, opts, assigned)
}

func (s Service) prepare(cfg config.Config, opts Options, assigned runspec.Spec) (Prepared, error) {
	cfg = cfg.Clone()
	reportPath := cfg.Report.Path
	sink := s.Sink
	if sink == nil {
		if reportPath == "" {
			return Prepared{}, ErrReportPathRequired
		}
		sink = report.JSONFileSink{Path: reportPath}
	}
	checkpoints := s.Checkpoints
	if checkpoints == nil {
		if reportPath == "" {
			return Prepared{}, ErrReportPathRequired
		}
		checkpoints = checkpoint.DirectoryStore{Path: checkpoint.PathForReport(reportPath)}
	}

	if err := cfg.ValidateDrill(); err != nil {
		return Prepared{}, fmt.Errorf("validate drill config: %w", err)
	}
	configuredProbes, err := probes.NewProbes(cfg.Probes)
	if err != nil {
		return Prepared{}, fmt.Errorf("create probes: %w", err)
	}
	var environment command.Environment
	var providerRunner, preflightRunner command.Runner
	var logRedactions []string
	if cfg.Provider.Type == model.ProviderWALG {
		environment = command.CaptureEnvironment()
	}
	cfg, drillSpec, err := runinput.ResolveNative(cfg, opts.BackupSelection, environment)
	if err != nil {
		return Prepared{}, fmt.Errorf("create drill spec: %w", err)
	}
	if cfg.Provider.Type == model.ProviderWALG {
		if err := pinWALGCommand(&cfg.Provider); err != nil {
			return Prepared{}, err
		}
		preflightRunner = command.NewRunner(command.Options{Environment: environment})
		providerRunner = walgRunner{
			archiveDigest: drillSpec.Document().Source.ArchiveDigest,
			Runner: command.NewRunner(command.Options{
				Environment: environment, DefaultTimeout: cfg.Provider.Timeout.Duration,
			}),
		}
		logRedactions = cfg.Provider.RedactValues
	}
	provider, err := adapters.NewProviderWithRunner(cfg.Provider, providerRunner, cfg.Restore)
	if err != nil {
		return Prepared{}, fmt.Errorf("create provider: %w", err)
	}
	target, err := targets.NewRestoreTargetWithEnvironment(cfg.Target, environment, logRedactions)
	if err != nil {
		return Prepared{}, fmt.Errorf("create restore target: %w", err)
	}
	preflightRequirements, err := preflight.Requirements(cfg)
	if err != nil {
		return Prepared{}, fmt.Errorf("create preflight: %w", err)
	}
	if assigned.Digest() != "" {
		if err := runinput.ValidateResolvedIntent(assigned, drillSpec); err != nil {
			return Prepared{}, err
		}
		drillSpec = assigned
	}

	if cfg.Provider.ObjectInventoryDigest != "" && s.ObjectObserver == nil {
		return Prepared{}, fmt.Errorf("versioned S3 execution requires -object-inventory")
	}
	return Prepared{engine: core.Engine{
		ObjectObserver:      s.ObjectObserver,
		Source:              provider,
		CatalogValidator:    provider,
		Planner:             provider,
		Target:              target,
		Preflight:           preflight.NewSuite(preflightRequirements, preflightRunner, 0),
		Probes:              configuredProbes,
		Sink:                sink,
		EventSink:           s.EventSink,
		Checkpoints:         checkpoints,
		PGDrillVersion:      version.String(),
		Clock:               s.Clock,
		FinalizationTimeout: s.FinalizationTimeout,
	}, request: core.DrillRequest{
		ID:        opts.RunID,
		AttemptID: opts.AttemptID,
		Spec:      drillSpec,
	}}, nil
}
