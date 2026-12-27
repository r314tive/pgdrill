package executor

import (
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
)

// Validate checks that the durable columns are an exact projection of the
// immutable controller assignment and that local deadline state is monotonic.
func (r AssignmentRecord) Validate() error {
	_, err := r.Assignment()
	return err
}

// Assignment validates the record and returns the detached canonical
// controller assignment it projects.
func (r AssignmentRecord) Assignment() (attemptdispatch.Assignment, error) {
	assignment, err := r.Snapshot.Assignment()
	if err != nil {
		return attemptdispatch.Assignment{}, fmt.Errorf("read assignment snapshot: %w", err)
	}
	lease := assignment.Attempt.Lease
	if r.AssignmentDigest != r.Snapshot.Digest() ||
		r.ClaimID != lease.ClaimID ||
		r.AttemptID != assignment.Attempt.AttemptID ||
		r.RunID != assignment.Attempt.RunID ||
		r.SpecDigest != assignment.Attempt.SpecDigest ||
		r.MutationScope != assignment.Attempt.MutationScope ||
		r.LeaseID != lease.LeaseID ||
		r.HolderID != lease.HolderID ||
		r.LeaseGeneration != lease.Generation ||
		r.FencingToken != lease.FencingToken ||
		!r.IssuedAt.Equal(lease.IssuedAt) ||
		!r.InitialExpiresAt.Equal(lease.ExpiresAt) {
		return attemptdispatch.Assignment{}, fmt.Errorf("assignment record does not match its canonical snapshot")
	}
	if !isUTCTime(r.IssuedAt) || !isUTCTime(r.InitialExpiresAt) ||
		!isUTCTime(r.KnownExpiresAt) || !isUTCTime(r.AdmittedAt) {
		return attemptdispatch.Assignment{}, fmt.Errorf("assignment record timestamps must be non-zero UTC values")
	}
	if r.KnownExpiresAt.Before(r.InitialExpiresAt) {
		return attemptdispatch.Assignment{}, fmt.Errorf("assignment known deadline precedes its initial deadline")
	}
	return assignment, nil
}

func isUTCTime(value time.Time) bool {
	return !value.IsZero() && value.Location() == time.UTC
}
