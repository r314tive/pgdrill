package executorlocal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/executorrun"
	"github.com/r314tive/pgdrill/internal/application/heartbeatschedule"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
	"github.com/r314tive/pgdrill/internal/model"
)

func TestOwnerOpenFailureReleasesLocks(t *testing.T) {
	for _, change := range []string{"controller identity", "executor identity", "missing journal", "invalid manifest"} {
		t.Run(change, func(t *testing.T) {
			fixture := localFixture(t, time.Minute, false)
			options := fixture.options
			switch change {
			case "controller identity":
				options.ControllerID = strings.Repeat("f", 32)
			case "executor identity":
				options.ExecutorID = "another-executor"
			case "missing journal":
				options.JournalDir = filepath.Join(t.TempDir(), "missing")
			case "invalid manifest":
				options.ConfigManifest = filepath.Join(t.TempDir(), "bindings.json")
				if err := os.WriteFile(options.ConfigManifest, []byte(`{}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if owner, err := Open(context.Background(), options); err == nil {
				_ = owner.Close()
				t.Fatal("invalid deployment accepted")
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			owner, err := Open(ctx, fixture.options)
			if err != nil {
				t.Fatalf("failed Open leaked a lock: %v", err)
			}
			if err := owner.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOwnerRejectsChangedConfigurationBeforeStart(t *testing.T) {
	fixture := localFixture(t, time.Minute, false)
	if err := os.WriteFile(fixture.configPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	owner := openFixture(t, fixture.options)
	if _, err := owner.Run(context.Background()); !errors.Is(err, executorrun.ErrConfigFileChanged) {
		t.Fatalf("Run() = %v", err)
	}
	attempt, found, err := owner.controller.Attempt(context.Background(), fixture.assignment.Attempt.AttemptID)
	if err != nil || !found || attempt.State != controllerstore.AttemptStateLeased {
		t.Fatalf("preparation crossed start: %+v err=%v", attempt, err)
	}
	if _, err := os.Stat(fixture.options.OutputDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("configuration failure created engine output: %v", err)
	}
}

func TestOwnerRejectsPendingClaimBeforeExpirySweep(t *testing.T) {
	fixture := localFixture(t, time.Minute, false)
	fixture.options.JournalDir = filepath.Join(t.TempDir(), "journal")
	ctx := context.Background()
	store, err := controllerstore.OpenExisting(ctx, fixture.options.ControllerDir)
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := store.CurrentAssignmentEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	journal, err := executor.Open(ctx, fixture.options.JournalDir, executor.Config{ExecutorID: fixture.options.ExecutorID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.PrepareAssignmentClaim(ctx, epoch.Identity(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	owner := openFixture(t, fixture.options)
	if _, err := owner.Run(ctx); !errors.Is(err, executor.ErrAssignmentClaimPending) {
		t.Fatalf("pending claim was bypassed: %v", err)
	}
	if _, pending, err := owner.journal.PendingAssignmentClaim(ctx); err != nil || !pending {
		t.Fatalf("pending request changed: %v", err)
	}
	if err := owner.journal.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerInvalidContextDoesNotConsumeSession(t *testing.T) {
	fixture := localFixture(t, time.Minute, false)
	//lint:ignore SA1012 Verify explicit rejection of a missing context.
	if _, err := Open(nil, fixture.options); err == nil {
		t.Fatal("nil Open context accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Open(ctx, fixture.options); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	owner := openFixture(t, fixture.options)
	//lint:ignore SA1012 Verify explicit rejection of a missing context.
	if _, err := owner.Run(nil); err == nil {
		t.Fatal("nil Run context accepted")
	}
	if _, err := owner.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if owner.used {
		t.Fatal("invalid context consumed session")
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Run(context.Background()); !errors.Is(err, ErrSessionUsed) {
		t.Fatal(err)
	}
	var absent *Owner
	if err := absent.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := absent.Run(context.Background()); err == nil {
		t.Fatal("nil owner accepted")
	}
	if err := (&Owner{}).Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStateProtectedResolverRejectsTargetOverlap(t *testing.T) {
	root := t.TempDir()
	options := Options{ControllerDir: filepath.Join(root, "controller"), JournalDir: filepath.Join(root, "journal")}
	for _, target := range []string{root, options.ControllerDir, filepath.Join(options.JournalDir, "target")} {
		r := stateProtectedResolver{options: options, resolver: configResolverFunc(func(context.Context, attemptdispatch.Assignment) (executorrun.ResolvedConfig, error) {
			var resolved executorrun.ResolvedConfig
			resolved.Config.Target.Type, resolved.Config.Target.WorkDir = model.RestoreTargetLocal, target
			return resolved, nil
		})}
		if _, err := r.Resolve(context.Background(), attemptdispatch.Assignment{}); err == nil {
			t.Fatalf("overlap accepted for %s", target)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("resolver mutated target: %v", err)
	}
}

func TestBoundedHeartbeatCycleEnforcesDeliveryBudget(t *testing.T) {
	cycle := boundedHeartbeatCycle{budget: 10 * time.Millisecond, cycle: cycleFunc(func(ctx context.Context, claim string) (heartbeatschedule.Result, error) {
		if claim != "claim-1" {
			t.Errorf("claim changed: %s", claim)
		}
		deadline, exists := ctx.Deadline()
		if !exists || time.Until(deadline) > 10*time.Millisecond {
			t.Error("delivery deadline missing")
		}
		<-ctx.Done()
		return heartbeatschedule.Result{}, ctx.Err()
	})}
	if _, err := cycle.RunOnce(context.Background(), "claim-1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

type configResolverFunc func(context.Context, attemptdispatch.Assignment) (executorrun.ResolvedConfig, error)

func (f configResolverFunc) Resolve(ctx context.Context, a attemptdispatch.Assignment) (executorrun.ResolvedConfig, error) {
	return f(ctx, a)
}

type cycleFunc func(context.Context, string) (heartbeatschedule.Result, error)

func (f cycleFunc) RunOnce(ctx context.Context, claim string) (heartbeatschedule.Result, error) {
	return f(ctx, claim)
}
