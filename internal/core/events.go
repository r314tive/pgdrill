package core

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/r314tive/pgdrill/internal/model"
)

type EventSinkFunc func(context.Context, model.RunEvent) error

func (f EventSinkFunc) WriteEvent(ctx context.Context, event model.RunEvent) error {
	return f(ctx, event)
}

type eventEmitter struct {
	reportDigest string
	prefix       string
	terminalTime time.Time
	sink         EventSink
	runID        string
	attemptID    string
	specDigest   string
	sequence     uint64
	pending      *model.RunEvent
	clock        func() time.Time
}

func newEventEmitter(sink EventSink, runID, attemptID, specDigest string, clock func() time.Time) (*eventEmitter, error) {
	if err := model.ValidateIdentity("event emitter run id", runID); err != nil {
		return nil, err
	}
	if err := model.ValidateIdentity("event emitter attempt id", attemptID); err != nil {
		return nil, err
	}
	if specDigest != "" && !model.IsSHA256Digest(specDigest) {
		return nil, fmt.Errorf("event emitter spec digest must be a sha256 digest")
	}
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
	return &eventEmitter{
		sink:       sink,
		runID:      runID,
		attemptID:  attemptID,
		specDigest: specDigest,
		clock:      clock,
	}, nil
}

func (e *eventEmitter) runStarted(ctx context.Context, attributes map[string]string) error {
	return e.emit(ctx, model.RunEvent{
		Type:       model.RunEventStarted,
		Attributes: attributes,
	})
}

func (e *eventEmitter) stageStarted(ctx context.Context, stage model.DrillStage) error {
	return e.emit(ctx, model.RunEvent{
		Type:  model.RunEventStageStarted,
		Stage: stage,
	})
}

func (e *eventEmitter) stageCompleted(ctx context.Context, stage model.DrillStage, outcome model.StageOutcome, message string) error {
	return e.emit(ctx, model.RunEvent{
		Type:    model.RunEventStageCompleted,
		Stage:   stage,
		Outcome: outcome,
		Message: boundedEventMessage(message),
	})
}

func (e *eventEmitter) runFinished(ctx context.Context, status model.DrillStatus, message string) error {
	var attrs map[string]string
	if e.reportDigest != "" {
		attrs = map[string]string{model.ReportDigestAttribute: e.reportDigest}
	}
	return e.emit(ctx, model.RunEvent{Attributes: attrs,
		Type:    model.RunEventFinished,
		Status:  status,
		Message: boundedEventMessage(message),
	})
}

func (e *eventEmitter) emit(ctx context.Context, event model.RunEvent) error {
	if e == nil || e.sink == nil {
		return nil
	}
	if e.pending != nil {
		pending := *e.pending
		if err := e.write(ctx, pending); err != nil {
			return fmt.Errorf("retry pending run event %d (%s): %w", pending.Sequence, pending.Type, err)
		}
		if err := e.accept(pending); err != nil {
			return err
		}
		e.pending = nil
		if sameEventIntent(pending, event) {
			return nil
		}
		// The pending event is now durably reconciled. Continue with the new
		// intent at the following sequence so a recovered start/stage event
		// cannot strand the attempt without its terminal event.
	}

	sequence := e.sequence + 1
	event.SchemaVersion = model.CurrentRunEventSchemaVersion
	event.RunID = e.runID
	event.AttemptID = e.attemptID
	event.SpecDigest = e.specDigest
	event.Sequence = sequence
	if event.Type == model.RunEventFinished && !e.terminalTime.IsZero() {
		event.OccurredAt = e.terminalTime
	} else {
		event.OccurredAt = e.clock().UTC()
	}
	event.Attributes = cloneStrings(event.Attributes)
	if err := event.Validate(); err != nil {
		return fmt.Errorf("validate run event %d: %w", event.Sequence, err)
	}
	if err := e.write(ctx, event); err != nil {
		firstErr := fmt.Errorf("write run event %d (%s): %w", event.Sequence, event.Type, err)
		// EventSink writes are immutable and idempotent by contract. An exact
		// retry reconciles the common case where publication succeeded but the
		// sink could not confirm its final durability step.
		if retryErr := e.write(ctx, event); retryErr != nil {
			pending := event
			e.pending = &pending
			return fmt.Errorf("%w; exact retry: %v", firstErr, retryErr)
		}
	}
	return e.accept(event)
}

func (e *eventEmitter) accept(event model.RunEvent) error {
	digest, err := model.ExtendEventDigest(e.prefix, event)
	if err != nil {
		return fmt.Errorf("digest accepted event: %w", err)
	}
	e.sequence = event.Sequence
	e.prefix = digest
	return nil
}

func (e *eventEmitter) write(ctx context.Context, event model.RunEvent) error {
	outbound := event
	outbound.Attributes = cloneStrings(event.Attributes)
	return e.sink.WriteEvent(ctx, outbound)
}

func (e *eventEmitter) hasPending() bool {
	return e != nil && e.pending != nil
}

func sameEventIntent(materialized, proposed model.RunEvent) bool {
	return materialized.Type == proposed.Type &&
		materialized.Stage == proposed.Stage &&
		materialized.Outcome == proposed.Outcome &&
		materialized.Status == proposed.Status &&
		materialized.Message == proposed.Message &&
		maps.Equal(materialized.Attributes, proposed.Attributes)
}

func cloneStrings(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	return maps.Clone(values)
}

func derivedAttemptID(runID string, startedAt time.Time) string {
	candidate := runID + "@" + startedAt.UTC().Format("20060102T150405.000000000Z")
	if model.ValidateIdentity("attempt_id", candidate) == nil {
		return candidate
	}
	return fmt.Sprintf("attempt-%x", sha256.Sum256([]byte(candidate)))
}

func boundedEventMessage(message string) string {
	message = strings.ToValidUTF8(strings.TrimSpace(message), "?")
	if len(message) <= model.MaxRunEventMessageBytes {
		return message
	}
	message = message[:model.MaxRunEventMessageBytes]
	for !utf8.ValidString(message) {
		message = message[:len(message)-1]
	}
	return message
}
