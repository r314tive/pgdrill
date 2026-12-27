package version

import "testing"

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

	if got, want := String(), "pgdrill v1.2.3 (0123456789abcdef, 2026-07-29T12:00:00Z)"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}
