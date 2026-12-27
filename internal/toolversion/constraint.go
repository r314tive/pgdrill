package toolversion

import (
	"fmt"
	"strconv"
	"strings"
)

// WALGSelectedBackupV6 is pinned to the native v6 report contract. A new
// admission floor must not change the meaning of previously issued proofs.
func WALGSelectedBackupV6() Constraint {
	return Constraint{
		Profile:          "wal_verify.selected_backup",
		Minimum:          "3.0.8",
		MaximumExclusive: "4.0.0",
		TokenIndex:       2,
	}
}

type Constraint struct {
	Profile          string
	Minimum          string
	MaximumExclusive string
	TokenIndex       int
}

type toolVersion struct {
	major int
	minor int
	patch int
}

func (c Constraint) String() string {
	parts := make([]string, 0, 2)
	if c.Minimum != "" {
		parts = append(parts, ">="+c.Minimum)
	}
	if c.MaximumExclusive != "" {
		parts = append(parts, "<"+c.MaximumExclusive)
	}
	return strings.Join(parts, ",")
}

func (c Constraint) Check(raw string) (string, error) {
	if c.Profile == WALGSelectedBackupV6().Profile && !strings.HasPrefix(raw, "wal-g version ") {
		return "", fmt.Errorf("expected wal-g version output")
	}
	version, err := parseToolVersionOutput(raw, c.TokenIndex)
	if err != nil {
		return "", err
	}
	if c.Minimum != "" {
		minimum, err := parseCanonicalToolVersion(c.Minimum)
		if err != nil {
			return version.String(), fmt.Errorf("invalid minimum version %q: %w", c.Minimum, err)
		}
		if version.compare(minimum) < 0 {
			return version.String(), fmt.Errorf("version %s does not satisfy %s", version, c)
		}
	}
	if c.MaximumExclusive != "" {
		maximum, err := parseCanonicalToolVersion(c.MaximumExclusive)
		if err != nil {
			return version.String(), fmt.Errorf("invalid exclusive maximum version %q: %w", c.MaximumExclusive, err)
		}
		if version.compare(maximum) >= 0 {
			return version.String(), fmt.Errorf("version %s does not satisfy %s", version, c)
		}
	}
	if c.Minimum == "" && c.MaximumExclusive == "" {
		return version.String(), fmt.Errorf("version constraint has no bounds")
	}
	return version.String(), nil
}

func parseToolVersionOutput(raw string, tokenIndex int) (toolVersion, error) {
	if tokenIndex < 0 {
		return toolVersion{}, fmt.Errorf("version token index must not be negative")
	}
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return toolVersion{}, fmt.Errorf("version output is empty")
	}
	if tokenIndex >= len(fields) {
		return toolVersion{}, fmt.Errorf("version output has no token at index %d", tokenIndex)
	}
	return parseToolVersionToken(fields[tokenIndex])
}

func parseCanonicalToolVersion(value string) (toolVersion, error) {
	version, err := parseToolVersionToken(value)
	if err != nil {
		return toolVersion{}, err
	}
	if version.String() != value {
		return toolVersion{}, fmt.Errorf("version must use major.minor.patch form")
	}
	return version, nil
}

func parseToolVersionToken(value string) (toolVersion, error) {
	value = strings.TrimPrefix(strings.TrimSpace(value), "v")
	parts := strings.Split(value, ".")
	if len(parts) != 2 && len(parts) != 3 {
		return toolVersion{}, fmt.Errorf("version %q must start with major.minor or major.minor.patch", value)
	}
	values := [3]int{}
	for index, part := range parts {
		if part == "" || !asciiDigits(part) {
			return toolVersion{}, fmt.Errorf("version %q contains a non-numeric component", value)
		}
		parsed, err := strconv.Atoi(part)
		if err != nil {
			return toolVersion{}, fmt.Errorf("parse version %q: %w", value, err)
		}
		values[index] = parsed
	}
	return toolVersion{major: values[0], minor: values[1], patch: values[2]}, nil
}

func asciiDigits(value string) bool {
	for index := 0; index < len(value); index++ {
		if value[index] < '0' || value[index] > '9' {
			return false
		}
	}
	return true
}

func (v toolVersion) String() string {
	return fmt.Sprintf("%d.%d.%d", v.major, v.minor, v.patch)
}

func (v toolVersion) compare(other toolVersion) int {
	left := [3]int{v.major, v.minor, v.patch}
	right := [3]int{other.major, other.minor, other.patch}
	for index := range left {
		switch {
		case left[index] < right[index]:
			return -1
		case left[index] > right[index]:
			return 1
		}
	}
	return 0
}
