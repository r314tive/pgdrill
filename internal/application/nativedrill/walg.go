package nativedrill

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/evidence/catalog"
)

// Pin the execution paths after constructing the spec. The postmaster runs
// restore_command from PGDATA, not from the provider's working directory.
func pinWALGCommand(provider *config.ProviderConfig) error {
	if provider.WorkDir == "" {
		dir, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("cannot determine WAL-G provider working directory")
		}
		provider.WorkDir = dir
	}
	if !filepath.IsAbs(provider.WorkDir) {
		return fmt.Errorf("WAL-G provider.work_dir must be absolute")
	}
	binary := provider.Binary
	if binary == "" {
		binary = "wal-g"
	}
	if filepath.Base(binary) == binary {
		resolved, err := exec.LookPath(binary)
		if errors.Is(err, exec.ErrNotFound) {
			// Let preflight diagnose a missing tool just as it does for an
			// explicitly configured absolute path.
			return nil
		}
		binary = resolved
	}
	// Percent escapes are expanded by PostgreSQL before the shell sees the
	// command. Backslashes and shell quoting escapes pass through the GUC
	// parser first and could change the executable's name.
	if !filepath.IsAbs(binary) || strings.ContainsAny(binary, "%\\'") || strings.IndexFunc(binary, unicode.IsControl) >= 0 {
		return fmt.Errorf("WAL-G provider.binary must resolve to an absolute path safe for restore_command")
	}
	provider.Binary = binary
	return nil
}

// A bare executable absent during preparation must not start working under
// a different PATH between preparation and discovery.
type walgRunner struct {
	command.Runner
	archiveDigest string
}

func (r walgRunner) Run(ctx context.Context, inv command.Invocation) (command.Result, error) {
	// Keep preflight diagnostics available even for incomplete configurations.
	repo, err := catalog.WALGRepository(inv.Env)
	if err != nil || len(repo) == 0 || catalog.RepositoryDigest(repo) != r.archiveDigest {
		return command.Result{}, fmt.Errorf("WAL-G requires a repository matching the prepared drill spec")
	}
	if !filepath.IsAbs(inv.Path) {
		return command.Result{}, fmt.Errorf("WAL-G provider.binary was unavailable during preparation")
	}
	return r.Runner.Run(ctx, inv)
}
