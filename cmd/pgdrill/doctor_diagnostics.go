package main

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/preflight"
)

func writeDoctorGuidance(w io.Writer, checks []model.Check) error {
	for _, check := range checks {
		if check.Status != model.CheckStatusFailed {
			continue
		}
		guidance := "Inspect the failed check and its command evidence before retrying."
		switch check.Attributes["reason_code"] {
		case preflight.ReasonCommandNotStarted:
			guidance = "Command did not start. Check the configured executable, execution account's PATH, execute permissions and working directory."
		case preflight.ReasonCommandTimedOut:
			guidance = "Version command timed out. Inspect the executable and environment before changing doctor -timeout (per command)."
		case preflight.ReasonCommandCanceled:
			guidance = "Version command was interrupted. Review partial results; rerun doctor before starting a drill."
		case preflight.ReasonCommandOutputLimit:
			guidance = "Version output exceeded the capture limit. Inspect the executable or wrapper; truncated output is not a valid version check."
		case preflight.ReasonCommandFailed:
			guidance = "Version command failed. Inspect VERSION / ERROR and command evidence under the same execution account and environment."
		case preflight.ReasonVersionRejected:
			guidance = "Reported version was not accepted. Use a binary admitted by the required profile; do not spoof version output or disable required checks."
		}
		if _, err := fmt.Fprintf(w, "\n%s [%s]\n  %s\n", oneLine(check.Name), oneLine(check.Attributes["reason_code"]), guidance); err != nil {
			return err
		}
		if fields := check.Attributes["binary_config_fields"]; fields != "" {
			if _, err := fmt.Fprintf(w, "  Configuration: %s\n", oneLine(fields)); err != nil {
				return err
			}
			if slices.Contains(strings.Split(fields, ","), "probes[].binary") {
				if _, err := fmt.Fprintln(w, "  Probe presets use PATH and cannot set binary; use explicit probe entries to set per-tool paths."); err != nil {
					return err
				}
			}
		}
		if constraint := check.Attributes["version_constraint"]; constraint != "" {
			if _, err := fmt.Fprintf(w, "  Required version: %s (profile %s)\n", oneLine(constraint), oneLine(check.Attributes["version_profile"])); err != nil {
				return err
			}
		}
	}
	return nil
}
