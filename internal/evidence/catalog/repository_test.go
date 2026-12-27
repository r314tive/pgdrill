package catalog_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/evidence/catalog"
)

func TestWALGRepository(t *testing.T) {
	for _, repo := range []map[string]string{
		nil,
		{"WALG_FILE_PREFIX": "/archives/main"},
		{"WALE_FILE_PREFIX": "/archives/main/"},
		{"WALG_GS_PREFIX": "gs://bucket/data"},
		{"WALE_S3_PREFIX": "s3://bucket", "AWS_DEFAULT_REGION": "us-east-1"},
		{"WALG_S3_PREFIX": "s3://bucket/data", "AWS_ENDPOINT": "http://minio:9000", "AWS_REGION": "us-east-1", "AWS_S3_FORCE_PATH_STYLE": "true"},
	} {
		env := map[string]string{"PGUSER": "target", "AWS_ACCESS_KEY_ID": "sensitive", "AWS_SECRET_ACCESS_KEY": "sensitive", "WALG_COMPRESSION_METHOD": "lz4"}
		maps.Copy(env, repo)
		got, err := catalog.WALGRepository(env)
		if err != nil || !maps.Equal(repo, got) || (repo == nil) != (got == nil) {
			t.Fatalf("repository = %v, %v, want %v", got, err, repo)
		}
	}
}

func TestWALGRepositoryRejectsAmbiguousSelectors(t *testing.T) {
	for _, env := range []map[string]string{
		{"WALG_PREFIX": "s3://bucket"},
		{"WALG__PREFIX": "s3://bucket"},
		{"WALG_FILE_PREFIX": ""},
		{"WALG_FILE_PREFIX": "relative"},
		{"WALG_FAKE_PREFIX": "fake://archive"},
		{"WALG_FILE_PREFIX": "/archive", "WALG_FAILOVER_STORAGES": "other"},
		{"WALG_FILE_PREFIX": "/archive/alias/../other"},
		{"WALG_FILE_PREFIX": "/[REDACTED]/subdir"},
		{"WALG_FILE_PREFIX": "/[RESOLVED_AT_EXECUTOR]"},
		{"WALG_FILE_PREFIX": "/repo", "WALE_FILE_PREFIX": "/repo"},
		{"WALG_FILE_PREFIX": "/repo", "WALG_S3_PREFIX": "s3://bucket"},
		{"WALG_S3_PREFIX": "s3://sensitive:pass@bucket"},
		{"WALG_S3_PREFIX": "s3://bucket?access=sensitive"},
		{"WALG_S3_PREFIX": "s3://bucket#sensitive"},
		{"WALG_S3_PREFIX": "s3://bucket", "AWS_ENDPOINT": "https://sensitive@host"},
		{"WALG_S3_PREFIX": "s3://bucket", "AWS_ENDPOINT": "https://host?sensitive"},
		{"WALG_S3_PREFIX": "s3://bucket", "AWS_ENDPOINT_URL": "[REDACTED]"},
		{"WALG_S3_PREFIX": "s3://bucket", "AWS_REGION": "https://sensitive@host"},
	} {
		if got, err := catalog.WALGRepository(env); err == nil || got != nil || strings.Contains(err.Error(), "sensitive") {
			t.Errorf("accepted or exposed invalid repository %v", env)
		}
	}
}

func TestRejectUnprovableStorage(t *testing.T) {
	swift := map[string]string{"WALG_SWIFT_PREFIX": "swift://container/path", "ST_AUTH": "https://auth.invalid/v3", "ST_AUTH_VERSION": "3", "OS_TENANT_ID": "project", "OS_REGION_NAME": "east"}
	for _, tc := range []struct {
		env  map[string]string
		keys []string
	}{
		{map[string]string{"WALG_AZ_PREFIX": "az://container/data", "AZURE_STORAGE_ACCOUNT": "account"}, []string{"AZURE_STORAGE_ACCOUNT", "AZURE_ENDPOINT_SUFFIX", "AZURE_ENVIRONMENT_NAME", "WALE_AZURE_ENDPOINT_SUFFIX", "WALG_AZURE_STORAGE_ACCOUNT"}},
		{map[string]string{"WALG_S3_PREFIX": "s3://bucket"}, []string{"S3_ENDPOINT_SOURCE", "S3_ENDPOINT_PORT", "S3_REQUEST_ADDITIONAL_HEADERS", "WALE_AWS_ENDPOINT", "WALG_S3_ENDPOINT_SOURCE", "AWS_SDK_LOAD_CONFIG", "AWS_DUAL_STACK"}},
		{map[string]string{"WALG_GS_PREFIX": "gs://bucket/data"}, []string{"STORAGE_EMULATOR_HOST", "WALG_GCS_NORMALIZE_PREFIX", "GCS_NORMALIZE_PREFIX"}},
		{swift, []string{"OS_AUTH_URL", "OS_PROJECT_ID", "OS_TENANT_NAME", "OS_STORAGE_URL", "OS_AUTH_TOKEN", "GOSWIFT_INTERNAL", "OS_APPLICATION_CREDENTIAL_ID", "OS_TRUST_ID", "ST_AUTH", "ST_AUTH_VERSION", "OS_REGION_NAME", "OS_TENANT_ID"}},
	} {
		for _, key := range tc.keys {
			env := maps.Clone(tc.env)
			env[key] = "https://secret@host.invalid/?sensitive"
			if got, err := catalog.WALGRepository(env); got != nil || err == nil || strings.Contains(err.Error(), "sensitive") {
				t.Errorf("accepted or exposed %s", key)
			}
		}
	}
	for _, env := range []map[string]string{
		{"WALG_AZ_PREFIX": "az://container/main"},
		{"WALG_AZ_PREFIX": "az://container/main", "AZURE_STORAGE_ACCOUNT": "account", "AZURE_ENVIRONMENT_NAME": "AzurePublicCloud", "AZURE_ENDPOINT_SUFFIX": "example.invalid"},
		{"WALG_GS_PREFIX": "gs://bucket", "GCS_NORMALIZE_PREFIX": "false"},
		{"WALG_SWIFT_PREFIX": "swift://container/main"},
		{"WALG_FILE_PREFIX": "/archives", "WALG_CONFIG_PATH": "/config"},
	} {
		if _, err := catalog.WALGRepository(env); err == nil {
			t.Fatal("accepted ambiguous route")
		}
	}
}
