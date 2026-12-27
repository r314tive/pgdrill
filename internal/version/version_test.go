package version

import (
	"runtime/debug"
	"testing"
)

func TestValidate(t *testing.T) {
	for _, value := range []string{"v0.0.0", "v0.3.0-alpha.18", "v1.2.3-rc.1+build-7"} {
		if err := Validate(value); err != nil {
			t.Errorf("Validate(%q) error = %v", value, err)
		}
	}
	for _, value := range []string{"", "0.3.0", "v1.2", "v01.2.3", "v1.2.3-01", "v1.2.3+bad_value", "v1.2.3\nforged"} {
		if err := Validate(value); err == nil {
			t.Errorf("Validate(%q) accepted invalid version", value)
		}
	}
}

func TestStringIncludesInjectedReleaseMetadata(t *testing.T) {
	previousVersion, previousCommit, previousDate := Version, Commit, Date
	t.Cleanup(func() {
		Version, Commit, Date = previousVersion, previousCommit, previousDate
	})
	Version = "v1.2.3"
	Commit = "0123456789abcdef"
	Date = "2026-07-29T12:00:00Z"
	if got := display(debug.Module{Path: "github.com/r314tive/pgdrill", Version: "v9.9.9"}); got != String() {
		t.Fatalf("module overrode release identity: %s", got)
	}

	if got, want := String(), "pgdrill v1.2.3 (0123456789abcdef, 2026-07-29T12:00:00Z)"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}

func TestModuleDisplay(t *testing.T) {
	main := debug.Module{Path: "github.com/r314tive/pgdrill", Version: "v1.2.3-rc.1"}
	if got := display(main); got != "pgdrill v1.2.3-rc.1 (Go module)" {
		t.Fatal(got)
	}
	if got := String(); got != "pgdrill 0.0.0 (unknown, unknown)" {
		t.Fatal(got)
	}
	for _, m := range []debug.Module{
		{},
		{Path: main.Path, Version: "(devel)"},
		{Path: "example.org/fork", Version: main.Version},
		{Path: main.Path, Version: main.Version, Replace: &main},
	} {
		if got := display(m); got != String() {
			t.Errorf("unexpected display for %+v: %s", m, got)
		}
	}
}
