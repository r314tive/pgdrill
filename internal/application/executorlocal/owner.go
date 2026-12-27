// Package executorlocal owns one local controller/executor process session.
// It acquires assignments before running a fixed worker batch. Run admission,
// enrollment, and scheduling remain separate application operations.
package executorlocal

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/application/executorrun"
	"github.com/r314tive/pgdrill/internal/application/executorstartup"
	"github.com/r314tive/pgdrill/internal/application/executorsupervisor"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
)

var (
	ErrSessionUsed    = errors.New("local executor session is already used or closed")
	ErrSessionRunning = errors.New("local executor session is still running")
	// ErrProcessTerminationRequired means Close must not release store locks.
	// The caller must terminate the process without reusing this owner.
	ErrProcessTerminationRequired = errors.New("local executor shutdown is unproven; process termination is required")
)

// Options selects pre-existing controller/journal state and private local
// configuration. The executor principal is deployment input, never taken from
// an assignment. Access to the private files is the local trust boundary.
type Options struct {
	ControllerDir  string
	JournalDir     string
	OutputDir      string
	ConfigManifest string
	ControllerID   string
	ExecutorID     string
	MaxWorkers     int
}

type sessionRunner interface {
	Run(context.Context, executor.StartupSession) error
}

// Owner keeps both process locks until every operation and worker has stopped.
// It permits acquisitions before one Run and exposes neither store handle.
type Owner struct {
	controller *controllerstore.Store
	journal    *executor.Journal
	dispatch   *attemptdispatch.Service
	startup    *executorstartup.Service
	supervisor sessionRunner
	options    Options

	mu       sync.Mutex
	used     bool
	running  bool
	closed   bool
	unproven bool
}

// Open verifies inputs, opens existing stores under their exclusive locks,
// and wires local engine, heartbeat, recovery, and startup services. It does
// not import inventory, enroll an executor, claim work, or invoke an engine.
// Older schemas require a separate verified backup-before-migrate upgrade.
func Open(ctx context.Context, options Options) (_ *Owner, returnErr error) {
	if ctx == nil {
		return nil, fmt.Errorf("local executor context is required")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateOptions(options); err != nil {
		return nil, err
	}
	resolver, err := executorrun.LoadFileConfigResolver(ctx, options.ConfigManifest)
	if err != nil {
		return nil, err
	}
	controller, err := controllerstore.OpenExisting(ctx, options.ControllerDir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if returnErr != nil {
			returnErr = errors.Join(returnErr, controller.Close())
		}
	}()
	diagnostics, err := controller.Diagnostics(ctx)
	if err != nil {
		return nil, err
	}
	if diagnostics.DatabaseID != options.ControllerID || diagnostics.AssignmentBlocked {
		return nil, fmt.Errorf("local controller identity differs or restore reconciliation is pending")
	}
	journal, err := executor.OpenExisting(ctx, options.JournalDir, executor.Config{ExecutorID: options.ExecutorID})
	if err != nil {
		return nil, err
	}
	defer func() {
		if returnErr != nil {
			returnErr = errors.Join(returnErr, journal.Close())
		}
	}()
	owner := &Owner{controller: controller, journal: journal, options: options}
	if err := owner.configure(resolver); err != nil {
		return nil, err
	}
	return owner, nil
}

// Run reconciles retained assignments, then owns exactly one fixed worker
// batch. A nil return proves worker completion, not passed recovery verdicts;
// failed drills and quarantined unknown outcomes are read from history/state.
func (o *Owner) Run(ctx context.Context) (executorstartup.Result, error) {
	if o == nil || o.supervisor == nil {
		return executorstartup.Result{}, fmt.Errorf("local executor owner is not initialized")
	}
	if ctx == nil {
		return executorstartup.Result{}, fmt.Errorf("local executor run context is required")
	}
	if err := ctx.Err(); err != nil {
		return executorstartup.Result{}, err
	}
	o.mu.Lock()
	if o.used || o.closed {
		o.mu.Unlock()
		return executorstartup.Result{}, ErrSessionUsed
	}
	if o.running {
		o.mu.Unlock()
		return executorstartup.Result{}, ErrSessionRunning
	}
	o.used, o.running = true, true
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		o.running = false
		o.mu.Unlock()
	}()
	if _, pending, err := o.journal.PendingAssignmentClaim(ctx); err != nil || pending {
		if err == nil {
			err = executor.ErrAssignmentClaimPending
		}
		return executorstartup.Result{}, err
	}
	reconciled, err := o.reconcileStartup(ctx)
	if err != nil {
		return executorstartup.Result{}, err
	}
	err = o.supervisor.Run(ctx, reconciled.Session)
	if errors.Is(err, executorsupervisor.ErrWorkerShutdownTimeout) {
		o.mu.Lock()
		o.unproven = true
		o.mu.Unlock()
		return reconciled, errors.Join(ErrProcessTerminationRequired, err)
	}
	return reconciled, err
}

func (o *Owner) reconcileStartup(ctx context.Context) (executorstartup.Result, error) {
	// Expiry is a controller transition, not an observer's clock inference.
	// Existing reports remain available for explicit terminal reconciliation.
	for batch := 0; ; batch++ {
		if batch == 100 {
			return executorstartup.Result{}, fmt.Errorf("local executor startup expiry backlog exceeds its bounded pass")
		}
		sweepCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		result, err := o.dispatch.SweepExpired(sweepCtx, attemptdispatch.ExpirySweepRequest{
			ActorID: o.options.ExecutorID, Reason: "local executor startup lease expiry", Limit: 100,
		})
		cancel()
		if err != nil {
			return executorstartup.Result{}, err
		}
		if !result.DueRemaining {
			break
		}
	}
	return o.startup.Reconcile(ctx)
}

// Close refuses an ongoing acquisition or Run, and requires proven worker
// shutdown. On ErrProcessTerminationRequired the stores deliberately stay open.
func (o *Owner) Close() error {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.unproven {
		return ErrProcessTerminationRequired
	}
	if o.running {
		return ErrSessionRunning
	}
	if o.closed {
		return nil
	}
	o.closed = true
	return errors.Join(o.journal.Close(), o.controller.Close())
}

func validateOptions(options Options) error {
	if err := executorprincipal.Validate(options.ExecutorID); err != nil {
		return err
	}
	if len(options.ControllerID) != 32 || strings.Trim(options.ControllerID, "0123456789abcdef") != "" {
		return fmt.Errorf("local executor controller identity is invalid")
	}
	if options.MaxWorkers < 1 || options.MaxWorkers > 64 {
		return fmt.Errorf("local executor worker limit must be between 1 and 64")
	}
	directories := []string{options.ControllerDir, options.JournalDir, options.OutputDir}
	for _, path := range append(directories, options.ConfigManifest) {
		if len(path) > 4096 || !utf8.ValidString(path) || !filepath.IsAbs(path) ||
			filepath.Clean(path) != path || filepath.Dir(path) == path || strings.TrimSpace(path) != path ||
			strings.IndexFunc(path, unicode.IsControl) >= 0 {
			return fmt.Errorf("local executor paths must be clean absolute non-root paths")
		}
	}
	for i, left := range directories {
		for _, right := range directories[i+1:] {
			if err := config.ValidateLocalStorageDirectory(left, right); err != nil {
				return fmt.Errorf("local executor directories must be disjoint: %w", err)
			}
		}
	}
	return nil
}
