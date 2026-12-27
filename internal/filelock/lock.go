package filelock

import (
	"context"
	"os"
	"time"
)

type Mode uint8

const (
	Shared Mode = iota
	Exclusive
)

func waitForRetry(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	timer := time.NewTimer(10 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Lock waits for a lock. TryLock instead reports contention immediately,
// separately from a filesystem failure.
func Lock(ctx context.Context, file *os.File, mode Mode) error {
	for {
		acquired, err := TryLock(file, mode)
		if err != nil || acquired {
			return err
		}
		if err := waitForRetry(ctx); err != nil {
			return err
		}
	}
}
