//go:build !unix && !windows

package executor

import (
	"fmt"
	"os"
)

func protectCreatedDirectory(path string) error {
	return requirePrivateDirectory(path)
}

func requirePrivateDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("executor journal path is not a real directory: %s", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("executor journal directory permissions %o are not private", info.Mode().Perm())
	}
	return nil
}
