//go:build !unix && !windows

package filelock

import (
	"fmt"
	"os"
	"runtime"
)

func TryLock(*os.File, Mode) (bool, error) {
	return false, fmt.Errorf("advisory file locking is unsupported on %s", runtime.GOOS)
}

func Unlock(*os.File) error {
	return nil
}
