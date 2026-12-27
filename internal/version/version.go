package version

import "runtime/debug"

var (
	Version = "0.0.0"
	Commit  = "unknown"
	Date    = "unknown"
)

func String() string {
	return "pgdrill " + Version + " (" + Commit + ", " + Date + ")"
}

// Display may show a module version without the commit and date required
// for a release identity. Persisted reports must continue to use String.
func Display() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return String()
	}
	return display(info.Main)
}

func display(main debug.Module) string {
	if Version != "0.0.0" || Commit != "unknown" || Date != "unknown" {
		return String()
	}
	if main.Path != "github.com/r314tive/pgdrill" || main.Replace != nil || Validate(main.Version) != nil {
		return String()
	}
	return "pgdrill " + main.Version + " (Go module)"
}
