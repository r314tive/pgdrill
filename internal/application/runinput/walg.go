package runinput

import (
	"fmt"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/evidence/catalog"
)

func bindWALGRepository(cfg *config.Config, env command.Environment) error {
	work := cfg.Target.WorkDir
	clean := filepath.Clean(work)
	if !filepath.IsAbs(work) || (work != clean && work != clean+"/") || work != strings.TrimSpace(work) {
		return fmt.Errorf("WAL-G target.work_dir must be a clean absolute path")
	}
	return bindStorageEnvironment(cfg, env)
}

// ResolveWALGCatalog applies the same snapshot policy to standalone catalog
// access, where no restore work directory is required.
func ResolveWALGCatalog(cfg config.Config, env command.Environment) (config.ProviderConfig, error) {
	if err := bindStorageEnvironment(&cfg, env); err != nil {
		return config.ProviderConfig{}, err
	}
	return cfg.Provider, nil
}

func bindStorageEnvironment(cfg *config.Config, env command.Environment) error {
	effective := make(map[string]string)
	redactions := allRedactions(*cfg)
	for _, entry := range env.Environ() {
		name, value, ok := strings.Cut(entry, "=")
		if ok {
			effective[name] = value
			if command.IsSensitiveEnvName(name) {
				redactions = append(redactions, value)
			}
		}
	}
	maps.Copy(effective, cfg.Provider.Env)
	for _, overrides := range []map[string]string{cfg.Provider.Env, cfg.Target.Env} {
		for name, value := range overrides {
			if strings.Contains(name, "=") {
				return fmt.Errorf("WAL-G environment name must not contain '='")
			}
			if command.IsSensitiveEnvName(name) {
				redactions = append(redactions, value)
			}
		}
	}
	// Target-only overrides reach backup-fetch and wal-fetch, but not
	// discovery or wal-verify. A second source of storage or tool settings
	// cannot safely participate in this protocol.
	for name, value := range cfg.Target.Env {
		if cfg.Provider.ObjectInventoryDigest != "" && (name == "AWS_ACCESS_KEY_ID" || name == "AWS_SECRET_ACCESS_KEY") {
			return fmt.Errorf("target.env cannot override gateway credentials")
		}
		if isWALGSetting(name) {
			if original, ok := effective[name]; !ok || original != value {
				return fmt.Errorf("target.env conflicts with the WAL-G provider environment")
			}
		}
	}
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "WALG_CONFIG_PATH", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"} {
		if v := effective[name]; v != "" && !filepath.IsAbs(v) {
			return fmt.Errorf("WAL-G configuration paths must be absolute")
		}
	}
	if cfg.Provider.ObjectInventoryDigest != "" {
		cfg.Provider.Env = maps.Clone(cfg.Provider.Env)
		if cfg.Provider.Env == nil {
			cfg.Provider.Env = map[string]string{}
		}
		if err := catalog.BindObjectProfile(effective, cfg.Provider.Env); err != nil {
			return err
		}
	}
	repository, err := catalog.WALGRepository(effective)
	if err != nil {
		return err
	}
	if err := checkWALGHome(effective["HOME"]); err != nil {
		return err
	}
	if cfg.Provider.ArchiveContentDigest != "" {
		if _, set := effective["WALG_DOWNLOAD_CONCURRENCY"]; !set {
			effective["WALG_DOWNLOAD_CONCURRENCY"] = "1"
		}
		if _, err := catalog.ContentRoot(effective); err != nil {
			return err
		}
		// Pin the implicit default even when the caller supplied no overrides.
		repository["WALG_DOWNLOAD_CONCURRENCY"] = "1"
	}
	if len(repository) == 0 {
		return nil
	}
	redactor := command.NewRedactor(redactions...)
	for name, value := range repository {
		if command.IsSensitiveEnvName(name) || redactor.RedactString(name) != name || redactor.RedactString(value) != value {
			return fmt.Errorf("WAL-G repository selector cannot be redacted")
		}
	}
	bound := maps.Clone(repository)
	maps.Copy(bound, cfg.Provider.Env)
	cfg.Provider.Env = bound
	return nil
}

func isWALGSetting(name string) bool {
	return strings.HasPrefix(name, "WALG_") || strings.HasPrefix(name, "WALE_") ||
		catalog.StorageEnvironment(name) || name == "HOME" || name == "XDG_CONFIG_HOME" || name == "PATH"
}

// WAL-G v3.0.8 consults user.Current, which can differ from HOME.
// Treat the executor account and its home directory as stable during a run.
func checkWALGHome(home string) error {
	u, err := user.Current()
	if err != nil || !filepath.IsAbs(u.HomeDir) {
		return fmt.Errorf("cannot determine WAL-G user home")
	}
	for _, dir := range []string{u.HomeDir, home} {
		if dir == "" {
			continue
		}
		if err := checkWALGFiles(dir); err != nil {
			return err
		}
	}
	return nil
}

func checkWALGFiles(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("cannot check WAL-G home for implicit configuration")
	}
	for _, e := range entries {
		name := strings.ToLower(e.Name())
		if name == ".walg" || strings.HasPrefix(name, ".walg.") {
			return fmt.Errorf("WAL-G requires a dedicated account without implicit .walg configuration")
		}
	}
	return nil
}
