package adapters

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/model"
)

func TestNewProviderBuildsPGProbackupAdapter(t *testing.T) {
	provider, err := NewProvider(config.ProviderConfig{
		Type:      model.ProviderPGProbackup,
		BackupDir: "/srv/pg_probackup",
		Instance:  "main",
	}, config.RestoreConfig{
		VerifyBackup: config.VerifyBackupConfig{Enabled: true, Profile: "strict"},
	})
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}
	if provider.Type() != model.ProviderPGProbackup {
		t.Fatalf("unexpected provider type %q", provider.Type())
	}
	plan, err := provider.PlanRestore(context.Background(), model.Backup{
		Provider:    model.ProviderPGProbackup,
		ProviderID:  "main/SBOL94",
		ClusterName: "main",
	}, model.RecoveryTarget{Type: model.RecoveryTargetLatest}, model.TargetSpec{
		Type:    model.RestoreTargetLocal,
		WorkDir: "/tmp/pgdrill/main",
	})
	if err != nil {
		t.Fatalf("plan restore: %v", err)
	}
	if len(plan.Steps) != 2 || plan.Steps[1].Name != "pg-verifybackup" {
		t.Fatalf("expected mapped pg_verifybackup step, got %#v", plan.Steps)
	}
}

func TestNewProviderKeepsRepositoryAndRestoreTimeoutsSeparate(t *testing.T) {
	provider, err := NewProvider(config.ProviderConfig{
		Type:    model.ProviderWALG,
		Timeout: config.Duration{Duration: 2 * time.Minute},
	}, config.RestoreConfig{
		Timeout: config.Duration{Duration: 6 * time.Hour},
	})
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}

	plan, err := provider.PlanRestore(context.Background(), model.Backup{
		ID:         "wal-g:base_1",
		Provider:   model.ProviderWALG,
		ProviderID: "base_1",
	}, model.RecoveryTarget{Type: model.RecoveryTargetLatest}, model.TargetSpec{
		Type:    model.RestoreTargetLocal,
		WorkDir: "/tmp/pgdrill/main",
	})
	if err != nil {
		t.Fatalf("plan restore: %v", err)
	}
	if len(plan.Steps) == 0 || plan.Steps[0].Command == nil || plan.Steps[0].Command.Timeout != "6h0m0s" {
		t.Fatalf("unexpected restore timeout in plan %#v", plan.Steps)
	}
}

func TestNewProviderRejectsInvalidSemanticConfig(t *testing.T) {
	tests := []struct {
		name     string
		provider config.ProviderConfig
		restore  config.RestoreConfig
		want     string
	}{
		{
			name: "wal-g wal-verify scope",
			provider: config.ProviderConfig{
				Type:      model.ProviderWALG,
				WALVerify: config.WALVerifyConfig{Enabled: true, Scope: "future"},
			},
			want: "unsupported wal-g wal-verify scope",
		},
		{
			name: "wal-g current-cluster selected backup input",
			provider: config.ProviderConfig{
				Type: model.ProviderWALG,
				WALVerify: config.WALVerifyConfig{
					Enabled:    true,
					Scope:      "current_cluster",
					BackupName: "base_1",
				},
			},
			want: "does not accept backup_name",
		},
		{
			name:     "barman server",
			provider: config.ProviderConfig{Type: model.ProviderBarman},
			want:     "provider.server is required",
		},
		{
			name: "barman profile",
			provider: config.ProviderConfig{
				Type:          model.ProviderBarman,
				Server:        "main",
				BarmanProfile: "future",
			},
			want: "unsupported barman profile",
		},
		{
			name: "barman legacy time zone",
			provider: config.ProviderConfig{
				Type:          model.ProviderBarman,
				Server:        "main",
				BarmanProfile: "legacy_2_4_recovery_only",
			},
			want: "time zone is required",
		},
		{
			name: "barman legacy manifest",
			provider: config.ProviderConfig{
				Type:               model.ProviderBarman,
				Server:             "main",
				BarmanProfile:      "legacy_2_4_recovery_only",
				BarmanListTimeZone: "UTC",
				BarmanManifest:     config.BarmanManifestConfig{Enabled: true},
			},
			want: "barman_generate_manifest is not supported",
		},
		{
			name: "barman legacy pg verifybackup",
			provider: config.ProviderConfig{
				Type:               model.ProviderBarman,
				Server:             "main",
				BarmanProfile:      "legacy_2_4_recovery_only",
				BarmanListTimeZone: "UTC",
			},
			restore: config.RestoreConfig{VerifyBackup: config.VerifyBackupConfig{Enabled: true}},
			want:    "restore.verify_backup is not supported",
		},
		{
			name: "pgbackrest verify output",
			provider: config.ProviderConfig{
				Type:             model.ProviderPGBackRest,
				PGBackRestVerify: config.PGBackRestVerifyConfig{Output: "json"},
			},
			want: "unsupported provider.pgbackrest_verify.output",
		},
		{
			name: "pgbackrest archive checks",
			provider: config.ProviderConfig{
				Type: model.ProviderPGBackRest,
				PGBackRest: config.PGBackRestConfig{
					NoArchiveCheck:     true,
					NoArchiveModeCheck: true,
				},
			},
			want: "no_archive_mode_check requires archive checks to remain enabled",
		},
		{
			name:     "pgprobackup directory",
			provider: config.ProviderConfig{Type: model.ProviderPGProbackup},
			want:     "provider.backup_dir is required",
		},
		{
			name: "pgprobackup threads",
			provider: config.ProviderConfig{
				Type:                model.ProviderPGProbackup,
				BackupDir:           "/backups",
				PGProbackupValidate: config.PGProbackupValidateConfig{Threads: -1},
			},
			want: "threads must not be negative",
		},
		{
			name:     "verify backup profile",
			provider: config.ProviderConfig{Type: model.ProviderWALG},
			restore: config.RestoreConfig{VerifyBackup: config.VerifyBackupConfig{
				Profile: "future",
			}},
			want: "unsupported pg_verifybackup profile",
		},
		{
			name:     "verify backup format",
			provider: config.ProviderConfig{Type: model.ProviderWALG},
			restore: config.RestoreConfig{VerifyBackup: config.VerifyBackupConfig{
				Format: "json",
			}},
			want: "unsupported pg_verifybackup format",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewProvider(tt.provider, tt.restore)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected error containing %q, got %v", tt.want, err)
			}
		})
	}
}

func TestProvidersRejectSubmicrosecondTarget(t *testing.T) {
	for _, kind := range []model.ProviderType{model.ProviderBarman, model.ProviderPGBackRest, model.ProviderPGProbackup, model.ProviderWALG} {
		t.Run(string(kind), func(t *testing.T) {
			provider, err := NewProvider(config.ProviderConfig{Type: kind, Server: "main", Stanza: "main", Instance: "main", BackupDir: "/backup"})
			if err != nil {
				t.Fatal(err)
			}
			backup := model.Backup{Provider: kind, ProviderID: "main/SBOL94", ClusterName: "main"}
			target := model.RecoveryTarget{Type: model.RecoveryTargetTimestamp, Value: "2026-07-20T00:00:00.0000000001Z"}
			if _, err := provider.ValidateCatalog(t.Context(), model.BackupCatalog{}, backup, target); err == nil || !strings.Contains(err.Error(), "microsecond precision") {
				t.Fatalf("ValidateCatalog: %v", err)
			}
			if _, err := provider.PlanRestore(t.Context(), backup, target, model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: "/work"}); err == nil || !strings.Contains(err.Error(), "microsecond precision") {
				t.Fatalf("PlanRestore: %v", err)
			}
		})
	}
}
