package runinput

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/command"
	"github.com/r314tive/pgdrill/internal/model"
)

func TestStorageRouteIsPartOfIntent(t *testing.T) {
	for _, tc := range []struct {
		provider          map[string]string
		key, a, b, secret string
	}{
		{map[string]string{"WALG_AZ_PREFIX": "az://container/main"}, "AZURE_STORAGE_ACCOUNT", "accounta", "accountb", "AZURE_STORAGE_ACCESS_KEY"},
		{map[string]string{"WALG_AZ_PREFIX": "az://container/main", "AZURE_STORAGE_ACCOUNT": "accounta"}, "AZURE_ENDPOINT_SUFFIX", "one.invalid", "two.invalid", "AZURE_STORAGE_SAS_TOKEN"},
		{map[string]string{"WALE_AZ_PREFIX": "az://container/main", "AZURE_STORAGE_ACCOUNT": "accounta"}, "AZURE_ENVIRONMENT_NAME", "AzureChinaCloud", "AzurePublicCloud", "AZURE_STORAGE_ACCESS_KEY"},
		{map[string]string{"WALG_GS_PREFIX": "gs://bucket/main"}, "GCS_NORMALIZE_PREFIX", "true", "false", "GOOGLE_APPLICATION_CREDENTIALS"},
		{map[string]string{"WALG_S3_PREFIX": "s3://bucket/main", "AWS_REGION": "us-east-1"}, "AWS_DUAL_STACK", "true", "false", "AWS_SECRET_ACCESS_KEY"},
		{map[string]string{"WALG_S3_PREFIX": "s3://bucket/main", "AWS_REGION": "us-east-1"}, "AWS_S3_US_EAST_1_REGIONAL_ENDPOINT", "legacy", "regional", "AWS_SECRET_ACCESS_KEY"},
		{map[string]string{"WALG_SWIFT_PREFIX": "swift://container/main", "ST_AUTH_VERSION": "3", "OS_TENANT_ID": "project", "OS_REGION_NAME": "west"}, "ST_AUTH", "https://one.invalid/v3", "https://two.invalid/v3", "OS_PASSWORD"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			cfg := nativeConfig()
			cfg.Provider.Env = tc.provider
			t.Setenv(tc.key, tc.a)
			t.Setenv(tc.secret, "private-credential")
			captured := command.CaptureEnvironment()
			selection := model.BackupSelection{}
			a, err := Native(cfg, selection)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv(tc.secret, "rotated-credential")
			rotated, err := Native(cfg, selection)
			if err != nil || rotated.Digest() != a.Digest() {
				t.Fatalf("rotation changed repository: %v", err)
			}
			t.Setenv(tc.key, tc.b)
			b, err := Native(cfg, selection)
			if err != nil || a.Document().Source.ArchiveDigest == b.Document().Source.ArchiveDigest || ValidateResolvedIntent(a, b) == nil {
				t.Fatalf("accepted route drift: %v", err)
			}
			bound, spec, err := ResolveNative(cfg, selection, captured)
			expected := maps.Clone(tc.provider)
			expected[tc.key] = tc.a
			if err != nil || !maps.Equal(expected, bound.Provider.Env) || spec.Digest() != a.Digest() {
				t.Fatalf("incorrect provider snapshot: %v", err)
			}
			cfg.Target.Env = map[string]string{tc.key: tc.a}
			if _, err := Native(cfg, selection); err == nil {
				t.Fatal("target changed route")
			}
		})
	}
}

func TestRejectImplicitWALGConfiguration(t *testing.T) {
	dir := t.TempDir()
	if err := checkWALGFiles(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".walg.yaml"), []byte("sensitive"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkWALGFiles(dir); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatal("implicit file accepted or exposed")
	}
}

func TestArchiveContentIntent(t *testing.T) {
	cfg := nativeConfig()
	cfg.Provider.Env = map[string]string{"WALG_FILE_PREFIX": "/archive"}
	cfg.Provider.ArchiveContentDigest = "sha256:" + strings.Repeat("a", 64)
	bound, a, err := ResolveNative(cfg, model.BackupSelection{}, command.CaptureEnvironment())
	if err != nil {
		t.Fatal(err)
	}
	if bound.Provider.Env["WALG_DOWNLOAD_CONCURRENCY"] != "1" || len(cfg.Provider.Env) != 1 || a.Document().Source.ArchiveContentDigest != cfg.Provider.ArchiveContentDigest {
		t.Fatal("incorrect snapshot profile")
	}
	cfg.Provider.ArchiveContentDigest = "sha256:" + strings.Repeat("b", 64)
	b, err := Native(cfg, model.BackupSelection{})
	if err != nil || b.Digest() == a.Digest() || b.Document().Source.ArchiveDigest != a.Document().Source.ArchiveDigest || ValidateResolvedIntent(a, b) == nil {
		t.Fatalf("incorrect content binding: %v", err)
	}
	for _, env := range []map[string]string{
		{"WALG_FILE_PREFIX": "/archive", "WALG_DOWNLOAD_CONCURRENCY": "2"},
		{"WALG_FILE_PREFIX": "/archive", "WALG_PREFETCH_DIR": "/other"},
		{"WALG_S3_PREFIX": "s3://bucket/archive"},
	} {
		cfg.Provider.Env = env
		if _, err := Native(cfg, model.BackupSelection{}); err == nil {
			t.Fatal("unsafe archive content profile accepted")
		}
	}
	cfg.Provider.Env = nil
	t.Setenv("WALG_FILE_PREFIX", "/archive")
	t.Setenv("WALG_PREFETCH_DIR", "/shared")
	if _, err := Native(cfg, model.BackupSelection{}); err == nil {
		t.Fatal("inherited prefetch accepted")
	}
}

func TestManagedCannotIgnoreArchiveContent(t *testing.T) {
	cfg := managedConfig()
	cfg.Provider.Type = model.ProviderWALG
	cfg.Provider.ArchiveContentDigest = "sha256:" + strings.Repeat("a", 64)
	if err := cfg.ValidateTarget(); err == nil || !strings.Contains(err.Error(), "archive_content_digest") {
		t.Fatalf("managed config: %v", err)
	}
	if _, err := ManagedCNPG(cfg, true); err == nil {
		t.Fatal("managed spec dropped archive content")
	}
}

func TestVersionedIntent(t *testing.T) {
	cfg := nativeConfig()
	cfg.Provider.Env = map[string]string{"WALG_S3_PREFIX": "s3://fixture/main"}
	cfg.Provider.ObjectInventoryDigest = "sha256:" + strings.Repeat("a", 64)
	selection := model.BackupSelection{}
	a, err := Native(cfg, selection)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Provider.ObjectInventoryDigest = "sha256:" + strings.Repeat("b", 64)
	b, err := Native(cfg, selection)
	if err != nil || a.Digest() == b.Digest() || ValidateResolvedIntent(a, b) == nil {
		t.Fatalf("inventory not bound: %v", err)
	}
	if _, err := ManagedCNPG(cfg, false); err == nil {
		t.Fatal("managed inventory accepted")
	}
	for _, env := range []map[string]string{
		{"WALG_GS_PREFIX": "gs://fixture/main"},
		{"WALG_S3_PREFIX": "s3://fixture/main", "AWS_ENDPOINT": "https://other.invalid"},
		{"WALG_S3_PREFIX": "s3://fixture/main", "WALG_PREFETCH_DIR": "/other"},
	} {
		cfg.Provider.Env = env
		if _, err := Native(cfg, selection); err == nil {
			t.Fatal("accepted conflicting profile", env)
		}
	}
}
