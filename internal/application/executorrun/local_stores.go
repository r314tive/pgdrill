package executorrun

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/cnpgverify"
	"github.com/r314tive/pgdrill/internal/application/nativedrill"
	"github.com/r314tive/pgdrill/internal/artifact"
	"github.com/r314tive/pgdrill/internal/checkpoint"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/history"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

// LocalStores separates replaceable engine output from the immutable history
// consumed by terminal intake and retained-running recovery. It owns no process
// lock, mutation lease, retention policy, or target authority.
type LocalStores struct {
	Reports     report.AttemptDirectoryStore
	Checkpoints checkpoint.DirectoryStore
	Artifacts   artifact.DirectoryStore
	History     history.DirectoryStore
}

// NewLocalStores constructs paths only. The root belongs to one trusted local
// execution deployment; each existing store enforces its own durable writes.
func NewLocalStores(root string) (LocalStores, error) {
	if !absoluteConfigPath(root) {
		return LocalStores{}, fmt.Errorf("local execution storage requires a clean absolute non-root path")
	}
	return LocalStores{
		Reports:     report.AttemptDirectoryStore{Path: filepath.Join(root, "reports")},
		Checkpoints: checkpoint.DirectoryStore{Path: filepath.Join(root, "checkpoints")},
		Artifacts:   artifact.DirectoryStore{Path: filepath.Join(root, "artifacts")},
		History:     history.DirectoryStore{Path: filepath.Join(root, "history")},
	}, nil
}

// EnginePreparer routes native/CNPG output through these stores instead of
// config.report.path. The same History must back terminal intake and recovery;
// working Reports are not proof that engine finalization completed.
func (s LocalStores) EnginePreparer(resolver ConfigResolver) (*EnginePreparer, error) {
	for _, path := range s.paths() {
		if !absoluteConfigPath(path) {
			return nil, fmt.Errorf("local execution stores require clean absolute non-root paths")
		}
	}
	if resolver == nil {
		return nil, ErrConfigResolverRequired
	}
	return NewEnginePreparer(localStoreConfigResolver{resolver: resolver, stores: s}, nativedrill.Service{
		Sink: s.Reports, Checkpoints: s.Checkpoints, EventSink: s.History,
	}, cnpgverify.Service{
		Sink: s.Reports, Checkpoints: s.Checkpoints, Artifacts: s.Artifacts, EventSink: s.History,
	})
}

func (s LocalStores) paths() []string {
	return []string{s.Reports.Path, s.Checkpoints.Path, s.Artifacts.Path, s.History.Path}
}

type localStoreConfigResolver struct {
	resolver ConfigResolver
	stores   LocalStores
}

func (r localStoreConfigResolver) Resolve(ctx context.Context, assignment attemptdispatch.Assignment) (ResolvedConfig, error) {
	resolved, err := r.resolver.Resolve(ctx, assignment)
	if err != nil {
		return ResolvedConfig{}, err
	}
	resolved.Config.Normalize()
	if resolved.Config.Target.Type == model.RestoreTargetLocal {
		for _, path := range r.stores.paths() {
			if err := config.ValidateLocalStorageDirectory(resolved.Config.Target.WorkDir, path); err != nil {
				return ResolvedConfig{}, fmt.Errorf("runtime storage is not separate from the local restore target")
			}
		}
	}
	return resolved, nil
}
