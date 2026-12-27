package executorprincipal

import (
	"errors"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/controllerstore"
)

func TestRequireLeaseHolder(t *testing.T) {
	for _, test := range []struct {
		name              string
		executorPrincipal string
		holderID          string
		wantErr           bool
	}{
		{name: "exact", executorPrincipal: "executor-1", holderID: "executor-1"},
		{name: "one byte", executorPrincipal: "e", holderID: "e"},
		{name: "maximum length", executorPrincipal: strings.Repeat("e", 128), holderID: strings.Repeat("e", 128)},
		{name: "missing", holderID: "executor-1", wantErr: true},
		{name: "different", executorPrincipal: "executor-2", holderID: "executor-1", wantErr: true},
		{name: "leading separator", executorPrincipal: "-executor-1", holderID: "-executor-1", wantErr: true},
		{name: "trailing separator", executorPrincipal: "executor-1/", holderID: "executor-1/", wantErr: true},
		{name: "whitespace", executorPrincipal: "executor 1", holderID: "executor 1", wantErr: true},
		{name: "too long", executorPrincipal: strings.Repeat("e", 129), holderID: strings.Repeat("e", 129), wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := RequireLeaseHolder(
				test.executorPrincipal,
				controllerstore.LeaseProof{HolderID: test.holderID},
			)
			if test.wantErr && !errors.Is(err, ErrLeaseHolderMismatch) {
				t.Fatalf("RequireLeaseHolder() error = %v, want ErrLeaseHolderMismatch", err)
			}
			if !test.wantErr && err != nil {
				t.Fatalf("RequireLeaseHolder() error = %v", err)
			}
		})
	}
}

func TestRequireHolder(t *testing.T) {
	if err := RequireHolder("executor-1", "executor-1"); err != nil {
		t.Fatal(err)
	}
	for _, principal := range []string{"", "executor-2", "invalid principal"} {
		if err := RequireHolder(principal, "executor-1"); !errors.Is(err, ErrHolderMismatch) {
			t.Fatalf("RequireHolder(%q) error = %v", principal, err)
		}
	}
}

func TestValidate(t *testing.T) {
	if err := Validate("executor-1"); err != nil {
		t.Fatal(err)
	}
	if err := Validate("invalid principal"); !errors.Is(err, ErrLeaseHolderMismatch) {
		t.Fatalf("Validate() error = %v, want ErrLeaseHolderMismatch", err)
	}
}
