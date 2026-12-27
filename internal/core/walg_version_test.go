package core

import (
	"slices"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestEngineChecksWALGVersionBeforeEffects(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stage  model.DrillStage
		change func(*model.Check, *model.CommandEvidence)
	}{
		{"below floor", model.DrillStagePreflight, func(c *model.Check, cmd *model.CommandEvidence) {
			cmd.Stdout = "wal-g version v3.0.7\n"
			c.Attributes["version"] = "wal-g version v3.0.7"
			c.Attributes["normalized_version"] = "3.0.7"
		}},
		{"different profile", model.DrillStagePreflight, func(c *model.Check, _ *model.CommandEvidence) {
			c.Attributes["version_profile"] = "wal_verify.current_cluster"
		}},
		{"disabled", model.DrillStagePreflight, func(c *model.Check, _ *model.CommandEvidence) {
			delete(c.Attributes, "version_profile")
			delete(c.Attributes, "normalized_version")
			delete(c.Attributes, "version_constraint")
		}},
		{"wrong arguments", model.DrillStagePreflight, func(_ *model.Check, cmd *model.CommandEvidence) { cmd.Args = []string{"version"} }},
		{"different executable", model.DrillStageBackupSelection, func(c *model.Check, cmd *model.CommandEvidence) {
			cmd.Path = "/other/wal-g"
			cmd.ResolvedPath = cmd.Path
			c.Attributes["binary"] = cmd.Path
			c.Attributes["resolved_path"] = cmd.Path
		}},
		{"different directory", model.DrillStageBackupSelection, func(_ *model.Check, cmd *model.CommandEvidence) { cmd.WorkDir = "/other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, req, provider := nativeAssuranceFixture(&fakeTarget{})
			pre, _ := canonicalNativePreflight{clock: engine.Clock}.Check(t.Context())
			tc.change(&pre.Checks[0], pre.Evidence[0].Command)
			engine.Preflight = &fakePreflight{report: pre}
			requireWALGFailure(t, engine, req, tc.stage)
			var want []string
			if tc.stage == model.DrillStageBackupSelection {
				want = []string{"discover"}
			}
			if !slices.Equal(provider.calls, want) {
				t.Fatalf("provider calls = %v, want %v", provider.calls, want)
			}
		})
	}
}
