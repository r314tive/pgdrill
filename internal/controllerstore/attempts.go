package controllerstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"
)

const (
	maxAttemptListLimit = 1000

	// MinAttemptLeaseDuration and MaxAttemptLeaseDuration bound controller
	// assignment and heartbeat policy.
	MinAttemptLeaseDuration = time.Second
	MaxAttemptLeaseDuration = time.Hour
	minLeaseDuration        = MinAttemptLeaseDuration
	maxLeaseDuration        = MaxAttemptLeaseDuration
)

var (
	attemptIDPattern   = regexp.MustCompile(`^attempt-[0-9a-f]{24}$`)
	claimIDPattern     = regexp.MustCompile(`^claim-[0-9a-f]{24}$`)
	heartbeatIDPattern = regexp.MustCompile(`^heartbeat-[0-9a-f]{24}$`)

	// ErrAttemptConflict identifies reuse of an attempt or claim identity with
	// different immutable input, or creation of a second active attempt for a run.
	ErrAttemptConflict = errors.New("controller attempt conflict")
	// ErrAttemptNotFound identifies an unknown durable controller attempt.
	ErrAttemptNotFound = errors.New("controller attempt not found")
	// ErrAttemptState identifies a transition that is invalid for current state.
	ErrAttemptState = errors.New("controller attempt state conflict")
	// ErrAttemptQueueEmpty reports that no unblocked queued attempt can be leased.
	ErrAttemptQueueEmpty = errors.New("controller attempt queue is empty")
	// ErrAttemptEpochMismatch reports a claim prepared for a controller state
	// lineage other than the one currently allowed to assign work.
	ErrAttemptEpochMismatch = errors.New("controller assignment epoch mismatch")
	// ErrAttemptLeaseLost identifies stale, expired, or mismatched lease proof.
	ErrAttemptLeaseLost = errors.New("controller attempt lease is not current")
	// ErrAttemptLeaseNotExpired identifies an expiry request received before the
	// controller's authoritative lease deadline.
	ErrAttemptLeaseNotExpired = errors.New("controller attempt lease has not expired")
	// ErrAttemptCorrupt identifies attempt, event, lease, fencing, or state data
	// whose durable invariants do not agree.
	ErrAttemptCorrupt = errors.New("controller attempt state is corrupt")
	// ErrAttemptHeartbeatConflict identifies reuse of a heartbeat identity or
	// sequence with different immutable input.
	ErrAttemptHeartbeatConflict = errors.New("controller attempt heartbeat conflict")
	// ErrAttemptHeartbeatSequence identifies a gap or stale value in one
	// lease's monotonic heartbeat sequence.
	ErrAttemptHeartbeatSequence = errors.New("controller attempt heartbeat sequence is not next")
)

// AttemptState is controller dispatch state. Controller-only states are not
// recovery verdicts; terminal report validation belongs to the intake layer.
type AttemptState string

const (
	AttemptStateQueued                 AttemptState = "queued"
	AttemptStateLeased                 AttemptState = "leased"
	AttemptStateRunning                AttemptState = "running"
	AttemptStateReconciliationRequired AttemptState = "reconciliation_required"
	AttemptStateTerminal               AttemptState = "terminal"
)

type attemptEventKind string

const (
	eventQueued                  attemptEventKind = "queued"
	eventLeaseAcquired           attemptEventKind = "lease_acquired"
	eventLeaseRenewed            attemptEventKind = "lease_renewed"
	eventExecutionStarted        attemptEventKind = "execution_started"
	eventLeaseReleased           attemptEventKind = "lease_released"
	eventLeaseExpired            attemptEventKind = "lease_expired"
	eventReconciliationCompleted attemptEventKind = "reconciliation_completed"
	eventTerminal                attemptEventKind = "terminal"
)

// AttemptLease is immutable claim identity plus the latest committed expiry.
// FencingToken is globally monotonic within one controller database.
type AttemptLease struct {
	ClaimID         string
	StreamID        string
	ClaimSequence   int64
	AssignmentEpoch string
	LeaseID         string
	Generation      int64
	FencingToken    int64
	HolderID        string
	IssuedAt        time.Time
	ExpiresAt       time.Time
}

// AttemptTerminalRecord binds terminal controller state to one externally
// retained, content-addressed engine report reference.
type AttemptTerminalRecord struct {
	Status       string
	ReportDigest string
	OccurredAt   time.Time
}

// Attempt is the reconstructed durable view of one controller execution try.
type Attempt struct {
	AttemptID         string
	RunID             string
	SpecDigest        string
	AttemptNumber     int64
	MutationScope     string
	ActorID           string
	Reason            string
	CreatedAt         time.Time
	CreatedSequence   int64
	State             AttemptState
	LastEventSequence int64
	UpdatedAt         time.Time
	Lease             *AttemptLease
	Terminal          *AttemptTerminalRecord
}

// AttemptInput identifies one execution try for an admitted run. MutationScope
// is the exclusive resource protected by the controller lease.
type AttemptInput struct {
	AttemptID     string
	RunID         string
	MutationScope string
}

// AttemptCreateResult distinguishes a new queue record from an exact retry.
type AttemptCreateResult struct {
	Attempt Attempt
	Created bool
}

// ClaimRequest is an idempotent request to lease the oldest unblocked attempt.
type ClaimRequest struct {
	ClaimID         string
	StreamID        string
	Sequence        int64
	HolderID        string
	AssignmentEpoch string
	LeaseDuration   time.Duration
}

// LeaseProof is required by every operation after assignment.
type LeaseProof struct {
	AttemptID    string
	ClaimID      string
	LeaseID      string
	HolderID     string
	FencingToken int64
}

// ClaimResult is the exact attempt assignment and current lease.
type ClaimResult struct {
	Attempt Attempt
	Created bool
}

// AttemptHeartbeatRequest identifies one executor heartbeat. Sequence starts
// at one for each claim and must advance without gaps. Renewal duration is
// derived from the immutable initial lease interval, not accepted as input.
type AttemptHeartbeatRequest struct {
	HeartbeatID string
	Sequence    int64
	Proof       LeaseProof
}

// AttemptHeartbeatReceipt is immutable evidence that one heartbeat extended a
// lease in a committed controller transaction. It is historical evidence, not
// proof that the lease is still current when the receipt is read later.
type AttemptHeartbeatReceipt struct {
	HeartbeatID       string
	ReceiptID         string
	AttemptID         string
	ClaimID           string
	LeaseID           string
	HolderID          string
	FencingToken      int64
	Sequence          int64
	RenewalDuration   time.Duration
	ObservedAt        time.Time
	PreviousExpiresAt time.Time
	RenewedExpiresAt  time.Time
	EventSequence     int64
}

// AttemptHeartbeatResult distinguishes a new heartbeat commit from an exact
// retry after an uncertain response.
type AttemptHeartbeatResult struct {
	Receipt AttemptHeartbeatReceipt
	Created bool
}

// AttemptCompleteResult distinguishes a new terminal ledger commit from an
// exact retry after an uncertain response.
type AttemptCompleteResult struct {
	Attempt Attempt
	Created bool
}

type attemptOptions struct {
	now   func() time.Time
	fault func(string)
}

type attemptStateHead struct {
	lastSequence     int64
	lastEventAt      time.Time
	lastFencingToken int64
}

type attemptRecord struct {
	Attempt
	admittedAt time.Time
}

type attemptLeaseRecord struct {
	AttemptLease
	AttemptID        string
	InitialExpiresAt time.Time
}

type attemptEvent struct {
	Sequence             int64
	EventID              string
	AttemptID            string
	Kind                 attemptEventKind
	StateAfter           AttemptState
	ActorID              string
	Reason               string
	OccurredAt           time.Time
	ClaimID              string
	ExpiresAt            time.Time
	ReconciliationDigest string
	TerminalStatus       string
	ReportDigest         string
}

type attemptEventEnvelope struct {
	DatabaseID           string `json:"database_id"`
	Sequence             int64  `json:"sequence"`
	AttemptID            string `json:"attempt_id"`
	Kind                 string `json:"kind"`
	StateAfter           string `json:"state_after"`
	ActorID              string `json:"actor_id"`
	Reason               string `json:"reason"`
	OccurredAt           string `json:"occurred_at"`
	ClaimID              string `json:"claim_id,omitempty"`
	ExpiresAt            string `json:"expires_at,omitempty"`
	ReconciliationDigest string `json:"reconciliation_digest,omitempty"`
	TerminalStatus       string `json:"terminal_status,omitempty"`
	ReportDigest         string `json:"report_digest,omitempty"`
}

type attemptHeartbeatRecord struct {
	AttemptHeartbeatReceipt
	EventID string
}

type attemptHeartbeatEnvelope struct {
	DatabaseID        string `json:"database_id"`
	HeartbeatID       string `json:"heartbeat_id"`
	ClaimID           string `json:"claim_id"`
	AttemptID         string `json:"attempt_id"`
	LeaseID           string `json:"lease_id"`
	HolderID          string `json:"holder_id"`
	FencingToken      int64  `json:"fencing_token"`
	HeartbeatSequence int64  `json:"heartbeat_sequence"`
	RenewalDurationNS int64  `json:"renewal_duration_ns"`
	ObservedAt        string `json:"observed_at"`
	PreviousExpiresAt string `json:"previous_expires_at"`
	RenewedExpiresAt  string `json:"renewed_expires_at"`
	EventSequence     int64  `json:"event_sequence"`
	EventID           string `json:"event_id"`
}

type leaseEnvelope struct {
	DatabaseID       string `json:"database_id"`
	ClaimID          string `json:"claim_id"`
	ClaimStreamID    string `json:"claim_stream_id,omitempty"`
	ClaimSequence    int64  `json:"claim_sequence,omitempty"`
	ClaimEpoch       string `json:"claim_epoch,omitempty"`
	AttemptID        string `json:"attempt_id"`
	LeaseGeneration  int64  `json:"lease_generation"`
	FencingToken     int64  `json:"fencing_token"`
	HolderID         string `json:"holder_id"`
	IssuedAt         string `json:"issued_at"`
	InitialExpiresAt string `json:"initial_expires_at"`
}

// CreateAttempt queues one immutable attempt for an admitted run. At most one
// non-terminal attempt may exist for a run. Exact retries return the original.
func (s *Store) CreateAttempt(
	ctx context.Context,
	actorID string,
	reason string,
	input AttemptInput,
) (AttemptCreateResult, error) {
	return s.createAttempt(ctx, actorID, reason, input, attemptOptions{now: time.Now})
}

func (s *Store) createAttempt(
	ctx context.Context,
	actorID string,
	reason string,
	input AttemptInput,
	options attemptOptions,
) (AttemptCreateResult, error) {
	if err := validateAttemptOperation(ctx, actorID, reason, options.now); err != nil {
		return AttemptCreateResult{}, err
	}
	if !attemptIDPattern.MatchString(input.AttemptID) {
		return AttemptCreateResult{}, fmt.Errorf("invalid controller attempt id %q", input.AttemptID)
	}
	if !plannedRunIDPattern.MatchString(input.RunID) {
		return AttemptCreateResult{}, fmt.Errorf("invalid admitted run id %q", input.RunID)
	}
	if err := validateMutationScope(input.MutationScope); err != nil {
		return AttemptCreateResult{}, err
	}

	var result AttemptCreateResult
	err := s.withDatabase(func(database *sql.DB) error {
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck

		metadata, err := validateSchemaMetadata(ctx, tx, currentSchema)
		if err != nil {
			return err
		}
		existing, found, err := loadAttempt(ctx, tx, metadata.databaseID, input.AttemptID)
		if err != nil {
			return err
		}
		if found {
			if existing.RunID != input.RunID || existing.MutationScope != input.MutationScope ||
				existing.ActorID != actorID || existing.Reason != reason {
				return fmt.Errorf("%w: attempt_id %q is already bound to different input", ErrAttemptConflict, input.AttemptID)
			}
			result.Attempt = existing
			return nil
		}
		admitted, found, err := loadAdmittedRunByID(ctx, tx, metadata.databaseID, input.RunID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: admitted run %q", ErrAttemptNotFound, input.RunID)
		}
		attempts, err := loadAttempts(ctx, tx, metadata.databaseID)
		if err != nil {
			return err
		}
		var attemptNumber int64 = 1
		for _, existing := range attempts {
			if existing.RunID != input.RunID {
				continue
			}
			if existing.State != AttemptStateTerminal {
				return fmt.Errorf("%w: run %q already has active attempt %q", ErrAttemptConflict, input.RunID, existing.AttemptID)
			}
			if existing.AttemptNumber >= attemptNumber {
				if existing.AttemptNumber == math.MaxInt64 {
					return fmt.Errorf("controller attempt number is exhausted for run %q", input.RunID)
				}
				attemptNumber = existing.AttemptNumber + 1
			}
		}
		occurredAt, head, err := nextAttemptEventTime(ctx, tx, metadata, options.now)
		if err != nil {
			return err
		}
		if occurredAt.Before(admitted.AdmittedAt) {
			return fmt.Errorf("controller attempt time precedes run admission")
		}
		occurredAtRaw := occurredAt.Format(time.RFC3339Nano)
		if _, err := tx.ExecContext(ctx, `
INSERT INTO controller_attempts (
    attempt_id, run_id, attempt_number, mutation_scope, actor_id, reason, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?)
`, input.AttemptID, input.RunID, attemptNumber, input.MutationScope, actorID, reason, occurredAtRaw); err != nil {
			return err
		}
		event := attemptEvent{
			Sequence: head.lastSequence + 1, AttemptID: input.AttemptID,
			Kind: eventQueued, StateAfter: AttemptStateQueued,
			ActorID: actorID, Reason: reason, OccurredAt: occurredAt,
		}
		if err := insertAttemptEvent(
			ctx, tx, metadata.databaseID, event,
			head.lastFencingToken, head.lastFencingToken,
		); err != nil {
			return err
		}
		if options.fault != nil {
			options.fault("before-commit")
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if options.fault != nil {
			options.fault("after-commit")
		}
		result = AttemptCreateResult{Created: true, Attempt: Attempt{
			AttemptID: input.AttemptID, RunID: input.RunID, SpecDigest: admitted.SpecDigest,
			AttemptNumber: attemptNumber, MutationScope: input.MutationScope,
			ActorID: actorID, Reason: reason, CreatedAt: occurredAt,
			CreatedSequence: event.Sequence, State: AttemptStateQueued,
			LastEventSequence: event.Sequence, UpdatedAt: occurredAt,
		}}
		return nil
	})
	if err != nil {
		return AttemptCreateResult{}, fmt.Errorf("create controller attempt: %w", err)
	}
	return result, nil
}

// ClaimNextAttempt atomically leases the oldest queued attempt whose mutation
// scope is not held or awaiting reconciliation. ClaimID makes response-loss
// retries exact and prevents accidental acquisition of additional work.
