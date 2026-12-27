package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/filelock"
	"github.com/r314tive/pgdrill/internal/model"
	"gopkg.in/yaml.v3"
)

func runSampleConfig(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sample-config", flag.ContinueOnError)
	fs.SetOutput(stderr)
	provider := fs.String("provider", string(model.ProviderWALG), "backup provider: wal-g, barman, pgbackrest, pg_probackup")
	output := fs.String("output", "", "create a private file without overwriting; omitted or - writes YAML to stdout")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: pgdrill sample-config [-provider <provider>] [-output <new-file>]")
		fs.PrintDefaults()
		fmt.Fprintln(stderr, "\nReview repository, target, checks, and policy; then run pgdrill doctor -f <file>.")
		fmt.Fprintln(stderr, "No provider commands or restores are executed. The output parent directory must exist.")
	}
	if ok, code := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "sample-config does not accept positional arguments")
		return 2
	}

	cfg, note, err := starterConfig(model.ProviderType(*provider))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	var payload bytes.Buffer
	fmt.Fprintln(&payload, "# Review all paths and limits before running doctor, catalog list, and run.")
	fmt.Fprintln(&payload, "# Use a dedicated restore host/account. Keep credentials outside this file.")
	fmt.Fprintln(&payload, "# SQL smoke checks connectivity only; add application-specific assertions.")
	fmt.Fprintln(&payload, "# PGUSER and PGDATABASE must exist in the restored cluster.")
	fmt.Fprintln(&payload, "# Relative paths resolve from the process working directory, not this file.")
	fmt.Fprintln(&payload, "# "+note)
	encoder := yaml.NewEncoder(&payload)
	encoder.SetIndent(2)
	if err := encoder.Encode(cfg); err != nil {
		fmt.Fprintf(stderr, "encode sample-config: %v\n", err)
		return 1
	}
	if *output == "" || *output == "-" {
		if _, err := stdout.Write(payload.Bytes()); err != nil {
			fmt.Fprintf(stderr, "write sample-config output: %v\n", err)
			return 1
		}
		return 0
	}
	if err := createStarterFile(*output, payload.Bytes()); err != nil {
		fmt.Fprintf(stderr, "create sample-config: %v\n", err)
		return 1
	}
	if _, err := fmt.Fprintf(stdout, "Created %q. Review repository, target, checks, and policy before running doctor.\n", *output); err != nil {
		fmt.Fprintf(stderr, "configuration created, but write confirmation failed: %v\n", err)
		return 1
	}
	return 0
}

func starterConfig(provider model.ProviderType) (config.Config, string, error) {
	duration := func(value time.Duration) config.Duration { return config.Duration{Duration: value} }
	cfg := config.Config{
		Cluster:  config.ClusterConfig{Name: "cluster-a"},
		Provider: config.ProviderConfig{Type: provider, Timeout: duration(30 * time.Minute)},
		Target: config.TargetConfig{
			Type: model.RestoreTargetLocal, WorkDir: "/var/tmp/pgdrill/cluster-a", RemoveWorkDir: true,
			Env: map[string]string{"PGUSER": "postgres", "PGDATABASE": "postgres"},
		},
		Restore:  config.RestoreConfig{Timeout: duration(6 * time.Hour)},
		Recovery: config.RecoveryConfig{Target: model.RecoveryTargetLatest},
		Policy: config.PolicyConfig{
			MaximumRTO: duration(2 * time.Hour), MaximumRPO: duration(15 * time.Minute),
			MaximumBackupAge: duration(24 * time.Hour), RequireRecoveryTarget: true, RequireCleanup: true,
		},
		Probes: []config.ProbeConfig{
			{Type: model.ProbePGIsReady, Timeout: duration(10 * time.Second)},
			{Type: model.ProbeSQL, Name: "boolean_smoke", Query: "select true", ExpectTrue: true, Timeout: duration(10 * time.Second)},
			{Type: model.ProbePGDump, Mode: "schema", Timeout: duration(30 * time.Second)},
		},
		Report: config.ReportConfig{Format: "json", Path: "./pgdrill-report.json"},
	}
	var note string
	switch provider {
	case model.ProviderWALG:
		cfg.Provider.WALVerify = config.WALVerifyConfig{Enabled: true, Scope: "selected_backup"}
		cfg.Provider.Env = map[string]string{"WALG_FILE_PREFIX": "/backups/postgresql/cluster-a"}
		note = "Selected-backup WAL verification is enabled; doctor checks the required WAL-G protocol."
	case model.ProviderBarman:
		cfg.Provider.Server = "cluster-a"
		cfg.Provider.BarmanProfile = "modern_json"
		cfg.Provider.ConfigPath = "/etc/barman.conf"
		note = "Barman check may contact the source; check-backup writes backup metadata. Manifest operations are not enabled."
	case model.ProviderPGBackRest:
		cfg.Provider.Stanza = "cluster-a"
		cfg.Provider.ConfigPath = "/etc/pgbackrest/pgbackrest.conf"
		cfg.Provider.Repo = "1"
		cfg.Provider.PGBackRestVerify = config.PGBackRestVerifyConfig{Enabled: true, Timeout: duration(2 * time.Hour)}
		note = "Selected-set verify is enabled. Source-interacting pgBackRest check is not enabled."
	case model.ProviderPGProbackup:
		cfg.Provider.BackupDir = "/srv/pg_probackup"
		cfg.Provider.Instance = "cluster-a"
		cfg.Provider.PGProbackupValidate = config.PGProbackupValidateConfig{Enabled: true, Timeout: duration(2 * time.Hour), Threads: 2}
		note = "Selected-chain validate is enabled; it writes backup metadata and lock files. Extra WAL validation is not enabled."
	default:
		return config.Config{}, "", fmt.Errorf("unsupported provider %q; choose wal-g, barman, pgbackrest, or pg_probackup", provider)
	}
	return cfg, note, nil
}

func createStarterFile(path string, payload []byte) error {
	file, err := filelock.OpenPrivate(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(payload)
	var syncErr error
	if writeErr == nil {
		syncErr = file.Sync()
	}
	if err := errors.Join(writeErr, syncErr, file.Close()); err != nil {
		return fmt.Errorf("file %q may be incomplete; inspect it before retrying: %w", path, err)
	}
	return nil
}
