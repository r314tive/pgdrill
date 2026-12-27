// Package heartbeatschedule evaluates and executes one bounded executor
// heartbeat scheduling cycle. It owns no goroutine, retry loop, or liveness
// inference.
package heartbeatschedule

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/application/heartbeatdelivery"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
)

// Config states executor timing assumptions for the future authenticated
// transport. Renewal duration is derived from the immutable assignment lease.
type Config struct {
	RenewalLeadTime time.Duration
	MaxClockSkew    time.Duration
	DeliveryBudget  time.Duration
}

// Action describes the one visible outcome of a scheduling cycle.
type Action string

const (
	ActionWait                 Action = "wait"
	ActionDeliveredPending     Action = "delivered_pending"
	ActionPreparedAndDelivered Action = "prepared_and_delivered"
	ActionStateChanged         Action = "state_changed"
)

// Timing exposes the local scheduling calculation. The controller deadline is
// still authoritative and a late local observation is not lease-loss proof.
type Timing struct {
	ObservedAt                 time.Time
	RenewalDuration            time.Duration
	AcceptanceWindowOpensAt    time.Time
	DueAt                      time.Time
	LatestExpectedDispatchAt   time.Time
	KnownControllerExpiresAt   time.Time
	PastExpectedDispatchWindow bool
}

// Result contains the exact state and commits observed during one cycle.
type Result struct {
	Action      Action
	Timing      Timing
	State       executor.HeartbeatScheduleState
	Preparation *executor.PrepareHeartbeatResult
	Delivery    *heartbeatdelivery.Result
}

// Journal is the transactionally consistent executor-local scheduling and
// outbox boundary.
type Journal interface {
	HeartbeatScheduleState(context.Context, string) (executor.HeartbeatScheduleState, error)
	PrepareHeartbeatForDeadline(
		context.Context,
		string,
		time.Time,
	) (executor.PrepareHeartbeatResult, error)
}

// Delivery submits and acknowledges one exact pending request.
type Delivery interface {
	DeliverPending(context.Context, string) (heartbeatdelivery.Result, error)
}

// Service evaluates one claim at a time. Its caller owns polling, backoff,
// supervision, and process lifecycle.
type Service struct {
	journal  Journal
	delivery Delivery
	config   Config
	now      func() time.Time
}

// New validates timing assumptions and returns a one-cycle service.
func New(journal Journal, delivery Delivery, config Config) (*Service, error) {
	return newService(journal, delivery, config, time.Now)
}

func newService(
	journal Journal,
	delivery Delivery,
	config Config,
	now func() time.Time,
) (*Service, error) {
	if journal == nil {
		return nil, fmt.Errorf("executor heartbeat scheduling journal is required")
	}
	if delivery == nil {
		return nil, fmt.Errorf("executor heartbeat delivery service is required")
	}
	if now == nil {
		return nil, fmt.Errorf("executor heartbeat scheduling clock is required")
	}
	if err := validateConfig(config); err != nil {
		return nil, err
	}
	return &Service{journal: journal, delivery: delivery, config: config, now: now}, nil
}

// RunOnce waits logically, delivers an existing pending request, or prepares
// and delivers one new request for the deadline observed in the initial local
// snapshot. It never waits, retries, or declares the lease expired.
func (s *Service) RunOnce(ctx context.Context, claimID string) (Result, error) {
	if s == nil || s.journal == nil || s.delivery == nil || s.now == nil {
		return Result{}, fmt.Errorf("executor heartbeat scheduling service is not initialized")
	}
	if ctx == nil {
		return Result{}, fmt.Errorf("executor heartbeat scheduling context is required")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	state, err := s.journal.HeartbeatScheduleState(ctx, claimID)
	if err != nil {
		return Result{}, fmt.Errorf("read executor heartbeat scheduling state: %w", err)
	}
	observedAt := s.now()
	if observedAt.IsZero() {
		return Result{}, fmt.Errorf("executor heartbeat scheduling clock returned zero time")
	}
	observedAt = observedAt.UTC()
	timing, err := calculateTiming(claimID, state, observedAt, s.config)
	if err != nil {
		return Result{}, err
	}
	result := Result{Action: ActionWait, Timing: timing, State: state}

	if state.PendingHeartbeat != nil {
		result.Action = ActionDeliveredPending
		return s.deliver(ctx, claimID, result)
	}
	if observedAt.Before(timing.DueAt) {
		return result, nil
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	prepared, err := s.journal.PrepareHeartbeatForDeadline(
		ctx,
		claimID,
		state.Assignment.KnownExpiresAt,
	)
	if err != nil {
		if errors.Is(err, executor.ErrHeartbeatStateChanged) {
			return s.changed(ctx, claimID, observedAt)
		}
		return result, fmt.Errorf("prepare scheduled executor heartbeat: %w", err)
	}
	preparedCopy := prepared
	result.Preparation = &preparedCopy
	if prepared.Created {
		result.Action = ActionPreparedAndDelivered
	} else {
		result.Action = ActionDeliveredPending
	}
	return s.deliver(ctx, claimID, result)
}

func (s *Service) deliver(
	ctx context.Context,
	claimID string,
	result Result,
) (Result, error) {
	if err := ctx.Err(); err != nil {
		return result, err
	}
	delivered, err := s.delivery.DeliverPending(ctx, claimID)
	if err != nil {
		if errors.Is(err, heartbeatdelivery.ErrPendingHeartbeatNotFound) {
			return s.changed(ctx, claimID, result.Timing.ObservedAt)
		}
		return result, fmt.Errorf("run scheduled executor heartbeat delivery: %w", err)
	}
	deliveredCopy := delivered
	result.Delivery = &deliveredCopy
	return result, nil
}

func (s *Service) changed(
	ctx context.Context,
	claimID string,
	observedAt time.Time,
) (Result, error) {
	state, err := s.journal.HeartbeatScheduleState(ctx, claimID)
	if err != nil {
		return Result{}, fmt.Errorf("refresh changed executor heartbeat scheduling state: %w", err)
	}
	timing, err := calculateTiming(claimID, state, observedAt, s.config)
	if err != nil {
		return Result{}, err
	}
	return Result{Action: ActionStateChanged, Timing: timing, State: state}, nil
}

func calculateTiming(
	claimID string,
	state executor.HeartbeatScheduleState,
	observedAt time.Time,
	config Config,
) (Timing, error) {
	deadline := state.Assignment.KnownExpiresAt
	issuedAt := state.Assignment.IssuedAt
	initialDeadline := state.Assignment.InitialExpiresAt
	if state.Assignment.ClaimID == "" || state.Assignment.ClaimID != claimID ||
		issuedAt.IsZero() || issuedAt.Location() != time.UTC ||
		initialDeadline.IsZero() || initialDeadline.Location() != time.UTC ||
		deadline.IsZero() || deadline.Location() != time.UTC ||
		deadline.Before(initialDeadline) {
		return Timing{}, fmt.Errorf("executor heartbeat scheduling state does not match claim_id %q", claimID)
	}
	renewalDuration := initialDeadline.Sub(issuedAt)
	if renewalDuration < controllerstore.MinAttemptLeaseDuration ||
		renewalDuration > controllerstore.MaxAttemptLeaseDuration {
		return Timing{}, fmt.Errorf("executor heartbeat lease-bound renewal duration is invalid")
	}
	if config.RenewalLeadTime+config.MaxClockSkew >= renewalDuration {
		return Timing{}, fmt.Errorf("heartbeat renewal lead time plus clock skew must be less than lease-bound renewal duration")
	}
	if state.PendingHeartbeat != nil &&
		(state.PendingHeartbeat.ClaimID != claimID || state.PendingHeartbeat.HeartbeatID == "" ||
			state.PendingHeartbeat.Sequence < 1 || !state.PendingHeartbeat.AcknowledgedAt.IsZero() ||
			state.PendingHeartbeat.Receipt != nil) {
		return Timing{}, fmt.Errorf("executor pending heartbeat state does not match claim_id %q", claimID)
	}
	latestExpectedDispatchAt := deadline.Add(-(config.MaxClockSkew + config.DeliveryBudget))
	return Timing{
		ObservedAt:                 observedAt,
		RenewalDuration:            renewalDuration,
		AcceptanceWindowOpensAt:    deadline.Add(-renewalDuration + config.MaxClockSkew),
		DueAt:                      deadline.Add(-config.RenewalLeadTime),
		LatestExpectedDispatchAt:   latestExpectedDispatchAt,
		KnownControllerExpiresAt:   deadline,
		PastExpectedDispatchWindow: !observedAt.Before(latestExpectedDispatchAt),
	}, nil
}

func validateConfig(config Config) error {
	if config.RenewalLeadTime <= 0 || config.RenewalLeadTime > controllerstore.MaxAttemptLeaseDuration {
		return fmt.Errorf("heartbeat renewal lead time must be positive and at most %s", controllerstore.MaxAttemptLeaseDuration)
	}
	if config.MaxClockSkew < 0 || config.MaxClockSkew > controllerstore.MaxAttemptLeaseDuration {
		return fmt.Errorf("heartbeat maximum clock skew must be between zero and %s", controllerstore.MaxAttemptLeaseDuration)
	}
	if config.DeliveryBudget <= 0 || config.DeliveryBudget > controllerstore.MaxAttemptLeaseDuration {
		return fmt.Errorf("heartbeat delivery budget must be positive and at most %s", controllerstore.MaxAttemptLeaseDuration)
	}
	if config.RenewalLeadTime <= config.MaxClockSkew+config.DeliveryBudget {
		return fmt.Errorf("heartbeat renewal lead time must exceed clock skew plus delivery budget")
	}
	return nil
}
