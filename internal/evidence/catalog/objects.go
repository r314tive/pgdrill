package catalog

import (
	"fmt"
	"strings"
)

// ObjectAddress is fixed so recovery can reproduce the original spec.
// A version-bound drill requires an isolated, single-user network namespace.
const ObjectAddress = "127.0.0.1:18765"

var objectSettings = map[string]string{
	"AWS_ENDPOINT":               "http://" + ObjectAddress,
	"AWS_S3_FORCE_PATH_STYLE":    "true",
	"AWS_REGION":                 "us-east-1",
	"S3_ENABLE_VERSIONING":       "disabled",
	"S3_SKIP_VALIDATION":         "true",
	"S3_RANGE_BATCH_ENABLED":     "false",
	"S3_USE_LIST_OBJECTS_V1":     "false",
	"WALG_DOWNLOAD_CONCURRENCY":  "1",
	"WALG_DOWNLOAD_FILE_RETRIES": "0",
}

// BindObjectProfile pins the local protocol settings into retained overrides.
func BindObjectProfile(effective, overrides map[string]string) error {
	for k, v := range objectSettings {
		if old, ok := effective[k]; ok && old != v {
			return fmt.Errorf("conflicting object gateway setting %s", k)
		}
		effective[k] = v
		overrides[k] = v
	}
	// WAL-G signs loopback requests with inert values. The origin receives
	// neither these headers nor the executor's own cloud credentials.
	for _, key := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"} {
		overrides[key] = "pgdrill-local-only-" + strings.ToLower(key)
		effective[key] = overrides[key]
	}
	return ValidateObjectProfile(effective)
}

func ValidateObjectProfile(env map[string]string) error {
	if !strings.HasPrefix(env["WALG_S3_PREFIX"], "s3://") {
		return fmt.Errorf("versioned objects require WALG_S3_PREFIX")
	}
	for k, v := range objectSettings {
		if env[k] != v {
			return fmt.Errorf("missing or invalid object gateway setting %s", k)
		}
	}
	for _, k := range []string{"WALG_PREFETCH_DIR", "AWS_ROLE_ARN", "S3_USE_YC_SESSION_TOKEN", "AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_S3",
		"AWS_SESSION_TOKEN", "AWS_SECURITY_TOKEN", "AWS_PROFILE", "AWS_DEFAULT_PROFILE", "S3_SSE_C", "AWS_ACCESS_KEY", "AWS_SECRET_KEY"} {
		if _, ok := env[k]; ok {
			return fmt.Errorf("unsupported object gateway override %s", k)
		}
	}
	return nil
}
