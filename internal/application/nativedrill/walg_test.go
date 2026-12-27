package nativedrill

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/application/runinput"
	"github.com/r314tive/pgdrill/internal/model"
)

func TestPreparedWALGBindsDiscoveryVerificationAndRestore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wal-g")
	const tool = `#!/bin/sh
set -eu
[ "$WALG_FILE_PREFIX" = /archives/A ]
[ "$AWS_SECRET_ACCESS_KEY" = frozen-secret ]
[ -z "${WALG_S3_PREFIX+x}" ]
printf '%s' "$AWS_SECRET_ACCESS_KEY" >&2
case "$1" in
    backup-list) printf '[{"name":"base_A"}]' ;;
    wal-verify) printf '{"integrity":{"status":"OK"}}' ;;
    *) exit 9 ;;
esac
`
	if err := os.WriteFile(path, []byte(tool), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("WALG_FILE_PREFIX", "/archives/A")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "frozen-secret")
	cfg := nativeConfig(t)
	cfg.Provider.WALVerify.Enabled = true
	cfg.Provider.WALVerify.Timeout = cfg.Provider.Timeout
	prepared, err := (Service{}).Prepare(cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	recovery, err := runinput.Native(cfg, model.BackupSelection{})
	if err != nil || prepared.Spec().Digest() != recovery.Digest() {
		t.Fatalf("recovery spec differs from prepared spec: %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("WALG_FILE_PREFIX", "/archives/B")
	t.Setenv("WALG_S3_PREFIX", "s3://unexpected")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "changed-secret")
	t.Chdir(t.TempDir())
	engine := prepared.engine
	catalog, err := engine.Source.DiscoverBackups(t.Context())
	if err != nil || len(catalog.Backups) != 1 {
		t.Fatalf("discovery: %v", err)
	}
	backup := catalog.Backups[0]
	validation, err := engine.CatalogValidator.ValidateCatalog(t.Context(), catalog, backup, cfg.RecoveryTarget())
	if err != nil || len(validation.Checks) != 1 || validation.Checks[0].Status != model.CheckStatusPassed {
		t.Fatalf("validation: %v", err)
	}
	plan, err := engine.Planner.PlanRestore(t.Context(), backup, cfg.RecoveryTarget(), cfg.TargetSpec())
	if err != nil {
		t.Fatal(err)
	}
	fetch := plan.Steps[0].Command
	for _, cmd := range []*model.CommandEvidence{catalog.Evidence[0].Command, validation.Evidence[0].Command} {
		if cmd.Path != path || cmd.WorkDir == "" || cmd.WorkDir != fetch.WorkDir || cmd.Env["WALG_FILE_PREFIX"] != "/archives/A" || cmd.Stderr != "[REDACTED]" {
			t.Fatal("provider invocation no longer bound to the prepared command")
		}
	}
	if fetch.Path != path || fetch.Env["WALG_FILE_PREFIX"] != "/archives/A" || plan.Runtime.Environment["WALG_FILE_PREFIX"] != "/archives/A" ||
		!strings.Contains(plan.Steps[1].Files[0].Content, path) {
		t.Fatal("backup-fetch or restore_command no longer uses the selected WAL-G")
	}
	payload, err := json.Marshal([]any{catalog, validation, plan})
	if err != nil || strings.Contains(string(payload), "frozen-secret") || strings.Contains(string(payload), "AWS_SECRET_ACCESS_KEY") {
		t.Fatal("inherited credentials exported to plan or evidence")
	}
}

func TestWALGRejectsAmbiguousPathsBeforeExecution(t *testing.T) {
	for _, bad := range []struct{ binary, providerDir, targetDir string }{
		{binary: "./wal-g"}, {binary: "bin/wal-g"}, {binary: "/bin/with%p"}, {binary: "/bin/with'quote"},
		{providerDir: "relative"}, {targetDir: "relative"},
	} {
		cfg := nativeConfig(t)
		cfg.Provider.Binary = bad.binary
		cfg.Provider.WorkDir = bad.providerDir
		if bad.targetDir != "" {
			cfg.Target.WorkDir = bad.targetDir
		}
		if _, err := (Service{}).Prepare(cfg, Options{}); err == nil {
			t.Fatalf("accepted ambiguous command path: %+v", bad)
		}
		if _, err := os.Stat(cfg.Report.Path); !os.IsNotExist(err) {
			t.Fatalf("unexpected report after failed preparation: %v", err)
		}
	}
}

func TestWALGRequiresRepositoryBeforeDiscovery(t *testing.T) {
	cfg := nativeConfig(t)
	cfg.Provider.Binary = "/bin/false"
	prepared, err := (Service{}).Prepare(cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = prepared.engine.Source.DiscoverBackups(t.Context())
	if err == nil || !strings.Contains(err.Error(), "repository") {
		t.Fatalf("missing prefix: %v", err)
	}
}
