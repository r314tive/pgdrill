package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/preflight"
)

func TestProviderStarterConfigs(t *testing.T) {
	for _, provider := range []model.ProviderType{model.ProviderWALG, model.ProviderBarman, model.ProviderPGBackRest, model.ProviderPGProbackup} {
		t.Run(string(provider), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run([]string{"sample-config", "-provider", string(provider)}, &stdout, &stderr); code != 0 {
				t.Fatalf("code=%d stderr=%s", code, &stderr)
			}
			cfg, err := config.Load(bytes.NewReader(stdout.Bytes()), "yaml")
			if err != nil {
				t.Fatal(err)
			}
			if err := cfg.ValidateDrill(); err != nil {
				t.Fatal(err)
			}
			if _, err := preflight.Requirements(cfg); err != nil {
				t.Fatalf("starter cannot reach preflight: %v", err)
			}
			if cfg.Provider.Type != provider || cfg.Cluster.Name != "cluster-a" ||
				cfg.Target.Type != model.RestoreTargetLocal || !cfg.Target.RemoveWorkDir ||
				!cfg.Policy.RequireCleanup || !cfg.Policy.RequireRecoveryTarget || cfg.Report.Path == "" {
				t.Fatalf("unexpected starter: %#v", cfg)
			}
			if cfg.Target.Env["PGUSER"] != "postgres" || cfg.Target.Env["PGDATABASE"] != "postgres" {
				t.Fatal("starter relies on the operating-system username for the restored database connection")
			}
			if cfg.Provider.BarmanManifest.Enabled || cfg.Provider.BarmanVerify.Enabled || cfg.Provider.PGBackRest.Enabled {
				t.Fatal("starter enables optional manifest generation/verification or source-interacting archive check")
			}
			switch provider {
			case model.ProviderWALG:
				if !cfg.Provider.WALVerify.Enabled || cfg.Provider.WALVerify.Scope != "selected_backup" || cfg.Provider.Env["WALG_FILE_PREFIX"] == "" {
					t.Fatal("missing selected-backup WAL verification or repository")
				}
			case model.ProviderBarman:
				if cfg.Provider.BarmanProfile != "modern_json" || cfg.Provider.Server == "" || cfg.Provider.ConfigPath == "" {
					t.Fatal("missing modern Barman identity")
				}
				for _, warning := range []string{"check may contact the source", "check-backup writes backup metadata"} {
					if !strings.Contains(stdout.String(), warning) {
						t.Errorf("Barman starter omits provider access warning: %s", warning)
					}
				}
			case model.ProviderPGBackRest:
				if !cfg.Provider.PGBackRestVerify.Enabled || cfg.Provider.Stanza == "" || cfg.Provider.ConfigPath == "" || cfg.Provider.Repo != "1" {
					t.Fatal("missing selected-set verification or repository identity")
				}
			case model.ProviderPGProbackup:
				if !cfg.Provider.PGProbackupValidate.Enabled || cfg.Provider.PGProbackupValidate.SkipBlockValidation || cfg.Provider.BackupDir == "" || cfg.Provider.Instance == "" {
					t.Fatal("missing selected-chain validation or repository identity")
				}
				if !strings.Contains(stdout.String(), "writes backup metadata and lock files") {
					t.Error("pg_probackup starter omits provider write-access warning")
				}
			}
			if strings.Contains(stdout.String(), "password") || cfg.Restore.VerifyBackup.Enabled {
				t.Fatal("starter unexpectedly requires credentials in YAML or a backup_manifest")
			}
			var again bytes.Buffer
			if code := run([]string{"sample-config", "-provider", string(provider), "-output", "-"}, &again, &stderr); code != 0 || !bytes.Equal(stdout.Bytes(), again.Bytes()) {
				t.Fatal("stdout generation is not deterministic")
			}
		})
	}
}

func TestSampleConfigDefaultRemainsWALG(t *testing.T) {
	var implicit, explicit, stderr bytes.Buffer
	if run([]string{"sample-config"}, &implicit, &stderr) != 0 || run([]string{"sample-config", "-provider", "wal-g"}, &explicit, &stderr) != 0 {
		t.Fatal(stderr.String())
	}
	if !bytes.Equal(implicit.Bytes(), explicit.Bytes()) {
		t.Fatal("default starter differs from explicit WAL-G")
	}
}

func TestSampleConfigCreatesPrivateFileOnly(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "config with spaces.yaml")
	var stdout, stderr, expected bytes.Buffer
	if code := run([]string{"sample-config", "-provider", "pgbackrest", "-output", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("code=%d stderr=%s", code, &stderr)
	}
	if !strings.Contains(stdout.String(), "Created") || stderr.Len() != 0 {
		t.Fatalf("stdout=%s stderr=%s", &stdout, &stderr)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode=%o", info.Mode().Perm())
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 {
		t.Fatalf("unexpected created files: %v, %v", entries, err)
	}
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"sample-config", "-provider", "pgbackrest"}, &expected, &stderr); code != 0 || !bytes.Equal(payload, expected.Bytes()) {
		t.Fatal("file and stdout templates differ")
	}
	stdout.Reset()
	if code := run([]string{"sample-config", "-output", path}, &stdout, &stderr); code != 1 || stdout.Len() != 0 {
		t.Fatalf("existing config was not refused: %d %s %s", code, &stdout, &stderr)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, payload) {
		t.Fatal("existing configuration changed")
	}
}

func TestSampleConfigRejectsUsageBeforeWriting(t *testing.T) {
	for _, args := range [][]string{{"-provider", "unknown"}, {"-provider", ""}, {"-provider", "WAL-G"}, {"-unknown"}, {"unexpected"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			var stdout, stderr bytes.Buffer
			command := append([]string{"sample-config", "-output", path}, args...)
			if code := run(command, &stdout, &stderr); code != 2 || stdout.Len() != 0 {
				t.Fatalf("code=%d stdout=%s stderr=%s", code, &stdout, &stderr)
			}
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatalf("invalid usage created output: %v", err)
			}
		})
	}
}

func TestSampleConfigRefusesUnsafeOrMissingDestination(t *testing.T) {
	root := t.TempDir()
	original := filepath.Join(root, "original")
	if err := os.WriteFile(original, []byte("retain"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := []string{root, filepath.Join(root, "missing", "config.yaml")}
	for _, target := range []string{original, filepath.Join(root, "absent")} {
		link := target + "-link"
		if err := os.Symlink(target, link); err == nil {
			paths = append(paths, link)
		} else if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
	}
	for _, path := range paths {
		var stdout, stderr bytes.Buffer
		if code := run([]string{"sample-config", "-output", path}, &stdout, &stderr); code != 1 || stdout.Len() != 0 {
			t.Fatalf("unsafe output accepted: %s, code=%d stderr=%s", path, code, &stderr)
		}
	}
	if payload, err := os.ReadFile(original); err != nil || string(payload) != "retain" {
		t.Fatal("symlink target changed")
	}
	for _, name := range []string{"absent", "missing"} {
		if _, err := os.Lstat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("unexpected path created: %s, %v", name, err)
		}
	}
}

func TestSampleConfigConcurrentCreationDoesNotOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	var group sync.WaitGroup
	codes := make([]int, 8)
	for index := range codes {
		group.Go(func() {
			var stdout, stderr bytes.Buffer
			codes[index] = run([]string{"sample-config", "-output", path}, &stdout, &stderr)
		})
	}
	group.Wait()
	counts := map[int]int{}
	for _, code := range codes {
		counts[code]++
	}
	if !reflect.DeepEqual(counts, map[int]int{0: 1, 1: 7}) {
		t.Fatalf("creation results=%v", counts)
	}
	if _, err := config.LoadFile(path); err != nil {
		t.Fatalf("winning config is invalid: %v", err)
	}
}

func TestSampleConfigReportsConfirmationFailureWithoutRemovingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	var stderr bytes.Buffer
	if code := run([]string{"sample-config", "-output", path}, failingOutputWriter{}, &stderr); code != 1 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(stderr.String(), "configuration created, but write confirmation failed") {
		t.Fatal(stderr.String())
	}
	if _, err := config.LoadFile(path); err != nil {
		t.Fatalf("created config was lost: %v", err)
	}
}
