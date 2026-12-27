package adapterutil

import (
	"strings"
	"testing"
)

func TestPostgreSQLConfigSettingQuotesLiteral(t *testing.T) {
	got, err := PostgreSQLConfigSetting("restore_command", "'/opt/barman' get-wal 'main' \"%f\" > \"%p\"")
	if err != nil {
		t.Fatalf("PostgreSQLConfigSetting() error = %v", err)
	}
	want := "restore_command = '''/opt/barman'' get-wal ''main'' \"%f\" > \"%p\"'"
	if got != want {
		t.Fatalf("PostgreSQLConfigSetting() = %q, want %q", got, want)
	}
}

func TestPostgreSQLConfigSettingRejectsUnsafeText(t *testing.T) {
	tests := []struct {
		name  string
		value string
	}{
		{name: "empty name", value: ""},
		{name: "uppercase name", value: "Restore_command"},
		{name: "separator in name", value: "restore-command"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := PostgreSQLConfigSetting(test.value, "safe"); err == nil {
				t.Fatalf("PostgreSQLConfigSetting() accepted name %q", test.value)
			}
		})
	}

	for _, value := range []string{"line\nbreak", "carriage\rreturn", "nul\x00byte", string([]byte{0xff})} {
		if _, err := PostgreSQLConfigSetting("restore_command", value); err == nil {
			t.Fatalf("PostgreSQLConfigSetting() accepted value %q", value)
		}
	}
}

func TestShellSingleQuote(t *testing.T) {
	for _, test := range []struct {
		value string
		want  string
	}{
		{value: "", want: "''"},
		{value: "/usr/bin/barman", want: "'/usr/bin/barman'"},
		{value: "server's copy", want: "'server'\\''s copy'"},
	} {
		got, err := ShellSingleQuote(test.value)
		if err != nil || got != test.want {
			t.Fatalf("ShellSingleQuote(%q) = %q, %v; want %q", test.value, got, err, test.want)
		}
	}

	for _, value := range []string{"line\nbreak", "tab\targument", string([]byte{0xff})} {
		_, err := ShellSingleQuote(value)
		if err == nil || (!strings.Contains(err.Error(), "control characters") && !strings.Contains(err.Error(), "UTF-8")) {
			t.Fatalf("ShellSingleQuote(%q) error = %v", value, err)
		}
	}
}
