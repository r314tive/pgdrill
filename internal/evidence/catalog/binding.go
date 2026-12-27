package catalog

import (
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"

	"github.com/r314tive/pgdrill/internal/model"
)

func discovery(r model.DrillResult) (*model.CommandEvidence, error) {
	var cmd *model.CommandEvidence
	for _, e := range r.Evidence {
		if e.Attributes[model.ProofRoleAttribute] != model.ProofRoleBackupDiscovery {
			continue
		}
		if cmd != nil || e.Command == nil {
			return nil, fmt.Errorf("ambiguous WAL-G discovery")
		}
		if err := validateContent(r, e); err != nil {
			return nil, err
		}
		cmd = e.Command
	}
	if cmd == nil || !cmd.ExitStatus.Success || cmd.StdoutTruncated || !slices.Equal(cmd.Args, []string{"backup-list", "--detail", "--json"}) {
		return nil, fmt.Errorf("complete WAL-G backup-list evidence required")
	}
	return cmd, nil
}

// ValidateSelection replays the selector on exactly the catalog a reader sees.
func ValidateSelection(r model.DrillResult) error {
	cmd, err := discovery(r)
	if err != nil {
		return err
	}
	if r.SchemaVersion == model.ReportSchemaV6 {
		// The proof is admitted before discovery. Bind it to the actual catalog
		// command before target mutation and again during offline replay.
		version, err := versionRecord(r.Evidence)
		if err != nil {
			return err
		}
		v := version.Command
		if v.Path != cmd.Path || v.ResolvedPath != cmd.ResolvedPath || v.WorkDir != cmd.WorkDir {
			return fmt.Errorf("WAL-G version command context differs from discovery")
		}
	}
	repo, err := reportRepository(r, cmd.Env)
	if err != nil {
		return err
	}
	if repo == nil {
		return fmt.Errorf("WAL-G requires an explicit or inherited repository prefix")
	}
	if r.Spec == nil || RepositoryDigest(repo) != r.Spec.Source.ArchiveDigest {
		return fmt.Errorf("WAL-G repository differs from drill specification")
	}
	rows, err := ParseWALGBackupList([]byte(cmd.Stdout))
	if err != nil {
		return fmt.Errorf("invalid retained WAL-G backup-list")
	}
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if seen[row.ID] {
			return fmt.Errorf("duplicate WAL-G backup in discovery")
		}
		seen[row.ID] = true
	}
	b, err := SelectBackup(r.Spec.BackupSelection, model.BackupCatalog{Provider: model.ProviderWALG, Backups: rows}, r.RecoveryTarget)
	if err != nil || !reflect.DeepEqual(b, r.Backup) {
		return fmt.Errorf("selected backup disagrees with retained WAL-G backup-list")
	}
	n, err := strconv.ParseUint(b.SystemIdentifier, 10, 64)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != b.SystemIdentifier {
		return fmt.Errorf("selected WAL-G backup requires a canonical system_identifier")
	}
	return nil
}

func reportRepository(r model.DrillResult, env map[string]string) (map[string]string, error) {
	return repositorySelectors(env, r.SchemaVersion != model.ReportSchemaV4 && r.SchemaVersion != model.ReportSchemaV5)
}

func ValidateRepository(r model.DrillResult, env map[string]string) error {
	cmd, err := discovery(r)
	if err != nil {
		return err
	}
	expected, err := reportRepository(r, cmd.Env)
	if err != nil {
		return err
	}
	if r.Spec != nil && r.Spec.Source.ArchiveContentDigest != "" {
		if _, err := ContentRoot(env); err != nil {
			return err
		}
	}
	if r.Spec != nil && r.Spec.Source.ObjectInventoryDigest != "" {
		if err := ValidateObjectProfile(env); err != nil {
			return err
		}
	}
	got, err := reportRepository(r, env)
	if err != nil || expected == nil || !maps.Equal(expected, got) {
		return fmt.Errorf("WAL-G repository differs from discovery")
	}
	return nil
}

func ValidateCommands(r model.DrillResult, records []model.EvidenceRecord) error {
	list, err := discovery(r)
	if err != nil {
		return err
	}
	for _, record := range records {
		cmd := record.Command
		if cmd == nil || len(cmd.Args) == 0 || (cmd.Args[0] != "wal-verify" && cmd.Args[0] != "backup-fetch") {
			continue
		}
		if cmd.Path != list.Path || cmd.ResolvedPath != list.ResolvedPath || cmd.WorkDir != list.WorkDir {
			return fmt.Errorf("WAL-G command context differs from discovery")
		}
		if err := ValidateRepository(r, cmd.Env); err != nil {
			return err
		}
	}
	return nil
}

// ValidateArchivePlan runs before the first target mutation.
func ValidateArchivePlan(r model.DrillResult, plan model.RestorePlan) error {
	list, err := discovery(r)
	if err != nil {
		return err
	}
	if err := ValidateRepository(r, plan.Runtime.Environment); err != nil {
		return err
	}
	if !filepath.IsAbs(r.Target.WorkDir) || plan.Runtime.DataDirectory != filepath.Join(r.Target.WorkDir, "data") {
		return fmt.Errorf("WAL-G backup-fetch destination differs from the selected target")
	}
	count := 0
	for _, step := range plan.Steps {
		if !IsFetchStep(r.Backup, step) {
			continue
		}
		count++
		cmd := step.Command
		if cmd == nil || cmd.Path != list.Path || cmd.WorkDir != list.WorkDir {
			return fmt.Errorf("WAL-G backup-fetch context differs from discovery")
		}
		if err := ValidateRepository(r, cmd.Env); err != nil {
			return err
		}
	}
	if count != 1 {
		return fmt.Errorf("WAL-G requires exactly one backup-fetch")
	}
	return nil
}
