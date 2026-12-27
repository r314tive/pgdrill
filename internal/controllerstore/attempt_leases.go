package controllerstore

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"
)

func (s *Store) ClaimNextAttempt(ctx context.Context, request ClaimRequest) (ClaimResult, error) {
	return s.claimNextAttempt(ctx, request, attemptOptions{now: time.Now})
}

func (s *Store) claimNextAttempt(
	ctx context.Context,
	request ClaimRequest,
	options attemptOptions,
) (ClaimResult, error) {
	if err := validateClaimRequest(ctx, request, options.now); err != nil {
		return ClaimResult{}, err
	}

	var result ClaimResult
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
		epoch, err := currentAssignmentEpoch(ctx, tx, metadata)
		if err != nil {
			return err
		}
		if _, retired, err := retiredClaimReceiptForRequest(
			ctx, tx, metadata, epoch.EpochID, request,
		); err != nil {
			return err
		} else if retired {
			return fmt.Errorf("%w: claim_id %q", ErrAttemptClaimRetired, request.ClaimID)
		}
		resolution, found, err := loadAttemptClaimResolutionByClaim(
			ctx, tx, metadata, request.ClaimID,
		)
		if err != nil {
			return err
		}
		if found {
			if !matchesAttemptClaimResolutionRequest(resolution, request) {
				return fmt.Errorf(
					"%w: claim_id %q resolution is bound to different input",
					ErrAttemptConflict,
					request.ClaimID,
				)
			}
			return fmt.Errorf("%w: claim_id %q", ErrAttemptClaimResolved, request.ClaimID)
		}
		existingLease, found, err := loadLeaseByClaim(ctx, tx, metadata.databaseID, request.ClaimID)
		if err != nil {
			return err
		}
		if found {
			if !matchesLeaseRequest(existingLease, request) {
				return fmt.Errorf("%w: claim_id %q is already bound to different input", ErrAttemptConflict, request.ClaimID)
			}
			attempt, found, err := loadAttempt(ctx, tx, metadata.databaseID, existingLease.AttemptID)
			if err != nil {
				return err
			}
			if !found || attempt.Lease == nil || attempt.Lease.ClaimID != request.ClaimID ||
				(attempt.State != AttemptStateLeased && attempt.State != AttemptStateRunning) {
				return fmt.Errorf("%w: claim_id %q is no longer active", ErrAttemptLeaseLost, request.ClaimID)
			}
			if request.AssignmentEpoch != epoch.EpochID {
				return fmt.Errorf(
					"%w: claim %q names %s, current epoch is %s",
					ErrAttemptEpochMismatch,
					request.ClaimID,
					request.AssignmentEpoch,
					epoch.EpochID,
				)
			}
			if err := requireAssignmentAllowed(ctx, tx); err != nil {
				return err
			}
			result.Attempt = attempt
			return nil
		}
		if request.AssignmentEpoch != epoch.EpochID {
			return fmt.Errorf(
				"%w: claim %q names %s, current epoch is %s",
				ErrAttemptEpochMismatch,
				request.ClaimID,
				request.AssignmentEpoch,
				epoch.EpochID,
			)
		}
		if err := requireAssignmentAllowed(ctx, tx); err != nil {
			return err
		}
		if !claimRequestHasStream(request) {
			return fmt.Errorf("%w: claim_id %q", ErrClaimStreamRequired, request.ClaimID)
		}
		streamPosition, err := requireNextClaimStreamPosition(ctx, tx, metadata, request)
		if err != nil {
			return err
		}

		attempts, err := loadAttempts(ctx, tx, metadata.databaseID)
		if err != nil {
			return err
		}
		blocked := make(map[string]struct{})
		for _, attempt := range attempts {
			if attempt.State == AttemptStateLeased || attempt.State == AttemptStateRunning ||
				attempt.State == AttemptStateReconciliationRequired {
				blocked[attempt.MutationScope] = struct{}{}
			}
		}
		var selected Attempt
		for _, attempt := range attempts {
			if attempt.State != AttemptStateQueued {
				continue
			}
			if _, exists := blocked[attempt.MutationScope]; exists {
				continue
			}
			selected = attempt
			break
		}
		if selected.AttemptID == "" {
			return ErrAttemptQueueEmpty
		}
		issuedAt, head, err := nextAttemptEventTime(ctx, tx, metadata, options.now)
		if err != nil {
			return err
		}
		if head.lastFencingToken == math.MaxInt64 {
			return fmt.Errorf("controller fencing token is exhausted")
		}
		generation, err := nextLeaseGeneration(ctx, tx, selected.AttemptID)
		if err != nil {
			return err
		}
		fencingToken := head.lastFencingToken + 1
		expiresAt := issuedAt.Add(request.LeaseDuration)
		lease := attemptLeaseRecord{
			AttemptID: selected.AttemptID,
			AttemptLease: AttemptLease{
				ClaimID: request.ClaimID, StreamID: request.StreamID,
				ClaimSequence: request.Sequence, AssignmentEpoch: request.AssignmentEpoch,
				Generation:   generation,
				FencingToken: fencingToken, HolderID: request.HolderID,
				IssuedAt: issuedAt, ExpiresAt: expiresAt,
			},
			InitialExpiresAt: expiresAt,
		}
		lease.LeaseID, err = leaseIdentity(metadata.databaseID, lease)
		if err != nil {
			return err
		}
		if err := insertLease(ctx, tx, lease); err != nil {
			return err
		}
		event := attemptEvent{
			Sequence: head.lastSequence + 1, AttemptID: selected.AttemptID,
			Kind: eventLeaseAcquired, StateAfter: AttemptStateLeased,
			ActorID: request.HolderID, Reason: "lease acquired", OccurredAt: issuedAt,
			ClaimID: request.ClaimID, ExpiresAt: expiresAt,
		}
		if err := insertAttemptEvent(
			ctx, tx, metadata.databaseID, event,
			head.lastFencingToken, fencingToken,
		); err != nil {
			return err
		}
		if err := advanceClaimStreamPosition(ctx, tx, streamPosition, request); err != nil {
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
		selected.State = AttemptStateLeased
		selected.LastEventSequence = event.Sequence
		selected.UpdatedAt = issuedAt
		selected.Lease = cloneLease(&lease.AttemptLease)
		result = ClaimResult{Attempt: selected, Created: true}
		return nil
	})
	if err != nil {
		return ClaimResult{}, fmt.Errorf("claim controller attempt: %w", err)
	}
	return result, nil
}

// StartAttempt records the protocol boundary that must commit before the first
// engine mutation. A stale or expired lease cannot cross this boundary.
func (s *Store) StartAttempt(ctx context.Context, proof LeaseProof) (Attempt, error) {
	attempt, _, err := s.transitionLease(ctx, proof, "execution started", 0, "", "", "", "", eventExecutionStarted, attemptOptions{now: time.Now})
	return attempt, err
}

// ReleaseAttemptLease safely returns work to the queue only before StartAttempt.
func (s *Store) ReleaseAttemptLease(ctx context.Context, proof LeaseProof, actorID, reason string) (Attempt, error) {
	attempt, _, err := s.transitionLease(ctx, proof, reason, 0, actorID, "", "", "", eventLeaseReleased, attemptOptions{now: time.Now})
	return attempt, err
}

// ExpireAttemptLease observes one expired lease. Pre-mutation work returns to
// the queue; running work becomes reconciliation_required and remains fenced.
func (s *Store) ExpireAttemptLease(ctx context.Context, proof LeaseProof, actorID, reason string) (Attempt, error) {
	attempt, _, err := s.transitionLease(ctx, proof, reason, 0, actorID, "", "", "", eventLeaseExpired, attemptOptions{now: time.Now})
	return attempt, err
}

// RequeueReconciledAttempt records external evidence that an expired running
// attempt no longer owns mutable state, then returns it to the queue.
func (s *Store) RequeueReconciledAttempt(
	ctx context.Context,
	proof LeaseProof,
	actorID string,
	reason string,
	reconciliationDigest string,
) (Attempt, error) {
	attempt, _, err := s.transitionLease(ctx, proof, reason, 0, actorID, reconciliationDigest, "", "", eventReconciliationCompleted, attemptOptions{now: time.Now})
	return attempt, err
}

// CompleteAttempt records a caller-validated engine status and report digest.
// The store does not load or validate the report artifact itself. Exact retry
// with the original proof, status, and digest returns the terminal record.
func (s *Store) CompleteAttempt(
	ctx context.Context,
	proof LeaseProof,
	status string,
	reportDigest string,
) (AttemptCompleteResult, error) {
	attempt, created, err := s.transitionLease(ctx, proof, "engine report accepted", 0, proof.HolderID, "", status, reportDigest, eventTerminal, attemptOptions{now: time.Now})
	if err != nil {
		return AttemptCompleteResult{}, err
	}
	return AttemptCompleteResult{Attempt: attempt, Created: created}, nil
}

func (s *Store) transitionLease(
	ctx context.Context,
	proof LeaseProof,
	reason string,
	duration time.Duration,
	actorID string,
	reconciliationDigest string,
	terminalStatus string,
	reportDigest string,
	kind attemptEventKind,
	options attemptOptions,
) (Attempt, bool, error) {
	if ctx == nil {
		return Attempt{}, false, fmt.Errorf("controller attempt transition context is required")
	}
	if err := ctx.Err(); err != nil {
		return Attempt{}, false, err
	}
	if err := validateLeaseProof(proof); err != nil {
		return Attempt{}, false, err
	}
	if options.now == nil {
		return Attempt{}, false, fmt.Errorf("controller attempt clock is required")
	}
	if actorID == "" {
		actorID = proof.HolderID
	}
	if err := validateInventoryID("actor_id", actorID); err != nil {
		return Attempt{}, false, err
	}
	if reason == "" || strings.TrimSpace(reason) != reason {
		return Attempt{}, false, fmt.Errorf("controller attempt transition reason is required without surrounding whitespace")
	}
	if err := validateInventoryText("reason", reason, maxInventoryReasonBytes); err != nil {
		return Attempt{}, false, err
	}
	if kind == eventLeaseRenewed {
		if err := validateLeaseDuration(duration); err != nil {
			return Attempt{}, false, err
		}
	}
	if kind == eventReconciliationCompleted && !validRunDigest(reconciliationDigest) {
		return Attempt{}, false, fmt.Errorf("reconciliation digest must be a sha256 digest")
	}
	if kind == eventTerminal {
		if !validTerminalStatus(terminalStatus) || !validRunDigest(reportDigest) {
			return Attempt{}, false, fmt.Errorf("terminal status and report digest are invalid")
		}
	}

	var result Attempt
	var created bool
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
		if kind == eventLeaseRenewed || kind == eventExecutionStarted {
			if err := requireAssignmentAllowed(ctx, tx); err != nil {
				return err
			}
		}
		attempt, found, err := loadAttempt(ctx, tx, metadata.databaseID, proof.AttemptID)
		if err != nil {
			return err
		}
		if !found {
			return ErrAttemptNotFound
		}
		if kind == eventTerminal && attempt.State == AttemptStateTerminal {
			lease, found, err := loadLeaseByClaim(ctx, tx, metadata.databaseID, proof.ClaimID)
			if err != nil {
				return err
			}
			if !found || !matchesLeaseRecordProof(lease, proof) {
				return ErrAttemptLeaseLost
			}
			latest, err := loadLatestAttemptEvent(ctx, tx, metadata.databaseID, attempt.AttemptID)
			if err != nil {
				return err
			}
			if latest.Sequence != attempt.LastEventSequence || latest.Kind != eventTerminal {
				return fmt.Errorf("%w: terminal attempt has no matching latest event", ErrAttemptCorrupt)
			}
			if latest.ClaimID != proof.ClaimID {
				return ErrAttemptLeaseLost
			}
			if attempt.Terminal == nil || attempt.Terminal.Status != terminalStatus ||
				attempt.Terminal.ReportDigest != reportDigest {
				return fmt.Errorf("%w: terminal attempt is bound to a different report", ErrAttemptConflict)
			}
			result = attempt
			return nil
		}
		if kind == eventLeaseExpired {
			latest, err := loadLatestAttemptEvent(ctx, tx, metadata.databaseID, attempt.AttemptID)
			if err != nil {
				return err
			}
			if latest.Sequence != attempt.LastEventSequence {
				return fmt.Errorf("%w: latest attempt event changed during expiry retry", ErrAttemptCorrupt)
			}
			if latest.Kind == eventLeaseExpired && latest.ClaimID == proof.ClaimID {
				lease, found, err := loadLeaseByClaim(ctx, tx, metadata.databaseID, proof.ClaimID)
				if err != nil {
					return err
				}
				if !found || !matchesLeaseRecordProof(lease, proof) {
					return ErrAttemptLeaseLost
				}
				if latest.ActorID != actorID || latest.Reason != reason {
					return fmt.Errorf("%w: lease expiry is already bound to different attribution",
						ErrAttemptConflict)
				}
				result = attempt
				return nil
			}
		}
		if !matchesLeaseProof(attempt.Lease, proof) {
			return ErrAttemptLeaseLost
		}
		if kind == eventExecutionStarted && attempt.State == AttemptStateRunning {
			observedAt, _, err := attemptObservationTime(ctx, tx, metadata, options.now)
			if err != nil {
				return err
			}
			if !observedAt.Before(attempt.Lease.ExpiresAt) {
				return ErrAttemptLeaseLost
			}
			result = attempt
			return nil
		}
		occurredAt, head, err := nextAttemptEventTime(ctx, tx, metadata, options.now)
		if err != nil {
			return err
		}
		event := attemptEvent{
			Sequence: head.lastSequence + 1, AttemptID: attempt.AttemptID,
			Kind: kind, ActorID: actorID, Reason: reason, OccurredAt: occurredAt,
			ClaimID: proof.ClaimID,
		}
		switch kind {
		case eventLeaseRenewed:
			if attempt.State != AttemptStateLeased && attempt.State != AttemptStateRunning {
				return ErrAttemptState
			}
			if !occurredAt.Before(attempt.Lease.ExpiresAt) {
				return ErrAttemptLeaseLost
			}
			event.ExpiresAt = occurredAt.Add(duration)
			if !event.ExpiresAt.After(attempt.Lease.ExpiresAt) {
				return fmt.Errorf("renewed lease expiry must extend the current lease")
			}
			event.StateAfter = attempt.State
		case eventExecutionStarted:
			if attempt.State != AttemptStateLeased || !occurredAt.Before(attempt.Lease.ExpiresAt) {
				return ErrAttemptLeaseLost
			}
			event.StateAfter = AttemptStateRunning
		case eventLeaseReleased:
			if attempt.State != AttemptStateLeased || !occurredAt.Before(attempt.Lease.ExpiresAt) {
				return ErrAttemptLeaseLost
			}
			event.StateAfter = AttemptStateQueued
		case eventLeaseExpired:
			if attempt.State != AttemptStateLeased && attempt.State != AttemptStateRunning {
				return ErrAttemptState
			}
			if occurredAt.Before(attempt.Lease.ExpiresAt) {
				return ErrAttemptLeaseNotExpired
			}
			if attempt.State == AttemptStateLeased {
				event.StateAfter = AttemptStateQueued
			} else {
				event.StateAfter = AttemptStateReconciliationRequired
			}
		case eventReconciliationCompleted:
			if attempt.State != AttemptStateReconciliationRequired {
				return ErrAttemptState
			}
			event.StateAfter = AttemptStateQueued
			event.ReconciliationDigest = reconciliationDigest
		case eventTerminal:
			if attempt.State != AttemptStateRunning || !occurredAt.Before(attempt.Lease.ExpiresAt) {
				return ErrAttemptLeaseLost
			}
			event.StateAfter = AttemptStateTerminal
			event.TerminalStatus = terminalStatus
			event.ReportDigest = reportDigest
		default:
			return fmt.Errorf("unsupported controller attempt transition %q", kind)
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
		created = true
		attempt.State = event.StateAfter
		attempt.LastEventSequence = event.Sequence
		attempt.UpdatedAt = occurredAt
		switch event.StateAfter {
		case AttemptStateQueued:
			attempt.Lease = nil
		case AttemptStateLeased, AttemptStateRunning:
			if !event.ExpiresAt.IsZero() {
				attempt.Lease.ExpiresAt = event.ExpiresAt
			}
		case AttemptStateTerminal:
			attempt.Lease = nil
			attempt.Terminal = &AttemptTerminalRecord{Status: terminalStatus, ReportDigest: reportDigest, OccurredAt: occurredAt}
		}
		result = attempt
		return nil
	})
	if err != nil {
		return Attempt{}, false, fmt.Errorf("transition controller attempt: %w", err)
	}
	return result, created, nil
}

// Attempt returns one reconstructed controller attempt.
