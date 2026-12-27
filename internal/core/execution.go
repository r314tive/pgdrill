package core

import (
	"context"
	"fmt"

	"github.com/r314tive/pgdrill/internal/finalize"
	"github.com/r314tive/pgdrill/internal/model"
)

func initialExecution(id model.AttemptIdentity, mode model.DrillMode) model.Execution {
	return model.Execution{Schema: model.ExecutionSchema, Identity: id, Mode: mode, Phase: model.ExecutionClaimed}
}

// Never guess whether a failed persistence call reached rename. Stop moving
// the cursor and leave inspection to the next owner. Cleanup stays available.
func (l *runLifecycle) advance(ctx context.Context, phase model.ExecutionPhase, stage model.DrillStage, failed bool, status model.DrillStatus) error {
	if l.journal == nil {
		return nil
	}
	if l.cursorErr != nil {
		return l.cursorErr
	}
	next := l.cursor
	next.Phase = phase
	next.Publication = l.publication
	next.Stage = stage
	next.Failed = next.Failed || failed
	next.Status = status
	write, cancel := finalize.Context(ctx, l.finalizationTimeout)
	defer cancel()
	var err error
	if phase == model.ExecutionDecided {
		err = l.journal.Decide(write, l.cursor, next, l.candidate)
	} else {
		err = l.journal.Advance(write, l.cursor, next)
	}
	if err != nil {
		l.cursorErr = fmt.Errorf("persist execution %s/%s: %w", phase, stage, err)
		return l.cursorErr
	}
	l.cursor = next
	return nil
}

func checkRecoveryCursor(ctx context.Context, store RecoveryReader, id model.AttemptIdentity) error {
	state, err := store.Execution(ctx, id)
	if err != nil {
		return fmt.Errorf("read execution cursor: %w", err)
	}
	switch state.Phase {
	case model.ExecutionPublishing:
		return fmt.Errorf("attempt %q has uncertain report publication; inspect report and history", id.AttemptID)
	case model.ExecutionDecided, model.ExecutionReported, model.ExecutionFinished:
		return fmt.Errorf("attempt %q already committed a terminal result", id.AttemptID)
	}
	return nil
}
