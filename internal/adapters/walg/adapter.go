package walg

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/r314tive/pgdrill/internal/adapterutil"
	"github.com/r314tive/pgdrill/internal/archivetree"
	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/evidence/catalog"
	"github.com/r314tive/pgdrill/internal/jsonutil"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/restorechecks/pgverifybackup"
)

const (
	defaultBinary      = "wal-g"
	maxWALVerifyChecks = model.MaxChecksPerReport - 1
)

type Config struct {
	ArchiveContentDigest string
	Binary               string
	Env                  map[string]string
	WorkDir              string
	Timeout              time.Duration
	RestoreTimeout       time.Duration
	RedactValues         []string
	WALVerify            WALVerifyConfig
	VerifyBackup         pgverifybackup.Config
}

type WALVerifyConfig struct {
	Enabled      bool
	Scope        WALVerifyScope
	Checks       []string
	BackupName   string
	LSN          string
	Timeline     string
	Timeout      time.Duration
	RedactValues []string
}

func (c WALVerifyConfig) Validate() error {
	scope := c.Scope.Normalized()
	if err := scope.Validate(); err != nil {
		return err
	}
	if scope == WALVerifyScopeCurrentCluster &&
		(strings.TrimSpace(c.BackupName) != "" || strings.TrimSpace(c.LSN) != "" || strings.TrimSpace(c.Timeline) != "") {
		return fmt.Errorf("wal-g wal-verify scope %q does not accept backup_name, lsn, or timeline", scope)
	}
	return nil
}

type Adapter struct {
	cfg    Config
	runner command.Runner
}

func New(cfg Config, runner command.Runner) *Adapter {
	if runner == nil {
		runner = command.NewRunner(command.Options{DefaultTimeout: cfg.Timeout})
	}
	return &Adapter{
		cfg:    cfg,
		runner: runner,
	}
}

func (a *Adapter) Type() model.ProviderType {
	return model.ProviderWALG
}

func (a *Adapter) DiscoverBackups(ctx context.Context) (model.BackupCatalog, error) {
	if expected := a.cfg.ArchiveContentDigest; expected != "" {
		root, err := catalog.ContentRoot(a.cfg.Env)
		if err != nil {
			return model.BackupCatalog{}, err
		}
		if err := archivetree.VerifyReadOnly(ctx, filepath.Clean(root), expected); err != nil {
			return model.BackupCatalog{}, fmt.Errorf("verify WAL-G archive content: %w", err)
		}
	}
	result, err := a.runner.Run(ctx, command.Invocation{
		Path:         a.binary(),
		Args:         []string{"backup-list", "--detail", "--json"},
		Env:          a.cfg.Env,
		WorkDir:      a.cfg.WorkDir,
		Timeout:      a.cfg.Timeout,
		RedactValues: a.cfg.RedactValues,
	})

	record := adapterutil.CommandEvidence(model.ProviderWALG, "backup-list", result.Evidence)
	if a.cfg.ArchiveContentDigest != "" {
		record.Attributes[catalog.ContentDigestAttribute] = a.cfg.ArchiveContentDigest
	}
	catalog := model.BackupCatalog{
		Provider: model.ProviderWALG,
		Evidence: []model.EvidenceRecord{record},
	}
	if err != nil {
		return catalog, fmt.Errorf("run wal-g backup-list: %w", err)
	}
	if !result.Evidence.ExitStatus.Success {
		return catalog, fmt.Errorf("wal-g backup-list failed: %s", result.Evidence.ExitStatus.Summary())
	}

	backups, err := ParseBackupList(result.Raw.Stdout)
	if err != nil {
		return catalog, result.RedactError(err)
	}
	backups, err = adapterutil.RedactBackups(backups, result)
	if err != nil {
		return catalog, fmt.Errorf("redact wal-g backup catalog: %w", err)
	}
	catalog.Backups = backups
	return catalog, nil
}

func (a *Adapter) ValidateCatalog(ctx context.Context, _ model.BackupCatalog, backup model.Backup, target model.RecoveryTarget) (model.CheckReport, error) {
	if err := target.ValidatePrecision(); err != nil {
		return model.CheckReport{}, err
	}
	if !a.cfg.WALVerify.Enabled {
		return model.CheckReport{
			Checks: []model.Check{{
				Name:    "wal-g-catalog-validation",
				Status:  model.CheckStatusSkipped,
				Message: "WAL-G wal-verify is not enabled; required selected-backup validation was not run.",
			}},
		}, nil
	}
	if backup.Provider != "" && backup.Provider != model.ProviderWALG {
		return model.CheckReport{}, fmt.Errorf("wal-g cannot validate backup from provider %q", backup.Provider)
	}

	args, err := a.walVerifyArgs(backup)
	if err != nil {
		return model.CheckReport{}, err
	}
	result, runErr := a.runner.Run(ctx, command.Invocation{
		Path:         a.binary(),
		Args:         args,
		Env:          a.cfg.Env,
		WorkDir:      a.cfg.WorkDir,
		Timeout:      a.walVerifyTimeout(),
		RedactValues: append(append([]string{}, a.cfg.RedactValues...), a.cfg.WALVerify.RedactValues...),
	})
	evidence := adapterutil.CommandEvidence(model.ProviderWALG, "wal-verify", result.Evidence)
	if result.Raw.StdoutTruncated {
		return model.CheckReport{Evidence: []model.EvidenceRecord{evidence}}, fmt.Errorf("wal-g wal-verify JSON output was truncated")
	}
	checks := walVerifyChecks(result.Raw.Stdout, a.walVerifyChecks(), evidence.ID, result.Evidence.ExitStatus, runErr)
	scope := a.cfg.WALVerify.Scope.Normalized()
	evidence.Attributes["scope"] = string(scope)
	if scope == WALVerifyScopeSelectedBackup {
		evidence.Attributes["backup_provider_id"] = result.RedactString(backup.ProviderID)
	}
	annotateWALVerifyChecks(checks, scope, backup.ProviderID)
	checks, err = adapterutil.RedactChecks(
		checks,
		result,
	)
	if err != nil {
		return model.CheckReport{
			Evidence: []model.EvidenceRecord{evidence},
		}, fmt.Errorf("redact wal-g wal-verify checks: %w", result.RedactError(err))
	}
	return model.CheckReport{
		Checks:   checks,
		Evidence: []model.EvidenceRecord{evidence},
	}, nil
}

func (a *Adapter) walVerifyArgs(backup model.Backup) ([]string, error) {
	if err := a.cfg.WALVerify.Validate(); err != nil {
		return nil, err
	}
	checks := a.walVerifyChecks()
	if len(checks) > maxWALVerifyChecks {
		return nil, fmt.Errorf(
			"wal-g wal_verify checks exceed maximum count %d",
			maxWALVerifyChecks,
		)
	}
	for _, check := range checks {
		if err := validateWALVerifyCheckName(check); err != nil {
			return nil, err
		}
	}
	args := []string{"wal-verify", "--json"}
	if a.cfg.WALVerify.Scope.Normalized() == WALVerifyScopeCurrentCluster {
		return append(args, checks...), nil
	}

	// The catalog selection is the only subject of both wal-verify and
	// backup-fetch. An explicit name can pin that selection, never replace it.
	if strings.TrimSpace(backup.ProviderID) == "" {
		return nil, fmt.Errorf("wal-g wal_verify selected_backup requires selected backup provider_id")
	}
	if name := a.cfg.WALVerify.BackupName; name != "" && name != backup.ProviderID {
		return nil, fmt.Errorf("provider.wal_verify.backup_name does not match the selected WAL-G backup")
	}
	args = append(args, "--backup-name", backup.ProviderID)
	configuredTarget := a.cfg.WALVerify.Timeline != "" || a.cfg.WALVerify.LSN != ""
	timeline := adapterutil.FirstNonEmpty(a.cfg.WALVerify.Timeline, backup.WALRange.Timeline)
	lsn := adapterutil.FirstNonEmpty(a.cfg.WALVerify.LSN, backup.WALRange.EndLSN)
	if timeline != "" && lsn != "" {
		if err := catalog.ValidateWALBoundary(timeline, lsn); err != nil {
			return nil, err
		}
		args = append(args, "--timeline", timeline, "--lsn", lsn)
	} else if configuredTarget {
		return nil, fmt.Errorf(
			"wal-g wal_verify timeline and lsn must both be available from configuration or selected backup metadata",
		)
	}
	args = append(args, checks...)
	return args, nil
}

func annotateWALVerifyChecks(checks []model.Check, scope WALVerifyScope, backupProviderID string) {
	for index := range checks {
		if checks[index].Attributes == nil {
			checks[index].Attributes = make(map[string]string)
		}
		checks[index].Attributes["scope"] = string(scope)
		if scope == WALVerifyScopeSelectedBackup && backupProviderID != "" {
			checks[index].Attributes["backup_provider_id"] = backupProviderID
		}
	}
}

func (a *Adapter) walVerifyChecks() []string {
	checks := make([]string, 0, len(a.cfg.WALVerify.Checks))
	seen := make(map[string]struct{}, len(a.cfg.WALVerify.Checks))
	for _, check := range a.cfg.WALVerify.Checks {
		check = strings.ToLower(strings.TrimSpace(check))
		if check != "" {
			if _, duplicate := seen[check]; duplicate {
				continue
			}
			seen[check] = struct{}{}
			checks = append(checks, check)
		}
	}
	if len(checks) == 0 {
		return []string{"integrity"}
	}
	return checks
}

func (a *Adapter) walVerifyTimeout() time.Duration {
	if a.cfg.WALVerify.Timeout > 0 {
		return a.cfg.WALVerify.Timeout
	}
	return a.cfg.Timeout
}

func walVerifyChecks(data []byte, requested []string, evidenceID string, exitStatus model.ExitStatus, runErr error) []model.Check {
	if len(data) == 0 {
		return []model.Check{walVerifyCommandCheck(model.CheckStatusFailed, evidenceID, "wal-g wal-verify did not produce JSON output", exitStatus, runErr)}
	}

	var output map[string]catalog.WALVerifyResult
	if err := jsonutil.DecodeOne(data, &output); err != nil {
		return []model.Check{{
			Name:        "wal-g-wal-verify",
			Status:      model.CheckStatusFailed,
			Message:     "parse wal-g wal-verify JSON output: " + err.Error(),
			EvidenceIDs: []string{evidenceID},
			Attributes: map[string]string{
				"operation": "wal-verify",
			},
		}}
	}
	if len(output) == 0 {
		return []model.Check{walVerifyCommandCheck(model.CheckStatusFailed, evidenceID, "wal-g wal-verify JSON output contained no checks", exitStatus, runErr)}
	}
	if len(output) > maxWALVerifyChecks || len(requested) > maxWALVerifyChecks {
		return []model.Check{walVerifyCommandCheck(
			model.CheckStatusFailed,
			evidenceID,
			fmt.Sprintf(
				"wal-g wal-verify checks exceed maximum count %d",
				maxWALVerifyChecks,
			),
			exitStatus,
			runErr,
		)}
	}

	keys := make([]string, 0, min(maxWALVerifyChecks, len(requested)+len(output)))
	seen := make(map[string]bool, len(requested)+len(output))
	for _, key := range requested {
		if seen[key] {
			continue
		}
		if err := validateWALVerifyCheckName(key); err != nil {
			return []model.Check{walVerifyCommandCheck(
				model.CheckStatusFailed,
				evidenceID,
				"wal-g wal-verify requested check name is invalid",
				exitStatus,
				runErr,
			)}
		}
		seen[key] = true
		keys = append(keys, key)
	}
	for key := range output {
		if err := validateWALVerifyCheckName(key); err != nil {
			return []model.Check{walVerifyCommandCheck(
				model.CheckStatusFailed,
				evidenceID,
				"wal-g wal-verify output contains an invalid check name",
				exitStatus,
				runErr,
			)}
		}
		if !seen[key] {
			if len(keys) == maxWALVerifyChecks {
				return []model.Check{walVerifyCommandCheck(
					model.CheckStatusFailed,
					evidenceID,
					fmt.Sprintf(
						"wal-g wal-verify checks exceed maximum count %d",
						maxWALVerifyChecks,
					),
					exitStatus,
					runErr,
				)}
			}
			keys = append(keys, key)
			seen[key] = true
		}
	}
	if len(keys) > len(requested) {
		sort.Strings(keys[len(requested):])
	}

	checks := make([]model.Check, 0, len(keys)+1)
	for _, key := range keys {
		value, ok := output[key]
		if !ok {
			checks = append(checks, model.Check{
				Name:        "wal-g-wal-verify-" + key,
				Status:      model.CheckStatusFailed,
				Message:     "wal-g wal-verify output did not include requested check " + key,
				EvidenceIDs: []string{evidenceID},
				Attributes: map[string]string{
					"operation": "wal-verify",
					"check":     key,
				},
			})
			continue
		}
		checks = append(checks, walVerifyStatusCheck(key, value, evidenceID))
	}
	if runErr != nil || !exitStatus.Success {
		checks = append(checks, walVerifyCommandCheck(model.CheckStatusFailed, evidenceID, "wal-g wal-verify command failed", exitStatus, runErr))
	}
	return checks
}

func validateWALVerifyCheckName(name string) error {
	if strings.HasPrefix(name, "-") {
		return fmt.Errorf("invalid wal-g wal_verify check name")
	}
	if err := model.ValidateIdentity(
		"wal-g wal_verify check name",
		"wal-g-wal-verify-"+name,
	); err != nil {
		return fmt.Errorf("invalid wal-g wal_verify check name: %w", err)
	}
	return nil
}

func walVerifyStatusCheck(name string, native catalog.WALVerifyResult, evidenceID string) model.Check {
	status := native.Normalized()
	check := model.Check{
		Name:        "wal-g-wal-verify-" + name,
		Status:      native.Verdict(),
		EvidenceIDs: []string{evidenceID},
		Attributes: map[string]string{
			"operation":         "wal-verify",
			"check":             name,
			"wal_verify_status": status,
		},
	}
	switch status {
	case "OK":
		return check
	case "WARNING":
		check.Message = "wal-g wal-verify " + name + " reported WARNING"
	case "FAILURE", "FAILED":
		check.Message = "wal-g wal-verify " + name + " reported " + status
	default:
		check.Message = "wal-g wal-verify " + name + " reported unknown status " + status
	}
	return check
}

func walVerifyCommandCheck(status model.CheckStatus, evidenceID string, message string, exitStatus model.ExitStatus, runErr error) model.Check {
	if runErr != nil {
		message += ": " + runErr.Error()
	} else if !exitStatus.Success {
		message += ": " + exitStatus.Summary()
	}
	return model.Check{
		Name:        "wal-g-wal-verify-command",
		Status:      status,
		Message:     message,
		EvidenceIDs: []string{evidenceID},
		Attributes: map[string]string{
			"operation": "wal-verify",
		},
	}
}

func (a *Adapter) PlanRestore(_ context.Context, backup model.Backup, target model.RecoveryTarget, spec model.TargetSpec) (model.RestorePlan, error) {
	target = target.Normalized()
	if backup.Provider != "" && backup.Provider != model.ProviderWALG {
		return model.RestorePlan{}, fmt.Errorf("wal-g cannot restore backup from provider %q", backup.Provider)
	}
	if backup.ProviderID == "" {
		return model.RestorePlan{}, fmt.Errorf("wal-g backup provider_id is required")
	}
	if spec.Type != model.RestoreTargetLocal {
		return model.RestorePlan{}, fmt.Errorf("wal-g restore planning currently supports only local targets")
	}
	if spec.WorkDir == "" {
		return model.RestorePlan{}, fmt.Errorf("target work_dir is required")
	}

	dataDir := filepath.Join(spec.WorkDir, "data")
	recoveryConfig, err := a.recoveryConfig(target)
	if err != nil {
		return model.RestorePlan{}, err
	}
	steps := []model.RestoreStep{
		{
			Name:        "wal-g-backup-fetch",
			Description: "Fetch the selected WAL-G base backup into the local target data directory.",
			Command: &model.CommandSpec{
				Tool:       model.ToolWALG,
				Path:       a.binary(),
				Args:       []string{"backup-fetch", dataDir, backup.ProviderID},
				Env:        adapterutil.CloneStringMap(a.cfg.Env),
				WorkDir:    a.cfg.WorkDir,
				Timeout:    adapterutil.DurationString(a.restoreTimeout()),
				Redactions: append([]string{}, a.cfg.RedactValues...),
			},
			Inputs: map[string]string{
				"backup_id":          backup.ID,
				"provider_backup_id": backup.ProviderID,
			},
			Outputs: map[string]string{
				"data_directory": dataDir,
			},
		},
	}
	verifyStep, err := a.cfg.VerifyBackup.Step(dataDir)
	if err != nil {
		return model.RestorePlan{}, err
	}
	if verifyStep != nil {
		steps = append(steps, *verifyStep)
	}
	steps = append(steps, model.RestoreStep{
		Name:        "wal-g-recovery-config",
		Description: "Configure PostgreSQL archive recovery using WAL-G wal-fetch.",
		Files: []model.FileSpec{
			{
				Path:    filepath.Join(dataDir, "postgresql.auto.conf"),
				Content: "\n" + recoveryConfig,
				Mode:    "0600",
				Append:  true,
			},
			{
				Path:    filepath.Join(dataDir, "recovery.signal"),
				Content: "",
				Mode:    "0600",
			},
		},
		Inputs: map[string]string{
			"recovery_target": string(target.Type),
		},
		Outputs: map[string]string{
			"postgresql_auto_conf": filepath.Join(dataDir, "postgresql.auto.conf"),
			"recovery_signal":      filepath.Join(dataDir, "recovery.signal"),
		},
	})

	plan := model.RestorePlan{
		Provider:       model.ProviderWALG,
		BackupID:       backup.ID,
		Target:         spec,
		RecoveryTarget: target,
		Runtime: model.RuntimeConfig{
			DataDirectory: dataDir,
			Environment:   adapterutil.CloneStringMap(a.cfg.Env),
		},
		Steps:    steps,
		Evidence: []model.EvidenceRecord{adapterutil.PlanEvidence(model.ProviderWALG, "restore-plan")},
	}
	return plan, nil
}

func (a *Adapter) binary() string {
	if a.cfg.Binary != "" {
		return a.cfg.Binary
	}
	return defaultBinary
}

func (a *Adapter) restoreTimeout() time.Duration {
	if a.cfg.RestoreTimeout > 0 {
		return a.cfg.RestoreTimeout
	}
	return a.cfg.Timeout
}

func (a *Adapter) recoveryConfig(target model.RecoveryTarget) (string, error) {
	target = target.Normalized()
	if err := target.ValidatePrecision(); err != nil {
		return "", err
	}
	if err := target.Validate(); err != nil {
		return "", err
	}
	binary, err := adapterutil.ShellSingleQuote(a.binary())
	if err != nil {
		return "", fmt.Errorf("quote wal-g binary for restore_command: %w", err)
	}
	restoreCommand, err := adapterutil.PostgreSQLConfigSetting(
		"restore_command",
		binary+` wal-fetch "%f" "%p"`,
	)
	if err != nil {
		return "", fmt.Errorf("build wal-g restore_command: %w", err)
	}
	lines := []string{restoreCommand}
	switch target.Type {
	case "", model.RecoveryTargetLatest:
	case model.RecoveryTargetImmediate:
		lines = append(lines, "recovery_target = 'immediate'")
	case model.RecoveryTargetTimestamp:
		if target.Value == "" {
			return "", fmt.Errorf("timestamp recovery target requires value")
		}
		timestamp, timestampErr := target.Timestamp()
		if timestampErr != nil {
			return "", timestampErr
		}
		postgresTimestamp := timestamp.UTC().Format("2006-01-02 15:04:05.999999999-07:00")
		lines, err = appendPostgreSQLSetting(lines, "recovery_target_time", postgresTimestamp)
		if err != nil {
			return "", err
		}
	case model.RecoveryTargetLSN:
		if target.Value == "" {
			return "", fmt.Errorf("lsn recovery target requires value")
		}
		lines, err = appendPostgreSQLSetting(lines, "recovery_target_lsn", target.Value)
		if err != nil {
			return "", err
		}
	case model.RecoveryTargetXID:
		if target.Value == "" {
			return "", fmt.Errorf("xid recovery target requires value")
		}
		lines, err = appendPostgreSQLSetting(lines, "recovery_target_xid", target.Value)
		if err != nil {
			return "", err
		}
	case model.RecoveryTargetRestorePoint:
		if target.Value == "" {
			return "", fmt.Errorf("restore point recovery target requires value")
		}
		lines, err = appendPostgreSQLSetting(lines, "recovery_target_name", target.Value)
		if err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("unsupported recovery target %q", target.Type)
	}
	if target.Timeline != "" {
		lines, err = appendPostgreSQLSetting(lines, "recovery_target_timeline", target.Timeline)
		if err != nil {
			return "", err
		}
	}
	if target.Inclusive != nil {
		lines = append(lines, "recovery_target_inclusive = "+boolString(*target.Inclusive))
	}
	if target.Type != model.RecoveryTargetLatest {
		lines = append(lines, "recovery_target_action = 'pause'")
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func appendPostgreSQLSetting(lines []string, name string, value string) ([]string, error) {
	setting, err := adapterutil.PostgreSQLConfigSetting(name, value)
	if err != nil {
		return lines, fmt.Errorf("build %s: %w", name, err)
	}
	return append(lines, setting), nil
}

func ParseBackupList(data []byte) ([]model.Backup, error) {
	return catalog.ParseWALGBackupList(data)
}

func boolString(value bool) string {
	if value {
		return "true"
	}
	return "false"
}
