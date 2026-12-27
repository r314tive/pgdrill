package executorlocal

import (
	"context"
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/application/executorrun"
	"github.com/r314tive/pgdrill/internal/application/heartbeatdelivery"
	"github.com/r314tive/pgdrill/internal/application/heartbeatintake"
	"github.com/r314tive/pgdrill/internal/application/heartbeatschedule"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
)

type localHeartbeatClient struct {
	principal string
	intake    *heartbeatintake.Service
}

func (c localHeartbeatClient) AcceptHeartbeat(ctx context.Context, request heartbeatintake.Request) (controllerstore.AttemptHeartbeatResult, error) {
	return c.intake.Accept(ctx, c.principal, request)
}

type heartbeatFactory struct {
	principal string
	journal   *executor.Journal
	delivery  *heartbeatdelivery.Service
}

func (f heartbeatFactory) NewWorker(assignment executor.AssignmentRecord) (executorrun.HeartbeatWorker, error) {
	if err := assignment.Validate(); err != nil {
		return nil, err
	}
	if err := executorprincipal.RequireHolder(f.principal, assignment.HolderID); err != nil {
		return nil, err
	}
	duration := assignment.InitialExpiresAt.Sub(assignment.IssuedAt)
	if duration < controllerstore.MinAttemptLeaseDuration || duration > controllerstore.MaxAttemptLeaseDuration {
		return nil, fmt.Errorf("local heartbeat lease duration is invalid")
	}
	// Both endpoints use the same process clock. Renew halfway through the
	// immutable lease interval and bound each local delivery to one quarter.
	budget := min(duration/4, 5*time.Second)
	cycle, err := heartbeatschedule.New(f.journal, f.delivery, heartbeatschedule.Config{
		RenewalLeadTime: duration / 2, MaxClockSkew: 0, DeliveryBudget: budget,
	})
	if err != nil {
		return nil, err
	}
	return heartbeatschedule.NewWorker(assignment.ClaimID, boundedHeartbeatCycle{cycle: cycle, budget: budget},
		func(error) bool { return false }, heartbeatschedule.WorkerConfig{
			PollInterval: min(duration/10, time.Second), InitialRetryDelay: time.Second,
			MaxRetryDelay: time.Second, MaxConsecutiveFailures: 1,
		})
}

type boundedHeartbeatCycle struct {
	cycle  heartbeatschedule.Cycle
	budget time.Duration
}

func (c boundedHeartbeatCycle) RunOnce(ctx context.Context, claimID string) (heartbeatschedule.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, c.budget)
	defer cancel()
	return c.cycle.RunOnce(ctx, claimID)
}
