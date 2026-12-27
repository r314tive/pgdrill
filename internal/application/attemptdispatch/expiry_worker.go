package attemptdispatch

import (
	"context"
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/controllerstore"
)

const (
	minExpiryWorkerInterval        = 100 * time.Millisecond
	maxExpiryWorkerInterval        = time.Hour
	maxExpiryWorkerBatchesPerCycle = 1000
)

// ExpiryWorkerConfig defines one serial in-process lease-expiry worker.
// The caller owns its goroutine, restart policy, and lifecycle.
type ExpiryWorkerConfig struct {
	ActorID            string
	Reason             string
	Interval           time.Duration
	BatchSize          int
	MaxBatchesPerCycle int
}

type expirySweepFunc func(context.Context, ExpirySweepRequest) (controllerstore.LeaseExpiryBatch, error)
type expiryWaitFunc func(context.Context, time.Duration) error

// RunExpiryWorker immediately sweeps due leases, drains bounded batches
// serially, then repeats at Interval until the context ends or a sweep fails.
// It does not start a goroutine and does not collect executor heartbeats.
func (s *Service) RunExpiryWorker(ctx context.Context, config ExpiryWorkerConfig) error {
	if s == nil || s.store == nil {
		return fmt.Errorf("controller attempt service is not initialized")
	}
	return runExpiryWorker(ctx, config, s.SweepExpired, waitExpiryInterval)
}

func runExpiryWorker(
	ctx context.Context,
	config ExpiryWorkerConfig,
	sweep expirySweepFunc,
	wait expiryWaitFunc,
) error {
	if ctx == nil {
		return fmt.Errorf("controller lease expiry worker context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if config.Interval < minExpiryWorkerInterval || config.Interval > maxExpiryWorkerInterval {
		return fmt.Errorf(
			"controller lease expiry interval must be between %s and %s",
			minExpiryWorkerInterval,
			maxExpiryWorkerInterval,
		)
	}
	if config.BatchSize < 1 || config.BatchSize > controllerstore.MaxLeaseExpiryBatchSize {
		return fmt.Errorf(
			"controller lease expiry batch size must be between 1 and %d",
			controllerstore.MaxLeaseExpiryBatchSize,
		)
	}
	if config.MaxBatchesPerCycle < 1 || config.MaxBatchesPerCycle > maxExpiryWorkerBatchesPerCycle {
		return fmt.Errorf(
			"controller lease expiry batches per cycle must be between 1 and %d",
			maxExpiryWorkerBatchesPerCycle,
		)
	}
	if sweep == nil || wait == nil {
		return fmt.Errorf("controller lease expiry worker dependencies are required")
	}

	request := ExpirySweepRequest{
		ActorID: config.ActorID,
		Reason:  config.Reason,
		Limit:   config.BatchSize,
	}
	for {
		for batch := 0; batch < config.MaxBatchesPerCycle; batch++ {
			result, err := sweep(ctx, request)
			if err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return ctxErr
				}
				return fmt.Errorf("sweep expired controller leases: %w", err)
			}
			if !result.DueRemaining {
				break
			}
		}
		if err := wait(ctx, config.Interval); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return fmt.Errorf("wait for controller lease expiry interval: %w", err)
		}
	}
}

func waitExpiryInterval(ctx context.Context, interval time.Duration) error {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
