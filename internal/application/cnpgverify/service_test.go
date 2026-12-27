package cnpgverify

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/checkpoint"
	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
	"github.com/r314tive/pgdrill/internal/targets/cnpg"
)

func TestIDPreservesExplicitValueAndUsesNanoseconds(t *testing.T) {
	startedAt := time.Date(2026, 7, 20, 12, 34, 56, 123456789, time.UTC)

	if got, want := ID("explicit-id", startedAt), "explicit-id"; got != want {
		t.Fatalf("ID() = %q, want %q", got, want)
	}
	if got, want := ID("", startedAt), "target-verify-20260720T123456.123456789Z"; got != want {
		t.Fatalf("ID() = %q, want %q", got, want)
	}
	if first, second := ID("", startedAt), ID("", startedAt.Add(time.Nanosecond)); first == second {
		t.Fatalf("generated IDs must distinguish concurrent starts, both were %q", first)
	}
}

func TestAppendCheckReportPreservesAllSections(t *testing.T) {
	destination := model.CheckReport{
		Checks:    []model.Check{{Name: "preflight"}},
		Evidence:  []model.EvidenceRecord{{ID: "preflight-evidence"}},
		Artifacts: []model.ArtifactRef{{ID: "sha256:" + strings.Repeat("a", 64)}},
	}
	appendCheckReport(&destination, model.CheckReport{
		Checks:    []model.Check{{Name: "probe"}},
		Evidence:  []model.EvidenceRecord{{ID: "probe-evidence"}},
		Artifacts: []model.ArtifactRef{{ID: "sha256:" + strings.Repeat("b", 64)}},
	})

	if len(destination.Checks) != 2 ||
		destination.Checks[1].Name != "probe" ||
		len(destination.Evidence) != 2 ||
		destination.Evidence[1].ID != "probe-evidence" ||
		len(destination.Artifacts) != 2 ||
		destination.Artifacts[1].ID != "sha256:"+strings.Repeat("b", 64) {
		t.Fatalf("merged check report = %#v", destination)
	}
}

func TestBuildSpecRejectsCanonicalRedactionOverlap(t *testing.T) {
	const secret = "manifest-secret"
	cfg := config.Config{
		Target: config.TargetConfig{
			Kubernetes:   config.KubernetesTargetConfig{Namespace: "pgdrill-demo"},
			RedactValues: []string{secret},
		},
	}
	target := config.CNPGTargetConfig{
		SourceCluster: "source-db",
		BackupName:    "backup-" + secret,
		ImageName:     "ghcr.io/cloudnative-pg/postgresql:17.5",
	}

	_, err := BuildSpec(cfg, target, "drill", "", "")
	if err == nil || !strings.Contains(err.Error(), "target intent") {
		t.Fatalf("BuildSpec() error = %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("BuildSpec() error leaked configured value: %v", err)
	}
}

func TestServiceRequiresMutationConfirmation(t *testing.T) {
	runner := &successRunner{}
	_, err := (Service{Runner: runner}).Run(context.Background(), config.Config{}, Options{})

	if err == nil || !strings.Contains(err.Error(), "explicit create confirmation") {
		t.Fatalf("Run() error = %v, want confirmation error", err)
	}
	if runner.calls != 0 {
		t.Fatalf("runner was called %d times before confirmation", runner.calls)
	}
}

func TestServiceRequiresProbeBeforePreflight(t *testing.T) {
	runner := &successRunner{}
	_, err := (Service{Runner: runner}).Run(context.Background(), config.Config{
		Target: config.TargetConfig{Type: model.RestoreTargetKubernetes},
	}, Options{ConfirmCreate: true})

	if err == nil || !strings.Contains(err.Error(), "at least one post-restore probe") {
		t.Fatalf("Run() error = %v, want probe error", err)
	}
	if runner.calls != 0 {
		t.Fatalf("runner was called %d times for invalid probe configuration", runner.calls)
	}
}

func TestServiceRejectsInvalidTargetConfigBeforePreflight(t *testing.T) {
	runner := &successRunner{}
	_, err := (Service{Runner: runner}).Run(context.Background(), config.Config{
		Target: config.TargetConfig{
			Type: model.RestoreTargetKubernetes,
			Kubernetes: config.KubernetesTargetConfig{
				Namespace:  "pgdrill-demo",
				EventsTail: -1,
			},
			CNPG: config.CNPGTargetConfig{
				SourceCluster: "source-db",
				BackupName:    "source-db-backup-1",
				ImageName:     "ghcr.io/cloudnative-pg/postgresql:17.5",
			},
		},
		Recovery: config.RecoveryConfig{Target: model.RecoveryTargetLatest},
		Probes: []config.ProbeConfig{{
			Type:  model.ProbeSQL,
			Query: "select 1",
		}},
		Report: config.ReportConfig{Format: "json", Path: filepath.Join(t.TempDir(), "report.json")},
	}, Options{ConfirmCreate: true})

	if err == nil || !strings.Contains(err.Error(), "events_tail must not be negative") {
		t.Fatalf("Run() error = %v, want target validation error", err)
	}
	if runner.calls != 0 {
		t.Fatalf("runner was called %d times for invalid target configuration", runner.calls)
	}
}

func TestServicePersistsCheckpointFailureThroughManagedLifecycle(t *testing.T) {
	now := time.Date(2026, 7, 21, 8, 0, 0, 0, time.UTC)
	reportPath := filepath.Join(t.TempDir(), "report.json")
	wantErr := errors.New("checkpoint unavailable")
	cfg := config.Config{
		Cluster: config.ClusterConfig{Name: "source-db"},
		Target: config.TargetConfig{
			Type: model.RestoreTargetKubernetes,
			Kubernetes: config.KubernetesTargetConfig{
				Namespace:     "pgdrill-demo",
				KubectlBinary: "kubectl",
			},
			CNPG: config.CNPGTargetConfig{
				SourceCluster: "source-db",
				BackupName:    "source-db-backup-1",
				ImageName:     "ghcr.io/cloudnative-pg/postgresql:16",
			},
		},
		Recovery: config.RecoveryConfig{Target: model.RecoveryTargetLatest},
		Probes: []config.ProbeConfig{{
			Type:  model.ProbeSQL,
			Query: "select 1",
		}},
		Report: config.ReportConfig{Format: "json", Path: reportPath},
	}

	result, err := (Service{
		Runner:      &successRunner{now: now},
		Clock:       func() time.Time { return now },
		Checkpoints: failingCheckpointStore{MemoryStore: checkpoint.NewMemoryStore(), err: wantErr},
	}).Run(context.Background(), cfg, Options{
		DrillID:       "ownership-failure",
		ConfirmCreate: true,
	})

	if !errors.Is(err, wantErr) {
		t.Fatalf("Run() error = %v, want checkpoint error", err)
	}
	if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != model.DrillStageTargetStart {
		t.Fatalf("unexpected result %s error %v", result.Status, err)
	}
	stored, readErr := report.ReadJSONFile(reportPath)
	if readErr != nil {
		t.Fatalf("read report: %v", readErr)
	}
	if stored.ID != "ownership-failure" || stored.Status != model.DrillStatusFailed {
		t.Fatalf("unexpected stored result %#v", stored)
	}
	if len(stored.Checks) != 1 || stored.Checks[0].Name != "tool.kubectl" || stored.Checks[0].Status != model.CheckStatusPassed {
		t.Fatalf("unexpected preflight checks %#v", stored.Checks)
	}
}

func TestDiscoverInputsResolvesExactPluginRecoveryContract(t *testing.T) {
	cfg := config.Config{
		Target: config.TargetConfig{
			Type: model.RestoreTargetKubernetes,
			Kubernetes: config.KubernetesTargetConfig{
				Namespace: "pgdrill-demo",
			},
		},
	}
	target := config.CNPGTargetConfig{
		SourceCluster:  "source-db",
		RecoveryMethod: config.CNPGRecoveryPlugin,
	}
	runner := &discoveryRunner{
		backupJSON: `{
  "items": [{
    "metadata": {"name": "source-db-backup-1", "creationTimestamp": "2026-07-21T01:00:00Z"},
    "spec": {
      "cluster": {"name": "source-db"},
      "method": "plugin",
      "pluginConfiguration": {"name": "barman-cloud.cloudnative-pg.io"}
    },
    "status": {
      "phase": "completed",
      "backupId": "20260721T010203",
      "pluginMetadata": {"version": "0.13.0"}
    }
  }]
}`,
		clusterJSON: `{
  "spec": {
    "imageName": "ghcr.io/cloudnative-pg/postgresql:17.5",
    "plugins": [{
      "name": "barman-cloud.cloudnative-pg.io",
      "isWALArchiver": true,
      "parameters": {"barmanObjectName": "source-db-backups"}
    }]
  }
}`,
	}

	evidence, err := DiscoverInputs(context.Background(), cfg, &target, runner)
	if err != nil {
		t.Fatalf("DiscoverInputs() error = %v", err)
	}
	if target.BackupName != "source-db-backup-1" ||
		target.BackupID != "20260721T010203" ||
		target.ImageName != "ghcr.io/cloudnative-pg/postgresql:17.5" {
		t.Fatalf("unexpected discovered backup/image %#v", target)
	}
	if target.Plugin.Name != config.DefaultCNPGPluginName ||
		target.Plugin.ObjectStore != "source-db-backups" ||
		target.Plugin.ServerName != "source-db" ||
		target.Plugin.RecoverySource != config.DefaultCNPGRecoverySource {
		t.Fatalf("unexpected discovered plugin config %#v", target.Plugin)
	}
	if target.ObservedPluginVersion != "0.13.0" {
		t.Fatalf("unexpected observed plugin version %q", target.ObservedPluginVersion)
	}
	for _, operation := range []string{
		"kubectl-discover-cnpg-backups",
		"kubectl-discover-cnpg-source-plugin",
		"kubectl-discover-cnpg-source-image",
	} {
		if !hasEvidenceOperation(evidence, operation) {
			t.Fatalf("missing %s evidence: %#v", operation, evidence)
		}
	}
}

func TestDiscoverInputsRejectsConfiguredPluginBackupIDMismatch(t *testing.T) {
	const secret = "configured-different-id"
	cfg := config.Config{
		Target: config.TargetConfig{
			Type:         model.RestoreTargetKubernetes,
			Kubernetes:   config.KubernetesTargetConfig{Namespace: "pgdrill-demo"},
			RedactValues: []string{secret},
		},
	}
	target := config.CNPGTargetConfig{
		SourceCluster:  "source-db",
		RecoveryMethod: config.CNPGRecoveryPlugin,
		BackupName:     "source-db-backup-1",
		BackupID:       secret,
		ImageName:      "ghcr.io/cloudnative-pg/postgresql:17.5",
		Plugin: config.CNPGPluginConfig{
			ObjectStore: "source-db-backups",
			ServerName:  "source-db",
		},
	}
	runner := &discoveryRunner{
		backupJSON: `{
  "items": [{
    "metadata": {"name": "source-db-backup-1", "creationTimestamp": "2026-07-21T01:00:00Z"},
    "spec": {
      "cluster": {"name": "source-db"},
      "method": "plugin",
      "pluginConfiguration": {"name": "barman-cloud.cloudnative-pg.io"}
    },
    "status": {"phase": "completed", "backupId": "actual-backup-id"}
  }]
}`,
	}

	evidence, err := DiscoverInputs(context.Background(), cfg, &target, runner)
	if err == nil || !strings.Contains(err.Error(), "does not match configured backup_id") {
		t.Fatalf("DiscoverInputs() error = %v, want backup ID mismatch", err)
	}
	if strings.Contains(err.Error(), secret) ||
		!strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("DiscoverInputs() leaked configured backup ID: %v", err)
	}
	if !hasEvidenceOperation(evidence, "kubectl-discover-cnpg-backups") {
		t.Fatalf("backup mismatch lost discovery evidence %#v", evidence)
	}
}

func TestDiscoverInputsRejectsConfiguredPluginSourceMismatch(t *testing.T) {
	cfg := config.Config{
		Target: config.TargetConfig{
			Type:       model.RestoreTargetKubernetes,
			Kubernetes: config.KubernetesTargetConfig{Namespace: "pgdrill-demo"},
		},
	}
	target := config.CNPGTargetConfig{
		SourceCluster:  "source-db",
		RecoveryMethod: config.CNPGRecoveryPlugin,
		Plugin: config.CNPGPluginConfig{
			ObjectStore: "wrong-backups",
		},
	}
	runner := &discoveryRunner{
		backupJSON: `{
  "items": [{
    "metadata": {"name": "source-db-backup-1", "creationTimestamp": "2026-07-21T01:00:00Z"},
    "spec": {
      "cluster": {"name": "source-db"},
      "method": "plugin",
      "pluginConfiguration": {"name": "barman-cloud.cloudnative-pg.io"}
    },
    "status": {"phase": "completed", "backupId": "20260721T010203"}
  }]
}`,
		clusterJSON: `{
  "spec": {
    "plugins": [{
      "name": "barman-cloud.cloudnative-pg.io",
      "isWALArchiver": true,
      "parameters": {"barmanObjectName": "source-db-backups"}
    }]
  }
}`,
	}

	evidence, err := DiscoverInputs(context.Background(), cfg, &target, runner)
	if err == nil || !strings.Contains(err.Error(), "does not match configured object_store") {
		t.Fatalf("DiscoverInputs() error = %v, want object store mismatch", err)
	}
	if !hasEvidenceOperation(evidence, "kubectl-discover-cnpg-source-plugin") {
		t.Fatalf("plugin mismatch lost discovery evidence %#v", evidence)
	}
}

func TestBackupRetainsObservedPluginMetadata(t *testing.T) {
	got := backup(config.CNPGTargetConfig{
		SourceCluster:         "source-db",
		RecoveryMethod:        config.CNPGRecoveryPlugin,
		BackupName:            "source-db-backup-1",
		BackupID:              "20260721T010203",
		ObservedPluginVersion: "0.13.0",
		Plugin: config.CNPGPluginConfig{
			Name:        config.DefaultCNPGPluginName,
			ObjectStore: "source-db-backups",
			ServerName:  "source-db",
		},
	}, "verify-source-db")

	for key, want := range map[string]string{
		"cnpg_backup_id":           "20260721T010203",
		"cnpg_plugin":              config.DefaultCNPGPluginName,
		"cnpg_plugin_object_store": "source-db-backups",
		"cnpg_plugin_server":       "source-db",
		"cnpg_plugin_version":      "0.13.0",
		"cnpg_recovery_method":     string(config.CNPGRecoveryPlugin),
	} {
		if got.Metadata[key] != want {
			t.Fatalf("backup metadata %s = %q, want %q", key, got.Metadata[key], want)
		}
	}
}

func TestRunPostRestoreChecksExecutesPreflightAndConfiguredProbeInPod(t *testing.T) {
	runner := &podCommandRunner{}
	report, err := runPostRestoreChecks(
		context.Background(),
		config.Config{
			Target: config.TargetConfig{
				Kubernetes: config.KubernetesTargetConfig{Namespace: "pgdrill-demo"},
			},
			Probes: []config.ProbeConfig{{
				Type:  model.ProbeSQL,
				Query: "select 1",
			}},
		},
		cnpgSpec("verify-source-db-1"),
		model.RunningPostgres{ConnString: "host=/controller/run dbname=postgres user=postgres"},
		runner,
	)

	if err != nil {
		t.Fatalf("runPostRestoreChecks() error = %v", err)
	}
	if len(report.Checks) != 3 || len(report.Evidence) != 3 {
		t.Fatalf("unexpected check report %#v", report)
	}
	if report.Checks[2].Status != model.CheckStatusPassed {
		t.Fatalf("probe check = %#v", report.Checks[2])
	}
	if got, want := runner.logicalCommands(), []string{"postgres", "psql", "psql"}; !slices.Equal(got, want) {
		t.Fatalf("logical commands = %v, want %v", got, want)
	}
}

func TestBooleanProbeThroughPodExec(t *testing.T) {
	runner := &podCommandRunner{}
	cfg := config.Config{Target: config.TargetConfig{Kubernetes: config.KubernetesTargetConfig{Namespace: "pgdrill-demo"}}, Probes: []config.ProbeConfig{{Type: model.ProbeSQL, Query: "SELECT true", ExpectTrue: true}}}
	result, err := runPostRestoreChecks(t.Context(), cfg, cnpgSpec("verify-source-db-1"), model.RunningPostgres{ConnString: cnpg.DefaultPodConnString}, runner)
	if err != nil || len(result.Checks) != 3 || result.Checks[2].Status != model.CheckStatusPassed {
		t.Fatalf("pod boolean assertion: %v %#v", err, result.Checks)
	}
}

func TestRunPostRestoreChecksStopsBeforeProbesWhenPreflightFails(t *testing.T) {
	runner := &podCommandRunner{failCommand: "postgres"}
	report, err := runPostRestoreChecks(
		context.Background(),
		config.Config{
			Target: config.TargetConfig{
				Kubernetes: config.KubernetesTargetConfig{Namespace: "pgdrill-demo"},
			},
			Probes: []config.ProbeConfig{{
				Type:  model.ProbeSQL,
				Query: "select 1",
			}},
		},
		cnpgSpec("verify-source-db-1"),
		model.RunningPostgres{ConnString: "host=/controller/run dbname=postgres user=postgres"},
		runner,
	)

	if err == nil || !strings.Contains(err.Error(), "probe preflight failed") {
		t.Fatalf("runPostRestoreChecks() error = %v, want preflight failure", err)
	}
	if len(report.Checks) != 2 || len(report.Evidence) != 2 {
		t.Fatalf("preflight report = %#v", report)
	}
	if report.Checks[0].Status != model.CheckStatusFailed {
		t.Fatalf("failed preflight check = %#v", report.Checks[0])
	}
	if got, want := runner.logicalCommands(), []string{"postgres", "psql"}; !slices.Equal(got, want) {
		t.Fatalf("logical commands = %v, want %v", got, want)
	}
}

type failingCheckpointStore struct {
	*checkpoint.MemoryStore
	err error
}

func (s failingCheckpointStore) TryBegin(context.Context, model.OperationCheckpoint) (model.OperationState, error) {
	return "", s.err
}

func (s failingCheckpointStore) Save(context.Context, model.OperationCheckpoint) error {
	return s.err
}

func (s failingCheckpointStore) Load(context.Context, model.Operation) (model.OperationCheckpoint, bool, error) {
	return model.OperationCheckpoint{}, false, s.err
}

func (s failingCheckpointStore) List(context.Context, model.AttemptIdentity) ([]model.OperationCheckpoint, error) {
	return nil, nil
}

type successRunner struct {
	now   time.Time
	calls int
}

type discoveryRunner struct {
	backupJSON  string
	clusterJSON string
}

type podCommandRunner struct {
	failCommand string
	commands    []command.Invocation
}

func (r *podCommandRunner) Run(_ context.Context, inv command.Invocation) (command.Result, error) {
	r.commands = append(r.commands, inv)
	logical := podLogicalCommand(inv.Args)
	now := time.Date(2026, 7, 21, 8, 0, 0, 0, time.UTC)
	status := model.ExitStatus{Started: true, Exited: true, Success: logical != r.failCommand}
	if !status.Success {
		status.ExitCode = 127
	}
	stdout := "PostgreSQL 17.5"
	if logical == "psql" && slices.Contains(inv.Args, "-q") {
		stdout = "16|t\n"
	}
	stderr := ""
	if !status.Success {
		stdout = ""
		stderr = logical + ": not found"
	}
	evidence := model.CommandEvidence{
		Path:        inv.Path,
		Args:        append([]string{}, inv.Args...),
		StartedAt:   now,
		FinishedAt:  now,
		ExitStatus:  status,
		Stdout:      stdout,
		StdoutBytes: int64(len(stdout)),
		Stderr:      stderr,
	}
	return command.Result{
		Raw: command.RawEvidence{
			Path:   inv.Path,
			Args:   append([]string{}, inv.Args...),
			Stdout: []byte(stdout),
			Stderr: []byte(stderr),
		},
		Evidence: evidence,
	}, nil
}

func (r *podCommandRunner) logicalCommands() []string {
	commands := make([]string, len(r.commands))
	for index, invocation := range r.commands {
		commands[index] = podLogicalCommand(invocation.Args)
	}
	return commands
}

func podLogicalCommand(args []string) string {
	for index, arg := range args {
		if arg == "--" && index+1 < len(args) {
			return args[index+1]
		}
	}
	return ""
}

func cnpgSpec(instancePodName string) cnpg.VerifyClusterSpec {
	return cnpg.VerifyClusterSpec{
		Namespace:       "pgdrill-demo",
		Name:            "verify-source-db",
		InstancePodName: instancePodName,
	}
}

func (r *discoveryRunner) Run(_ context.Context, inv command.Invocation) (command.Result, error) {
	stdout := r.clusterJSON
	if strings.Contains(strings.Join(inv.Args, " "), "backups.postgresql.cnpg.io") {
		stdout = r.backupJSON
	}
	now := time.Date(2026, 7, 21, 8, 0, 0, 0, time.UTC)
	return command.Result{
		Raw: command.RawEvidence{
			Path:   inv.Path,
			Args:   append([]string{}, inv.Args...),
			Stdout: []byte(stdout),
		},
		Evidence: model.CommandEvidence{
			Path:       inv.Path,
			Args:       append([]string{}, inv.Args...),
			StartedAt:  now,
			FinishedAt: now,
			ExitStatus: model.ExitStatus{Started: true, Exited: true, Success: true},
			Stdout:     stdout,
		},
	}, nil
}

func hasEvidenceOperation(evidence []model.EvidenceRecord, operation string) bool {
	for _, record := range evidence {
		if record.Attributes["operation"] == operation {
			return true
		}
	}
	return false
}

func (r *successRunner) Run(_ context.Context, inv command.Invocation) (command.Result, error) {
	r.calls++
	now := r.now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return command.Result{Evidence: model.CommandEvidence{
		Path:       inv.Path,
		Args:       append([]string{}, inv.Args...),
		StartedAt:  now,
		FinishedAt: now,
		ExitStatus: model.ExitStatus{Started: true, Exited: true, Success: true},
		Stdout:     `{"clientVersion":{"gitVersion":"v1.34.1"}}`,
	}}, nil
}
