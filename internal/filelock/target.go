package filelock

import "path/filepath"

// TargetPath stays outside the workspace removed or renamed by cleanup.
func TargetPath(workDir string) string {
	if workDir == "" {
		return ""
	}
	return filepath.Clean(workDir) + ".pgdrill.lock"
}
