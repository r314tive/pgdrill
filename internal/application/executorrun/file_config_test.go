package executorrun

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/cnpgverify"
	"github.com/r314tive/pgdrill/internal/application/nativedrill"
	"github.com/r314tive/pgdrill/internal/model"
	"gopkg.in/yaml.v3"
)

func TestFileConfigResolverPreparesExistingNativeAndManagedEngines(t *testing.T) {
	for _, mode := range []model.DrillMode{model.DrillModeNative, model.DrillModeManaged} {
		t.Run(string(mode), func(t *testing.T) {
			var fixture executionFixture
			var resolved ResolvedConfig
			if mode == model.DrillModeNative {
				fixture = newExecutionFixture(t)
				resolved = nativeResolvedConfig(t, fixture.assignment)
			} else {
				fixture = newExecutionFixtureFromFleet(t, managedExecutionFleet())
				resolved = managedResolvedConfig(t, fixture.assignment)
			}
			resolved.Config.Provider.Env = map[string]string{"PGPASSWORD": "local-test-credential"}
			resolved.Config.Provider.RedactValues = []string{"local-test-credential"}
			resolver, manifest, _ := fileConfigFixture(t, resolved)
			preparer, err := NewEnginePreparer(resolver, nativedrill.Service{}, cnpgverify.Service{})
			if err != nil {
				t.Fatal(err)
			}
			prepared, err := preparer.Prepare(context.Background(), fixture.assignment)
			if err != nil {
				t.Fatal(err)
			}
			if prepared.Spec().Digest() != fixture.spec.Digest() {
				t.Fatal("file configuration changed assigned intent")
			}
			loaded, err := resolver.Resolve(context.Background(), fixture.assignment)
			if err != nil || loaded.Config.Provider.Env["PGPASSWORD"] != "local-test-credential" {
				t.Fatalf("local credential resolution failed: %v", err)
			}
			// A caller cannot mutate a later resolution through shared maps/slices.
			loaded.Config.Provider.Env["PGPASSWORD"] = "changed"
			loaded.Config.Probes[0].Name = "changed"
			loaded, err = resolver.Resolve(context.Background(), fixture.assignment)
			if err != nil || loaded.Config.Provider.Env["PGPASSWORD"] != "local-test-credential" ||
				loaded.Config.Probes[0].Name == "changed" {
				t.Fatalf("resolution was not independent: %v", err)
			}
			for _, path := range []string{manifest, resolved.Config.Report.Path} {
				payload, err := os.ReadFile(path)
				if errors.Is(err, os.ErrNotExist) && path == resolved.Config.Report.Path {
					continue
				}
				if err != nil || bytes.Contains(payload, []byte("local-test-credential")) {
					t.Fatalf("unexpected credential exposure in local metadata: %v", err)
				}
			}
			if bytes.Contains(prepared.Spec().CanonicalJSON(), []byte("local-test-credential")) {
				t.Fatal("credential appeared in assigned spec")
			}
		})
	}
}

func TestFileConfigResolverRequiresEveryReferenceWithoutOpeningConfig(t *testing.T) {
	fixture := newExecutionFixture(t)
	resolved := nativeResolvedConfig(t, fixture.assignment)
	_, _, binding := fileConfigFixture(t, resolved)
	if err := os.Remove(binding.Path); err != nil {
		t.Fatal(err)
	}
	refs := []struct {
		name string
		pick func(*RunReferences) *model.ComponentRef
	}{
		{"drill_set", func(r *RunReferences) *model.ComponentRef { return &r.DrillSet }},
		{"source", func(r *RunReferences) *model.ComponentRef { return &r.Source }},
		{"target_pool", func(r *RunReferences) *model.ComponentRef { return &r.TargetPool }},
		{"target", func(r *RunReferences) *model.ComponentRef { return &r.Target }},
		{"policy", func(r *RunReferences) *model.ComponentRef { return &r.Policy }},
		{"probe", func(r *RunReferences) *model.ComponentRef { return &r.Probe }},
	}
	for _, ref := range refs {
		for _, field := range []string{"id", "driver", "revision"} {
			t.Run(ref.name+"/"+field, func(t *testing.T) {
				changed := binding
				component := ref.pick(&changed.References)
				switch field {
				case "id":
					component.ID += "-other"
				case "driver":
					component.Driver += "-other"
				case "revision":
					component.Revision = "sha256:" + strings.Repeat("f", 64)
				}
				resolver := loadFileConfigBindings(t, changed)
				if _, err := resolver.Resolve(context.Background(), fixture.assignment); !errors.Is(err, ErrConfigBindingMissing) {
					t.Fatalf("Resolve() error = %v", err)
				}
			})
		}
	}
	resolver := loadFileConfigBindings(t, binding)
	if _, err := resolver.Resolve(context.Background(), fixture.assignment); !errors.Is(err, ErrConfigFileUnreadable) {
		t.Fatalf("matching missing file error = %v", err)
	}
}

func TestFileConfigResolverPinsRawBytesAndRequiresExplicitReload(t *testing.T) {
	fixture := newExecutionFixture(t)
	resolver, manifestPath, binding := fileConfigFixture(t, nativeResolvedConfig(t, fixture.assignment))
	original := readFileConfigTest(t, binding.Path)
	changed := append(append([]byte(nil), original...), '\n')
	writeFileConfigTest(t, binding.Path, changed)
	if _, err := resolver.Resolve(context.Background(), fixture.assignment); !errors.Is(err, ErrConfigFileChanged) {
		t.Fatalf("changed byte error = %v", err)
	}
	binding.SHA256 = fileConfigTestDigest(changed)
	writeFileConfigManifest(t, manifestPath, binding)
	if _, err := resolver.Resolve(context.Background(), fixture.assignment); !errors.Is(err, ErrConfigFileChanged) {
		t.Fatalf("manifest changed an existing resolver: %v", err)
	}
	reloaded, err := LoadFileConfigResolver(context.Background(), manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reloaded.Resolve(context.Background(), fixture.assignment); err != nil {
		t.Fatal(err)
	}
	writeFileConfigTest(t, binding.Path, original)
	if _, err := resolver.Resolve(context.Background(), fixture.assignment); err != nil {
		t.Fatal(err)
	}
}

func TestFileConfigResolverLoadsYAMLAndIgnoresUnselectedFiles(t *testing.T) {
	fixture := newExecutionFixture(t)
	resolved := nativeResolvedConfig(t, fixture.assignment)
	payload, err := yaml.Marshal(resolved.Config)
	if err != nil {
		t.Fatal(err)
	}
	binding := FileConfigBinding{
		References: resolved.References,
		Path:       filepath.Join(t.TempDir(), "engine.yaml"),
		SHA256:     fileConfigTestDigest(payload),
	}
	writeFileConfigTest(t, binding.Path, payload)
	unselected := binding
	unselected.References.Source.ID += "-unselected"
	unselected.Path = filepath.Join(t.TempDir(), "does-not-exist.yaml")
	resolver := loadFileConfigBindings(t, unselected, binding)
	preparer, err := NewEnginePreparer(resolver, nativedrill.Service{}, cnpgverify.Service{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := preparer.Prepare(context.Background(), fixture.assignment); err != nil {
		t.Fatal(err)
	}
}

func TestFileConfigResolverRejectsPrivateFileFailuresWithoutLeakingInput(t *testing.T) {
	fixture := newExecutionFixture(t)
	const sensitive = "unpublished-test-value"
	for _, test := range []struct {
		name string
		edit func(*testing.T, *FileConfigBinding)
		want error
	}{
		{"invalid json", func(t *testing.T, b *FileConfigBinding) {
			payload := []byte(`{"` + sensitive + `":true}`)
			writeFileConfigTest(t, b.Path, payload)
			b.SHA256 = fileConfigTestDigest(payload)
		}, ErrConfigFileInvalid},
		{"semantic error", func(t *testing.T, b *FileConfigBinding) {
			payload := []byte(`{"provider":{"type":"` + sensitive + `"}}`)
			writeFileConfigTest(t, b.Path, payload)
			b.SHA256 = fileConfigTestDigest(payload)
		}, ErrConfigFileInvalid},
		{"invalid yaml", func(t *testing.T, b *FileConfigBinding) {
			payload := []byte("provider:\n  type: " + sensitive + "\n")
			b.Path = filepath.Join(t.TempDir(), "invalid.yaml")
			writeFileConfigTest(t, b.Path, payload)
			b.SHA256 = fileConfigTestDigest(payload)
		}, ErrConfigFileInvalid},
		{"oversized", func(t *testing.T, b *FileConfigBinding) {
			file, err := os.OpenFile(b.Path, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			err = file.Truncate(4<<20 + 1)
			closeErr := file.Close()
			if err != nil || closeErr != nil {
				t.Fatalf("create oversized fixture: %v %v", err, closeErr)
			}
		}, ErrConfigFileUnreadable},
		{"directory", func(t *testing.T, b *FileConfigBinding) { b.Path = t.TempDir() }, ErrConfigFileUnreadable},
		{"symlink", func(t *testing.T, b *FileConfigBinding) {
			link := b.Path + ".link"
			if err := os.Symlink(b.Path, link); err != nil {
				t.Skipf("symbolic links unavailable: %v", err)
			}
			b.Path = link
		}, ErrConfigFileUnreadable},
		{"public permissions", func(t *testing.T, b *FileConfigBinding) {
			if runtime.GOOS == "windows" {
				t.Skip("Windows privacy is enforced by DACL, not chmod")
			}
			if err := os.Chmod(b.Path, 0o644); err != nil {
				t.Fatal(err)
			}
		}, ErrConfigFileUnreadable},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, _, binding := fileConfigFixture(t, nativeResolvedConfig(t, fixture.assignment))
			test.edit(t, &binding)
			resolver := loadFileConfigBindings(t, binding)
			result, err := resolver.Resolve(context.Background(), fixture.assignment)
			if !errors.Is(err, test.want) || !reflect.DeepEqual(result, ResolvedConfig{}) {
				t.Fatalf("Resolve() returned unexpected result/error: %v", err)
			}
			if strings.Contains(err.Error(), sensitive) || strings.Contains(err.Error(), binding.Path) {
				t.Fatal("resolution error exposed private input")
			}
		})
	}
}

func TestFileConfigResolverValidatesManifestAndContext(t *testing.T) {
	fixture := newExecutionFixture(t)
	resolver, manifestPath, binding := fileConfigFixture(t, nativeResolvedConfig(t, fixture.assignment))
	validManifest := FileConfigManifest{SchemaVersion: FileConfigSchemaVersion, Bindings: []FileConfigBinding{binding}}
	for _, test := range []struct {
		name string
		edit func(*FileConfigManifest)
	}{
		{"schema", func(m *FileConfigManifest) { m.SchemaVersion = "future" }},
		{"empty", func(m *FileConfigManifest) { m.Bindings = nil }},
		{"too many", func(m *FileConfigManifest) { m.Bindings = make([]FileConfigBinding, MaxFileConfigBindings+1) }},
		{"duplicate", func(m *FileConfigManifest) { m.Bindings = append(m.Bindings, binding) }},
		{"relative", func(m *FileConfigManifest) { m.Bindings[0].Path = "config.yaml" }},
		{"unclean", func(m *FileConfigManifest) { m.Bindings[0].Path += "/../config.yaml" }},
		{"no digest", func(m *FileConfigManifest) { m.Bindings[0].SHA256 = "" }},
		{"uppercase digest", func(m *FileConfigManifest) { m.Bindings[0].SHA256 = strings.Repeat("A", 64) }},
		{"nonhex digest", func(m *FileConfigManifest) { m.Bindings[0].SHA256 = strings.Repeat("g", 64) }},
		{"short digest", func(m *FileConfigManifest) { m.Bindings[0].SHA256 = "aa" }},
		{"missing reference", func(m *FileConfigManifest) { m.Bindings[0].References.Policy = model.ComponentRef{} }},
		{"padded reference", func(m *FileConfigManifest) { m.Bindings[0].References.Source.ID += " " }},
		{"control reference", func(m *FileConfigManifest) { m.Bindings[0].References.Target.Revision += "\n" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := validManifest
			m.Bindings = append([]FileConfigBinding(nil), validManifest.Bindings...)
			test.edit(&m)
			payload, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "bindings.json")
			writeFileConfigTest(t, path, payload)
			if _, err := LoadFileConfigResolver(context.Background(), path); err == nil {
				t.Fatal("invalid manifest accepted")
			}
		})
	}
	validJSON := readFileConfigTest(t, manifestPath)
	for _, payload := range [][]byte{
		[]byte(`{"unpublished-manifest-field":true}`),
		append(append([]byte(nil), validJSON...), []byte(`{}`)...),
		bytes.Replace(validJSON, []byte(`"bindings":`), []byte(`"schema_version":"duplicate","bindings":`), 1),
		bytes.Repeat([]byte(" "), MaxFileConfigBytes+1),
	} {
		path := filepath.Join(t.TempDir(), "bindings.json")
		writeFileConfigTest(t, path, payload)
		if _, err := LoadFileConfigResolver(context.Background(), path); err == nil || strings.Contains(err.Error(), "unpublished-manifest-field") {
			t.Fatalf("invalid manifest/error disclosure: %v", err)
		}
	}
	var nilContext context.Context
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, ctx := range []context.Context{nilContext, canceled} {
		if _, err := LoadFileConfigResolver(ctx, manifestPath); err == nil {
			t.Fatal("invalid context accepted by manifest loader")
		}
		if _, err := resolver.Resolve(ctx, fixture.assignment); err == nil {
			t.Fatal("invalid context accepted by resolver")
		}
	}
	for _, path := range []string{"", "bindings.json", string(filepath.Separator), filepath.Join(t.TempDir(), "missing.json")} {
		if _, err := LoadFileConfigResolver(context.Background(), path); err == nil {
			t.Fatal("invalid manifest path accepted")
		}
	}
	if _, err := resolver.Resolve(context.Background(), attemptdispatch.Assignment{}); err == nil {
		t.Fatal("invalid assignment accepted")
	}
	var nilResolver *FileConfigResolver
	if _, err := nilResolver.Resolve(context.Background(), fixture.assignment); err == nil {
		t.Fatal("nil resolver accepted")
	}
}

func TestFileConfigResolverConcurrentIndependentReads(t *testing.T) {
	fixture := newExecutionFixture(t)
	resolver, _, _ := fileConfigFixture(t, nativeResolvedConfig(t, fixture.assignment))
	var workers sync.WaitGroup
	for range 12 {
		workers.Go(func() {
			resolved, err := resolver.Resolve(context.Background(), fixture.assignment)
			if err != nil || resolved.References != referencesOf(fixture.assignment.Admission.Run) {
				t.Errorf("concurrent Resolve(): %v", err)
			}
		})
	}
	workers.Wait()
}

func TestFileConfigResolverStillRejectsPinnedIntentDrift(t *testing.T) {
	fixture := newExecutionFixture(t)
	resolved := nativeResolvedConfig(t, fixture.assignment)
	resolved.Config.Cluster.Name = "different-cluster"
	resolver, _, _ := fileConfigFixture(t, resolved)
	preparer, err := NewEnginePreparer(resolver, nativedrill.Service{}, cnpgverify.Service{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := preparer.Prepare(context.Background(), fixture.assignment); err == nil {
		t.Fatal("pinned file bypassed engine intent check")
	}
}

func fileConfigFixture(t *testing.T, resolved ResolvedConfig) (*FileConfigResolver, string, FileConfigBinding) {
	t.Helper()
	dir := t.TempDir()
	payload, err := json.Marshal(resolved.Config)
	if err != nil {
		t.Fatal(err)
	}
	binding := FileConfigBinding{References: resolved.References, Path: filepath.Join(dir, "engine.json"), SHA256: fileConfigTestDigest(payload)}
	writeFileConfigTest(t, binding.Path, payload)
	manifest := filepath.Join(dir, "bindings.json")
	writeFileConfigManifest(t, manifest, binding)
	resolver, err := LoadFileConfigResolver(context.Background(), manifest)
	if err != nil {
		t.Fatal(err)
	}
	return resolver, manifest, binding
}

func loadFileConfigBindings(t *testing.T, bindings ...FileConfigBinding) *FileConfigResolver {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bindings.json")
	writeFileConfigManifest(t, path, bindings...)
	resolver, err := LoadFileConfigResolver(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return resolver
}

func writeFileConfigManifest(t *testing.T, path string, bindings ...FileConfigBinding) {
	t.Helper()
	payload, err := json.Marshal(FileConfigManifest{SchemaVersion: FileConfigSchemaVersion, Bindings: bindings})
	if err != nil {
		t.Fatal(err)
	}
	writeFileConfigTest(t, path, payload)
}

func writeFileConfigTest(t *testing.T, path string, payload []byte) {
	t.Helper()
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFileConfigTest(t *testing.T, path string) []byte {
	t.Helper()
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func fileConfigTestDigest(payload []byte) string {
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:])
}
