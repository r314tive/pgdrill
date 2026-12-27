package executorrun

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/filelock"
	"github.com/r314tive/pgdrill/internal/jsonutil"
	"github.com/r314tive/pgdrill/internal/model"
)

const (
	FileConfigSchemaVersion = "pgdrill.executor-config/v1"
	MaxFileConfigBindings   = 1000
	MaxFileConfigBytes      = 1 << 20
)

var (
	ErrConfigBindingMissing = errors.New("no executor-local configuration matches the assigned inventory references")
	ErrConfigFileUnreadable = errors.New("executor-local configuration file is unavailable or not a private regular file")
	ErrConfigFileChanged    = errors.New("executor-local configuration bytes do not match the pinned SHA256")
	ErrConfigFileInvalid    = errors.New("executor-local configuration is invalid")
)

// FileConfigBinding authorizes one exact inventory tuple to select one local
// configuration snapshot. SHA256 covers the raw file bytes, not normalized JSON.
type FileConfigBinding struct {
	References RunReferences `json:"references"`
	Path       string        `json:"path"`
	SHA256     string        `json:"sha256"`
}

// FileConfigManifest is private executor deployment input, never controller
// inventory. Configuration contents and referenced credentials remain local.
type FileConfigManifest struct {
	SchemaVersion string              `json:"schema_version"`
	Bindings      []FileConfigBinding `json:"bindings"`
}

// FileConfigResolver retains a validated manifest in memory. It reads only the
// selected configuration during Resolve and does not cache secret values.
type FileConfigResolver struct {
	bindings map[RunReferences]FileConfigBinding
}

var _ ConfigResolver = (*FileConfigResolver)(nil)

// LoadFileConfigResolver reads one private JSON manifest without opening any
// referenced configuration. Reload explicitly to adopt a changed manifest.
func LoadFileConfigResolver(ctx context.Context, path string) (*FileConfigResolver, error) {
	if err := configContext(ctx); err != nil {
		return nil, err
	}
	if !absoluteConfigPath(path) {
		return nil, fmt.Errorf("executor configuration manifest requires a clean absolute file path")
	}
	payload, err := readPrivateConfig(ctx, path, MaxFileConfigBytes)
	if err != nil {
		return nil, fmt.Errorf("read executor configuration manifest: %w", err)
	}
	var manifest FileConfigManifest
	if err := jsonutil.DecodeOneStrict(payload, &manifest); err != nil {
		// Parser errors may contain values or keys from an accidentally supplied
		// secret file. Keep those details out of the caller's diagnostics.
		return nil, fmt.Errorf("executor configuration manifest must be one strict JSON document")
	}
	if manifest.SchemaVersion != FileConfigSchemaVersion {
		return nil, fmt.Errorf("unsupported executor configuration manifest schema")
	}
	if len(manifest.Bindings) < 1 || len(manifest.Bindings) > MaxFileConfigBindings {
		return nil, fmt.Errorf("executor configuration manifest requires 1-%d bindings", MaxFileConfigBindings)
	}
	resolver := &FileConfigResolver{bindings: make(map[RunReferences]FileConfigBinding, len(manifest.Bindings))}
	for index, binding := range manifest.Bindings {
		if err := validateFileConfigBinding(binding); err != nil {
			return nil, fmt.Errorf("executor configuration binding %d: %w", index+1, err)
		}
		if _, found := resolver.bindings[binding.References]; found {
			return nil, fmt.Errorf("executor configuration binding %d duplicates inventory references", index+1)
		}
		resolver.bindings[binding.References] = binding
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return resolver, nil
}

// Resolve requires a canonical assignment, selects exact references only, and
// verifies private file bytes before parsing them. The owning execution service
// must durably admit and authorize the assignment before calling this method;
// a valid assignment is not itself authentication or current lease authority.
func (r *FileConfigResolver) Resolve(ctx context.Context, assignment attemptdispatch.Assignment) (ResolvedConfig, error) {
	if err := configContext(ctx); err != nil {
		return ResolvedConfig{}, err
	}
	if r == nil || len(r.bindings) == 0 {
		return ResolvedConfig{}, fmt.Errorf("executor file configuration resolver is not initialized")
	}
	if _, err := attemptdispatch.SnapshotAssignment(assignment); err != nil {
		return ResolvedConfig{}, fmt.Errorf("executor configuration requires a valid assignment")
	}
	binding, found := r.bindings[referencesOf(assignment.Admission.Run)]
	if !found {
		return ResolvedConfig{}, ErrConfigBindingMissing
	}
	mode := assignment.Admission.Run.Spec.Mode
	if mode != model.DrillModeNative && mode != model.DrillModeManaged {
		return ResolvedConfig{}, ErrExecutionMode
	}
	payload, err := readPrivateConfig(ctx, binding.Path, config.MaxConfigBytes)
	if err != nil {
		return ResolvedConfig{}, err
	}
	digest := sha256.Sum256(payload)
	if hex.EncodeToString(digest[:]) != binding.SHA256 {
		return ResolvedConfig{}, ErrConfigFileChanged
	}
	loader := config.Load
	if mode == model.DrillModeManaged {
		loader = config.LoadTarget
	}
	cfg, err := loader(bytes.NewReader(payload), config.FormatFromPath(binding.Path))
	if err != nil {
		return ResolvedConfig{}, ErrConfigFileInvalid
	}
	if err := ctx.Err(); err != nil {
		return ResolvedConfig{}, err
	}
	return ResolvedConfig{Config: cfg, References: binding.References}, nil
}

func validateFileConfigBinding(binding FileConfigBinding) error {
	for _, item := range []struct {
		name string
		ref  model.ComponentRef
	}{
		{"drill_set", binding.References.DrillSet}, {"source", binding.References.Source},
		{"target_pool", binding.References.TargetPool}, {"target", binding.References.Target},
		{"policy", binding.References.Policy}, {"probe", binding.References.Probe},
	} {
		if !configReferenceText(item.ref.ID) || !configReferenceText(item.ref.Driver) ||
			!configReferenceText(item.ref.Revision) {
			return fmt.Errorf("%s requires exact non-empty id, driver, and revision", item.name)
		}
	}
	if !absoluteConfigPath(binding.Path) {
		return fmt.Errorf("path must be a clean absolute file path")
	}
	decoded, err := hex.DecodeString(binding.SHA256)
	if err != nil || len(decoded) != sha256.Size || strings.ToLower(binding.SHA256) != binding.SHA256 {
		return fmt.Errorf("sha256 must contain 64 lowercase hexadecimal characters")
	}
	return nil
}

func configReferenceText(value string) bool {
	return value != "" && len(value) <= 512 && utf8.ValidString(value) && strings.TrimSpace(value) == value &&
		strings.IndexFunc(value, unicode.IsControl) < 0
}

func absoluteConfigPath(path string) bool {
	return len(path) <= 4096 && utf8.ValidString(path) && filepath.IsAbs(path) &&
		filepath.Clean(path) == path && filepath.Dir(path) != path && strings.TrimSpace(path) == path &&
		strings.IndexFunc(path, unicode.IsControl) < 0
}

func configContext(ctx context.Context) error {
	if ctx == nil {
		return fmt.Errorf("executor configuration context is required")
	}
	return ctx.Err()
}

func readPrivateConfig(ctx context.Context, path string, limit int64) (_ []byte, returnErr error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, err := filelock.OpenPrivate(path, os.O_RDONLY)
	if err != nil {
		return nil, ErrConfigFileUnreadable
	}
	defer func() {
		if err := file.Close(); err != nil {
			returnErr = errors.Join(returnErr, ErrConfigFileUnreadable)
		}
	}()
	info, err := file.Stat()
	if err != nil || info.Size() > limit {
		return nil, ErrConfigFileUnreadable
	}
	payload, err := io.ReadAll(io.LimitReader(file, limit+1))
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, contextErr
	}
	if err != nil || int64(len(payload)) > limit {
		return nil, ErrConfigFileUnreadable
	}
	return payload, nil
}
