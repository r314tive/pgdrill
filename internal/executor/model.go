// Package executor owns durable local execution admission and outbound
// delivery state. It does not own controller scheduling or recovery verdicts.
package executor

import (
	"errors"
	"regexp"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/controllerstore"
)

var (
	executorIDPattern  = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._:/-]{0,126}[A-Za-z0-9])?$`)
	attemptIDPattern   = regexp.MustCompile(`^attempt-[0-9a-f]{24}$`)
	claimIDPattern     = regexp.MustCompile(`^claim-[0-9a-f]{24}$`)
	heartbeatIDPattern = regexp.MustCompile(`^heartbeat-[0-9a-f]{24}$`)
	rawDigestPattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)

	// ErrClosed identifies use after the journal released its database and lock.
	ErrClosed = errors.New("executor journal is closed")
	// ErrAssignmentConflict identifies immutable assignment identity reuse.
	ErrAssignmentConflict = errors.New("executor assignment conflict")
	// ErrAssignmentNotFound identifies an unknown locally admitted claim.
	ErrAssignmentNotFound = errors.New("executor assignment not found")
	// ErrAssignmentClaimNotFound identifies a missing durable assignment-claim
	// request when a controller result is committed locally.
	ErrAssignmentClaimNotFound = errors.New("executor assignment claim not found")
	// ErrAssignmentClaimConflict identifies immutable pending-claim input or
	// controller-result disagreement.
	ErrAssignmentClaimConflict = errors.New("executor assignment claim conflict")
	// ErrAssignmentClaimPending identifies a durable controller request that
	// must be resolved before startup reconciliation or direct admission.
	ErrAssignmentClaimPending = errors.New("executor assignment claim is pending")
	// ErrAssignmentClaimBlocked identifies a new claim request attempted outside
	// an empty unresolved journal or a verified ready startup boundary.
	ErrAssignmentClaimBlocked = errors.New("executor assignment claim is blocked")
	// ErrAssignmentClaimEpochRequired identifies a legacy pending claim that
	// predates controller restore-lineage binding and cannot be migrated safely.
	ErrAssignmentClaimEpochRequired = errors.New("executor assignment claim requires controller epoch reconciliation")
	// ErrAssignmentClaimSequenceRequired identifies a pending pre-sequence claim
	// that cannot be promoted without inventing controller delivery history.
	ErrAssignmentClaimSequenceRequired = errors.New("executor assignment claim requires stream sequence reconciliation")
	// ErrClaimOutcomeAcknowledgementNotFound identifies an acknowledgement that
	// has not been prepared from a durable claim outcome.
	ErrClaimOutcomeAcknowledgementNotFound = errors.New("executor claim outcome acknowledgement not found")
	// ErrClaimOutcomeAcknowledgementConflict identifies immutable request or
	// controller receipt disagreement.
	ErrClaimOutcomeAcknowledgementConflict = errors.New("executor claim outcome acknowledgement conflict")
	// ErrClaimOutcomeAcknowledgementUnavailable identifies a pending or legacy
	// claim that cannot produce sequenced acknowledgement evidence.
	ErrClaimOutcomeAcknowledgementUnavailable = errors.New("executor claim outcome acknowledgement is unavailable")
	// ErrHeartbeatNotFound identifies an unknown outbound heartbeat.
	ErrHeartbeatNotFound = errors.New("executor heartbeat not found")
	// ErrHeartbeatConflict identifies a receipt or identity collision.
	ErrHeartbeatConflict = errors.New("executor heartbeat conflict")
	// ErrHeartbeatStateChanged identifies a locally known controller deadline
	// that advanced before a heartbeat could be prepared for it.
	ErrHeartbeatStateChanged = errors.New("executor heartbeat state changed")
	// ErrCorrupt identifies journal content that disagrees with its durable
	// identities, sequence, or receipt chain.
	ErrCorrupt = errors.New("executor journal is corrupt")
	// ErrReconciliationChanged identifies a journal mutation after a startup
	// reconciliation snapshot was captured.
	ErrReconciliationChanged = errors.New("executor reconciliation snapshot changed")
	// ErrStartupSessionChanged identifies use of an obsolete or concurrently
	// replaced executor startup session.
	ErrStartupSessionChanged = errors.New("executor startup session changed")
	// ErrStartupSessionActive identifies an attempt to replace a session while
	// it durably owns per-claim workers in the current process.
	ErrStartupSessionActive = errors.New("executor startup session is supervising workers")
	// ErrStartupAuthorityExpired identifies active authority that elapsed after
	// disposition commit but before worker ownership could be activated.
	ErrStartupAuthorityExpired = errors.New("executor startup authority expired before activation")
	// ErrStartupMutationBlocked identifies a write that would invalidate the
	// fixed assignment or heartbeat state of a ready startup session, or mutate
	// work that the active supervisor does not own.
	ErrStartupMutationBlocked = errors.New("executor startup session blocks journal mutation")
	// ErrStartupObservationInvalid identifies malformed, incomplete, stale, or
	// assignment-mismatched authority evidence.
	ErrStartupObservationInvalid = errors.New("executor startup observation is invalid")
)

// Config binds one journal to one executor identity.
type Config struct {
	ExecutorID string
}

// AssignmentRecord is the executor's durable view of one exact controller
// assignment. KnownExpiresAt advances only through validated controller
// heartbeat receipts.
type AssignmentRecord struct {
	AssignmentDigest string
	ClaimID          string
	AttemptID        string
	RunID            string
	SpecDigest       string
	MutationScope    string
	LeaseID          string
	HolderID         string
	LeaseGeneration  int64
	FencingToken     int64
	IssuedAt         time.Time
	InitialExpiresAt time.Time
	KnownExpiresAt   time.Time
	AdmittedAt       time.Time
	Snapshot         attemptdispatch.AssignmentSnapshot
}

// AdmissionResult distinguishes a new local commit from an exact retry.
type AdmissionResult struct {
	Assignment AssignmentRecord
	Created    bool
}

// AssignmentClaim is the exact durable request that may be retried against a
// controller after response loss or process restart.
type AssignmentClaim struct {
	ClaimID         string
	HolderID        string
	ControllerID    string
	AssignmentEpoch string
	StreamID        string
	Sequence        int64
	LeaseDuration   time.Duration
	PreparedAt      time.Time
}

// PrepareAssignmentClaimResult distinguishes a new outbox commit from reuse
// of the unresolved request already retained by the journal.
type PrepareAssignmentClaimResult struct {
	Claim   AssignmentClaim
	Created bool
}

// AssignmentClaimResolutionRecord is the executor's durable copy of
// controller evidence that an exact claim has no active work in the controller
// state represented by that receipt.
type AssignmentClaimResolutionRecord struct {
	Claim      AssignmentClaim
	Resolution controllerstore.AttemptClaimResolution
	ResolvedAt time.Time
}

// ResolveAssignmentClaimResult distinguishes a new local commit from an
// exact retry after response loss.
type ResolveAssignmentClaimResult struct {
	Record  AssignmentClaimResolutionRecord
	Created bool
}

// AssignmentClaimRetirementRecord is the executor's durable copy of a
// controller receipt rejecting an exact pending request below a retired stream
// boundary.
type AssignmentClaimRetirementRecord struct {
	Claim      AssignmentClaim
	Retirement controllerstore.RetiredClaimReceipt
	ResolvedAt time.Time
}

// RetireAssignmentClaimResult distinguishes a new local commit from an exact
// retry after response loss.
type RetireAssignmentClaimResult struct {
	Record  AssignmentClaimRetirementRecord
	Created bool
}

// ClaimOutcomeAcknowledgement retains one exact outbound acknowledgement and
// its optional matching receipt. Retirement and restore disagreement close
// delivery without asserting controller acceptance of the outcome.
type ClaimOutcomeAcknowledgement struct {
	Request        controllerstore.ClaimOutcomeAcknowledgement
	PreparedAt     time.Time
	Receipt        *controllerstore.ClaimOutcomeAcknowledgementReceipt
	AcknowledgedAt time.Time
	Retirement     *controllerstore.RetiredClaimAcknowledgementReceipt
	RetiredAt      time.Time
	Unavailable    *controllerstore.UnavailableClaimAcknowledgementReceipt
	UnavailableAt  time.Time
}

// PrepareClaimOutcomeAcknowledgementResult distinguishes a new outbox commit
// from an exact retry.
type PrepareClaimOutcomeAcknowledgementResult struct {
	Acknowledgement ClaimOutcomeAcknowledgement
	Created         bool
}

// AcknowledgeClaimOutcomeResult distinguishes a new receipt commit from an
// exact retry after local response loss.
type AcknowledgeClaimOutcomeResult struct {
	Acknowledgement ClaimOutcomeAcknowledgement
	Created         bool
}

// Heartbeat is one durable outbound request and its optional exact controller
// acknowledgement.
type Heartbeat struct {
	HeartbeatID    string
	ClaimID        string
	Sequence       int64
	Proof          controllerstore.LeaseProof
	CreatedAt      time.Time
	AcknowledgedAt time.Time
	Receipt        *controllerstore.AttemptHeartbeatReceipt
}

// PrepareHeartbeatResult distinguishes a new request from a pending retry.
type PrepareHeartbeatResult struct {
	Heartbeat Heartbeat
	Created   bool
}

// AcknowledgeHeartbeatResult distinguishes a new acknowledgement from an
// exact response retry.
type AcknowledgeHeartbeatResult struct {
	Heartbeat Heartbeat
	Created   bool
}

// HeartbeatScheduleState is one transactionally consistent view used to
// decide whether a new heartbeat may be prepared or an existing request must
// be retried. It does not establish that the controller lease is still live.
type HeartbeatScheduleState struct {
	Assignment       AssignmentRecord
	PendingHeartbeat *Heartbeat
}

// ReconciliationSnapshot binds one fully verified, compact view of the
// journal state used by a future executor startup reconciler.
type ReconciliationSnapshot struct {
	JournalID       string
	ExecutorID      string
	SchemaVersion   int
	AssignmentCount int
	StateDigest     string
}

// ReconciliationCursor is an opaque position within one exact snapshot. Its
// zero value starts at the first retained assignment.
type ReconciliationCursor struct {
	claimID     string
	stateDigest string
}

// ReconciliationAssignment contains the secret-free durable assignment and
// the exact heartbeat request that still requires delivery, when one exists.
type ReconciliationAssignment struct {
	Assignment       AssignmentRecord
	PendingHeartbeat *Heartbeat
}

// ReconciliationPage is one bounded, deterministic portion of a snapshot.
// Complete means no later retained assignment exists in that snapshot.
type ReconciliationPage struct {
	Assignments []ReconciliationAssignment
	Next        ReconciliationCursor
	Complete    bool
}

// StartupPhase is the durable state of one executor startup session.
type StartupPhase string

const (
	StartupPhaseReconciling StartupPhase = "reconciling"
	StartupPhaseReady       StartupPhase = "ready"
	StartupPhaseSupervising StartupPhase = "supervising"
	// StartupPhaseAcquiring freezes a reconciled snapshot while a durable
	// assignment request is unresolved. It never grants worker ownership.
	StartupPhaseAcquiring StartupPhase = "acquiring"
)

// StartupDisposition decides only whether the current process may own the
// per-claim worker selected from observed controller authority. It does not
// authorize engine mutation; a leased execution must still commit Start.
type StartupDisposition string

const (
	StartupDispositionActive   StartupDisposition = "active"
	StartupDispositionInactive StartupDisposition = "inactive"
)

// StartupAuthorityState is a trusted observer's exact conclusion about the
// controller authority originally retained by the assignment.
type StartupAuthorityState string

const (
	StartupAuthorityLeased     StartupAuthorityState = "leased"
	StartupAuthorityRunning    StartupAuthorityState = "running"
	StartupAuthorityReleased   StartupAuthorityState = "released"
	StartupAuthorityExpired    StartupAuthorityState = "expired"
	StartupAuthorityTerminal   StartupAuthorityState = "terminal"
	StartupAuthoritySuperseded StartupAuthorityState = "superseded"
	StartupAuthorityAbsent     StartupAuthorityState = "absent"
)

// StartupObservation is secret-free authority evidence returned by a trusted
// controller observer for one exact retained assignment.
type StartupObservation struct {
	ControllerID        string
	SessionID           string
	Generation          int64
	ClaimID             string
	AssignmentDigest    string
	AttemptID           string
	LeaseID             string
	HolderID            string
	LeaseGeneration     int64
	FencingToken        int64
	Disposition         StartupDisposition
	AuthorityState      StartupAuthorityState
	ObservedAt          time.Time
	ControllerExpiresAt time.Time
	EventSequence       int64
}

// StartupSession binds one process-start reconciliation pass to the exact
// journal state it observed. A later Begin invalidates this handle.
type StartupSession struct {
	SessionID         string
	ControllerID      string
	Generation        int64
	Phase             StartupPhase
	Snapshot          ReconciliationSnapshot
	StartedAt         time.Time
	CommittedAt       time.Time
	DispositionDigest string
}

// StartupAssignment is one exact retained assignment plus its durable current
// startup disposition and observation.
type StartupAssignment struct {
	Assignment  AssignmentRecord
	Disposition StartupDisposition
	Observation StartupObservation
}

// StartupCursor is an opaque position within one ready startup session.
type StartupCursor struct {
	claimID    string
	sessionID  string
	generation int64
}

// StartupPage is one bounded deterministic page of durable dispositions.
type StartupPage struct {
	Assignments []StartupAssignment
	Next        StartupCursor
	Complete    bool
}
