package claimackintake

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/controllerstore"
)

func TestServiceAcceptBindsPrincipalAndDelegates(t *testing.T) {
	request := claimAcknowledgementFixture(t)
	want := controllerstore.ClaimOutcomeAcknowledgementResult{Created: true}
	store := &fakeStore{result: want}
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.Accept(context.Background(), "executor-1", request)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result, want) || store.calls != 1 || store.request != request {
		t.Fatalf("Accept() = %+v, store=%+v", result, store)
	}
}

func TestServiceAcceptRejectsPrincipalBeforeStore(t *testing.T) {
	store := &fakeStore{}
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	request := claimAcknowledgementFixture(t)
	for _, principal := range []string{"", "executor-2", "invalid principal"} {
		if _, err := service.Accept(
			context.Background(), principal, request,
		); !errors.Is(err, executorprincipal.ErrHolderMismatch) {
			t.Fatalf("Accept(%q) error = %v", principal, err)
		}
	}
	if store.calls != 0 {
		t.Fatalf("store calls = %d, want 0", store.calls)
	}
}

func TestServiceAcceptValidatesLifecycleAndPropagatesStoreError(t *testing.T) {
	want := errors.New("store failed")
	store := &fakeStore{err: want}
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	request := claimAcknowledgementFixture(t)
	if _, err := service.Accept(
		context.Background(), "executor-1", request,
	); !errors.Is(err, want) {
		t.Fatalf("Accept() error = %v", err)
	}
	var nilContext context.Context
	if _, err := service.Accept(nilContext, "", request); err == nil {
		t.Fatal("Accept(nil context) error = nil")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.Accept(canceled, "", request); !errors.Is(err, context.Canceled) {
		t.Fatalf("Accept(canceled) error = %v", err)
	}
	if _, err := New(nil); err == nil {
		t.Fatal("New(nil) error = nil")
	}
	var nilService *Service
	if _, err := nilService.Accept(
		context.Background(), "executor-1", request,
	); err == nil {
		t.Fatal("nil Service.Accept() error = nil")
	}
}

type fakeStore struct {
	calls   int
	request controllerstore.ClaimOutcomeAcknowledgement
	result  controllerstore.ClaimOutcomeAcknowledgementResult
	err     error
}

func (s *fakeStore) AcknowledgeClaimOutcome(
	_ context.Context,
	request controllerstore.ClaimOutcomeAcknowledgement,
) (controllerstore.ClaimOutcomeAcknowledgementResult, error) {
	s.calls++
	s.request = request
	return s.result, s.err
}

func claimAcknowledgementFixture(t testing.TB) controllerstore.ClaimOutcomeAcknowledgement {
	t.Helper()
	request, err := controllerstore.NewClaimOutcomeAcknowledgement(
		"000102030405060708090a0b0c0d0e0f",
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"101112131415161718191a1b1c1d1e1f",
		1,
		"claim-aaaaaaaaaaaaaaaaaaaaaaaa",
		"executor-1",
		controllerstore.ClaimOutcomeResolution,
		"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	)
	if err != nil {
		t.Fatal(err)
	}
	return request
}
