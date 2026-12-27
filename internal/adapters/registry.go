package adapters

import (
	"fmt"
	"strings"

	"github.com/r314tive/pgdrill/internal/adapters/barman"
	"github.com/r314tive/pgdrill/internal/adapters/pgbackrest"
	"github.com/r314tive/pgdrill/internal/adapters/pgprobackup"
	"github.com/r314tive/pgdrill/internal/adapters/walg"
	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/core"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/restorechecks/pgverifybackup"
)

func NewProvider(cfg config.ProviderConfig, restoreCfgs ...config.RestoreConfig) (core.BackupProvider, error) {
	return NewProviderWithRunner(cfg, nil, restoreCfgs...)
}

func NewProviderWithRunner(cfg config.ProviderConfig, runner command.Runner, restoreCfgs ...config.RestoreConfig) (core.BackupProvider, error) {
	if err := ValidateConfig(cfg, restoreCfgs...); err != nil {
		return nil, err
	}
	restoreCfg := firstRestoreConfig(restoreCfgs)
	verifyBackup := verifyBackupConfig(restoreCfg.VerifyBackup, cfg.RedactValues)

	switch cfg.Type {
	case model.ProviderWALG:
		return walg.New(walg.Config{
			ArchiveContentDigest: cfg.ArchiveContentDigest,
			Binary:               cfg.Binary,
			Env:                  cfg.Env,
			WorkDir:              cfg.WorkDir,
			Timeout:              cfg.Timeout.Duration,
			RestoreTimeout:       restoreCfg.Timeout.Duration,
			RedactValues:         cfg.RedactValues,
			WALVerify:            walVerifyConfig(cfg.WALVerify),
			VerifyBackup:         verifyBackup,
		}, runner), nil
	case model.ProviderBarman:
		return barman.New(barman.Config{
			Binary:         cfg.Binary,
			ConfigPath:     cfg.ConfigPath,
			Server:         cfg.Server,
			Profile:        barman.Profile(cfg.BarmanProfile),
			ListTimeZone:   cfg.BarmanListTimeZone,
			Env:            cfg.Env,
			WorkDir:        cfg.WorkDir,
			Timeout:        cfg.Timeout.Duration,
			RestoreTimeout: restoreCfg.Timeout.Duration,
			RedactValues:   cfg.RedactValues,
			Manifest:       barmanManifestConfig(cfg.BarmanManifest),
			BarmanVerify:   barmanVerifyConfig(cfg.BarmanVerify),
			VerifyBackup:   verifyBackup,
		}, runner), nil
	case model.ProviderPGBackRest:
		return pgbackrest.New(pgbackrest.Config{
			Binary:         cfg.Binary,
			ConfigPath:     cfg.ConfigPath,
			Stanza:         cfg.Stanza,
			Repo:           cfg.Repo,
			Env:            cfg.Env,
			WorkDir:        cfg.WorkDir,
			Timeout:        cfg.Timeout.Duration,
			RestoreTimeout: restoreCfg.Timeout.Duration,
			RedactValues:   cfg.RedactValues,
			Check:          pgBackRestCheckConfig(cfg.PGBackRest),
			Verify:         pgBackRestVerifyConfig(cfg.PGBackRestVerify),
			VerifyBackup:   verifyBackup,
		}, runner), nil
	case model.ProviderPGProbackup:
		return pgprobackup.New(pgprobackup.Config{
			Binary:         cfg.Binary,
			BackupDir:      cfg.BackupDir,
			Instance:       cfg.Instance,
			Env:            cfg.Env,
			WorkDir:        cfg.WorkDir,
			Timeout:        cfg.Timeout.Duration,
			RestoreTimeout: restoreCfg.Timeout.Duration,
			RedactValues:   cfg.RedactValues,
			Validate:       pgProbackupValidateConfig(cfg.PGProbackupValidate),
			VerifyBackup:   verifyBackup,
		}, runner), nil
	default:
		return nil, fmt.Errorf("provider %q is not implemented", cfg.Type)
	}
}

func ValidateConfig(cfg config.ProviderConfig, restoreCfgs ...config.RestoreConfig) error {
	restoreCfg := firstRestoreConfig(restoreCfgs)
	switch cfg.Type {
	case model.ProviderWALG:
		if err := walVerifyConfig(cfg.WALVerify).Validate(); err != nil {
			return fmt.Errorf("provider.wal_verify: %w", err)
		}
	case model.ProviderBarman:
		if strings.TrimSpace(cfg.Server) == "" {
			return fmt.Errorf("provider.server is required for barman")
		}
		profile := barman.Profile(cfg.BarmanProfile).Normalized()
		if err := profile.Validate(cfg.BarmanListTimeZone); err != nil {
			return fmt.Errorf("provider barman profile: %w", err)
		}
		if profile == barman.ProfileLegacy24RecoveryOnly {
			if cfg.BarmanManifest.Enabled {
				return fmt.Errorf("provider.barman_generate_manifest is not supported by barman profile %q", profile)
			}
			if cfg.BarmanVerify.Enabled {
				return fmt.Errorf("provider.barman_verify_backup is not supported by barman profile %q", profile)
			}
			if restoreCfg.VerifyBackup.Enabled {
				return fmt.Errorf("restore.verify_backup is not supported by barman profile %q", profile)
			}
		}
	case model.ProviderPGBackRest:
		if cfg.PGBackRest.NoArchiveCheck && cfg.PGBackRest.NoArchiveModeCheck {
			return fmt.Errorf("provider.pgbackrest_check.no_archive_mode_check requires archive checks to remain enabled")
		}
		output := strings.TrimSpace(cfg.PGBackRestVerify.Output)
		switch output {
		case "", "none", "text":
		default:
			return fmt.Errorf("unsupported provider.pgbackrest_verify.output %q", output)
		}
	case model.ProviderPGProbackup:
		if strings.TrimSpace(cfg.BackupDir) == "" {
			return fmt.Errorf("provider.backup_dir is required for pg_probackup")
		}
		if cfg.PGProbackupValidate.Threads < 0 {
			return fmt.Errorf("provider.pg_probackup_validate.threads must not be negative")
		}
	default:
		return fmt.Errorf("provider %q is not implemented", cfg.Type)
	}

	if err := verifyBackupConfig(restoreCfg.VerifyBackup, cfg.RedactValues).Validate(); err != nil {
		return fmt.Errorf("restore.verify_backup: %w", err)
	}
	return nil
}

func firstRestoreConfig(cfgs []config.RestoreConfig) config.RestoreConfig {
	if len(cfgs) == 0 {
		return config.RestoreConfig{}
	}
	return cfgs[0]
}

func pgProbackupValidateConfig(cfg config.PGProbackupValidateConfig) pgprobackup.ValidateConfig {
	return pgprobackup.ValidateConfig{
		Enabled:             cfg.Enabled,
		Timeout:             cfg.Timeout.Duration,
		WAL:                 cfg.WAL,
		SkipBlockValidation: cfg.SkipBlockValidation,
		Threads:             cfg.Threads,
		RedactValues:        append([]string{}, cfg.RedactValues...),
	}
}

func walVerifyConfig(cfg config.WALVerifyConfig) walg.WALVerifyConfig {
	return walg.WALVerifyConfig{
		Enabled:      cfg.Enabled,
		Scope:        walg.WALVerifyScope(cfg.Scope),
		Checks:       append([]string{}, cfg.Checks...),
		BackupName:   cfg.BackupName,
		LSN:          cfg.LSN,
		Timeline:     cfg.Timeline,
		Timeout:      cfg.Timeout.Duration,
		RedactValues: append([]string{}, cfg.RedactValues...),
	}
}

func barmanVerifyConfig(cfg config.BarmanVerifyConfig) barman.BarmanVerifyConfig {
	return barman.BarmanVerifyConfig{
		Enabled:      cfg.Enabled,
		Timeout:      cfg.Timeout.Duration,
		RedactValues: append([]string{}, cfg.RedactValues...),
	}
}

func barmanManifestConfig(cfg config.BarmanManifestConfig) barman.ManifestConfig {
	return barman.ManifestConfig{
		Enabled:      cfg.Enabled,
		Timeout:      cfg.Timeout.Duration,
		RedactValues: append([]string{}, cfg.RedactValues...),
	}
}

func pgBackRestCheckConfig(cfg config.PGBackRestConfig) pgbackrest.CheckConfig {
	return pgbackrest.CheckConfig{
		Enabled:            cfg.Enabled,
		Timeout:            cfg.Timeout.Duration,
		NoArchiveCheck:     cfg.NoArchiveCheck,
		NoArchiveModeCheck: cfg.NoArchiveModeCheck,
		ArchiveTimeout:     cfg.ArchiveTimeout.Duration,
		RedactValues:       append([]string{}, cfg.RedactValues...),
	}
}

func pgBackRestVerifyConfig(cfg config.PGBackRestVerifyConfig) pgbackrest.VerifyConfig {
	return pgbackrest.VerifyConfig{
		Enabled:      cfg.Enabled,
		Timeout:      cfg.Timeout.Duration,
		Output:       cfg.Output,
		Verbose:      cfg.Verbose,
		RedactValues: append([]string{}, cfg.RedactValues...),
	}
}

func verifyBackupConfig(cfg config.VerifyBackupConfig, providerRedactions []string) pgverifybackup.Config {
	return pgverifybackup.Config{
		Enabled:       cfg.Enabled,
		Profile:       cfg.Profile,
		Binary:        cfg.Binary,
		Timeout:       cfg.Timeout.Duration,
		Format:        cfg.Format,
		ManifestPath:  cfg.ManifestPath,
		WALDirectory:  cfg.WALDirectory,
		NoParseWAL:    cfg.NoParseWAL,
		SkipChecksums: cfg.SkipChecksums,
		ExitOnError:   cfg.ExitOnError,
		Quiet:         cfg.Quiet,
		Ignore:        append([]string{}, cfg.Ignore...),
		RedactValues:  append(append([]string{}, providerRedactions...), cfg.RedactValues...),
	}
}
