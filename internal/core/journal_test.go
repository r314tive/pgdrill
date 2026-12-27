package core

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/checkpoint"
	"github.com/r314tive/pgdrill/internal/model"
)

func TestLiveAttemptExcludesRecovery(t *testing.T) {
	ctx := t.Context()
	s := checkpoint.NewMemoryStore()
	a := recoveryAttempt(t.TempDir())
	release, err := claimFreshAttempt(ctx, s, a.Identity, model.DrillModeNative, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	op := recoveryOperation(t, a.Identity, model.DrillStageTargetPreparation, model.OperationTargetPrepare, "prepare-target", 0)
	saveRecoveryCheckpoint(t, s, op, model.OperationStateIntent)
	req := recoveryRequest(a)
	plan, err := PlanAttemptRecovery(ctx, s, req)
	if err != nil {
		t.Fatal(err)
	}
	target := &recoveryTargetStub{}
	if _, err := RecoverAttempt(ctx, s, target, req, recoveryConfirmation(plan.Digest), nil); !errors.Is(err, checkpoint.ErrAttemptBusy) {
		t.Fatalf("recover: %v", err)
	}
	if _, _, _, err := ReconcileAttempt(ctx, s, target, a, nil); !errors.Is(err, checkpoint.ErrAttemptBusy) {
		t.Fatalf("reconcile: %v", err)
	}
	if _, err := claimFreshAttempt(ctx, s, a.Identity, model.DrillModeNative, time.Second); !errors.Is(err, checkpoint.ErrAttemptBusy) {
		t.Fatalf("execute: %v", err)
	}
	release()
	if _, err := claimFreshAttempt(ctx, s, a.Identity, model.DrillModeNative, time.Second); err == nil {
		t.Fatal("replayed existing attempt")
	}
}

type faultJournal struct {
	*checkpoint.MemoryStore
	afterBegin func() error
}

func (s faultJournal) TryBegin(ctx context.Context, c model.OperationCheckpoint) (model.OperationState, error) {
	prior, err := s.MemoryStore.TryBegin(ctx, c)
	if prior != "" || err != nil {
		return prior, err
	}
	return "", s.afterBegin()
}
func (s faultJournal) Save(ctx context.Context, c model.OperationCheckpoint) error {
	if c.State == model.OperationStateSucceeded {
		return errors.New("lost terminal write")
	}
	return s.MemoryStore.Save(ctx, c)
}
func TestJournalFailureNeverGrantsReplay(t *testing.T) {
	for _, mode := range []string{"intent", "cancel", "terminal"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s := faultJournal{checkpoint.NewMemoryStore(), func() error {
				if mode == "intent" {
					return errors.New("lost intent acknowledgement")
				}
				if mode == "cancel" {
					cancel()
				}
				return nil
			}}
			r := operationResult(t)
			op := operationForResult(t, r)
			calls := 0
			for _, c := range []context.Context{ctx, t.Context()} {
				x, err := newOperationExecutor(s, &r, nil, time.Second)
				if err != nil {
					t.Fatal(err)
				}
				_, err = x.Execute(c, &operationTargetStub{}, op, false, func() (operationOutput, error) { calls++; return operationOutput{}, nil })
				if err == nil {
					t.Fatal("unexpected success")
				}
			}
			want := 0
			if mode == "terminal" {
				want = 1
			}
			if calls != want {
				t.Fatalf("calls=%d, want %d", calls, want)
			}
		})
	}
}

func TestCleanupAdmissionFailureRequiresOwnership(t *testing.T) {
	for _, owned := range []bool{false, true} {
		r := operationResult(t)
		prepare := operationForResult(t, r)
		cleanup := recoveryOperation(t, prepare.Identity, model.DrillStageTargetCleanup, model.OperationTargetCleanup, "cleanup", 1)
		s := checkpoint.NewMemoryStore()
		x, err := newOperationExecutor(s, &r, nil, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		target := &operationTargetStub{}
		if owned {
			if _, err := x.Execute(t.Context(), target, prepare, false, func() (operationOutput, error) { return operationOutput{}, nil }); err != nil {
				t.Fatal(err)
			}
		}
		x.store = faultJournal{s, func() error { return errors.New("intent write failed") }}
		calls := 0
		for range 2 {
			_, err = x.Execute(t.Context(), target, cleanup, true, func() (operationOutput, error) { calls++; return operationOutput{}, nil })
			if err == nil {
				t.Fatal("cleanup journal failure hidden")
			}
		}
		if owned && calls != 1 || !owned && calls != 0 {
			t.Fatalf("owned=%t calls=%d", owned, calls)
		}
	}
}

func TestConcurrentOperationAdmitsOneCallback(t *testing.T) {
	s := checkpoint.NewMemoryStore()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	op := operationForResult(t, operationResult(t))
	entered := make(chan struct{}, 2)
	done := make(chan error, 2)
	finish := make(chan struct{})
	for range 2 {
		r := operationResult(t)
		x, err := newOperationExecutor(s, &r, nil, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			_, err := x.Execute(ctx, &operationTargetStub{}, op, false, func() (operationOutput, error) {
				entered <- struct{}{}
				select {
				case <-finish:
					return operationOutput{}, nil
				case <-ctx.Done():
					return operationOutput{}, ctx.Err()
				}
			})
			done <- err
		}()
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-entered:
		t.Fatal("duplicate callback while first mutation pending")
	case err := <-done:
		if err == nil {
			t.Fatal("duplicate admission succeeded")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	close(finish)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
