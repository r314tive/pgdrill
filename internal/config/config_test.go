package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/testkit"
)

func TestLoadYAMLConfig(t *testing.T) {
	cfg, err := Load(strings.NewReader(`
cluster:
  name: main
provider:
  type: wal-g
  binary: /usr/local/bin/wal-g
  timeout: 30s
  wal_verify:
    enabled: true
    scope: selected_backup
    checks:
      - integrity
      - timeline
    backup_name: base_00000001000000000000007F
    lsn: "0/80000028"
    timeline: "1"
    timeout: 15s
    redact_values:
      - wal-secret
  env:
    WALG_FILE_PREFIX: /backups/main
target:
  type: local
  work_dir: /var/tmp/pgdrill/main
  postgres_binary: /usr/lib/postgresql/16/bin/postgres
  psql_binary: /usr/lib/postgresql/16/bin/psql
  postgres_port: 15432
  startup_timeout: 500ms
  shutdown_timeout: 5s
restore:
  timeout: 7h
  verify_backup:
    enabled: true
    profile: strict
    binary: /usr/lib/postgresql/16/bin/pg_verifybackup
    timeout: 20s
    exit_on_error: true
    quiet: true
    ignore:
      - postgresql.auto.conf
    redact_values:
      - secret
recovery:
  target: timestamp
  value: "2026-07-06T00:00:00Z"
policy:
  maximum_rto: 30m
  maximum_rpo: 5m
  maximum_backup_age: 24h
  require_recovery_target: true
  require_cleanup: true
probes:
  - type: pg_isready
    binary: /usr/lib/postgresql/16/bin/pg_isready
    timeout: 2s
report:
  format: json
`), "yaml")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	if cfg.Cluster.Name != "main" {
		t.Fatalf("unexpected cluster name %q", cfg.Cluster.Name)
	}
	if cfg.Provider.Type != model.ProviderWALG {
		t.Fatalf("unexpected provider type %q", cfg.Provider.Type)
	}
	if cfg.Provider.Timeout.Duration != 30*time.Second {
		t.Fatalf("unexpected provider timeout %s", cfg.Provider.Timeout.Duration)
	}
	if !cfg.Provider.WALVerify.Enabled {
		t.Fatal("expected wal_verify to be enabled")
	}
	if cfg.Provider.WALVerify.Scope != "selected_backup" {
		t.Fatalf("unexpected wal_verify scope %q", cfg.Provider.WALVerify.Scope)
	}
	if got, want := cfg.Provider.WALVerify.Checks, []string{"integrity", "timeline"}; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("unexpected wal_verify checks %#v", got)
	}
	if cfg.Provider.WALVerify.BackupName != "base_00000001000000000000007F" {
		t.Fatalf("unexpected wal_verify backup name %q", cfg.Provider.WALVerify.BackupName)
	}
	if cfg.Provider.WALVerify.LSN != "0/80000028" || cfg.Provider.WALVerify.Timeline != "1" {
		t.Fatalf("unexpected wal_verify target %#v", cfg.Provider.WALVerify)
	}
	if cfg.Provider.WALVerify.Timeout.Duration != 15*time.Second {
		t.Fatalf("unexpected wal_verify timeout %s", cfg.Provider.WALVerify.Timeout.Duration)
	}
	if got, want := cfg.Provider.WALVerify.RedactValues, []string{"wal-secret"}; len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("unexpected wal_verify redactions %#v", got)
	}
	if cfg.TargetSpec().WorkDir != "/var/tmp/pgdrill/main" {
		t.Fatalf("unexpected target spec %#v", cfg.TargetSpec())
	}
	if cfg.Target.PostgresBinary != "/usr/lib/postgresql/16/bin/postgres" {
		t.Fatalf("unexpected postgres binary %q", cfg.Target.PostgresBinary)
	}
	if cfg.Target.PSQLBinary != "/usr/lib/postgresql/16/bin/psql" {
		t.Fatalf("unexpected psql binary %q", cfg.Target.PSQLBinary)
	}
	if cfg.Target.PostgresPort != 15432 {
		t.Fatalf("unexpected postgres port %d", cfg.Target.PostgresPort)
	}
	if cfg.Target.StartupTimeout.Duration != 500*time.Millisecond {
		t.Fatalf("unexpected startup timeout %s", cfg.Target.StartupTimeout.Duration)
	}
	if cfg.Target.ShutdownTimeout.Duration != 5*time.Second {
		t.Fatalf("unexpected shutdown timeout %s", cfg.Target.ShutdownTimeout.Duration)
	}
	if !cfg.Restore.VerifyBackup.Enabled {
		t.Fatal("expected verify_backup to be enabled")
	}
	if cfg.Restore.Timeout.Duration != 7*time.Hour {
		t.Fatalf("unexpected restore timeout %s", cfg.Restore.Timeout.Duration)
	}
	if cfg.Restore.VerifyBackup.Profile != "strict" {
		t.Fatalf("unexpected verify_backup profile %q", cfg.Restore.VerifyBackup.Profile)
	}
	if cfg.Restore.VerifyBackup.Binary != "/usr/lib/postgresql/16/bin/pg_verifybackup" {
		t.Fatalf("unexpected verify_backup binary %q", cfg.Restore.VerifyBackup.Binary)
	}
	if cfg.Restore.VerifyBackup.Timeout.Duration != 20*time.Second {
		t.Fatalf("unexpected verify_backup timeout %s", cfg.Restore.VerifyBackup.Timeout.Duration)
	}
	if !cfg.Restore.VerifyBackup.ExitOnError || !cfg.Restore.VerifyBackup.Quiet {
		t.Fatalf("unexpected verify_backup flags %#v", cfg.Restore.VerifyBackup)
	}
	if got, want := cfg.Restore.VerifyBackup.Ignore, []string{"postgresql.auto.conf"}; len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("unexpected verify_backup ignore list %#v", got)
	}
	if got, want := cfg.Restore.VerifyBackup.RedactValues, []string{"secret"}; len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("unexpected verify_backup redactions %#v", got)
	}
	if len(cfg.Probes) != 1 || cfg.Probes[0].Binary != "/usr/lib/postgresql/16/bin/pg_isready" || cfg.Probes[0].Timeout.Duration != 2*time.Second {
		t.Fatalf("unexpected probes %#v", cfg.Probes)
	}
	if got := cfg.RecoveryTarget(); got.Type != model.RecoveryTargetTimestamp || got.Value != "2026-07-06T00:00:00Z" {
		t.Fatalf("unexpected recovery target %#v", got)
	}
	if got := cfg.RecoveryPolicy(); got.MaximumRTO != "30m0s" || got.MaximumRPO != "5m0s" || got.MaximumBackupAge != "24h0m0s" || !got.RequireRecoveryTarget || !got.RequireCleanup {
		t.Fatalf("unexpected recovery policy %#v", got)
	}
}

func TestYandexCloudDemoConfigRemainsValid(t *testing.T) {
	cfg, err := LoadFile(filepath.Join("..", "..", "demo", "yandex-cloud", "config", "pgdrill.yaml"))
	if err != nil {
		t.Fatalf("load Yandex Cloud demo config: %v", err)
	}
	if err := cfg.ValidateDrill(); err != nil {
		t.Fatalf("validate Yandex Cloud demo config: %v", err)
	}
	if cfg.Cluster.Name != "yc-walg-demo-postgresql-18" {
		t.Fatalf("unexpected demo cluster name %q", cfg.Cluster.Name)
	}
	if cfg.Provider.Type != model.ProviderWALG || !cfg.Provider.WALVerify.Enabled {
		t.Fatalf("unexpected demo provider config %#v", cfg.Provider)
	}
	if cfg.Target.Type != model.RestoreTargetLocal || !cfg.Target.RemoveWorkDir {
		t.Fatalf("unexpected demo target config %#v", cfg.Target)
	}
	if len(cfg.Probes) != 4 {
		t.Fatalf("demo probe count = %d, want 4", len(cfg.Probes))
	}
	if !cfg.Policy.RequireRecoveryTarget || !cfg.Policy.RequireCleanup {
		t.Fatalf("demo recovery policy is not fail-closed: %#v", cfg.Policy)
	}
}

func TestYandexCloudPGBackRestDemoConfigRemainsValid(t *testing.T) {
	cfg, err := LoadFile(filepath.Join("..", "..", "demo", "yandex-cloud", "config", "pgbackrest.yaml"))
	if err != nil {
		t.Fatalf("load Yandex Cloud pgBackRest demo config: %v", err)
	}
	if err := cfg.ValidateDrill(); err != nil {
		t.Fatalf("validate Yandex Cloud pgBackRest demo config: %v", err)
	}
	if cfg.Cluster.Name != "yc-pgbackrest-demo-postgresql-18" {
		t.Fatalf("unexpected pgBackRest demo cluster name %q", cfg.Cluster.Name)
	}
	if cfg.Provider.Type != model.ProviderPGBackRest ||
		cfg.Provider.ConfigPath != "/etc/pgdrill/pgbackrest.conf" ||
		cfg.Provider.Stanza != "demo" {
		t.Fatalf("unexpected pgBackRest demo provider config %#v", cfg.Provider)
	}
	if cfg.Provider.PGBackRest.Enabled ||
		!cfg.Provider.PGBackRestVerify.Enabled ||
		cfg.Provider.PGBackRestVerify.Output != "text" {
		t.Fatalf("unexpected pgBackRest demo validation boundary: %#v", cfg.Provider)
	}
	if cfg.Target.Type != model.RestoreTargetLocal ||
		cfg.Target.WorkDir != "/var/lib/pgdrill-demo/work/pgbackrest-restore" ||
		cfg.Target.PostgresPort != 55433 ||
		!cfg.Target.RemoveWorkDir {
		t.Fatalf("unexpected pgBackRest demo target config %#v", cfg.Target)
	}
	if len(cfg.Probes) != 4 {
		t.Fatalf("pgBackRest demo probe count = %d, want 4", len(cfg.Probes))
	}
	if !cfg.Policy.RequireRecoveryTarget || !cfg.Policy.RequireCleanup {
		t.Fatalf("pgBackRest demo recovery policy is not fail-closed: %#v", cfg.Policy)
	}
	if cfg.Report.Path != "/var/lib/pgdrill-demo/reports/pgbackrest-current.json" {
		t.Fatalf("unexpected pgBackRest demo report path %q", cfg.Report.Path)
	}
}

func TestLoadRejectsInvalidPolicyDurations(t *testing.T) {
	for _, test := range []struct {
		name  string
		field string
		value string
		want  string
	}{
		{name: "negative rto", field: "maximum_rto", value: "-1s", want: "must not be negative"},
		{name: "sub millisecond rpo", field: "maximum_rpo", value: "1us", want: "must be at least 1ms"},
		{name: "invalid backup age", field: "maximum_backup_age", value: "soon", want: "parse duration"},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := "provider:\n  type: wal-g\ntarget:\n  type: local\npolicy:\n  " + test.field + ": " + test.value + "\n"
			_, err := Load(strings.NewReader(input), "yaml")
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Load() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestDurationJSONContract(t *testing.T) {
	for _, test := range []struct {
		name      string
		input     string
		want      time.Duration
		wantError string
	}{
		{name: "duration", input: `"1m30s"`, want: 90 * time.Second},
		{name: "empty", input: `""`},
		{name: "null", input: `null`},
		{name: "non string", input: `30`, wantError: "must be a string"},
		{name: "invalid", input: `"forever"`, wantError: "parse duration"},
	} {
		t.Run(test.name, func(t *testing.T) {
			value := Duration{Duration: time.Hour}
			err := value.UnmarshalJSON([]byte(test.input))
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("UnmarshalJSON() error = %v, want %q", err, test.wantError)
				}
				return
			}
			if err != nil {
				t.Fatalf("UnmarshalJSON() error = %v", err)
			}
			if value.Duration != test.want || value.IsZero() != (test.want == 0) {
				t.Fatalf(
					"UnmarshalJSON() = %s, IsZero() = %t",
					value.Duration,
					value.IsZero(),
				)
			}
			encoded, err := value.MarshalJSON()
			if err != nil {
				t.Fatalf("MarshalJSON() error = %v", err)
			}
			if test.want == 0 && string(encoded) != `""` {
				t.Fatalf("MarshalJSON() = %s, want empty duration", encoded)
			}
		})
	}
}

func TestLoadConfigDefaultsRecoveryAndReport(t *testing.T) {
	cfg, err := Load(strings.NewReader(`
provider:
  type: barman
  server: main
target:
  type: local
`), "yaml")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	if cfg.Recovery.Target != model.RecoveryTargetLatest {
		t.Fatalf("expected latest recovery target default, got %q", cfg.Recovery.Target)
	}
	if cfg.Report.Format != "json" {
		t.Fatalf("expected json report format default, got %q", cfg.Report.Format)
	}
	if cfg.Provider.Timeout.Duration != DefaultProviderTimeout {
		t.Fatalf("expected provider timeout default %s, got %s", DefaultProviderTimeout, cfg.Provider.Timeout.Duration)
	}
	if cfg.Restore.Timeout.Duration != DefaultRestoreTimeout {
		t.Fatalf("expected restore timeout default %s, got %s", DefaultRestoreTimeout, cfg.Restore.Timeout.Duration)
	}
}

func TestLoadRejectsAmbiguousOrOversizedInput(t *testing.T) {
	tests := []struct {
		name    string
		format  string
		input   string
		wantErr string
	}{
		{
			name:    "multiple json values",
			format:  "json",
			input:   `{"provider":{"type":"wal-g"},"target":{"type":"local"}} {}`,
			wantErr: "multiple JSON values",
		},
		{
			name:    "duplicate json member",
			format:  "json",
			input:   `{"provider":{"type":"wal-g"},"target":{"type":"local"},"target":{"type":"kubernetes"}}`,
			wantErr: `duplicate JSON object member "target"`,
		},
		{
			name: "multiple yaml documents",
			input: `provider:
  type: wal-g
target:
  type: local
---
provider:
  type: barman
`,
			format:  "yaml",
			wantErr: "multiple YAML documents",
		},
		{
			name:    "json trailing garbage",
			format:  "json",
			input:   `{"provider":{"type":"wal-g"},"target":{"type":"local"}} x`,
			wantErr: "trailing data",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := Load(strings.NewReader(test.input), test.format)
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("Load() error = %v, want %q", err, test.wantErr)
			}
		})
	}

	if _, err := Load(nil, "json"); err == nil || !strings.Contains(err.Error(), "config input is required") {
		t.Fatalf("Load(nil) error = %v", err)
	}
	oversized := strings.NewReader(strings.Repeat(" ", int(MaxConfigBytes)+1))
	if _, err := Load(oversized, "yaml"); err == nil || !strings.Contains(err.Error(), "config exceeds") {
		t.Fatalf("Load(oversized) error = %v", err)
	}
}

func FuzzLoad(f *testing.F) {
	f.Add([]byte(`{"provider":{"type":"wal-g"},"target":{"type":"local"}}`), true)
	f.Add([]byte("provider:\n  type: wal-g\ntarget:\n  type: local\n"), false)
	f.Add([]byte(`{} {}`), true)
	f.Add([]byte("---\n{}\n---\n{}\n"), false)

	f.Fuzz(func(t *testing.T, data []byte, useJSON bool) {
		if len(data) > testkit.MaxSemanticFuzzInputBytes {
			return
		}
		format := "yaml"
		if useJSON {
			format = "json"
		}
		first, firstErr := Load(strings.NewReader(string(data)), format)
		second, secondErr := Load(strings.NewReader(string(data)), format)
		if (firstErr == nil) != (secondErr == nil) {
			t.Fatalf("Load() acceptance is not deterministic: first=%v second=%v", firstErr, secondErr)
		}
		if firstErr == nil {
			if err := first.Validate(); err != nil {
				t.Fatalf("Load() returned invalid config: %v", err)
			}
			if !reflect.DeepEqual(first, second) {
				t.Fatal("Load() result is not deterministic")
			}
		}
	})
}

func TestValidateDrillRequiresProbe(t *testing.T) {
	cfg := Config{
		Provider: ProviderConfig{Type: model.ProviderWALG},
		Target:   TargetConfig{Type: model.RestoreTargetLocal, WorkDir: "/var/tmp/pgdrill/main"},
	}
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("base config should remain valid for non-drill commands: %v", err)
	}
	if err := cfg.ValidateDrill(); err == nil || !strings.Contains(err.Error(), "at least one probe is required") {
		t.Fatalf("expected drill probe requirement, got %v", err)
	}

	cfg.Probes = []ProbeConfig{{Preset: "readiness"}}
	cfg.Normalize()
	if err := cfg.ValidateDrill(); err != nil {
		t.Fatalf("validate drill with probe: %v", err)
	}
}

func TestValidateDrillRequiresLocalWorkDir(t *testing.T) {
	cfg := Config{
		Provider: ProviderConfig{Type: model.ProviderWALG},
		Target:   TargetConfig{Type: model.RestoreTargetLocal},
		Probes:   []ProbeConfig{{Preset: "readiness"}},
	}
	cfg.Normalize()
	if err := cfg.ValidateDrill(); err == nil || !strings.Contains(err.Error(), "target.work_dir is required") {
		t.Fatalf("expected local workdir requirement, got %v", err)
	}
}

func TestValidateDrillRejectsTargetsWithoutFullRestoreExecution(t *testing.T) {
	for _, targetType := range []model.RestoreTargetType{
		model.RestoreTargetContainer,
		model.RestoreTargetKubernetes,
	} {
		t.Run(string(targetType), func(t *testing.T) {
			cfg := Config{
				Provider: ProviderConfig{Type: model.ProviderWALG},
				Target:   TargetConfig{Type: targetType},
				Probes:   []ProbeConfig{{Preset: "readiness"}},
			}
			cfg.Normalize()

			err := cfg.ValidateDrill()
			if err == nil || !strings.Contains(err.Error(), `full restore drills support target.type "local"`) {
				t.Fatalf("expected unsupported full-drill target error, got %v", err)
			}
		})
	}
}

func TestLoadConfigAppliesBoundedOperationalDefaults(t *testing.T) {
	cfg, err := Load(strings.NewReader(`
provider:
  type: barman
  server: main
  barman_verify_backup:
    enabled: true
  barman_generate_manifest:
    enabled: true
target:
  type: kubernetes
restore:
  verify_backup:
    enabled: true
probes:
  - preset: structural
`), "yaml")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	if cfg.Provider.Timeout.Duration != DefaultProviderTimeout {
		t.Fatalf("unexpected provider timeout %s", cfg.Provider.Timeout.Duration)
	}
	if cfg.Provider.BarmanVerify.Timeout.Duration != DefaultValidationTimeout || cfg.Provider.BarmanManifest.Timeout.Duration != DefaultValidationTimeout {
		t.Fatalf("unexpected provider validation defaults %#v", cfg.Provider)
	}
	if cfg.Restore.Timeout.Duration != DefaultRestoreTimeout || cfg.Restore.VerifyBackup.Timeout.Duration != DefaultValidationTimeout {
		t.Fatalf("unexpected restore defaults %#v", cfg.Restore)
	}
	if len(cfg.Probes) != 1 || cfg.Probes[0].Timeout.Duration != DefaultProbeTimeout {
		t.Fatalf("unexpected probe defaults %#v", cfg.Probes)
	}
	kubernetes := cfg.Target.Kubernetes
	if kubernetes.CommandTimeout.Duration != DefaultKubernetesCommandTimeout ||
		kubernetes.WaitTimeout.Duration != 2*time.Hour ||
		kubernetes.PollInterval.Duration != DefaultKubernetesPollInterval {
		t.Fatalf("unexpected kubernetes timeout defaults %#v", kubernetes)
	}
}

func TestValidateRejectsNegativeDurations(t *testing.T) {
	tests := []struct {
		name   string
		field  string
		mutate func(*Config)
	}{
		{name: "provider", field: "provider.timeout", mutate: func(cfg *Config) { cfg.Provider.Timeout.Duration = -time.Second }},
		{name: "restore", field: "restore.timeout", mutate: func(cfg *Config) { cfg.Restore.Timeout.Duration = -time.Second }},
		{name: "probe", field: "probes[0].timeout", mutate: func(cfg *Config) { cfg.Probes[0].Timeout.Duration = -time.Second }},
		{name: "local startup", field: "target.startup_timeout", mutate: func(cfg *Config) { cfg.Target.StartupTimeout.Duration = -time.Second }},
		{name: "provider validation", field: "provider.wal_verify.timeout", mutate: func(cfg *Config) { cfg.Provider.WALVerify.Timeout.Duration = -time.Second }},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := Config{
				Provider: ProviderConfig{Type: model.ProviderWALG},
				Target:   TargetConfig{Type: model.RestoreTargetLocal},
				Probes:   []ProbeConfig{{Type: model.ProbeSQL, Query: "select 1"}},
			}
			cfg.Normalize()
			test.mutate(&cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), test.field+" must not be negative") {
				t.Fatalf("expected %s validation error, got %v", test.field, err)
			}
		})
	}
}

func TestValidateRejectsKubernetesPollIntervalBeyondWaitTimeout(t *testing.T) {
	cfg := Config{
		Target: TargetConfig{
			Type: model.RestoreTargetKubernetes,
			Kubernetes: KubernetesTargetConfig{
				CommandTimeout: Duration{Duration: time.Minute},
				WaitTimeout:    Duration{Duration: time.Minute},
				PollInterval:   Duration{Duration: 2 * time.Minute},
			},
		},
	}
	cfg.Normalize()
	err := cfg.ValidateTarget()
	if err == nil || !strings.Contains(err.Error(), "poll_interval must not exceed") {
		t.Fatalf("expected Kubernetes polling validation error, got %v", err)
	}
}

func TestValidateRejectsInvalidTargetNumericSettings(t *testing.T) {
	tests := []struct {
		name   string
		target TargetConfig
		want   string
	}{
		{
			name:   "negative postgres port",
			target: TargetConfig{Type: model.RestoreTargetLocal, PostgresPort: -1},
			want:   "target.postgres_port must be between 0 and 65535",
		},
		{
			name:   "postgres port overflow",
			target: TargetConfig{Type: model.RestoreTargetLocal, PostgresPort: 65536},
			want:   "target.postgres_port must be between 0 and 65535",
		},
		{
			name: "negative events tail",
			target: TargetConfig{Type: model.RestoreTargetKubernetes, Kubernetes: KubernetesTargetConfig{
				EventsTail: -1,
			}},
			want: "target.kubernetes.events_tail must not be negative",
		},
		{
			name: "negative postgres log tail",
			target: TargetConfig{Type: model.RestoreTargetKubernetes, Kubernetes: KubernetesTargetConfig{
				PostgresLogTail: -1,
			}},
			want: "target.kubernetes.postgres_log_tail must not be negative",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := Config{Provider: ProviderConfig{Type: model.ProviderWALG}, Target: test.target}
			cfg.Normalize()
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("expected %q, got %v", test.want, err)
			}
		})
	}
}

func TestLoadConfigRejectsReportInsideLocalWorkDir(t *testing.T) {
	_, err := Load(strings.NewReader(`
provider:
  type: wal-g
target:
  type: local
  work_dir: /var/tmp/pgdrill/main
report:
  path: /var/tmp/pgdrill/main/report.json
`), "yaml")
	if err == nil || !strings.Contains(err.Error(), "report.path must be outside local target.work_dir") {
		t.Fatalf("expected report/workdir boundary error, got %v", err)
	}
}

func TestLoadConfigRejectsReportInsideLocalWorkDirThroughSymlinkAlias(t *testing.T) {
	root := t.TempDir()
	realParent := filepath.Join(root, "real")
	if err := os.Mkdir(realParent, 0o700); err != nil {
		t.Fatalf("create real parent: %v", err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(realParent, alias); err != nil {
		t.Skipf("create report path alias: %v", err)
	}

	_, err := Load(strings.NewReader(`
provider:
  type: wal-g
target:
  type: local
  work_dir: `+filepath.Join(realParent, "restore")+`
report:
  path: `+filepath.Join(alias, "restore", "report.json")+`
`), "yaml")
	if err == nil || !strings.Contains(err.Error(), "report.path must be outside local target.work_dir") {
		t.Fatalf("expected canonical report/workdir boundary error, got %v", err)
	}
}

func TestLoadConfigRejectsAmbiguousRecoveryTimestamp(t *testing.T) {
	_, err := Load(strings.NewReader(`
provider:
  type: wal-g
target:
  type: local
recovery:
  target: timestamp
  value: "2026-07-20 01:02:03"
`), "yaml")

	if err == nil || !strings.Contains(err.Error(), "must be RFC3339 with timezone") {
		t.Fatalf("expected canonical timestamp error, got %v", err)
	}
}

func TestLoadConfigRejectsInclusiveForLatestRecovery(t *testing.T) {
	_, err := Load(strings.NewReader(`
provider:
  type: wal-g
target:
  type: local
recovery:
  target: latest
  inclusive: false
`), "yaml")

	if err == nil || !strings.Contains(err.Error(), "does not support inclusive") {
		t.Fatalf("expected inclusive validation error, got %v", err)
	}
}

func TestLoadProbePresetConfig(t *testing.T) {
	cfg, err := Load(strings.NewReader(`
provider:
  type: wal-g
target:
  type: local
probes:
  - preset: smoke
    name: quick
    timeout: 2s
    redact_values:
      - probe-secret
`), "yaml")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	if len(cfg.Probes) != 1 {
		t.Fatalf("unexpected probes %#v", cfg.Probes)
	}
	if cfg.Probes[0].Preset != "smoke" || cfg.Probes[0].Name != "quick" {
		t.Fatalf("unexpected probe preset %#v", cfg.Probes[0])
	}
	if cfg.Probes[0].Timeout.Duration != 2*time.Second {
		t.Fatalf("unexpected probe preset timeout %s", cfg.Probes[0].Timeout.Duration)
	}
	if got, want := cfg.Probes[0].RedactValues, []string{"probe-secret"}; len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("unexpected probe preset redactions %#v", got)
	}
}

func TestLoadKubernetesCNPGTargetConfig(t *testing.T) {
	cfg, err := Load(strings.NewReader(`
provider:
  type: wal-g
target:
  type: kubernetes
  labels:
    env: demo
  kubernetes:
    namespace: pgdrill-demo
    kubeconfig: /home/pgdrill/.kube/config
    context: demo
    kubectl_binary: /usr/local/bin/kubectl
    command_timeout: 2m
    wait_timeout: 20m
    poll_interval: 5s
    cleanup_pvc: true
    cleanup_on_fail: true
    capture_logs: true
    events_tail: 200
    postgres_log_tail: 5000
  cnpg:
    source_cluster: source-db
    verify_cluster_name: verify-source-db-manual
    backup_name: source-db-backup-20260707
    image_name: ghcr.io/cloudnative-pg/postgresql:16
    storage_size: 20Gi
    storage_class: fast
    cpu_request: 500m
    memory_request: 1Gi
    cpu_limit: "2"
    memory_limit: 4Gi
    node_label_key: node-role.kubernetes.io/database
    node_label_value: "true"
`), "yaml")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	if cfg.Target.Type != model.RestoreTargetKubernetes {
		t.Fatalf("unexpected target type %q", cfg.Target.Type)
	}
	if cfg.Target.Labels["env"] != "demo" {
		t.Fatalf("unexpected target labels %#v", cfg.Target.Labels)
	}
	if cfg.Target.Kubernetes.Namespace != "pgdrill-demo" || cfg.Target.Kubernetes.Context != "demo" {
		t.Fatalf("unexpected kubernetes config %#v", cfg.Target.Kubernetes)
	}
	if cfg.Target.Kubernetes.KubectlBinary != "/usr/local/bin/kubectl" {
		t.Fatalf("unexpected kubectl binary %q", cfg.Target.Kubernetes.KubectlBinary)
	}
	if cfg.Target.Kubernetes.CommandTimeout.Duration != 2*time.Minute {
		t.Fatalf("unexpected command timeout %s", cfg.Target.Kubernetes.CommandTimeout.Duration)
	}
	if cfg.Target.Kubernetes.WaitTimeout.Duration != 20*time.Minute {
		t.Fatalf("unexpected wait timeout %s", cfg.Target.Kubernetes.WaitTimeout.Duration)
	}
	if cfg.Target.Kubernetes.PollInterval.Duration != 5*time.Second {
		t.Fatalf("unexpected poll interval %s", cfg.Target.Kubernetes.PollInterval.Duration)
	}
	if !cfg.Target.Kubernetes.CleanupPVC || !cfg.Target.Kubernetes.CleanupOnFail || !cfg.Target.Kubernetes.CaptureLogs {
		t.Fatalf("unexpected kubernetes booleans %#v", cfg.Target.Kubernetes)
	}
	if cfg.Target.Kubernetes.EventsTail != 200 || cfg.Target.Kubernetes.PostgresLogTail != 5000 {
		t.Fatalf("unexpected log tail config %#v", cfg.Target.Kubernetes)
	}
	if cfg.Target.CNPG.SourceCluster != "source-db" || cfg.Target.CNPG.BackupName != "source-db-backup-20260707" {
		t.Fatalf("unexpected cnpg config %#v", cfg.Target.CNPG)
	}
	if cfg.Target.CNPG.RecoveryMethod != CNPGRecoveryBackupResource {
		t.Fatalf("unexpected CNPG recovery method %q", cfg.Target.CNPG.RecoveryMethod)
	}
	if cfg.Target.CNPG.VerifyClusterName != "verify-source-db-manual" {
		t.Fatalf("unexpected verify cluster name %q", cfg.Target.CNPG.VerifyClusterName)
	}
	if cfg.Target.CNPG.StorageSize != "20Gi" || cfg.Target.CNPG.StorageClass != "fast" {
		t.Fatalf("unexpected cnpg storage config %#v", cfg.Target.CNPG)
	}
	if cfg.Target.CNPG.CPURequest != "500m" || cfg.Target.CNPG.MemoryRequest != "1Gi" {
		t.Fatalf("unexpected cnpg requests %#v", cfg.Target.CNPG)
	}
	if cfg.Target.CNPG.CPULimit != "2" || cfg.Target.CNPG.MemoryLimit != "4Gi" {
		t.Fatalf("unexpected cnpg limits %#v", cfg.Target.CNPG)
	}
	if cfg.Target.CNPG.NodeLabelKey != "node-role.kubernetes.io/database" || cfg.Target.CNPG.NodeLabelValue != "true" {
		t.Fatalf("unexpected cnpg node selector %#v", cfg.Target.CNPG)
	}
}

func TestLoadKubernetesCNPGPluginRecoveryConfig(t *testing.T) {
	cfg, err := LoadTarget(strings.NewReader(`
target:
  type: kubernetes
  kubernetes:
    namespace: pgdrill-demo
  cnpg:
    source_cluster: source-db
    recovery_method: plugin
    backup_name: source-db-backup-20260707
    backup_id: 20260707T010203
    image_name: ghcr.io/cloudnative-pg/postgresql:18
    plugin:
      object_store: source-db-backups
      server_name: source-db
recovery:
  target: latest
`), "yaml")
	if err != nil {
		t.Fatalf("load plugin config: %v", err)
	}

	cnpg := cfg.Target.CNPG
	if cnpg.RecoveryMethod != CNPGRecoveryPlugin {
		t.Fatalf("recovery method = %q, want plugin", cnpg.RecoveryMethod)
	}
	if cnpg.BackupID != "20260707T010203" {
		t.Fatalf("backup id = %q", cnpg.BackupID)
	}
	if cnpg.Plugin.Name != DefaultCNPGPluginName {
		t.Fatalf("plugin name = %q", cnpg.Plugin.Name)
	}
	if cnpg.Plugin.RecoverySource != DefaultCNPGRecoverySource {
		t.Fatalf("recovery source = %q", cnpg.Plugin.RecoverySource)
	}
	if cnpg.Plugin.ObjectStore != "source-db-backups" || cnpg.Plugin.ServerName != "source-db" {
		t.Fatalf("plugin config = %#v", cnpg.Plugin)
	}
}

func TestLoadKubernetesCNPGRecoveryMethodValidation(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "unknown method",
			body: "recovery_method: future",
			want: "recovery_method",
		},
		{
			name: "backup id without name",
			body: "recovery_method: plugin\n    backup_id: 20260707T010203",
			want: "backup_id requires",
		},
		{
			name: "plugin fields in backup resource mode",
			body: "recovery_method: backup_resource\n    plugin:\n      object_store: backups",
			want: "valid only for plugin",
		},
		{
			name: "backup id in backup resource mode",
			body: "recovery_method: backup_resource\n    backup_name: backup\n    backup_id: 20260707T010203",
			want: "backup_id is valid only",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := LoadTarget(strings.NewReader(`
target:
  type: kubernetes
  kubernetes:
    namespace: pgdrill-demo
  cnpg:
    source_cluster: source-db
    `+test.body+`
recovery:
  target: latest
`), "yaml")
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("LoadTarget() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestLoadBarmanProviderVerifyBackupConfig(t *testing.T) {
	cfg, err := Load(strings.NewReader(`
provider:
  type: barman
  server: main
  barman_verify_backup:
    enabled: true
    timeout: 2m
    redact_values:
      - barman-secret
  barman_generate_manifest:
    enabled: true
    timeout: 90s
    redact_values:
      - barman-generate-secret
target:
  type: local
`), "yaml")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	if !cfg.Provider.BarmanVerify.Enabled {
		t.Fatal("expected barman_verify_backup to be enabled")
	}
	if cfg.Provider.BarmanVerify.Timeout.Duration != 2*time.Minute {
		t.Fatalf("unexpected barman_verify_backup timeout %s", cfg.Provider.BarmanVerify.Timeout.Duration)
	}
	if got, want := cfg.Provider.BarmanVerify.RedactValues, []string{"barman-secret"}; len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("unexpected barman_verify_backup redactions %#v", got)
	}
	if !cfg.Provider.BarmanManifest.Enabled {
		t.Fatal("expected barman_generate_manifest to be enabled")
	}
	if cfg.Provider.BarmanManifest.Timeout.Duration != 90*time.Second {
		t.Fatalf("unexpected barman_generate_manifest timeout %s", cfg.Provider.BarmanManifest.Timeout.Duration)
	}
	if got, want := cfg.Provider.BarmanManifest.RedactValues, []string{"barman-generate-secret"}; len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("unexpected barman_generate_manifest redactions %#v", got)
	}
}

func TestLoadBarmanLegacyRecoveryOnlyProfile(t *testing.T) {
	cfg, err := Load(strings.NewReader(`
provider:
  type: barman
  server: legacy-demo
  barman_profile: legacy_2_4_recovery_only
  barman_list_time_zone: UTC
target:
  type: local
`), "yaml")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Provider.BarmanProfile != "legacy_2_4_recovery_only" ||
		cfg.Provider.BarmanListTimeZone != "UTC" {
		t.Fatalf("unexpected barman legacy config %#v", cfg.Provider)
	}
}

func TestLoadPgBackRestProviderConfig(t *testing.T) {
	cfg, err := Load(strings.NewReader(`
provider:
  type: pgbackrest
  binary: /usr/bin/pgbackrest
  config_path: /etc/pgbackrest.conf
  stanza: main
  repo: "1"
  pgbackrest_check:
    enabled: true
    timeout: 2m
    no_archive_mode_check: true
    archive_timeout: 30s
    redact_values:
      - pgbackrest-secret
  pgbackrest_verify:
    enabled: true
    timeout: 3m
    output: text
    verbose: true
    redact_values:
      - pgbackrest-verify-secret
target:
  type: local
`), "yaml")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	if cfg.Provider.Type != model.ProviderPGBackRest {
		t.Fatalf("unexpected provider type %q", cfg.Provider.Type)
	}
	if cfg.Provider.Binary != "/usr/bin/pgbackrest" {
		t.Fatalf("unexpected binary %q", cfg.Provider.Binary)
	}
	if cfg.Provider.ConfigPath != "/etc/pgbackrest.conf" {
		t.Fatalf("unexpected config path %q", cfg.Provider.ConfigPath)
	}
	if cfg.Provider.Stanza != "main" {
		t.Fatalf("unexpected stanza %q", cfg.Provider.Stanza)
	}
	if cfg.Provider.Repo != "1" {
		t.Fatalf("unexpected repo %q", cfg.Provider.Repo)
	}
	if !cfg.Provider.PGBackRest.Enabled {
		t.Fatal("expected pgbackrest_check to be enabled")
	}
	if cfg.Provider.PGBackRest.Timeout.Duration != 2*time.Minute {
		t.Fatalf("unexpected pgbackrest_check timeout %s", cfg.Provider.PGBackRest.Timeout.Duration)
	}
	if cfg.Provider.PGBackRest.NoArchiveCheck || !cfg.Provider.PGBackRest.NoArchiveModeCheck {
		t.Fatalf("unexpected pgbackrest_check flags %#v", cfg.Provider.PGBackRest)
	}
	if cfg.Provider.PGBackRest.ArchiveTimeout.Duration != 30*time.Second {
		t.Fatalf("unexpected pgbackrest_check archive timeout %s", cfg.Provider.PGBackRest.ArchiveTimeout.Duration)
	}
	if got, want := cfg.Provider.PGBackRest.RedactValues, []string{"pgbackrest-secret"}; len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("unexpected pgbackrest_check redactions %#v", got)
	}
	if !cfg.Provider.PGBackRestVerify.Enabled {
		t.Fatal("expected pgbackrest_verify to be enabled")
	}
	if cfg.Provider.PGBackRestVerify.Timeout.Duration != 3*time.Minute {
		t.Fatalf("unexpected pgbackrest_verify timeout %s", cfg.Provider.PGBackRestVerify.Timeout.Duration)
	}
	if cfg.Provider.PGBackRestVerify.Output != "text" || !cfg.Provider.PGBackRestVerify.Verbose {
		t.Fatalf("unexpected pgbackrest_verify config %#v", cfg.Provider.PGBackRestVerify)
	}
	if got, want := cfg.Provider.PGBackRestVerify.RedactValues, []string{"pgbackrest-verify-secret"}; len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("unexpected pgbackrest_verify redactions %#v", got)
	}
}

func TestLoadRejectsIncompatiblePGBackRestArchiveCheckOptions(t *testing.T) {
	_, err := Load(strings.NewReader(`
provider:
  type: pgbackrest
  pgbackrest_check:
    enabled: true
    no_archive_check: true
    no_archive_mode_check: true
target:
  type: local
`), "yaml")
	if err == nil || !strings.Contains(err.Error(), "no_archive_mode_check requires archive checks to remain enabled") {
		t.Fatalf("expected incompatible pgBackRest check options to fail, got %v", err)
	}
}

func TestLoadPGProbackupProviderConfig(t *testing.T) {
	cfg, err := Load(strings.NewReader(`
provider:
  type: pg_probackup
  binary: /usr/bin/pg_probackup
  backup_dir: /srv/pg_probackup
  instance: main
  timeout: 30m
  pg_probackup_validate:
    enabled: true
    timeout: 2h
    wal: true
    skip_block_validation: true
    threads: 4
    redact_values:
      - pg-probackup-secret
target:
  type: local
`), "yaml")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	if cfg.Provider.Type != model.ProviderPGProbackup {
		t.Fatalf("unexpected provider type %q", cfg.Provider.Type)
	}
	if cfg.Provider.Binary != "/usr/bin/pg_probackup" || cfg.Provider.BackupDir != "/srv/pg_probackup" || cfg.Provider.Instance != "main" {
		t.Fatalf("unexpected pg_probackup provider config %#v", cfg.Provider)
	}
	if cfg.Provider.Timeout.Duration != 30*time.Minute {
		t.Fatalf("unexpected provider timeout %s", cfg.Provider.Timeout.Duration)
	}
	validate := cfg.Provider.PGProbackupValidate
	if !validate.Enabled || !validate.WAL || !validate.SkipBlockValidation || validate.Threads != 4 {
		t.Fatalf("unexpected pg_probackup validate config %#v", validate)
	}
	if validate.Timeout.Duration != 2*time.Hour {
		t.Fatalf("unexpected validate timeout %s", validate.Timeout.Duration)
	}
	if got, want := validate.RedactValues, []string{"pg-probackup-secret"}; len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("unexpected validate redactions %#v", got)
	}
}

func TestLoadPGProbackupRequiresBackupDir(t *testing.T) {
	_, err := Load(strings.NewReader(`
provider:
  type: pg_probackup
target:
  type: local
`), "yaml")
	if err == nil || !strings.Contains(err.Error(), "provider.backup_dir is required") {
		t.Fatalf("expected backup_dir validation error, got %v", err)
	}
}

func TestLoadPGProbackupRejectsNegativeValidateThreads(t *testing.T) {
	_, err := Load(strings.NewReader(`
provider:
  type: pg_probackup
  backup_dir: /srv/pg_probackup
  pg_probackup_validate:
    threads: -1
target:
  type: local
`), "yaml")
	if err == nil || !strings.Contains(err.Error(), "threads must not be negative") {
		t.Fatalf("expected validate threads error, got %v", err)
	}
}

func TestLoadPGProbackupRejectsFractionalRecoveryTimestamp(t *testing.T) {
	_, err := Load(strings.NewReader(`
provider:
  type: pg_probackup
  backup_dir: /srv/pg_probackup
target:
  type: local
recovery:
  target: timestamp
  value: "2026-07-20T01:02:03.000001Z"
`), "yaml")
	if err == nil || !strings.Contains(err.Error(), "whole-second precision") {
		t.Fatalf("expected pg_probackup timestamp precision error, got %v", err)
	}
}

func TestLoadPGProbackupExampleConfig(t *testing.T) {
	cfg, err := LoadFile(filepath.Join("..", "..", "examples", "pgprobackup.yaml"))
	if err != nil {
		t.Fatalf("load pg_probackup example config: %v", err)
	}
	if cfg.Provider.Type != model.ProviderPGProbackup || cfg.Target.Type != model.RestoreTargetLocal {
		t.Fatalf("unexpected example config %#v", cfg)
	}
}

func TestLoadWALGExampleConfig(t *testing.T) {
	cfg, err := LoadFile(filepath.Join("..", "..", "examples", "pgdrill.yaml"))
	if err != nil {
		t.Fatalf("load WAL-G example config: %v", err)
	}
	if cfg.Provider.Type != model.ProviderWALG || cfg.Provider.Timeout.Duration != 30*time.Minute {
		t.Fatalf("unexpected example provider config %#v", cfg.Provider)
	}
	if cfg.Restore.Timeout.Duration != 6*time.Hour {
		t.Fatalf("unexpected example restore timeout %s", cfg.Restore.Timeout.Duration)
	}
	if got := cfg.RecoveryPolicy(); got.MaximumRTO != "2h0m0s" || got.MaximumRPO != "" || got.MaximumBackupAge != "24h0m0s" || !got.RequireRecoveryTarget || !got.RequireCleanup {
		t.Fatalf("unexpected example recovery policy %#v", got)
	}
}

func TestLoadBarmanLegacyCatalogExampleConfig(t *testing.T) {
	cfg, err := LoadFile(filepath.Join("..", "..", "examples", "barman-legacy-2.4-catalog.yaml"))
	if err != nil {
		t.Fatalf("load Barman legacy catalog example config: %v", err)
	}
	if cfg.Provider.Type != model.ProviderBarman ||
		cfg.Provider.BarmanProfile != "legacy_2_4_recovery_only" ||
		cfg.Provider.BarmanListTimeZone != "UTC" ||
		cfg.Target.Type != model.RestoreTargetLocal {
		t.Fatalf("unexpected legacy Barman example config %#v", cfg)
	}
}

func TestLoadConfigRejectsUnknownFields(t *testing.T) {
	_, err := Load(strings.NewReader(`
provider:
  type: wal-g
target:
  type: local
surprise: true
`), "yaml")
	if err == nil || !strings.Contains(err.Error(), "field surprise not found") {
		t.Fatalf("expected unknown field error, got %v", err)
	}
}

func TestLoadConfigRequiresProvider(t *testing.T) {
	_, err := Load(strings.NewReader(`
target:
  type: local
`), "yaml")
	if err == nil || !strings.Contains(err.Error(), "provider.type is required") {
		t.Fatalf("expected provider validation error, got %v", err)
	}
}

func TestLoadTargetConfigAllowsMissingProvider(t *testing.T) {
	cfg, err := LoadTarget(strings.NewReader(`
target:
  type: kubernetes
  kubernetes:
    namespace: pgdrill-demo
  cnpg:
    source_cluster: source-db
    backup_name: source-db-backup
    image_name: ghcr.io/cloudnative-pg/postgresql:16
`), "yaml")
	if err != nil {
		t.Fatalf("load target config: %v", err)
	}
	if cfg.Provider.Type != "" {
		t.Fatalf("expected optional provider to remain empty, got %q", cfg.Provider.Type)
	}
	if cfg.Target.Type != model.RestoreTargetKubernetes {
		t.Fatalf("unexpected target type %q", cfg.Target.Type)
	}
	if cfg.Recovery.Target != model.RecoveryTargetLatest || cfg.Report.Format != "json" {
		t.Fatalf("expected normalized target defaults, got %#v", cfg)
	}
}

func TestLoadTargetConfigRejectsUnsupportedProviderWhenPresent(t *testing.T) {
	_, err := LoadTarget(strings.NewReader(`
provider:
  type: imaginary
target:
  type: kubernetes
`), "yaml")
	if err == nil || !strings.Contains(err.Error(), "unsupported provider.type") {
		t.Fatalf("expected provider validation error, got %v", err)
	}
}

func TestLoadCNPGTargetExampleConfig(t *testing.T) {
	cfg, err := LoadTargetFile(filepath.Join("..", "..", "examples", "cnpg-target-verify.yaml"))
	if err != nil {
		t.Fatalf("load CNPG target example config: %v", err)
	}
	if cfg.Provider.Type != "" {
		t.Fatalf("target example must not invent a provider, got %q", cfg.Provider.Type)
	}
	if cfg.Target.Type != model.RestoreTargetKubernetes || cfg.Target.CNPG.SourceCluster != "source-db" {
		t.Fatalf("unexpected CNPG target example %#v", cfg.Target)
	}
}

func TestLoadRejectsSubmicrosecondTimestamp(t *testing.T) {
	_, err := Load(strings.NewReader(`
provider:
  type: wal-g
target:
  type: local
recovery:
  target: timestamp
  value: 2026-07-20T01:02:03.1234560001Z
`), "yaml")
	if err == nil || !strings.Contains(err.Error(), "microsecond precision") {
		t.Fatalf("expected precision error, got %v", err)
	}
}
