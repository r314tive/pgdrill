//go:build !unix

package local

import "os/exec"

func isolatePostgres(*exec.Cmd) {}

// There is no Unix process group on this platform. The lock-file check
// still applies, including after a forced stop.
func verifyPostgresGroupGone(int) error { return nil }
