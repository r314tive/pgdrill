package nativedrill

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/checkpoint"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/core"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

func TestServiceRequiresDurableStoresBeforeConfigurationValidation(t *testing.T) {
	tests := []struct {
		name    string
		service Service
	}{
		{name: "neither store"},
		{name: "evidence only", service: Service{Sink: discardSink{}}},
		{name: "checkpoints only", service: Service{Checkpoints: checkpoint.NewMemoryStore()}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.service.Run(context.Background(), config.Config{}, Options{})
			if !IsPreparationError(err) || !errors.Is(err, ErrReportPathRequired) {
				t.Fatalf("Run() error = %v, want report-path preparation error", err)
			}
		})
	}
}

func TestServiceReturnsConfigurationFailuresAsPreparationErrors(t *testing.T) {
	cfg := nativeConfig(t)
	cfg.Provider.Type = "future-provider"

	_, err := (Service{}).Run(context.Background(), cfg, Options{})

	if !IsPreparationError(err) || !strings.Contains(err.Error(), "validate drill config") {
		t.Fatalf("Run() error = %v, want configuration preparation error", err)
	}
}

func TestServiceReturnsProviderConstructionFailuresAsPreparationErrors(t *testing.T) {
	cfg := nativeConfig(t)
	cfg.Provider.Type = model.ProviderBarman

	_, err := (Service{}).Run(context.Background(), cfg, Options{})

	if !IsPreparationError(err) || !strings.Contains(err.Error(), "create provider: provider.server is required") {
		t.Fatalf("Run() error = %v, want provider preparation error", err)
	}
}

func TestServiceReturnsProbeConstructionFailuresAsPreparationErrors(t *testing.T) {
	cfg := nativeConfig(t)
	cfg.Probes = []config.ProbeConfig{{
		Type:    model.ProbeSQL,
		Timeout: config.Duration{Duration: config.DefaultProbeTimeout},
	}}

	_, err := (Service{}).Run(context.Background(), cfg, Options{})

	if !IsPreparationError(err) || !strings.Contains(err.Error(), "create probes: probe 0") {
		t.Fatalf("Run() error = %v, want probe preparation error", err)
	}
}

func TestServiceReturnsRunInputFailuresAsPreparationErrors(t *testing.T) {
	cfg := nativeConfig(t)

	_, err := (Service{}).Run(context.Background(), cfg, Options{
		BackupSelection: model.BackupSelection{Type: "future-selection"},
	})

	if !IsPreparationError(err) || !strings.Contains(err.Error(), "create drill spec: build native drill spec: unsupported backup selection type") {
		t.Fatalf("Run() error = %v, want run-input preparation error", err)
	}
}

func TestServiceRunsWithInjectedStoresAndNoReportPath(t *testing.T) {
	cfg := nativeConfig(t)
	cfg.Report.Path = ""
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	selection := model.BackupSelection{
		Type:     model.BackupSelectionByID,
		BackupID: "wal-g:base-20260825",
	}
	result, err := (Service{
		Sink:        discardSink{},
		Checkpoints: checkpoint.NewMemoryStore(),
	}).Run(ctx, cfg, Options{
		RunID:           "planned-run",
		AttemptID:       "attempt-1",
		BackupSelection: selection,
	})

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context cancellation", err)
	}
	if IsPreparationError(err) {
		t.Fatalf("Run() error unexpectedly classified as preparation failure: %v", err)
	}
	if result.Status != model.DrillStatusAborted || result.ID != "planned-run" {
		t.Fatalf("Run() result = %#v", result)
	}
	if result.Spec == nil || result.Spec.BackupSelection != selection {
		t.Fatalf("Run() spec selection = %#v, want %#v", result.Spec, selection)
	}
}

func TestServiceDefaultsToFileReportSink(t *testing.T) {
	cfg := nativeConfig(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result, err := (Service{}).Run(ctx, cfg, Options{RunID: "file-backed-run"})

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context cancellation", err)
	}
	if result.Status != model.DrillStatusAborted {
		t.Fatalf("Run() status = %q, want %q", result.Status, model.DrillStatusAborted)
	}
	stored, readErr := report.ReadJSONFile(cfg.Report.Path)
	if readErr != nil {
		t.Fatalf("read terminal report: %v", readErr)
	}
	if stored.ID != result.ID || stored.Status != result.Status {
		t.Fatalf("stored result = %#v, want identity/status from %#v", stored, result)
	}
}

func nativeConfig(t *testing.T) config.Config {
	t.Helper()
	dir := t.TempDir()
	return config.Config{
		Cluster: config.ClusterConfig{Name: "production-main"},
		Provider: config.ProviderConfig{
			Type:    model.ProviderWALG,
			Timeout: config.Duration{Duration: config.DefaultProviderTimeout},
		},
		Target: config.TargetConfig{
			Type:    model.RestoreTargetLocal,
			WorkDir: filepath.Join(dir, "restore"),
		},
		Recovery: config.RecoveryConfig{Target: model.RecoveryTargetLatest},
		Restore: config.RestoreConfig{
			Timeout: config.Duration{Duration: config.DefaultRestoreTimeout},
		},
		Probes: []config.ProbeConfig{{
			Preset:  "readiness",
			Timeout: config.Duration{Duration: config.DefaultProbeTimeout},
		}},
		Report: config.ReportConfig{
			Format: "json",
			Path:   filepath.Join(dir, "report.json"),
		},
	}
}

type discardSink struct{}

func (discardSink) Write(context.Context, model.DrillResult) error {
	return nil
}

var _ core.EvidenceSink = discardSink{}
