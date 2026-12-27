package heartbeatintake

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/controllerstore"
)

func TestServiceAcceptDelegatesWithoutExecutorControlledRenewalPolicy(t *testing.T) {
	store := &fakeStore{result: controllerstore.AttemptHeartbeatResult{
		Receipt: controllerstore.AttemptHeartbeatReceipt{
			HeartbeatID: "heartbeat-aaaaaaaaaaaaaaaaaaaaaaaa",
		},
		Created: true,
	}}
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	request := Request{
		HeartbeatID: "heartbeat-aaaaaaaaaaaaaaaaaaaaaaaa",
		Sequence:    1,
		Proof: controllerstore.LeaseProof{
			AttemptID: "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
			ClaimID:   "claim-aaaaaaaaaaaaaaaaaaaaaaaa",
			HolderID:  "executor-1",
		},
	}
	result, err := service.Accept(context.Background(), "executor-1", request)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result, store.result) || store.calls != 1 {
		t.Fatalf("Accept() = %+v, calls=%d", result, store.calls)
	}
	if store.request.HeartbeatID != request.HeartbeatID ||
		store.request.Sequence != request.Sequence ||
		!reflect.DeepEqual(store.request.Proof, request.Proof) {
		t.Fatalf("store request = %+v", store.request)
	}
}

func TestServiceAcceptPropagatesStoreError(t *testing.T) {
	want := errors.New("heartbeat store failed")
	store := &fakeStore{err: want}
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	request := Request{Proof: controllerstore.LeaseProof{HolderID: "executor-1"}}
	if _, err := service.Accept(context.Background(), "executor-1", request); !errors.Is(err, want) {
		t.Fatalf("Accept() error = %v, want %v", err, want)
	}
}

func TestServiceAcceptRejectsMissingOrDifferentPrincipalBeforeStore(t *testing.T) {
	store := &fakeStore{}
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	request := Request{Proof: controllerstore.LeaseProof{HolderID: "executor-1"}}
	for _, executorPrincipal := range []string{"", "executor-2"} {
		if _, err := service.Accept(
			context.Background(), executorPrincipal, request,
		); !errors.Is(err, executorprincipal.ErrLeaseHolderMismatch) {
			t.Fatalf("Accept(%q) error = %v", executorPrincipal, err)
		}
	}
	if store.calls != 0 {
		t.Fatalf("heartbeat store calls = %d, want 0", store.calls)
	}
}

func TestServiceAcceptChecksContextBeforeIdentity(t *testing.T) {
	service, err := New(&fakeStore{})
	if err != nil {
		t.Fatal(err)
	}
	var nilContext context.Context
	if _, err := service.Accept(nilContext, "", Request{}); err == nil {
		t.Fatal("Accept(nil) succeeded")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.Accept(canceled, "", Request{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Accept(canceled) error = %v, want context.Canceled", err)
	}
}

func TestNewRequiresStore(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("New(nil) succeeded")
	}
}

func TestNilServiceRejectsAccept(t *testing.T) {
	var service *Service
	if _, err := service.Accept(context.Background(), "executor-1", Request{}); err == nil {
		t.Fatal("nil Service.Accept() succeeded")
	}
}

type fakeStore struct {
	calls   int
	request controllerstore.AttemptHeartbeatRequest
	result  controllerstore.AttemptHeartbeatResult
	err     error
}

func (s *fakeStore) AcceptAttemptHeartbeat(
	_ context.Context,
	request controllerstore.AttemptHeartbeatRequest,
) (controllerstore.AttemptHeartbeatResult, error) {
	s.calls++
	s.request = request
	return s.result, s.err
}
