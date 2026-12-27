package executionintake

import (
	"context"
	"errors"
	"fmt"

	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

// ErrStoreRequired reports that no durable execution-intake store was supplied.
var ErrStoreRequired = errors.New("execution intake store is required")

// Store durably accepts current execution events and terminal reports. Event
// identity, ordering, idempotency, and report/event consistency remain store
// invariants because acceptance can be uncertain across a process boundary.
type Store interface {
	WriteEvent(context.Context, model.RunEvent) error
	SaveCandidate(context.Context, report.Candidate) error
}

// Service validates current producer payloads before durable intake. It does
// not construct lifecycle events, reports, policy verdicts, or recovery claims.
type Service struct {
	Store Store
}

// WriteEvent validates and durably accepts one current lifecycle event.
func (s Service) WriteEvent(ctx context.Context, event model.RunEvent) error {
	if s.Store == nil {
		return ErrStoreRequired
	}
	if err := event.Validate(); err != nil {
		return fmt.Errorf("validate history event: %w", err)
	}
	if event.SchemaVersion != model.CurrentRunEventSchemaVersion {
		return fmt.Errorf(
			"history event writer requires schema_version %q",
			model.CurrentRunEventSchemaVersion,
		)
	}
	if !model.IsSHA256Digest(event.SpecDigest) {
		return fmt.Errorf("history event spec_digest is required")
	}
	return s.Store.WriteEvent(ctx, event)
}

// SaveCandidate accepts only a validated current producer payload.
func (s Service) SaveCandidate(ctx context.Context, c report.Candidate) error {
	if s.Store == nil {
		return ErrStoreRequired
	}
	if !c.Valid() || c.SchemaVersion() != model.CurrentReportSchemaVersion {
		return fmt.Errorf("history report writer requires schema_version %q", model.CurrentReportSchemaVersion)
	}
	return s.Store.SaveCandidate(ctx, c)
}
