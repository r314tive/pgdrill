package catalog

import (
	"fmt"
	"path/filepath"
	"slices"

	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/toolversion"
)

func versionRecord(records []model.EvidenceRecord) (*model.EvidenceRecord, error) {
	var version *model.EvidenceRecord
	for i := range records {
		r := &records[i]
		if r.Attributes[model.ProofRoleAttribute] != model.ProofRoleProviderVersion {
			continue
		}
		if version != nil {
			return nil, fmt.Errorf("ambiguous WAL-G version evidence")
		}
		version = r
	}
	if version == nil || version.Kind != model.EvidenceCommand || version.Command == nil || !version.Command.ExitStatus.Success {
		return nil, fmt.Errorf("WAL-G requires successful command evidence for provider-version check")
	}
	return version, nil
}

// ValidateWALGVersionV6 validates the native selected-backup profile, never
// a profile or version range chosen by the submitted check.
func ValidateWALGVersionV6(r model.DrillResult) error {
	rec, err := versionRecord(r.Evidence)
	if err != nil {
		return err
	}
	var check *model.Check
	for i := range r.Checks {
		c := &r.Checks[i]
		if c.Attributes[model.ProofRoleAttribute] != model.ProofRoleProviderVersion {
			continue
		}
		if check != nil {
			return fmt.Errorf("ambiguous WAL-G provider-version check")
		}
		check = c
	}
	if check == nil || check.Status != model.CheckStatusPassed || !slices.Equal(check.EvidenceIDs, []string{rec.ID}) {
		return fmt.Errorf("WAL-G requires one passed provider-version check linked to its command")
	}
	attrs := check.Attributes
	for _, a := range []map[string]string{attrs, rec.Attributes} {
		if a[model.ProofSchemaAttribute] != model.CurrentAssuranceProofSchema ||
			a[model.ProofProviderAttribute] != string(model.ProviderWALG) ||
			a["tool"] != string(model.ToolWALG) {
			return fmt.Errorf("WAL-G provider-version check requires expected tool and version attributes")
		}
	}
	cmd := rec.Command
	if rec.Attributes["operation"] != "version" || !slices.Equal(cmd.Args, []string{"--version"}) ||
		cmd.StdoutTruncated || cmd.StderrTruncated {
		return fmt.Errorf("WAL-G requires complete --version command evidence")
	}
	if !filepath.IsAbs(cmd.Path) || !filepath.IsAbs(cmd.ResolvedPath) ||
		attrs["binary"] != cmd.Path || attrs["resolved_path"] != cmd.ResolvedPath ||
		attrs["transport"] != "" || attrs["transport_resolved_path"] != "" {
		return fmt.Errorf("WAL-G provider-version check requires the direct version command path")
	}
	raw := toolversion.Text(model.ToolWALG, cmd.Stdout, cmd.Stderr)
	if rec.Attributes["version"] != raw {
		return fmt.Errorf("WAL-G version does not match command output")
	}
	if attrs["version"] != raw {
		return fmt.Errorf("WAL-G provider-version check does not match command evidence")
	}
	constraint := toolversion.WALGSelectedBackupV6()
	if attrs["version_profile"] != constraint.Profile {
		return fmt.Errorf("native WAL-G requires wal_verify.enabled=true with scope selected_backup")
	}
	normalized, err := constraint.Check(raw)
	if err != nil {
		return fmt.Errorf("WAL-G provider-version check: %w", err)
	}
	if attrs["version_constraint"] != constraint.String() || attrs["normalized_version"] != normalized {
		return fmt.Errorf("WAL-G version attributes do not match the selected-backup profile")
	}
	return nil
}
