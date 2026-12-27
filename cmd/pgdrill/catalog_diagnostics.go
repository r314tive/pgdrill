package main

import (
	"errors"
	"fmt"
	"io"

	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/toolversion"
)

func catalogConfigurationFields(provider model.ProviderType) string {
	switch provider {
	case model.ProviderWALG:
		return "provider.env and provider-native repository settings"
	case model.ProviderBarman:
		return "provider.config_path, provider.server and provider.barman_profile"
	case model.ProviderPGBackRest:
		return "provider.config_path, provider.stanza and provider.repo"
	case model.ProviderPGProbackup:
		return "provider.backup_dir and provider.instance"
	default:
		return "provider configuration"
	}
}

func writeCatalogFailureGuidance(w io.Writer, provider model.ProviderType, catalog model.BackupCatalog, discoveryErr, contextErr error, rejected bool) error {
	var observed *model.CommandEvidence
	for _, evidence := range catalog.Evidence {
		if evidence.Command == nil {
			continue
		}
		observed = evidence.Command
		if !observed.ExitStatus.Success {
			break
		}
	}
	reason := "discovery_failed"
	action := "Review the original error and provider configuration. No usable catalog was accepted."
	var outputLimit *command.OutputLimitError
	switch {
	case contextErr != nil || (observed != nil && observed.ExitStatus.Canceled):
		reason = "discovery_interrupted"
		action = "Discovery was interrupted. No complete catalog was accepted; review the interruption before retrying."
	case observed != nil && observed.ExitStatus.TimedOut:
		reason = "command_timed_out"
		action = "Discovery command timed out. Check repository connectivity and provider logs before changing provider.timeout."
	case errors.As(discoveryErr, &outputLimit):
		reason = "command_output_limit"
		action = "Discovery output exceeded the capture limit. Inspect provider output or wrapper behavior; do not treat a partial catalog as complete."
	case observed != nil && !observed.ExitStatus.Started:
		reason = "command_not_started"
		action = "Discovery command did not start. Check provider.binary, the execution account's PATH, permissions and provider.work_dir; run doctor before retrying."
	case observed != nil && !observed.ExitStatus.Success:
		reason = "command_failed"
		action = "Discovery command failed. Inspect the provider detail and repository settings under the same execution account. The exit status alone does not identify credentials, networking or retention as the cause."
	case rejected || observed != nil:
		reason = "catalog_rejected"
		action = "Returned catalog was not accepted. Check the provider version/profile, output format and metadata against the original error; do not select from this result or edit it into a pass."
	}
	if _, err := fmt.Fprintf(w, "Catalog diagnosis [%s]: %s\nConfiguration: %s\n", reason, action, catalogConfigurationFields(provider)); err != nil {
		return err
	}
	if observed != nil && !observed.ExitStatus.Success {
		// Evidence is already redacted by the runner; never print raw parser input.
		if detail := toolversion.FirstOutputLine(observed.Stderr); detail != "" {
			if _, err := fmt.Fprintf(w, "Provider detail: %s\n", oneLine(detail)); err != nil {
				return err
			}
		}
	}
	_, err := fmt.Fprintln(w, "No backup was selected or restore started by catalog list. No automatic retry was made.")
	return err
}
