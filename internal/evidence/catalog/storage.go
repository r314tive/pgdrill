package catalog

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

var (
	accountName = regexp.MustCompile("^[a-z0-9]{3,24}$")
	dnsSuffix   = regexp.MustCompile("^[A-Za-z0-9-]+([.][A-Za-z0-9-]+)*$")
)

// bindStorage admits only public routing inputs. WAL-G's storage adapter
// tries KEY, WALG_KEY and WALE_KEY. Reject aliases instead of depending on
// precedence or accidentally exporting an inherited credential.
func bindStorage(env, repo map[string]string, backend, prefix string) error {
	for name := range env {
		if strings.HasPrefix(name, "WALG_") || strings.HasPrefix(name, "WALE_") {
			if _, selected := repo[name]; !selected && StorageEnvironment(name[5:]) {
				return fmt.Errorf("WAL-G storage settings require unprefixed provider variable names")
			}
		}
	}
	if _, ok := env["WALG_CONFIG_PATH"]; ok {
		return fmt.Errorf("WAL-G requires environment-only storage configuration")
	}
	var selectors, unsupported []string
	switch backend {
	case "S3":
		selectors = []string{
			"AWS_DUAL_STACK", "AWS_USE_DUALSTACK_ENDPOINT", "AWS_USE_FIPS_ENDPOINT",
			"AWS_S3_US_EAST_1_REGIONAL_ENDPOINT", "AWS_S3_USE_ARN_REGION",
		}
		unsupported = []string{
			"S3_ENDPOINT_SOURCE", "S3_ENDPOINT_PORT", "S3_REQUEST_ADDITIONAL_HEADERS",
			"AWS_SDK_LOAD_CONFIG", "AWS_ENDPOINT_URL_S3",
		}
		if v, ok := env["AWS_S3_FORCE_PATH_STYLE"]; ok && !boolean(v) {
			return fmt.Errorf("invalid AWS_S3_FORCE_PATH_STYLE")
		}
	case "GS":
		selectors = []string{"GCS_NORMALIZE_PREFIX"}
		// The SDK can route reads and listing through different transports.
		unsupported = []string{"STORAGE_EMULATOR_HOST"}
		if env["GCS_NORMALIZE_PREFIX"] == "false" {
			u, err := url.Parse(prefix)
			if err != nil || u.Path == "" {
				return fmt.Errorf("unnormalized GS prefix requires a path")
			}
		}
	case "AZ":
		if env["AZURE_STORAGE_ACCOUNT"] == "" {
			return fmt.Errorf("WAL-G AZ requires a valid AZURE_STORAGE_ACCOUNT")
		}
		selectors = []string{"AZURE_STORAGE_ACCOUNT", "AZURE_ENDPOINT_SUFFIX", "AZURE_ENVIRONMENT_NAME"}
		if env["AZURE_ENDPOINT_SUFFIX"] != "" && env["AZURE_ENVIRONMENT_NAME"] != "" {
			return fmt.Errorf("choose either Azure environment or endpoint suffix")
		}
	case "SWIFT":
		// ncw/swift reads ST_AUTH directly. OS_AUTH_URL cannot be retained
		// in command evidence. A project ID avoids name/domain fallbacks.
		selectors = []string{"ST_AUTH", "ST_AUTH_VERSION", "OS_TENANT_ID", "OS_REGION_NAME", "OS_ENDPOINT_TYPE"}
		unsupported = []string{
			"OS_AUTH_URL", "OS_STORAGE_URL", "OS_AUTH_TOKEN",
			"OS_TRUST_ID", "OS_APPLICATION_CREDENTIAL_ID", "OS_APPLICATION_CREDENTIAL_NAME",
			"OS_APPLICATION_CREDENTIAL_SECRET", "GOSWIFT_INTERNAL", "OS_PROJECT_NAME",
			"OS_PROJECT_ID", "OS_TENANT_NAME", "OS_PROJECT_DOMAIN_NAME",
			"OS_PROJECT_DOMAIN_ID",
		}
		for _, key := range []string{"ST_AUTH", "ST_AUTH_VERSION", "OS_TENANT_ID", "OS_REGION_NAME"} {
			if env[key] == "" {
				return fmt.Errorf("WAL-G Swift requires %s", key)
			}
		}
	}
	for _, key := range unsupported {
		if _, ok := env[key]; ok {
			return fmt.Errorf("unsupported WAL-G routing setting %s", key)
		}
	}
	for _, key := range selectors {
		v, ok := env[key]
		if !ok {
			continue
		}
		if !selectorText(v) || !validSelector(key, v) {
			return fmt.Errorf("invalid WAL-G routing setting %s", key)
		}
		repo[key] = v
	}
	return nil
}

func boolean(value string) bool { return value == "true" || value == "false" }

func validSelector(key, value string) bool {
	switch key {
	case "AWS_S3_US_EAST_1_REGIONAL_ENDPOINT":
		return value == "legacy" || value == "regional"
	case "AZURE_ENVIRONMENT_NAME":
		return value == "AzurePublicCloud" || value == "AzureChinaCloud" || value == "AzureGermanCloud" || value == "AzureUSGovernmentCloud"
	case "AZURE_ENDPOINT_SUFFIX":
		return dnsSuffix.MatchString(value)
	case "AZURE_STORAGE_ACCOUNT":
		return accountName.MatchString(value)
	case "OS_TENANT_ID", "OS_REGION_NAME":
		return selectorLabel(value)
	case "ST_AUTH":
		return repositoryURL(value, "HTTP")
	case "ST_AUTH_VERSION":
		return value == "2" || value == "3"
	case "OS_ENDPOINT_TYPE":
		return value == "public" || value == "internal" || value == "admin"
	case "AWS_DUAL_STACK", "AWS_USE_DUALSTACK_ENDPOINT", "AWS_USE_FIPS_ENDPOINT", "AWS_S3_USE_ARN_REGION", "GCS_NORMALIZE_PREFIX":
		return boolean(value)
	default:
		return false
	}
}

// StorageEnvironment also covers credentials and SDK-specific settings
// that must never be overridden just for fetch or postmaster startup.
func StorageEnvironment(name string) bool {
	for _, prefix := range []string{"AWS_", "S3_", "AZURE_", "GCS_", "GOOGLE_", "OS_", "ST_", "GOSWIFT_"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return name == "STORAGE_EMULATOR_HOST"
}
