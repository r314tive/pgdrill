//go:build windows

package local

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

func processIdentity(pid int) (string, error) {
	nativePID, err := windowsProcessID(pid)
	if err != nil {
		return "", err
	}
	handle, err := windows.OpenProcess(
		windows.PROCESS_QUERY_LIMITED_INFORMATION,
		false,
		nativePID,
	)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return "", os.ErrProcessDone
	}
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(handle) //nolint:errcheck
	return windowsProcessIdentity(handle)
}

func windowsProcessID(pid int) (uint32, error) {
	if pid <= 0 || uint64(pid) > uint64(^uint32(0)) {
		return 0, fmt.Errorf("invalid process id %d", pid)
	}
	return uint32(pid), nil
}
