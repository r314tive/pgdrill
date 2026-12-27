package attemptdispatch

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/controllerstore"
)

func TestRunExpiryWorkerSweepsImmediatelyAndDrainsCycle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	config := testExpiryWorkerConfig()
	var calls int
	var waits int
	err := runExpiryWorker(
		ctx,
		config,
		func(_ context.Context, request ExpirySweepRequest) (controllerstore.LeaseExpiryBatch, error) {
			calls++
			if request.ActorID != config.ActorID || request.Reason != config.Reason ||
				request.Limit != config.BatchSize {
				t.Fatalf("expiry request = %+v", request)
			}
			return controllerstore.LeaseExpiryBatch{DueRemaining: calls == 1}, nil
		},
		func(_ context.Context, interval time.Duration) error {
			waits++
			if interval != config.Interval {
				t.Fatalf("wait interval = %s", interval)
			}
			cancel()
			return ctx.Err()
		},
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RunExpiryWorker() error = %v", err)
	}
	if calls != 2 || waits != 1 {
		t.Fatalf("worker calls=%d waits=%d, want 2 and 1", calls, waits)
	}
}

func TestRunExpiryWorkerCapsOneCycle(t *testing.T) {
	config := testExpiryWorkerConfig()
	config.MaxBatchesPerCycle = 2
	waitErr := errors.New("stop after bounded cycle")
	var calls int
	err := runExpiryWorker(
		context.Background(),
		config,
		func(context.Context, ExpirySweepRequest) (controllerstore.LeaseExpiryBatch, error) {
			calls++
			return controllerstore.LeaseExpiryBatch{DueRemaining: true}, nil
		},
		func(context.Context, time.Duration) error { return waitErr },
	)
	if !errors.Is(err, waitErr) {
		t.Fatalf("RunExpiryWorker() error = %v", err)
	}
	if calls != config.MaxBatchesPerCycle {
		t.Fatalf("worker calls = %d, want %d", calls, config.MaxBatchesPerCycle)
	}
}

func TestRunExpiryWorkerStopsOnSweepFailure(t *testing.T) {
	sweepErr := errors.New("store unavailable")
	waited := false
	err := runExpiryWorker(
		context.Background(),
		testExpiryWorkerConfig(),
		func(context.Context, ExpirySweepRequest) (controllerstore.LeaseExpiryBatch, error) {
			return controllerstore.LeaseExpiryBatch{}, sweepErr
		},
		func(context.Context, time.Duration) error {
			waited = true
			return nil
		},
	)
	if !errors.Is(err, sweepErr) || waited {
		t.Fatalf("RunExpiryWorker() error=%v waited=%v", err, waited)
	}
}

func TestRunExpiryWorkerReturnsCanceledSweepContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	waited := false
	err := runExpiryWorker(
		ctx,
		testExpiryWorkerConfig(),
		func(context.Context, ExpirySweepRequest) (controllerstore.LeaseExpiryBatch, error) {
			cancel()
			return controllerstore.LeaseExpiryBatch{}, errors.New("interrupted sweep")
		},
		func(context.Context, time.Duration) error {
			waited = true
			return nil
		},
	)
	if !errors.Is(err, context.Canceled) || waited {
		t.Fatalf("RunExpiryWorker() error=%v waited=%v", err, waited)
	}
}

func TestRunExpiryWorkerValidatesLifecycle(t *testing.T) {
	valid := testExpiryWorkerConfig()
	sweep := func(context.Context, ExpirySweepRequest) (controllerstore.LeaseExpiryBatch, error) {
		return controllerstore.LeaseExpiryBatch{}, nil
	}
	wait := func(context.Context, time.Duration) error { return errors.New("stop") }

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	var nilContext context.Context
	tests := map[string]struct {
		ctx    context.Context
		config ExpiryWorkerConfig
		sweep  expirySweepFunc
		wait   expiryWaitFunc
	}{
		"nil context":       {ctx: nilContext, config: valid, sweep: sweep, wait: wait},
		"canceled context":  {ctx: canceled, config: valid, sweep: sweep, wait: wait},
		"short interval":    {ctx: context.Background(), config: withExpiryInterval(valid, minExpiryWorkerInterval-time.Nanosecond), sweep: sweep, wait: wait},
		"long interval":     {ctx: context.Background(), config: withExpiryInterval(valid, maxExpiryWorkerInterval+time.Nanosecond), sweep: sweep, wait: wait},
		"zero batch":        {ctx: context.Background(), config: withExpiryBatchSize(valid, 0), sweep: sweep, wait: wait},
		"excessive batch":   {ctx: context.Background(), config: withExpiryBatchSize(valid, controllerstore.MaxLeaseExpiryBatchSize+1), sweep: sweep, wait: wait},
		"zero cycle limit":  {ctx: context.Background(), config: withExpiryCycleLimit(valid, 0), sweep: sweep, wait: wait},
		"large cycle limit": {ctx: context.Background(), config: withExpiryCycleLimit(valid, maxExpiryWorkerBatchesPerCycle+1), sweep: sweep, wait: wait},
		"nil sweep":         {ctx: context.Background(), config: valid, wait: wait},
		"nil wait":          {ctx: context.Background(), config: valid, sweep: sweep},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			if err := runExpiryWorker(test.ctx, test.config, test.sweep, test.wait); err == nil {
				t.Fatal("RunExpiryWorker() succeeded")
			}
		})
	}

	var service *Service
	if err := service.RunExpiryWorker(context.Background(), valid); err == nil {
		t.Fatal("nil Service.RunExpiryWorker() succeeded")
	}
}

func TestServiceRunExpiryWorkerHonorsCanceledContext(t *testing.T) {
	_, service, _ := configuredAttemptService(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := service.RunExpiryWorker(ctx, testExpiryWorkerConfig()); !errors.Is(err, context.Canceled) {
		t.Fatalf("RunExpiryWorker() error = %v", err)
	}
}

func TestRunExpiryWorkerUsesTransactionalSweep(t *testing.T) {
	_, service, run := configuredAttemptService(t)
	created, err := service.Create(context.Background(), CreateRequest{
		RunID: run.RunID, AttemptID: "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		ActorID: "operator-1", Reason: "manual evaluation",
	})
	if err != nil || created.Attempt.State != controllerstore.AttemptStateQueued {
		t.Fatalf("Create() = %+v, err=%v", created, err)
	}
	claimed, err := service.ClaimNext(
		context.Background(),
		claimRequestForServiceTest(
			t, service, "claim-aaaaaaaaaaaaaaaaaaaaaaaa", "executor-1", time.Second,
		),
	)
	if err != nil || claimed.Assignment.Attempt.State != controllerstore.AttemptStateLeased {
		t.Fatalf("ClaimNext() = %+v, err=%v", claimed, err)
	}
	time.Sleep(1100 * time.Millisecond)
	waitErr := errors.New("one integration cycle completed")
	err = runExpiryWorker(
		context.Background(),
		testExpiryWorkerConfig(),
		service.SweepExpired,
		func(context.Context, time.Duration) error { return waitErr },
	)
	if !errors.Is(err, waitErr) {
		t.Fatalf("RunExpiryWorker() error = %v", err)
	}
	attempt, found, err := service.Get(context.Background(), created.Attempt.AttemptID)
	if err != nil || !found || attempt.State != controllerstore.AttemptStateQueued || attempt.Lease != nil {
		t.Fatalf("expired attempt = %+v, found=%v, err=%v", attempt, found, err)
	}
}

func TestWaitExpiryIntervalReturnsContextError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitExpiryInterval(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("waitExpiryInterval() error = %v", err)
	}
}

func TestWaitExpiryIntervalCompletes(t *testing.T) {
	if err := waitExpiryInterval(context.Background(), time.Millisecond); err != nil {
		t.Fatalf("waitExpiryInterval() error = %v", err)
	}
}

func testExpiryWorkerConfig() ExpiryWorkerConfig {
	return ExpiryWorkerConfig{
		ActorID:            "controller",
		Reason:             "heartbeat deadline exceeded",
		Interval:           time.Second,
		BatchSize:          10,
		MaxBatchesPerCycle: 4,
	}
}

func withExpiryInterval(config ExpiryWorkerConfig, interval time.Duration) ExpiryWorkerConfig {
	config.Interval = interval
	return config
}

func withExpiryBatchSize(config ExpiryWorkerConfig, size int) ExpiryWorkerConfig {
	config.BatchSize = size
	return config
}

func withExpiryCycleLimit(config ExpiryWorkerConfig, limit int) ExpiryWorkerConfig {
	config.MaxBatchesPerCycle = limit
	return config
}
