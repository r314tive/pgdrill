package catalog

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// WALGRepository extracts the repository selectors from either process
// overrides or retained command evidence. An absent selector is not proof of
// a repository. Never include a value in an error: inputs may contain secrets.
func WALGRepository(env map[string]string) (map[string]string, error) {
	return repositorySelectors(env, true)
}

// v4 and v5 recorded only the prefix and a subset of S3 settings.
func repositorySelectors(env map[string]string, strict bool) (map[string]string, error) {
	if env["WALG_FAILOVER_STORAGES"] != "" {
		return nil, fmt.Errorf("WAL-G source proof requires a single storage")
	}
	var prefix, backend string
	for name := range env {
		if !(strings.HasPrefix(name, "WALG_") || strings.HasPrefix(name, "WALE_")) || !strings.HasSuffix(name, "_PREFIX") {
			continue
		}
		if prefix != "" {
			return nil, fmt.Errorf("WAL-G requires a single repository prefix")
		}
		prefix = name
		var ok bool
		backend, ok = strings.CutSuffix(name[len("WALG_"):], "_PREFIX")
		if !ok || backend == "" {
			return nil, fmt.Errorf("WAL-G repository prefix must specify a storage backend")
		}
	}
	if prefix == "" {
		return nil, nil
	}
	value := env[prefix]
	if !selectorText(value) {
		return nil, fmt.Errorf("WAL-G repository prefix is empty, redacted or invalid")
	}
	if backend == "FILE" {
		clean := filepath.Clean(value)
		if !filepath.IsAbs(value) || (value != clean && value != clean+"/") {
			return nil, fmt.Errorf("WAL-G file repository requires a clean absolute path")
		}
	} else if backend == "HTTP" || !repositoryURL(value, backend) {
		return nil, fmt.Errorf("WAL-G repository requires an absolute storage URI without credentials or query parameters")
	}
	repository := map[string]string{prefix: value}
	if strict {
		if err := bindStorage(env, repository, backend, value); err != nil {
			return nil, err
		}
	}
	if backend != "S3" {
		return repository, nil
	}
	// AWS_ENDPOINT_URL is a sensitive field in command evidence, so it
	// cannot distinguish two endpoints after redaction.
	if _, ok := env["AWS_ENDPOINT_URL"]; ok {
		return nil, fmt.Errorf("WAL-G S3 requires an unambiguous endpoint, use AWS_ENDPOINT")
	}
	for _, name := range []string{"AWS_ENDPOINT", "AWS_ENDPOINT_URL_S3", "AWS_REGION", "AWS_DEFAULT_REGION", "AWS_S3_FORCE_PATH_STYLE"} {
		if v, ok := env[name]; ok {
			if !selectorText(v) || !s3Selector(name, v) {
				return nil, fmt.Errorf("WAL-G S3 repository selector %s is empty, redacted or invalid", name)
			}
			repository[name] = v
		}
	}
	return repository, nil
}

func s3Selector(name, value string) bool {
	if strings.HasPrefix(name, "AWS_ENDPOINT") {
		return repositoryURL(value, "HTTP")
	}
	return selectorLabel(value)
}

func selectorLabel(value string) bool {
	for _, c := range value {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func selectorText(value string) bool {
	return value != "" && strings.TrimSpace(value) == value && utf8.ValidString(value) &&
		strings.IndexFunc(value, unicode.IsControl) < 0 && !strings.Contains(value, "[REDACTED]") &&
		!strings.Contains(value, "[RESOLVED_AT_EXECUTOR]")
}

func repositoryURL(value, backend string) bool {
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(value, "?#") {
		return false
	}
	switch backend {
	case "HTTP":
		return u.Scheme == "http" || u.Scheme == "https"
	case "S3":
		return u.Scheme == "s3"
	case "GS", "AZ", "SWIFT":
		return u.Scheme == strings.ToLower(backend)
	default:
		return false
	}
}

// RepositoryDigest binds only public selectors returned by WALGRepository.
func RepositoryDigest(repository map[string]string) string {
	if len(repository) == 0 {
		return ""
	}
	data, _ := json.Marshal(repository)
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data))
}
