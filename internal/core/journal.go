package core

import (
	"context"
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/finalize"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

// Journal separates admission of a single mutation from exclusive ownership
// of an attempt. Inspection does not need ownership. Reconciliation, cleanup
// and live execution all do, even when they use different operation keys.
type Journal interface {
	StageReport(context.Context, report.Candidate) error
	// Decide is the only transition to decided. It must compare the exact
	// staged bytes with the selected candidate under the cursor lock.
	Decide(context.Context, model.Execution, model.Execution, report.Candidate) error
	CheckpointStore
	Execution(context.Context, model.AttemptIdentity) (model.Execution, error)
	Advance(context.Context, model.Execution, model.Execution) error
	AcquireAttempt(model.AttemptIdentity) (release func(), err error)
}

func (l *runLifecycle) claim(ctx context.Context, journal Journal, id model.AttemptIdentity, mode model.DrillMode) (func(), error) {
	release, err := claimFreshAttempt(ctx, journal, id, mode, l.finalizationTimeout)
	if err != nil {
		return nil, err
	}
	l.journal = journal
	l.cursor = initialExecution(id, mode)
	return release, nil
}

// Claim before the first event: a rejected replay must not publish a second
// terminal report for an existing attempt. The caller holds ownership through
// finalization, including detached cleanup. Do not retain a journal data lock.
func claimFreshAttempt(ctx context.Context, journal Journal, id model.AttemptIdentity, mode model.DrillMode, timeout time.Duration) (func(), error) {
	release, err := journal.AcquireAttempt(id)
	if err != nil {
		return nil, fmt.Errorf("claim attempt %q: %w", id.AttemptID, err)
	}
	// A canceled fresh attempt still owes its caller an aborted report.
	// Bound the read independently, without detaching the mutation context.
	inspect, cancel := finalize.Context(ctx, timeout)
	defer cancel()
	existing, err := journal.List(inspect, id)
	if err != nil {
		release()
		return nil, fmt.Errorf("inspect attempt %q: %w", id.AttemptID, err)
	}
	if len(existing) != 0 {
		release()
		return nil, fmt.Errorf("attempt %q already has checkpoints; reconcile attempt before another execution", id.AttemptID)
	}
	if err := journal.Advance(inspect, model.Execution{}, initialExecution(id, mode)); err != nil {
		release()
		return nil, fmt.Errorf("reserve attempt %q: %w", id.AttemptID, err)
	}
	return release, nil
}
