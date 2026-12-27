package executorrun

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/terminalintake"
	"github.com/r314tive/pgdrill/internal/executor"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/planner"
)

func TestLocalStoresConstructionAndPreparationDoNotCreateStorage(t *testing.T) {
	for _, root := range []string{"", "relative", string(filepath.Separator)} {
		if _, err := NewLocalStores(root); err == nil {
			t.Errorf("accepted invalid storage root %q", root)
		}
	}
	if _, err := (LocalStores{}).EnginePreparer(nil); err == nil {
		t.Fatal("accepted uninitialized stores")
	}
	for _, managed := range []bool{false, true} {
		t.Run(map[bool]string{false: "native", true: "managed"}[managed], func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "storage")
			stores, err := NewLocalStores(root)
			if err != nil {
				t.Fatal(err)
			}
			var fixture executionFixture
			var resolved ResolvedConfig
			if managed {
				fixture = newExecutionFixtureFromFleet(t, managedExecutionFleet())
				resolved = managedResolvedConfig(t, fixture.assignment)
			} else {
				fixture = newExecutionFixture(t)
				resolved = nativeResolvedConfig(t, fixture.assignment)
			}
			resolved.Config.Report.Path = ""
			resolver, _, binding := fileConfigFixture(t, resolved)
			if _, err := stores.EnginePreparer(nil); !errors.Is(err, ErrConfigResolverRequired) {
				t.Fatalf("nil resolver: %v", err)
			}
			preparer, err := stores.EnginePreparer(resolver)
			if err != nil {
				t.Fatal(err)
			}
			prepared, err := preparer.Prepare(context.Background(), fixture.assignment)
			if err != nil || prepared.Spec().Digest() != fixture.spec.Digest() {
				t.Fatalf("prepare assigned intent: %v", err)
			}
			if err := os.Remove(binding.Path); err != nil {
				t.Fatal(err)
			}
			if _, err := preparer.Prepare(context.Background(), fixture.assignment); !errors.Is(err, ErrConfigFileUnreadable) {
				t.Fatalf("missing configuration: %v", err)
			}
			if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("preparation created storage: %v", err)
			}
		})
	}
}

func TestLocalStoresIsolateTwoNativeExecutionsWithOneConfiguration(t *testing.T) {
	ctx := context.Background()
	fleet, err := planner.LoadFile(filepath.Join("..", "..", "planner", "testdata", "fleet.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	clearExecutionFleetRevisions(&fleet)
	for i := range fleet.TargetPools[0].Targets {
		fleet.TargetPools[0].Targets[i].WorkDir = filepath.Join(t.TempDir(), "target")
	}
	fixture := newExecutionFixtureFromFleet(t, fleet)
	resolved := nativeResolvedConfig(t, fixture.assignment)
	resolved.Config.Provider.Binary = filepath.Join(t.TempDir(), "unavailable-wal-g")
	resolver, _, _ := fileConfigFixture(t, resolved)
	stores, err := NewLocalStores(filepath.Join(t.TempDir(), "storage"))
	if err != nil {
		t.Fatal(err)
	}
	preparer, err := stores.EnginePreparer(resolver)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := executor.Open(ctx, filepath.Join(t.TempDir(), "executor"), executor.Config{ExecutorID: executionPrincipal})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	terminal, err := terminalintake.New(fixture.store, stores.History)
	if err != nil {
		t.Fatal(err)
	}
	service, err := New(journal, preparer, fixture.dispatch,
		heartbeatFactoryFunc(func(executor.AssignmentRecord) (HeartbeatWorker, error) {
			return heartbeatWorkerFunc(func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			}), nil
		}), terminal, testServiceConfig())
	if err != nil {
		t.Fatal(err)
	}
	snapshot := fixture.snapshot
	var reports []model.DrillResult
	for i := range 2 {
		if i == 1 {
			if _, err := fixture.dispatch.Create(ctx, attemptdispatch.CreateRequest{
				RunID: fixture.assignment.Attempt.RunID, AttemptID: "attempt-bbbbbbbbbbbbbbbbbbbbbbbb",
				ActorID: "operator-1", Reason: "retry failed preflight",
			}); err != nil {
				t.Fatal(err)
			}
			epoch, err := fixture.store.CurrentAssignmentEpoch(ctx)
			if err != nil {
				t.Fatal(err)
			}
			claimed, err := fixture.dispatch.ClaimNext(ctx, attemptdispatch.ClaimRequest{
				ClaimID: "claim-bbbbbbbbbbbbbbbbbbbbbbbb", StreamID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				Sequence: 2, ExecutorID: executionPrincipal, AssignmentEpoch: epoch.EpochID, LeaseDuration: 5 * time.Minute,
			})
			if err != nil {
				t.Fatal(err)
			}
			snapshot, err = attemptdispatch.SnapshotAssignment(claimed.Assignment)
			if err != nil {
				t.Fatal(err)
			}
		}
		result, executeErr := service.Execute(ctx, executionPrincipal, snapshot)
		if executeErr == nil || !result.TerminalCommitted || result.Report.Status != model.DrillStatusFailed ||
			result.Report.Failure == nil || result.Report.Failure.Stage != model.DrillStagePreflight {
			t.Fatalf("execution %d: terminal=%v failure=%+v err=%v", i, result.TerminalCommitted, result.Report.Failure, executeErr)
		}
		reports = append(reports, result.Report)
	}
	if reports[0].ID != reports[1].ID || reports[0].AttemptID == reports[1].AttemptID {
		t.Fatal("executions did not retry the same logical run")
	}
	paths := make(map[string]bool)
	for _, result := range reports {
		identity := model.AttemptIdentity{RunID: result.ID, AttemptID: result.AttemptID, SpecDigest: result.SpecDigest}
		working, found, err := stores.Reports.Read(ctx, identity)
		if err != nil || !found || !reflect.DeepEqual(working, result) {
			t.Fatalf("working report lost or changed: found=%v err=%v", found, err)
		}
		retained, found, err := stores.History.LoadReport(ctx, result.ID, result.AttemptID)
		if err != nil || !found || !reflect.DeepEqual(retained, result) {
			t.Fatalf("terminal report lost or changed: found=%v err=%v", found, err)
		}
		path, err := stores.Reports.ReportPath(identity)
		if err != nil || paths[path] {
			t.Fatalf("duplicate report path: %v", err)
		}
		paths[path] = true
	}
	for _, path := range []string{resolved.Config.Report.Path, resolved.Config.Target.WorkDir} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("execution touched configured report path or restore target: %v", err)
		}
	}
	verified, err := stores.History.Verify(ctx)
	if err != nil || verified.Runs != 1 || verified.Attempts != 2 || verified.TerminalReports != 2 {
		t.Fatalf("history verification: %+v err=%v", verified, err)
	}
	if err := journal.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestLocalWorkingReportIsNotAvailableToTerminalRecovery(t *testing.T) {
	fixture := newExecutionFixture(t)
	stores, err := NewLocalStores(filepath.Join(t.TempDir(), "storage"))
	if err != nil {
		t.Fatal(err)
	}
	if err := stores.Reports.Write(context.Background(), fixture.report); err != nil {
		t.Fatal(err)
	}
	if _, found, err := stores.History.LoadReport(context.Background(), fixture.report.ID, fixture.report.AttemptID); err != nil || found {
		t.Fatalf("working report promoted to terminal history: found=%v err=%v", found, err)
	}
	if _, err := os.Stat(stores.History.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read created terminal history: %v", err)
	}
}

func TestLocalStoresRejectTargetOverlapBeforeEnginePreparation(t *testing.T) {
	for _, name := range []string{"reports", "checkpoints", "artifacts", "history"} {
		for _, placement := range []string{"inside", "equal", "parent", "alias"} {
			t.Run(name+"/"+placement, func(t *testing.T) {
				base := t.TempDir()
				target := filepath.Join(base, "target")
				fleet, err := planner.LoadFile(filepath.Join("..", "..", "planner", "testdata", "fleet.yaml"))
				if err != nil {
					t.Fatal(err)
				}
				clearExecutionFleetRevisions(&fleet)
				for i := range fleet.TargetPools[0].Targets {
					fleet.TargetPools[0].Targets[i].WorkDir = target
				}
				fixture := newExecutionFixtureFromFleet(t, fleet)
				resolved := nativeResolvedConfig(t, fixture.assignment)
				resolver, _, _ := fileConfigFixture(t, resolved)
				stores, err := NewLocalStores(filepath.Join(base, "storage"))
				if err != nil {
					t.Fatal(err)
				}
				bad := target
				switch placement {
				case "inside":
					bad = filepath.Join(target, "store")
				case "parent":
					bad = base
				case "alias":
					if runtime.GOOS == "windows" {
						t.Skip("requires unprivileged symlinks")
					}
					if err := os.Mkdir(target, 0o700); err != nil {
						t.Fatal(err)
					}
					bad = filepath.Join(base, "alias")
					if err := os.Symlink(target, bad); err != nil {
						t.Fatal(err)
					}
				}
				switch name {
				case "reports":
					stores.Reports.Path = bad
				case "checkpoints":
					stores.Checkpoints.Path = bad
				case "artifacts":
					stores.Artifacts.Path = bad
				case "history":
					stores.History.Path = bad
				}
				preparer, err := stores.EnginePreparer(resolver)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := preparer.Prepare(context.Background(), fixture.assignment); err == nil {
					t.Fatal("accepted overlapping runtime store and restore target")
				}
				if _, err := os.Stat(filepath.Join(base, "storage")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("failed preparation created storage: %v", err)
				}
			})
		}
	}
}
