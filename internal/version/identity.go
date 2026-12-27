package version

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// ValidateBuildIdentity accepts exactly the identity shape emitted by String
// for either the unlinked development default or a versioned build. Dirty
// integration builds retain their explicit -dirty commit suffix.
func ValidateBuildIdentity(value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("is required")
	}
	if value != strings.TrimSpace(value) || !utf8.ValidString(value) {
		return fmt.Errorf("must be canonical UTF-8 without surrounding whitespace")
	}
	const prefix = "pgdrill "
	if !strings.HasPrefix(value, prefix) || !strings.HasSuffix(value, ")") {
		return buildIdentityShapeError()
	}
	versionValue, build, found := strings.Cut(
		strings.TrimSuffix(strings.TrimPrefix(value, prefix), ")"),
		" (",
	)
	if !found {
		return buildIdentityShapeError()
	}
	commit, date, found := strings.Cut(build, ", ")
	if !found || strings.Contains(date, ", ") {
		return buildIdentityShapeError()
	}
	if versionValue == "0.0.0" || commit == "unknown" || date == "unknown" {
		if versionValue == "0.0.0" && commit == "unknown" && date == "unknown" {
			return nil
		}
		return fmt.Errorf("unknown build fields are allowed only for %q", "pgdrill 0.0.0 (unknown, unknown)")
	}
	if err := Validate(versionValue); err != nil {
		return fmt.Errorf("invalid release version: %w", err)
	}
	commitValue := strings.TrimSuffix(commit, "-dirty")
	if len(commitValue) < 7 || len(commitValue) > 64 || !isLowerHex(commitValue) {
		return fmt.Errorf("commit must be 7 to 64 lowercase hexadecimal characters, optionally suffixed by -dirty")
	}
	if _, err := time.Parse(time.RFC3339, date); err != nil {
		return fmt.Errorf("build date must be RFC3339: %w", err)
	}
	return nil
}

func buildIdentityShapeError() error {
	return fmt.Errorf("must use version.String() form %q", "pgdrill <version> (<commit>, <RFC3339 date>)")
}

func isLowerHex(value string) bool {
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return value != ""
}
