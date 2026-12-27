package historyquery

import (
	"context"
	"errors"
	"fmt"

	"github.com/r314tive/pgdrill/internal/history"
)

const (
	// DefaultListLimit is the bounded result size used when callers omit a
	// limit.
	DefaultListLimit = 50
	// MaxListLimit is the largest result size accepted by the local query
	// service.
	MaxListLimit = 1000
)

// ErrReaderRequired reports that no history read boundary was supplied.
var ErrReaderRequired = errors.New("history query reader is required")

// Reader is the read-only history contract needed by Service. List must return
// validated summaries in newest-first order.
type Reader interface {
	List(context.Context) ([]history.AttemptSummary, error)
	Show(context.Context, string) (history.RunRecord, error)
	ShowAttempt(context.Context, string, string) (history.RunRecord, error)
}

var _ Reader = history.DirectoryStore{}

// ListOptions controls one bounded summary query.
type ListOptions struct {
	Limit int
}

// ShowOptions identifies a run or one attempt within that run.
type ShowOptions struct {
	RunID     string
	AttemptID string
}

// Service exposes bounded read-only history queries. Store mutation,
// retention, migration, and verification remain separate use cases.
type Service struct {
	Reader Reader
}

// List returns the newest bounded attempt summaries supplied by the reader.
func (s Service) List(ctx context.Context, opts ListOptions) ([]history.AttemptSummary, error) {
	if s.Reader == nil {
		return nil, ErrReaderRequired
	}
	limit := opts.Limit
	if limit == 0 {
		limit = DefaultListLimit
	}
	if limit < 1 || limit > MaxListLimit {
		return nil, fmt.Errorf("history query limit must be between 1 and %d", MaxListLimit)
	}
	summaries, err := s.Reader.List(ctx)
	if err != nil {
		return nil, err
	}
	if len(summaries) > limit {
		summaries = summaries[:limit]
	}
	return append([]history.AttemptSummary(nil), summaries...), nil
}

// Show returns one run or one exact attempt when AttemptID is supplied.
func (s Service) Show(ctx context.Context, opts ShowOptions) (history.RunRecord, error) {
	if s.Reader == nil {
		return history.RunRecord{}, ErrReaderRequired
	}
	if opts.AttemptID == "" {
		return s.Reader.Show(ctx, opts.RunID)
	}
	return s.Reader.ShowAttempt(ctx, opts.RunID, opts.AttemptID)
}
