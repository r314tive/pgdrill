package durablefs

import (
	"fmt"
	"path/filepath"
	"strings"
)

// ValidatePath rejects a parent step after a named component. The kernel
// resolves symlinks before "..", whereas Dir and Abs remove the pair
// lexically. A rename could otherwise change a different directory from
// the one validated and synced. Leading "../" remains unambiguous.
func ValidatePath(path string) error {
	named := false
	for part := range strings.SplitSeq(filepath.ToSlash(path), "/") {
		switch part {
		case "", ".":
		case "..":
			if named {
				return fmt.Errorf("storage path %q contains a parent step after a named component", path)
			}
		default:
			named = true
		}
	}
	return nil
}
