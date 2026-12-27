package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/r314tive/pgdrill/internal/adapters"
	"github.com/r314tive/pgdrill/internal/application/cnpgverify"
	"github.com/r314tive/pgdrill/internal/application/nativedrill"
	"github.com/r314tive/pgdrill/internal/application/runinput"
	"github.com/r314tive/pgdrill/internal/artifact"
	"github.com/r314tive/pgdrill/internal/checkpoint"
	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/core"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/objectproof"
	"github.com/r314tive/pgdrill/internal/preflight"
	"github.com/r314tive/pgdrill/internal/report"
	"github.com/r314tive/pgdrill/internal/targets"
	"github.com/r314tive/pgdrill/internal/version"
)

const exitCodeInterrupted = 130

const preRunFailureNote = "No drill was started. Existing report/history files do not describe this invocation."

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ctx.Done()
		stop()
	}()
	code := runContext(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(args []string, stdout, stderr io.Writer) int {
	return runContext(context.Background(), args, stdout, stderr)
}

func runContext(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}

	switch args[0] {
	case "run":
		return runDrill(ctx, args[1:], stdout, stderr)
	case "version":
		return runVersion(args[1:], stdout, stderr)
	case "sample-config":
		return runSampleConfig(args[1:], stdout, stderr)
	case "explain":
		return runExplain(args[1:], stdout, stderr)
	case "doctor":
		return runDoctor(ctx, args[1:], stdout, stderr)
	case "catalog":
		return runCatalog(ctx, args[1:], stdout, stderr)
	case "barman":
		return runBarman(args[1:], stdout, stderr)
	case "target":
		return runTarget(ctx, args[1:], stdout, stderr)
	case "archive":
		return runArchive(ctx, args[1:], stdout, stderr)
	case "marker":
		return runMarker(args[1:], stdout, stderr)
	case "report":
		return runReport(args[1:], stdout, stderr)
	case "plan":
		return runPlan(args[1:], stdout, stderr)
	case "history":
		return runHistory(ctx, args[1:], stdout, stderr)
	case "artifact":
		return runArtifact(ctx, args[1:], stdout, stderr)
	case "attempt":
		return runAttempt(ctx, args[1:], stdout, stderr)
	case "state":
		return runState(ctx, args[1:], stdout, stderr)
	case "help", "-h", "--help":
		printUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n", args[0])
		printUsage(stderr)
		return 2
	}
}

func validateRunStorage(cfg config.Config, historyDir string, proofPaths ...string) error {
	reportPath := cfg.Report.Path
	if reportPath == "" {
		return nil // The command reports a missing required path separately.
	}
	paths := []string{reportPath, historyDir,
		checkpoint.PathForReport(reportPath), artifact.PathForReport(reportPath)}
	return config.ValidateTargetLayout(cfg.Target.WorkDir, append(paths, proofPaths...)...)
}

func runDrill(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var configPath string
	var configPathLong string
	inventory := evidenceFlag(fs, "object-inventory", "trusted S3 version inventory")
	receipt := evidenceFlag(fs, "object-receipt", "export successful versioned reads to a new file")
	var runID string
	var attemptID string
	var historyDir string
	fs.StringVar(&configPath, "f", "", "configuration file")
	fs.StringVar(&configPathLong, "config", "", "configuration file")
	fs.StringVar(&runID, "run-id", "", "logical run id")
	fs.StringVar(&attemptID, "attempt-id", "", "execution attempt id")
	fs.StringVar(&historyDir, "history-dir", "", "optional local durable history store")
	if ok, code := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "run does not accept positional arguments")
		return 2
	}
	if configPath == "" {
		configPath = configPathLong
	}
	if configPath == "" {
		fmt.Fprintln(stderr, "run requires -f or -config")
		return 2
	}
	if err := validateOptionalIdentity("run id", runID); err != nil {
		fmt.Fprintf(stderr, "invalid -run-id: %v\n", err)
		return 2
	}
	if err := validateOptionalIdentity("attempt id", attemptID); err != nil {
		fmt.Fprintf(stderr, "invalid -attempt-id: %v\n", err)
		return 2
	}

	cfg, err := config.LoadFile(configPath)
	if err != nil {
		fmt.Fprintf(stderr, "load config: %v\n", err)
		fmt.Fprintln(stderr, preRunFailureNote)
		return 1
	}
	if err := validateRunStorage(cfg, historyDir, *inventory, *receipt); err != nil {
		fmt.Fprintln(stderr, err)
		fmt.Fprintln(stderr, preRunFailureNote)
		return 1
	}
	output := &runOutput{JSONFileSink: report.JSONFileSink{Path: cfg.Report.Path}}
	service := nativedrill.Service{Sink: output, EventSink: historyEventSink(historyDir)}
	if *receipt != "" && *inventory == "" {
		fmt.Fprintln(stderr, "-object-receipt requires -object-inventory")
		return 2
	}
	if *inventory != "" {
		if cfg.Provider.Type != model.ProviderWALG || cfg.Provider.ArchiveContentDigest != "" {
			fmt.Fprintln(stderr, "object inventory requires a WAL-G S3 drill")
			return 2
		}
		gateway, err := objectproof.Start(*inventory, cfg.Provider.Env["WALG_S3_PREFIX"], cfg.Provider.ObjectInventoryDigest)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		defer gateway.Close()
		service.ObjectObserver = gateway
	}
	result, runErr := service.Run(ctx, cfg, nativedrill.Options{
		RunID:           runID,
		AttemptID:       attemptID,
		BackupSelection: model.BackupSelection{Type: model.BackupSelectionLatestAvailable},
	})
	if nativedrill.IsPreparationError(runErr) {
		fmt.Fprintln(stderr, preRunFailureNote)
		if errors.Is(runErr, nativedrill.ErrReportPathRequired) {
			fmt.Fprintln(stderr, "run requires report.path in config")
			return 2
		}
		fmt.Fprintln(stderr, runErr)
		return 1
	}
	if result.ID == "" {
		fmt.Fprintf(stderr, "run returned no confirmed report: %v\n", runErr)
		return failureExitCode(ctx, model.DrillStatusUnknown)
	}
	historyErr := persistHistory(ctx, historyDir, output.selected)
	if err := writeRunSummary(stdout, result, cfg.Report.Path); err != nil {
		fmt.Fprintf(stderr, "write run summary: %v\n", err)
		return 1
	}
	if historyErr != nil {
		fmt.Fprintf(stderr, "persist run history: %v\n", historyErr)
	}
	if runErr != nil {
		if result.Status == model.DrillStatusAborted {
			fmt.Fprintf(stderr, "run aborted: %v\n", runErr)
		} else {
			fmt.Fprintf(stderr, "run failed: %v\n", runErr)
		}
		return failureExitCode(ctx, result.Status)
	}
	if historyErr != nil {
		return 1
	}
	if result.Status != model.DrillStatusPassed {
		fmt.Fprintf(stderr, "run finished with status %s\n", result.Status)
		return failureExitCode(ctx, result.Status)
	}
	if *receipt != "" {
		if err := exportObjects(*receipt, output.selected); err != nil {
			fmt.Fprintf(stderr, "drill passed, object receipt export failed: %v\n", err)
			return 1
		}
	}
	return 0
}

func runReport(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printReportUsage(stderr)
		return 2
	}

	switch args[0] {
	case "show":
		return runReportShow(args[1:], stdout, stderr)
	case "archive":
		return runReportArchive(args[1:], stdout, stderr)
	case "objects":
		return runReportObjects(args[1:], stdout, stderr)
	case "freshness":
		return runFreshness(args[1:], stdout, stderr)
	case "metrics":
		return runReportMetrics(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		printReportUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown report command %q\n\n", args[0])
		printReportUsage(stderr)
		return 2
	}
}

func runReportShow(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("report show", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var format string
	fs.StringVar(&format, "format", "text", "output format: text or json")
	if ok, code := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "report show requires exactly one report path")
		return 2
	}

	result, err := report.ReadJSONFile(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(stderr, "read report: %v\n", err)
		return 1
	}

	switch strings.ToLower(format) {
	case "text":
		if err := writeReportShowText(stdout, result); err != nil {
			fmt.Fprintf(stderr, "write report output: %v\n", err)
			return 1
		}
		return 0
	case "json":
		if err := report.WriteCompatibleJSON(stdout, result); err != nil {
			fmt.Fprintf(stderr, "write report output: %v\n", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(stderr, "%v\n", errors.New("unsupported format: "+format))
		return 2
	}
}

func runReportMetrics(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("report metrics", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var format string
	fs.StringVar(&format, "format", "prometheus", "output format: prometheus")
	if ok, code := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "report metrics requires exactly one report path")
		return 2
	}

	result, err := report.ReadJSONFile(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(stderr, "read report: %v\n", err)
		return 1
	}

	switch strings.ToLower(format) {
	case "prometheus", "prom":
		if err := report.WritePrometheus(stdout, result); err != nil {
			fmt.Fprintf(stderr, "write report metrics: %v\n", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(stderr, "%v\n", errors.New("unsupported format: "+format))
		return 2
	}
}

func runCatalog(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printCatalogUsage(stderr)
		return 2
	}

	switch args[0] {
	case "list":
		return runCatalogList(ctx, args[1:], stdout, stderr)
	case "help", "-h", "--help":
		printCatalogUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown catalog command %q\n\n", args[0])
		printCatalogUsage(stderr)
		return 2
	}
}

func runCatalogList(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("catalog list", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var configPath string
	var configPathLong string
	var format string
	var includeEvidence bool
	fs.StringVar(&configPath, "f", "", "configuration file")
	fs.StringVar(&configPathLong, "config", "", "configuration file")
	fs.StringVar(&format, "format", "text", "output format: text or json")
	fs.BoolVar(&includeEvidence, "evidence", false, "include command evidence in json output")
	if ok, code := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "catalog list does not accept positional arguments")
		return 2
	}
	if configPath == "" {
		configPath = configPathLong
	}
	if configPath == "" {
		fmt.Fprintln(stderr, "catalog list requires -f or -config")
		return 2
	}
	format = strings.ToLower(strings.TrimSpace(format))
	if format != "text" && format != "json" {
		fmt.Fprintf(stderr, "unsupported format: %s\n", format)
		return 2
	}

	cfg, err := config.LoadFile(configPath)
	if err != nil {
		fmt.Fprintf(stderr, "load config: %v\n", err)
		return 1
	}

	if cfg.Provider.ObjectInventoryDigest != "" {
		fmt.Fprintln(stderr, "standalone catalog cannot verify object inventory")
		return 1
	}
	var runner command.Runner
	if cfg.Provider.ArchiveContentDigest != "" {
		env := command.CaptureEnvironment()
		cfg.Provider, err = runinput.ResolveWALGCatalog(cfg, env)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		runner = command.NewRunner(command.Options{Environment: env, DefaultTimeout: cfg.Provider.Timeout.Duration})
	}
	provider, err := adapters.NewProviderWithRunner(cfg.Provider, runner)
	if err != nil {
		fmt.Fprintf(stderr, "create provider: %v\n", err)
		return 1
	}

	catalog, err := provider.DiscoverBackups(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "discover backups: %v\n", err)
		_ = writeCatalogFailureGuidance(stderr, cfg.Provider.Type, catalog, err, ctx.Err(), false)
		return failureExitCode(ctx, model.DrillStatusUnknown)
	}
	if err := core.ValidateBackupCatalog(provider.Type(), catalog); err != nil {
		fmt.Fprintf(stderr, "validate backup catalog: %v\n", err)
		_ = writeCatalogFailureGuidance(stderr, cfg.Provider.Type, catalog, err, ctx.Err(), true)
		return 1
	}

	output := catalogListOutput{
		Cluster:     cfg.Cluster.Name,
		Provider:    catalog.Provider,
		BackupCount: len(catalog.Backups),
		Backups:     catalog.Backups,
	}
	if includeEvidence {
		output.Evidence = catalog.Evidence
	}

	switch format {
	case "text":
		if err := writeCatalogListText(stdout, output); err != nil {
			fmt.Fprintf(stderr, "write catalog list output: %v\n", err)
			return 1
		}
		return 0
	case "json":
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(output); err != nil {
			fmt.Fprintf(stderr, "write catalog list output: %v\n", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(stderr, "%v\n", errors.New("unsupported format: "+format))
		return 2
	}
}

func runTarget(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printTargetUsage(stderr)
		return 2
	}

	switch args[0] {
	case "manifest":
		return runTargetManifest(ctx, args[1:], stdout, stderr)
	case "verify":
		return runTargetVerify(ctx, args[1:], stdout, stderr)
	case "help", "-h", "--help":
		printTargetUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown target command %q\n\n", args[0])
		printTargetUsage(stderr)
		return 2
	}
}

func runTargetManifest(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("target manifest", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var configPath string
	var configPathLong string
	var drillID string
	var discover bool
	fs.StringVar(&configPath, "f", "", "configuration file")
	fs.StringVar(&configPathLong, "config", "", "configuration file")
	fs.StringVar(&drillID, "drill-id", "", "drill id used for generated labels and names")
	fs.BoolVar(&discover, "discover", false, "discover missing CNPG backup_name and image_name through kubectl")
	if ok, code := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "target manifest does not accept positional arguments")
		return 2
	}
	if configPath == "" {
		configPath = configPathLong
	}
	if configPath == "" {
		fmt.Fprintln(stderr, "target manifest requires -f or -config")
		return 2
	}
	if err := validateOptionalIdentity("drill id", drillID); err != nil {
		fmt.Fprintf(stderr, "invalid -drill-id: %v\n", err)
		return 2
	}

	cfg, err := config.LoadTargetFile(configPath)
	if err != nil {
		fmt.Fprintf(stderr, "load config: %v\n", err)
		return 1
	}
	if cfg.Target.Type != model.RestoreTargetKubernetes {
		fmt.Fprintf(stderr, "target manifest supports target.type %q, got %q\n", model.RestoreTargetKubernetes, cfg.Target.Type)
		return 2
	}

	cnpgTarget := cfg.Target.CNPG
	if discover {
		if _, err := cnpgverify.DiscoverInputs(ctx, cfg, &cnpgTarget, nil); err != nil {
			fmt.Fprintf(stderr, "discover target manifest inputs: %v\n", err)
			return failureExitCode(ctx, model.DrillStatusUnknown)
		}
	}

	spec, err := cnpgverify.BuildSpec(cfg, cnpgTarget, drillID, "", "")
	if err != nil {
		fmt.Fprintf(stderr, "build target manifest: %v\n", err)
		return 1
	}

	manifest, err := spec.ManifestYAML()
	if err != nil {
		fmt.Fprintf(stderr, "render target manifest: %v\n", err)
		return 1
	}
	if _, err := stdout.Write(manifest); err != nil {
		fmt.Fprintf(stderr, "write target manifest: %v\n", err)
		return 1
	}
	return 0
}

func runTargetVerify(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("target verify", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var configPath string
	var configPathLong string
	var drillID string
	var attemptID string
	var discover bool
	var confirmCreate bool
	var historyDir string
	fs.StringVar(&configPath, "f", "", "configuration file")
	fs.StringVar(&configPathLong, "config", "", "configuration file")
	fs.StringVar(&drillID, "drill-id", "", "drill id used for generated labels and report id")
	fs.StringVar(&attemptID, "attempt-id", "", "execution attempt id")
	fs.BoolVar(&discover, "discover", false, "discover missing CNPG backup_name and image_name through kubectl")
	fs.BoolVar(&confirmCreate, "confirm-create", false, "confirm that pgdrill may create and delete Kubernetes resources")
	fs.StringVar(&historyDir, "history-dir", "", "optional local durable history store")
	if ok, code := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "target verify does not accept positional arguments")
		return 2
	}
	if configPath == "" {
		configPath = configPathLong
	}
	if configPath == "" {
		fmt.Fprintln(stderr, "target verify requires -f or -config")
		return 2
	}
	if err := validateOptionalIdentity("drill id", drillID); err != nil {
		fmt.Fprintf(stderr, "invalid -drill-id: %v\n", err)
		return 2
	}
	if err := validateOptionalIdentity("attempt id", attemptID); err != nil {
		fmt.Fprintf(stderr, "invalid -attempt-id: %v\n", err)
		return 2
	}
	if !confirmCreate {
		fmt.Fprintln(stderr, "target verify requires -confirm-create because it creates and deletes Kubernetes resources")
		return 2
	}

	cfg, err := config.LoadTargetFile(configPath)
	if err != nil {
		fmt.Fprintf(stderr, "load config: %v\n", err)
		return 1
	}
	if cfg.Target.Type != model.RestoreTargetKubernetes {
		fmt.Fprintf(stderr, "target verify supports target.type %q, got %q\n", model.RestoreTargetKubernetes, cfg.Target.Type)
		return 2
	}
	if cfg.Report.Path == "" {
		fmt.Fprintln(stderr, "target verify requires report.path in config")
		return 2
	}

	if err := validateRunStorage(cfg, historyDir); err != nil {
		fmt.Fprintln(stderr, err)
		fmt.Fprintln(stderr, preRunFailureNote)
		return 1
	}
	output := &runOutput{JSONFileSink: report.JSONFileSink{Path: cfg.Report.Path}}
	result, runErr := (cnpgverify.Service{Sink: output, EventSink: historyEventSink(historyDir)}).Run(ctx, cfg, cnpgverify.Options{
		DrillID:       drillID,
		AttemptID:     attemptID,
		Discover:      discover,
		ConfirmCreate: confirmCreate,
	})
	if result.ID == "" {
		fmt.Fprintf(stderr, "prepare target verify: %v\n", runErr)
		return failureExitCode(ctx, model.DrillStatusUnknown)
	}
	historyErr := persistHistory(ctx, historyDir, output.selected)
	code := finishCNPGTargetVerify(ctx, stdout, stderr, cfg.Report.Path, result, runErr)
	if historyErr != nil {
		fmt.Fprintf(stderr, "persist target verify history: %v\n", historyErr)
		if code == 0 {
			return 1
		}
	}
	return code
}

func finishCNPGTargetVerify(ctx context.Context, stdout, stderr io.Writer, reportPath string, result model.DrillResult, runErr error) int {
	if err := writeRunSummary(stdout, result, reportPath); err != nil {
		fmt.Fprintf(stderr, "write target verify summary: %v\n", err)
		return 1
	}
	if runErr != nil {
		if result.Status == model.DrillStatusAborted {
			fmt.Fprintf(stderr, "target verify aborted: %v\n", runErr)
		} else {
			fmt.Fprintf(stderr, "target verify failed: %v\n", runErr)
		}
		return failureExitCode(ctx, result.Status)
	}
	if result.Status != model.DrillStatusPassed {
		fmt.Fprintf(stderr, "target verify finished with status %s\n", result.Status)
		return failureExitCode(ctx, result.Status)
	}
	return 0
}

func failureExitCode(ctx context.Context, status model.DrillStatus) int {
	if status == model.DrillStatusAborted || (ctx != nil && ctx.Err() != nil) {
		return exitCodeInterrupted
	}
	return 1
}

func runVersion(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if ok, code := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "version does not accept positional arguments")
		return 2
	}

	if _, err := fmt.Fprintln(stdout, version.String()); err != nil {
		fmt.Fprintf(stderr, "write version output: %v\n", err)
		return 1
	}
	return 0
}

func runExplain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("explain", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var format string
	fs.StringVar(&format, "format", "text", "output format: text or json")
	if ok, code := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "explain does not accept positional arguments")
		return 2
	}

	switch strings.ToLower(format) {
	case "text":
		if _, err := fmt.Fprint(stdout, explainText); err != nil {
			fmt.Fprintf(stderr, "write explain output: %v\n", err)
			return 1
		}
		return 0
	case "json":
		doc := model.ProjectOverview()
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(doc); err != nil {
			fmt.Fprintf(stderr, "write explain output: %v\n", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(stderr, "%v\n", errors.New("unsupported format: "+format))
		return 2
	}
}

func runDoctor(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var configPath string
	var configPathLong string
	var format string
	var timeout time.Duration
	fs.StringVar(&configPath, "f", "", "configuration file")
	fs.StringVar(&configPathLong, "config", "", "configuration file")
	fs.StringVar(&format, "format", "text", "output format: text or json")
	fs.DurationVar(&timeout, "timeout", preflight.DefaultTimeout, "timeout for each version command")
	if ok, code := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "doctor does not accept positional arguments")
		return 2
	}
	if configPath == "" {
		configPath = configPathLong
	}
	if configPath == "" {
		fmt.Fprintln(stderr, "doctor requires -f or -config")
		return 2
	}
	format = strings.ToLower(strings.TrimSpace(format))
	if format != "text" && format != "json" {
		fmt.Fprintf(stderr, "unsupported format: %s\n", format)
		return 2
	}
	if timeout <= 0 {
		fmt.Fprintln(stderr, "doctor timeout must be positive")
		return 2
	}

	cfg, err := config.LoadTargetFile(configPath)
	if err != nil {
		fmt.Fprintf(stderr, "load config: %v\n", err)
		return 1
	}
	if cfg.Target.Type == model.RestoreTargetLocal {
		if err := cfg.ValidateDrill(); err != nil {
			fmt.Fprintf(stderr, "validate local drill config: %v\n", err)
			return 1
		}
		restoreTarget, err := targets.NewRestoreTarget(cfg.Target)
		if err != nil {
			fmt.Fprintf(stderr, "create local restore target: %v\n", err)
			return 1
		}
		validator, ok := restoreTarget.(core.TargetValidator)
		if !ok {
			fmt.Fprintln(stderr, "local restore target does not implement read-only validation")
			return 1
		}
		if err := validator.Validate(ctx, cfg.TargetSpec()); err != nil && ctx.Err() == nil {
			fmt.Fprintf(stderr, "validate local restore target: %v\n", err)
			return 1
		}
	}
	requirements, err := preflight.Requirements(cfg)
	if err != nil {
		fmt.Fprintf(stderr, "build preflight requirements: %v\n", err)
		return 1
	}

	result, checkErr := preflight.NewChecker(command.NewRunner(command.Options{}), timeout).Run(ctx, requirements)
	result.PGDrillVersion = version.String()
	result.Cluster = cfg.Cluster.Name
	result.Target = cfg.Target.Type
	if cfg.Target.Type == model.RestoreTargetLocal {
		result.Provider = cfg.Provider.Type
	}
	switch format {
	case "text":
		if err := writeDoctorText(stdout, result); err != nil {
			fmt.Fprintf(stderr, "write doctor output: %v\n", err)
			return 1
		}
	case "json":
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(result); err != nil {
			fmt.Fprintf(stderr, "write doctor output: %v\n", err)
			return 1
		}
	}

	if checkErr != nil && preflight.IsInterrupted(checkErr) {
		fmt.Fprintf(stderr, "doctor aborted: %v\n", checkErr)
		return exitCodeInterrupted
	}
	if checkErr != nil {
		fmt.Fprintf(stderr, "doctor failed: %v\n", checkErr)
		return 1
	}
	if result.Status != model.DrillStatusPassed {
		fmt.Fprintf(stderr, "doctor found %d failed tool check(s)\n", preflight.FailedCount(result))
		return 1
	}
	return 0
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `pgdrill verifies PostgreSQL recovery readiness.

Usage:
  pgdrill <command> [flags]

Commands:
  run              Execute a restore drill.
  doctor           Validate config and required executable versions.
  version          Print the pgdrill version.
  sample-config    Create a provider-specific starter configuration.
  explain          Explain the project model.
  catalog          Discover and inspect backup catalogs.
  barman           Inspect guarded Barman compatibility metadata.
  target           Inspect restore target artifacts.
  plan             Validate and inspect daemon-free fleet plans.
  history          Inspect local durable run history.
  artifact         Verify and garbage-collect local evidence blobs.
  attempt          Reconcile and clean up interrupted attempts.
  state            Inspect offline controller and executor state.
  archive          Hash or copy a WAL-G FILE archive.
  marker           Generate the first SQL probe from a source receipt.
  report           Inspect drill reports.
  help             Show this help.

Start here:
  pgdrill sample-config -provider pgbackrest -output pgdrill.yaml
  Review the generated paths, checks, and policy before running doctor.
  pgdrill doctor -f pgdrill.yaml

`)
}

func parseFlags(fs *flag.FlagSet, args []string) (bool, int) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return false, 0
		}
		return false, 2
	}
	return true, 0
}

func validateOptionalIdentity(field, value string) error {
	if value == "" {
		return nil
	}
	return model.ValidateIdentity(field, value)
}

func printReportUsage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  pgdrill report <command> [flags]

Commands:
  show             Print a drill report summary.
  archive          Verify a passed report against an independent archive digest.
  objects          Verify versioned S3 reads against an inventory.
  freshness        Verify a source marker against a local WAL-G report.
  metrics          Export drill report metrics.
  help             Show this help.

`)
}

func printCatalogUsage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  pgdrill catalog <command> [flags]

Commands:
  list             Discover backups through the configured provider.
  help             Show this help.

`)
}

func printTargetUsage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  pgdrill target <command> [flags]

Commands:
  manifest         Render restore target manifests from config.
  verify           Create a temporary restore target, run probes, and clean it up.
  help             Show this help.

`)
}

type catalogListOutput struct {
	Cluster     string                 `json:"cluster,omitempty"`
	Provider    model.ProviderType     `json:"provider"`
	BackupCount int                    `json:"backup_count"`
	Backups     []model.Backup         `json:"backups"`
	Evidence    []model.EvidenceRecord `json:"evidence,omitempty"`
}

func writeRunSummary(w io.Writer, result model.DrillResult, reportPath string) error {
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	rows := [][2]string{
		{"Schema", valueOrDash(result.SchemaVersion)},
		{"pgdrill", valueOrDash(result.PGDrillVersion)},
		{"ID", valueOrDash(result.ID)},
		{"Attempt", valueOrDash(result.AttemptID)},
		{"Spec digest", valueOrDash(result.SpecDigest)},
		{"Cluster", valueOrDash(result.Cluster)},
		{"Status", string(result.Status)},
	}
	rows = append(rows, reportInterpretationRows(result)...)
	if result.Failure != nil {
		rows = append(rows,
			[2]string{"Stage", valueOrDash(string(result.Failure.Stage))},
			[2]string{"Error", valueOrDash(oneLine(result.Failure.Message))},
		)
	}
	rows = append(rows,
		[2]string{"Provider", valueOrDash(string(result.Provider))},
		[2]string{"Backup", valueOrDash(result.Backup.ID)},
		[2]string{"Policy", policySummary(result.PolicyEvaluation)},
		[2]string{"Operations", fmt.Sprintf("%d recorded", len(result.Operations))},
		[2]string{"Artifacts", fmt.Sprintf("%d referenced", len(result.Artifacts))},
		[2]string{"Report", valueOrDash(reportPath)},
	)
	for _, row := range rows {
		if _, err := fmt.Fprintf(table, "%s\t%s\n", row[0], oneLine(row[1])); err != nil {
			return err
		}
	}
	return table.Flush()
}

func writeDoctorText(w io.Writer, result preflight.Result) error {
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintf(
		table,
		"Schema\t%s\npgdrill\t%s\nCluster\t%s\nProvider\t%s\nTarget\t%s\nStatus\t%s\nTools\t%d checked, %d failed\n",
		oneLine(result.SchemaVersion),
		oneLine(result.PGDrillVersion),
		oneLine(result.Cluster),
		valueOrDash(string(result.Provider)),
		valueOrDash(string(result.Target)),
		result.Status,
		len(result.Checks),
		preflight.FailedCount(result),
	); err != nil {
		return err
	}
	scope := "Scope: configuration and client tool versions; Kubernetes access and recovery resources are not checked."
	if result.Target == model.RestoreTargetLocal {
		scope = "Scope: configuration, local target path and tool versions; backup availability and recovery are not checked."
	}
	next := "Next: review the incomplete checks and rerun doctor before starting a drill."
	switch result.Status {
	case model.DrillStatusPassed:
		if result.Target == model.RestoreTargetLocal {
			next = "Next: inspect the approved repository with pgdrill catalog list -f <config>. No restore was started."
		} else {
			next = "Next: review the recovery manifest and cluster-side permissions. No restore was started."
		}
	case model.DrillStatusFailed:
		next = "Next: review failed executable paths, permissions and versions for the execution account, then rerun doctor. No restore was started."
	}
	if _, err := fmt.Fprintf(table, "\n%s\n%s\n", scope, next); err != nil {
		return err
	}
	if len(result.Checks) == 0 {
		return table.Flush()
	}
	if _, err := fmt.Fprintln(table, "\nTOOL\tCOMPONENTS\tSTATUS\tBINARY\tRESOLVED\tVERSION / ERROR"); err != nil {
		return err
	}
	for _, check := range result.Checks {
		if _, err := fmt.Fprintf(
			table,
			"%s\t%s\t%s\t%s\t%s\t%s\n",
			oneLine(check.Attributes["tool"]),
			oneLine(check.Attributes["components"]),
			check.Status,
			oneLine(check.Attributes["binary"]),
			oneLine(check.Attributes["resolved_path"]),
			oneLine(check.Message),
		); err != nil {
			return err
		}
	}
	if err := table.Flush(); err != nil {
		return err
	}
	return writeDoctorGuidance(w, result.Checks)
}

func writeCatalogListText(w io.Writer, output catalogListOutput) error {
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	available := 0
	for _, backup := range output.Backups {
		if backup.Status == model.BackupStatusAvailable {
			available++
		}
	}
	if _, err := fmt.Fprintf(table, "Cluster\t%s\nProvider\t%s\nBackups\t%d listed, %d available in provider metadata\n\n", oneLine(output.Cluster), oneLine(string(output.Provider)), len(output.Backups), available); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(table, "Scope: catalog discovery only; not backup-integrity or recovery proof."); err != nil {
		return err
	}
	if len(output.Backups) == 0 {
		if _, err := fmt.Fprintf(table, "No backups returned. Review %s and the execution account's repository access; this is not proof that backups expired.\n", catalogConfigurationFields(output.Provider)); err != nil {
			return err
		}
	} else if available == 0 {
		if _, err := fmt.Fprintln(table, "No listed backup is marked available. Inspect provider status before planning a restore; do not override it."); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(table, "PROVIDER\tID\tKIND\tSTATUS\tSTARTED\tFINISHED"); err != nil {
		return err
	}
	for _, backup := range output.Backups {
		if _, err := fmt.Fprintf(
			table,
			"%s\t%s\t%s\t%s\t%s\t%s\n",
			backup.Provider,
			oneLine(backup.ID),
			backup.Kind,
			backup.Status,
			timeField(backup.StartedAt),
			timeField(backup.FinishedAt),
		); err != nil {
			return err
		}
	}
	return table.Flush()
}

func writeReportShowText(w io.Writer, result model.DrillResult) error {
	statusCounts := countCheckStatuses(result.Checks)
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)

	rows := [][2]string{
		{"Schema", valueOrDash(result.SchemaVersion)},
		{"pgdrill", valueOrDash(result.PGDrillVersion)},
		{"ID", valueOrDash(result.ID)},
		{"Attempt", valueOrDash(result.AttemptID)},
		{"Spec digest", valueOrDash(result.SpecDigest)},
		{"Cluster", valueOrDash(result.Cluster)},
		{"Status", string(result.Status)},
	}
	rows = append(rows, reportInterpretationRows(result)...)
	if result.Failure != nil {
		rows = append(rows,
			[2]string{"Stage", valueOrDash(string(result.Failure.Stage))},
			[2]string{"Error", valueOrDash(oneLine(result.Failure.Message))},
		)
	}
	rows = append(rows,
		[2]string{"Provider", valueOrDash(string(result.Provider))},
		[2]string{"Backup", valueOrDash(result.Backup.ID)},
		[2]string{"Target", targetSummary(result.Target)},
		[2]string{"Recovery", recoveryTargetSummary(result.RecoveryTarget)},
		[2]string{"Started", timeValue(result.StartedAt)},
		[2]string{"Finished", timeValue(result.FinishedAt)},
		[2]string{"Proof at", policyRecoveryProvenAt(result.PolicyEvaluation)},
		[2]string{"Checks", fmt.Sprintf("%d passed, %d failed, %d warnings, %d skipped", statusCounts.passed, statusCounts.failed, statusCounts.warning, statusCounts.skipped)},
		[2]string{"Evidence", fmt.Sprintf("%d records", len(result.Evidence))},
		[2]string{"Policy", policySummary(result.PolicyEvaluation)},
		[2]string{"Operations", fmt.Sprintf("%d recorded", len(result.Operations))},
		[2]string{"Artifacts", fmt.Sprintf("%d referenced", len(result.Artifacts))},
	)
	for _, row := range rows {
		if _, err := fmt.Fprintf(table, "%s\t%s\n", row[0], oneLine(row[1])); err != nil {
			return err
		}
	}
	if err := writePolicyVerdictsText(table, result.PolicyEvaluation); err != nil {
		return err
	}
	if len(result.Checks) > 0 {
		if _, err := fmt.Fprintln(table); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(table, "CHECK\tPROBE\tSTATUS\tMESSAGE"); err != nil {
			return err
		}
		for _, check := range result.Checks {
			if _, err := fmt.Fprintf(
				table,
				"%s\t%s\t%s\t%s\n",
				oneLine(check.Name),
				valueOrDash(string(check.Probe)),
				check.Status,
				oneLine(check.Message),
			); err != nil {
				return err
			}
		}
	}
	if len(result.Operations) > 0 {
		if _, err := fmt.Fprintln(table); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(table, "OPERATION\tKIND\tSTATE\tRECONCILED\tKEY"); err != nil {
			return err
		}
		for _, checkpoint := range result.Operations {
			if _, err := fmt.Fprintf(
				table,
				"%s\t%s\t%s\t%t\t%s\n",
				oneLine(checkpoint.Operation.Name),
				checkpoint.Operation.Kind,
				checkpoint.State,
				checkpoint.Reconciled,
				checkpoint.Operation.Key,
			); err != nil {
				return err
			}
		}
	}
	if len(result.Artifacts) > 0 {
		if _, err := fmt.Fprintln(table); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(table, "ARTIFACT	MEDIA TYPE	BYTES	RETENTION	REDACTION	URI"); err != nil {
			return err
		}
		for _, artifact := range result.Artifacts {
			if _, err := fmt.Fprintf(
				table,
				"%s\t%s\t%d\t%s\t%s\t%s\n",
				artifact.ID,
				oneLine(artifact.MediaType),
				artifact.SizeBytes,
				artifact.RetentionClass,
				artifact.RedactionState,
				oneLine(artifact.URI),
			); err != nil {
				return err
			}
		}
	}

	return table.Flush()
}

type policyCounts struct {
	passed        int
	failed        int
	unknown       int
	notConfigured int
}

func policySummary(evaluation *model.RecoveryPolicyEvaluation) string {
	if evaluation == nil {
		return "-"
	}
	counts := policyCounts{}
	for _, verdict := range evaluation.Verdicts {
		switch verdict.Status {
		case model.PolicyVerdictPassed:
			counts.passed++
		case model.PolicyVerdictFailed:
			counts.failed++
		case model.PolicyVerdictUnknown:
			counts.unknown++
		case model.PolicyVerdictNotConfigured:
			counts.notConfigured++
		}
	}
	return fmt.Sprintf(
		"%d passed, %d failed, %d unknown, %d not configured",
		counts.passed,
		counts.failed,
		counts.unknown,
		counts.notConfigured,
	)
}

func policyRecoveryProvenAt(evaluation *model.RecoveryPolicyEvaluation) string {
	if evaluation == nil || evaluation.RecoveryProvenAt == nil {
		return "-"
	}
	return timeValue(*evaluation.RecoveryProvenAt)
}

func policyDuration(milliseconds *int64) string {
	if milliseconds == nil {
		return "-"
	}
	return (time.Duration(*milliseconds) * time.Millisecond).String()
}

func policyObservation(verdict model.PolicyVerdict) string {
	if verdict.ObservedMillis != nil {
		return policyDuration(verdict.ObservedMillis)
	}
	if verdict.Satisfied != nil {
		return fmt.Sprintf("%t", *verdict.Satisfied)
	}
	return "-"
}

func timeField(value *time.Time) string {
	if value == nil || value.IsZero() {
		return "-"
	}
	return value.UTC().Format(time.RFC3339)
}

func timeValue(value time.Time) string {
	if value.IsZero() {
		return "-"
	}
	return value.UTC().Format(time.RFC3339)
}

func targetSummary(target model.TargetSpec) string {
	if target.Type == "" && target.WorkDir == "" {
		return "-"
	}
	if target.WorkDir == "" {
		return string(target.Type)
	}
	return string(target.Type) + " " + target.WorkDir
}

func recoveryTargetSummary(target model.RecoveryTarget) string {
	if target.Type == "" {
		return "-"
	}
	value := string(target.Type)
	if target.Value != "" {
		value += " " + target.Value
	}
	var options []string
	if target.Timeline != "" {
		options = append(options, "timeline="+target.Timeline)
	}
	if target.Inclusive != nil {
		options = append(options, fmt.Sprintf("inclusive=%t", *target.Inclusive))
	}
	if len(options) > 0 {
		value += " (" + strings.Join(options, ", ") + ")"
	}
	return value
}

func valueOrDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

func oneLine(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "-"
	}
	value = strings.Map(func(char rune) rune {
		if unicode.IsControl(char) || unicode.Is(unicode.Cf, char) {
			return ' '
		}
		return char
	}, value)
	value = strings.TrimSpace(value)
	if value == "" {
		return "-"
	}
	return value
}

type checkStatusCounts struct {
	passed  int
	failed  int
	warning int
	skipped int
	unknown int
}

func countCheckStatuses(checks []model.Check) checkStatusCounts {
	var counts checkStatusCounts
	for _, check := range checks {
		switch check.Status {
		case model.CheckStatusPassed:
			counts.passed++
		case model.CheckStatusFailed:
			counts.failed++
		case model.CheckStatusWarning:
			counts.warning++
		case model.CheckStatusSkipped:
			counts.skipped++
		default:
			counts.unknown++
		}
	}
	return counts
}

const explainText = `pgdrill model:

Provider       Discovers backup metadata and prepares provider-specific restore steps.
RestoreTarget  Provides disposable storage and runtime for a restore drill.
RecoveryTarget Describes what recovery point must be reached.
RecoveryPolicy Evaluates RTO, RPO, backup age, target, and cleanup assertions.
Probe          Runs post-restore checks against the recovered PostgreSQL instance.
EvidenceSink   Persists drill facts, timings, command outputs, and final status.
FleetPlanner   Compiles typed inventory into bounded immutable run specs without mutation.
HistoryStore   Persists optional local specs, attempts, events, reports, and artifact references.
ArtifactStore  Persists, verifies, and retires bounded content-addressed evidence blobs.

Implemented target command paths:
  pgdrill run              local
  pgdrill target manifest  kubernetes (CloudNativePG)
  pgdrill target verify    kubernetes (CloudNativePG)

Implemented daemon-free operator paths:
  pgdrill plan validate
  pgdrill plan show
  pgdrill history list
  pgdrill history show
  pgdrill artifact verify
  pgdrill artifact gc
  pgdrill barman legacy-handoff

Canonical but not yet executable target type: container.

`
