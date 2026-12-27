package runinput

import (
	"maps"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/model"
)

func TestNativeBindsInheritedRepositoryButNotCredentials(t *testing.T) {
	cfg := nativeConfig()
	cfg.Provider.Env = map[string]string{"WALG_COMPRESSION_METHOD": "lz4"}
	cfg.Target.Env = map[string]string{"PGUSER": "alice", "PGDATABASE": "postgres"}
	t.Setenv("WALG_S3_PREFIX", "s3://bucket/main")
	t.Setenv("AWS_ENDPOINT", "http://storage-1:9000")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "never-export-this")
	captured := command.CaptureEnvironment()
	original, err := Native(cfg, model.BackupSelection{})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_SECRET_ACCESS_KEY", "another-credential")
	recovered, err := Native(cfg, model.BackupSelection{})
	if err != nil || original.Digest() != recovered.Digest() {
		t.Fatalf("credential rotation changed the spec: %v", err)
	}
	t.Setenv("AWS_ENDPOINT", "http://storage-2:9000")
	other, err := Native(cfg, model.BackupSelection{})
	if err != nil || original.Digest() == other.Digest() {
		t.Fatalf("endpoint drift not detected: %v", err)
	}
	resolved, spec, err := ResolveNative(cfg, model.BackupSelection{}, captured)
	if err != nil || spec.Digest() != original.Digest() {
		t.Fatalf("captured provider and recovery spec differ: %v", err)
	}
	if resolved.Provider.Env["AWS_ENDPOINT"] != "http://storage-1:9000" || resolved.Provider.Env["WALG_S3_PREFIX"] != "s3://bucket/main" {
		t.Fatal("provider did not receive the captured selectors")
	}
	if _, ok := resolved.Provider.Env["AWS_SECRET_ACCESS_KEY"]; ok || len(cfg.Provider.Env) != 1 {
		t.Fatal("inherited credentials exported or caller config modified")
	}
	for _, value := range []string{"s3://bucket", "storage-1", "never-export-this", "another-credential"} {
		if strings.Contains(string(spec.CanonicalJSON()), value) {
			t.Fatal("execution config leaked to spec")
		}
	}
}

func TestNativeExplicitRepositoryPreservesSpec(t *testing.T) {
	cfg := nativeConfig()
	cfg.Provider.Env = map[string]string{"WALG_FILE_PREFIX": "/archives/A"}
	t.Setenv("WALG_FILE_PREFIX", "/archives/B")
	legacy, err := nativeSpec(cfg, model.BackupSelection{})
	if err != nil {
		t.Fatal(err)
	}
	bound, spec, err := ResolveNative(cfg, model.BackupSelection{}, command.CaptureEnvironment())
	if err != nil || spec.Digest() != legacy.Digest() || !maps.Equal(bound.Provider.Env, cfg.Provider.Env) {
		t.Fatalf("explicit archive changed: %v", err)
	}
}

func TestNativeRejectsWALGRepositoryDrift(t *testing.T) {
	t.Setenv("WALG_FILE_PREFIX", "/archive/sensitive")
	for _, target := range []map[string]string{
		{"WALG_FILE_PREFIX": "/B"}, {"WALE_FILE_PREFIX": "/B"}, {"WALG_S3_PREFIX": "s3://bucket"},
		{"AWS_ENDPOINT": "https://other.invalid"}, {"HOME": "/other"}, {"WALG_CONFIG_PATH": "/B"},
		{"WALG_FILE_PREFIX=/other": "invalid-name"},
	} {
		cfg := nativeConfig()
		cfg.Target.Env = target
		if _, err := Native(cfg, model.BackupSelection{}); err == nil || strings.Contains(err.Error(), "sensitive") {
			t.Fatalf("accepted conflicting target or leaked selector: %v", err)
		}
	}
	cfg := nativeConfig()
	cfg.Target.WorkDir = "relative"
	if _, err := Native(cfg, model.BackupSelection{}); err == nil {
		t.Fatal("accepted relative target in attempt recovery")
	}
	cfg = nativeConfig()
	cfg.Provider.RedactValues = []string{"sensitive"}
	if _, err := Native(cfg, model.BackupSelection{}); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("accepted redacted repository or exposed its value: %v", err)
	}
}

func TestAssignedArchiveSurvivesReferenceResolution(t *testing.T) {
	cfg := nativeConfig()
	cfg.Provider.Env = nil
	t.Setenv("WALG_FILE_PREFIX", "/archive/a")
	assigned, err := Native(cfg, model.BackupSelection{})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("WALG_FILE_PREFIX", "/archive/b")
	resolved, err := Native(cfg, model.BackupSelection{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateResolvedIntent(assigned, resolved); err == nil {
		t.Fatal("assigned archive changed during resolution")
	}
}
