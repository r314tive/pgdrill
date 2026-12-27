// Package executorprincipal binds a separately supplied executor principal to
// an executor-originated holder identity. It neither establishes nor
// authenticates that principal.
package executorprincipal

import (
	"errors"
	"fmt"
	"regexp"

	"github.com/r314tive/pgdrill/internal/controllerstore"
)

var executorIDPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._:/-]{0,126}[A-Za-z0-9])?$`)

// ErrHolderMismatch identifies a missing or different executor principal at an
// executor-originated application boundary.
var ErrHolderMismatch = errors.New("executor principal does not match the retained holder")

// ErrLeaseHolderMismatch is the compatibility name used by lease-bound callers.
var ErrLeaseHolderMismatch = ErrHolderMismatch

// Validate checks the syntax of an independently established executor
// principal without binding it to operation content.
func Validate(executorPrincipal string) error {
	if !executorIDPattern.MatchString(executorPrincipal) {
		return fmt.Errorf("%w: executor identity is invalid", ErrHolderMismatch)
	}
	return nil
}

// RequireLeaseHolder verifies that the caller identity supplied independently
// of the operation payload is the exact holder retained in the lease proof.
func RequireLeaseHolder(executorPrincipal string, proof controllerstore.LeaseProof) error {
	return RequireHolder(executorPrincipal, proof.HolderID)
}

// RequireHolder verifies that the caller identity supplied independently of
// an operation payload is its exact retained holder.
func RequireHolder(executorPrincipal string, holderID string) error {
	if err := Validate(executorPrincipal); err != nil {
		return err
	}
	if executorPrincipal != holderID {
		return ErrHolderMismatch
	}
	return nil
}
