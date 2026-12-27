//go:build darwin

package local

import (
	"strings"
	"testing"
)

func TestProcessIdentityRejectsPIDOutsideDarwinRange(t *testing.T) {
	for _, pid := range []int{0, -1, int(^uint32(0)>>1) + 1} {
		if _, err := processIdentity(pid); err == nil || !strings.Contains(err.Error(), "invalid process id") {
			t.Fatalf("processIdentity(%d) error = %v", pid, err)
		}
	}
}
