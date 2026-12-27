package executorrun

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/cnpgverify"
	"github.com/r314tive/pgdrill/internal/application/nativedrill"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/planner"
)

func TestEnginePreparerBindsNativeConfigurationToAssignedIntent(t *testing.T) {
	fixture := newExecutionFixture(t)
	resolved := nativeResolvedConfig(t, fixture.assignment)
	resolverCalls := 0
	preparer, err := NewEnginePreparer(
		configResolverFunc(func(_ context.Context, assignment attemptdispatch.Assignment) (ResolvedConfig, error) {
			resolverCalls++
			if assignment.Attempt.AttemptID != fixture.assignment.Attempt.AttemptID {
				t.Fatalf("resolved assignment = %+v", assignment.Attempt)
			}
			return resolved, nil
		}),
		nativedrill.Service{},
		cnpgverify.Service{},
	)
	if err != nil {
		t.Fatal(err)
	}

	prepared, err := preparer.Prepare(context.Background(), fixture.assignment)
	if err != nil {
		t.Fatal(err)
	}
	if resolverCalls != 1 || prepared.Spec().Digest() != fixture.spec.Digest() {
		t.Fatalf("resolver calls=%d prepared digest=%q want %q", resolverCalls, prepared.Spec().Digest(), fixture.spec.Digest())
	}
}

func TestEnginePreparerBindsManagedCNPGConfigurationToAssignedIntent(t *testing.T) {
	fixture := newExecutionFixtureFromFleet(t, managedExecutionFleet())
	resolved := managedResolvedConfig(t, fixture.assignment)
	preparer, err := NewEnginePreparer(
		configResolverFunc(func(context.Context, attemptdispatch.Assignment) (ResolvedConfig, error) {
			return resolved, nil
		}),
		nativedrill.Service{},
		cnpgverify.Service{},
	)
	if err != nil {
		t.Fatal(err)
	}

	prepared, err := preparer.Prepare(context.Background(), fixture.assignment)
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Spec().Digest() != fixture.spec.Digest() ||
		prepared.Spec().Document().Mode != model.DrillModeManaged {
		t.Fatalf("prepared spec = %+v", prepared.Spec().Document())
	}
}

func TestEnginePreparerRejectsReferenceAndResolvedIntentDrift(t *testing.T) {
	fixture := newExecutionFixture(t)
	tests := []struct {
		name      string
		configure func(*ResolvedConfig)
		want      error
	}{
		{
			name: "source revision",
			configure: func(resolved *ResolvedConfig) {
				resolved.References.Source.Revision = "sha256:" + strings.Repeat("f", 64)
			},
			want: ErrResolutionBinding,
		},
		{
			name: "cluster",
			configure: func(resolved *ResolvedConfig) {
				resolved.Config.Cluster.Name = "different-cluster"
			},
		},
		{
			name: "target",
			configure: func(resolved *ResolvedConfig) {
				resolved.Config.Target.WorkDir = "/var/lib/pgdrill/different-target"
			},
		},
		{
			name: "policy",
			configure: func(resolved *ResolvedConfig) {
				resolved.Config.Policy.MaximumRTO.Duration = 46 * time.Minute
			},
		},
		{
			name: "probe",
			configure: func(resolved *ResolvedConfig) {
				resolved.Config.Probes[1].Name = "different-probe"
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			resolved := nativeResolvedConfig(t, fixture.assignment)
			test.configure(&resolved)
			preparer, err := NewEnginePreparer(
				configResolverFunc(func(context.Context, attemptdispatch.Assignment) (ResolvedConfig, error) {
					return resolved, nil
				}),
				nativedrill.Service{},
				cnpgverify.Service{},
			)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := preparer.Prepare(context.Background(), fixture.assignment); err == nil ||
				(test.want != nil && !errors.Is(err, test.want)) {
				t.Fatalf("Prepare() error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestEnginePreparerRejectsUnsupportedManagedDriver(t *testing.T) {
	fleet := managedExecutionFleet()
	fleet.Sources[0].Driver = "future-managed"
	fleet.TargetPools[0].Targets[0].SourceDrivers = []string{"future-managed"}
	fixture := newExecutionFixtureFromFleet(t, fleet)
	resolved := managedResolvedConfig(t, fixture.assignment)
	preparer, err := NewEnginePreparer(
		configResolverFunc(func(context.Context, attemptdispatch.Assignment) (ResolvedConfig, error) {
			return resolved, nil
		}),
		nativedrill.Service{},
		cnpgverify.Service{},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := preparer.Prepare(context.Background(), fixture.assignment); !errors.Is(err, ErrExecutionMode) {
		t.Fatalf("Prepare() error = %v, want %v", err, ErrExecutionMode)
	}
}

func TestEnginePreparerValidatesResolverAndAssignmentBeforeResolution(t *testing.T) {
	if _, err := NewEnginePreparer(nil, nativedrill.Service{}, cnpgverify.Service{}); !errors.Is(err, ErrConfigResolverRequired) {
		t.Fatalf("NewEnginePreparer(nil) error = %v", err)
	}
	var nilPreparer *EnginePreparer
	if _, err := nilPreparer.Prepare(context.Background(), attemptdispatch.Assignment{}); err == nil {
		t.Fatal("nil EnginePreparer.Prepare() succeeded")
	}

	fixture := newExecutionFixture(t)
	resolverCalls := 0
	resolverFailure := errors.New("resolver unavailable")
	preparer, err := NewEnginePreparer(
		configResolverFunc(func(context.Context, attemptdispatch.Assignment) (ResolvedConfig, error) {
			resolverCalls++
			return ResolvedConfig{}, resolverFailure
		}),
		nativedrill.Service{},
		cnpgverify.Service{},
	)
	if err != nil {
		t.Fatal(err)
	}
	var nilContext context.Context
	if _, err := preparer.Prepare(nilContext, fixture.assignment); err == nil {
		t.Fatal("Prepare(nil context) succeeded")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := preparer.Prepare(canceled, fixture.assignment); !errors.Is(err, context.Canceled) {
		t.Fatalf("Prepare(canceled) error = %v", err)
	}
	if _, err := preparer.Prepare(context.Background(), attemptdispatch.Assignment{}); err == nil {
		t.Fatal("Prepare(empty assignment) succeeded")
	}
	if resolverCalls != 0 {
		t.Fatalf("invalid inputs reached resolver %d times", resolverCalls)
	}
	if _, err := preparer.Prepare(context.Background(), fixture.assignment); !errors.Is(err, resolverFailure) {
		t.Fatalf("Prepare(resolver failure) error = %v", err)
	}
}

type configResolverFunc func(context.Context, attemptdispatch.Assignment) (ResolvedConfig, error)

func (f configResolverFunc) Resolve(ctx context.Context, assignment attemptdispatch.Assignment) (ResolvedConfig, error) {
	return f(ctx, assignment)
}

func nativeResolvedConfig(t *testing.T, assignment attemptdispatch.Assignment) ResolvedConfig {
	t.Helper()
	document := assignment.Admission.Run.Spec
	return ResolvedConfig{
		References: referencesOf(assignment.Admission.Run),
		Config: config.Config{
			Cluster:  config.ClusterConfig{Name: document.Cluster},
			Provider: config.ProviderConfig{Type: document.Source.Provider},
			Target: config.TargetConfig{
				Type: document.Target.Spec.Type, WorkDir: document.Target.Spec.WorkDir,
				Labels: document.Target.Spec.Labels,
			},
			Recovery: recoveryConfig(document.RecoveryTarget),
			Policy:   policyConfig(t, document.Policy),
			Probes: []config.ProbeConfig{
				{Type: model.ProbePGIsReady, Name: "pg_isready"},
				{Type: model.ProbeSQL, Name: "read-only-smoke", Query: "select true", ExpectTrue: true},
				{Type: model.ProbeAMCheck, Name: "pg_amcheck"},
			},
			Report: config.ReportConfig{Format: "json", Path: filepath.Join(t.TempDir(), "report.json")},
		},
	}
}

func managedResolvedConfig(t *testing.T, assignment attemptdispatch.Assignment) ResolvedConfig {
	t.Helper()
	document := assignment.Admission.Run.Spec
	return ResolvedConfig{
		References: referencesOf(assignment.Admission.Run),
		Config: config.Config{
			Cluster: config.ClusterConfig{Name: document.Cluster},
			Target: config.TargetConfig{
				Type:   document.Target.Spec.Type,
				Labels: document.Target.Spec.Labels,
				Kubernetes: config.KubernetesTargetConfig{
					Namespace: "pgdrill-system",
				},
				CNPG: config.CNPGTargetConfig{SourceCluster: document.Cluster},
			},
			Recovery: recoveryConfig(document.RecoveryTarget),
			Policy:   policyConfig(t, document.Policy),
			Probes: []config.ProbeConfig{{
				Type: model.ProbeSQL, Name: "read-only-smoke", Query: "select true", ExpectTrue: true,
			}},
			Report: config.ReportConfig{Format: "json", Path: filepath.Join(t.TempDir(), "report.json")},
		},
	}
}

func recoveryConfig(target model.RecoveryTarget) config.RecoveryConfig {
	return config.RecoveryConfig{
		Target: target.Type, Value: target.Value, Timeline: target.Timeline, Inclusive: target.Inclusive,
	}
}

func policyConfig(t *testing.T, recoveryPolicy model.RecoveryPolicy) config.PolicyConfig {
	t.Helper()
	parse := func(value string) config.Duration {
		if value == "" {
			return config.Duration{}
		}
		duration, err := time.ParseDuration(value)
		if err != nil {
			t.Fatalf("parse policy duration %q: %v", value, err)
		}
		return config.Duration{Duration: duration}
	}
	return config.PolicyConfig{
		MaximumRTO: parse(recoveryPolicy.MaximumRTO), MaximumRPO: parse(recoveryPolicy.MaximumRPO),
		MaximumBackupAge:      parse(recoveryPolicy.MaximumBackupAge),
		RequireRecoveryTarget: recoveryPolicy.RequireRecoveryTarget,
		RequireCleanup:        recoveryPolicy.RequireCleanup,
	}
}

func managedExecutionFleet() planner.Fleet {
	return planner.Fleet{
		SchemaVersion: planner.CurrentFleetSchemaVersion,
		Sources: []planner.BackupSource{{
			ID: "prod/managed", Labels: map[string]string{"tier": "critical"},
			Mode: model.DrillModeManaged, Cluster: "managed-primary", Driver: "cnpg",
			ExecutionPool: "managed-pool",
		}},
		TargetPools: []planner.TargetPool{{
			ID: "managed-targets", ExecutionPool: "managed-pool",
			Targets: []planner.RestoreTarget{{
				ID: "restore-a", Labels: map[string]string{"zone": "a"},
				Driver: "cnpg", Type: model.RestoreTargetKubernetes,
				Capacity: 1, Modes: []model.DrillMode{model.DrillModeManaged},
				SourceDrivers: []string{"cnpg"},
			}},
		}},
		ProbeProfiles: []planner.ProbeProfile{{
			ID:     "managed-smoke",
			Probes: []planner.Probe{{Type: model.ProbeSQL, Name: "read-only-smoke"}},
		}},
		RecoveryPolicies: []planner.RecoveryPolicy{{
			ID: "managed-latest", Modes: []model.DrillMode{model.DrillModeManaged},
			BackupSelection: planner.BackupSelection{Type: model.BackupSelectionLatestAvailable},
			RecoveryTarget:  planner.RecoveryTarget{Type: model.RecoveryTargetLatest},
			Assertions: planner.PolicyAssertions{
				MaximumRTO: "45m", MaximumBackupAge: "24h",
				RequireRecoveryTarget: true, RequireCleanup: true,
			},
		}},
		DrillSets: []planner.DrillSet{{
			ID: "managed-daily", SourceSelector: planner.Selector{IDs: []string{"prod/managed"}},
			TargetPool: "managed-targets", ProbeProfile: "managed-smoke",
			RecoveryPolicy: "managed-latest", MaxRuns: 1,
		}},
	}
}
