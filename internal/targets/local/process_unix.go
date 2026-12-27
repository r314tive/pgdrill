//go:build unix

package local

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

func terminateStartedProcess(process *os.Process) error {
	return process.Signal(syscall.SIGTERM)
}

func isolatePostgres(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func verifyPostgresGroupGone(pid int) error {
	if pid <= 1 || uint64(pid) > uint64(^uint32(0)>>1) {
		return fmt.Errorf("invalid postgres process group %d", pid)
	}
	// Probe only. A group can outlive its leader or have been reused.
	err := syscall.Kill(-pid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check postgres process group: %w", err)
	}
	return fmt.Errorf("postgres process group %d still exists, preserving work directory", pid)
}
