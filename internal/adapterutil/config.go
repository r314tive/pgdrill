package adapterutil

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

func PostgreSQLConfigSetting(name string, value string) (string, error) {
	if !postgresqlSettingName(name) {
		return "", fmt.Errorf("invalid PostgreSQL setting name %q", name)
	}
	if err := validateCommandText("PostgreSQL setting value", value); err != nil {
		return "", err
	}
	return name + " = '" + strings.ReplaceAll(value, "'", "''") + "'", nil
}

func ShellSingleQuote(value string) (string, error) {
	if err := validateCommandText("shell argument", value); err != nil {
		return "", err
	}
	if value == "" {
		return "''", nil
	}
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'", nil
}

func validateCommandText(field string, value string) error {
	if !utf8.ValidString(value) {
		return fmt.Errorf("%s must be valid UTF-8", field)
	}
	if strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return fmt.Errorf("%s must not contain control characters", field)
	}
	return nil
}

func postgresqlSettingName(value string) bool {
	if value == "" || value[0] < 'a' || value[0] > 'z' {
		return false
	}
	for index := 1; index < len(value); index++ {
		character := value[index]
		if (character < 'a' || character > 'z') &&
			(character < '0' || character > '9') &&
			character != '_' {
			return false
		}
	}
	return true
}
