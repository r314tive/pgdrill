package command

import (
	"context"
	"os"
	"os/exec"
	"runtime"
)

type processLeaseKey struct{}

// WithProcessLease scopes an already locked file to this execution.
// Its owner keeps it open until command launches have ceased.
func WithProcessLease(ctx context.Context, f *os.File) context.Context {
	return context.WithValue(ctx, processLeaseKey{}, f)
}

// InheritProcessLease extends the Unix open file description across exec.
// Windows has no ExtraFiles support and uses executor-only exclusion.
func InheritProcessLease(ctx context.Context, cmd *exec.Cmd) {
	if runtime.GOOS == "windows" {
		return
	}
	if f, _ := ctx.Value(processLeaseKey{}).(*os.File); f != nil {
		cmd.ExtraFiles = append(cmd.ExtraFiles, f)
	}
}
