package executorrun

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/cnpgverify"
	"github.com/r314tive/pgdrill/internal/application/nativedrill"
	"github.com/r314tive/pgdrill/internal/application/terminalintake"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
	"github.com/r314tive/pgdrill/internal/history"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/planner"
	"github.com/r314tive/pgdrill/internal/report"
)

func TestFileConfigExecutionPersistsAdmissionBeforeReadAndRealEngineFailure(t *testing.T) {
	for _, missingConfig := range []bool{true, false} {
		name := "real engine preflight failure"
		if missingConfig {
			name = "missing configuration"
		}
		t.Run(name, func(t *testing.T) {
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
			resolved.Config.Provider.Env = map[string]string{"PGPASSWORD": "private-integration-value"}
			resolved.Config.Provider.RedactValues = []string{"private-integration-value"}
			resolver, _, binding := fileConfigFixture(t, resolved)
			if missingConfig {
				if err := os.Remove(binding.Path); err != nil {
					t.Fatal(err)
				}
			}
			journal, err := executor.Open(ctx, filepath.Join(t.TempDir(), "executor"), executor.Config{ExecutorID: executionPrincipal})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = journal.Close() })
			resolutionCalls := 0
			preparer, err := NewEnginePreparer(configResolverFunc(func(ctx context.Context, assignment attemptdispatch.Assignment) (ResolvedConfig, error) {
				resolutionCalls++
				stored, found, err := journal.Assignment(ctx, assignment.Proof.ClaimID)
				if err != nil || !found || stored.AssignmentDigest != fixture.snapshot.Digest() {
					t.Fatalf("configuration read preceded durable admission: found=%v err=%v", found, err)
				}
				return resolver.Resolve(ctx, assignment)
			}), nativedrill.Service{}, cnpgverify.Service{})
			if err != nil {
				t.Fatal(err)
			}
			historyStore := history.DirectoryStore{Path: filepath.Join(t.TempDir(), "history")}
			terminal, err := terminalintake.New(fixture.store, historyStore)
			if err != nil {
				t.Fatal(err)
			}
			workerConstructed := false
			service, err := New(journal, preparer, fixture.dispatch,
				heartbeatFactoryFunc(func(executor.AssignmentRecord) (HeartbeatWorker, error) {
					workerConstructed = true
					return heartbeatWorkerFunc(func(ctx context.Context) error {
						<-ctx.Done()
						return ctx.Err()
					}), nil
				}), terminal, testServiceConfig())
			if err != nil {
				t.Fatal(err)
			}
			result, executeErr := service.Execute(ctx, executionPrincipal, fixture.snapshot)
			if resolutionCalls != 1 || !result.Admission.Created {
				t.Fatalf("resolution calls=%d admission=%v", resolutionCalls, result.Admission.Created)
			}
			attempt, found, err := fixture.store.Attempt(ctx, executionAttemptID)
			if err != nil || !found {
				t.Fatalf("controller attempt read: found=%v err=%v", found, err)
			}
			if missingConfig {
				if !errors.Is(executeErr, ErrConfigFileUnreadable) || workerConstructed ||
					result.TerminalCommitted || attempt.State != controllerstore.AttemptStateLeased {
					t.Fatalf("configuration failure crossed execution boundary: err=%v state=%s", executeErr, attempt.State)
				}
				if _, err := os.Stat(resolved.Config.Report.Path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("configuration failure created report: %v", err)
				}
			} else {
				if executeErr == nil || !workerConstructed || !result.TerminalCommitted ||
					result.Started.State != controllerstore.AttemptStateRunning ||
					attempt.State != controllerstore.AttemptStateTerminal ||
					result.Report.Status != model.DrillStatusFailed || result.Report.Failure == nil ||
					result.Report.Failure.Stage != model.DrillStagePreflight {
					t.Fatalf("real engine failure not durably published: err=%v terminal=%v state=%s failure=%+v",
						executeErr, result.TerminalCommitted, attempt.State, result.Report.Failure)
				}
				if err := report.ValidateProduced(result.Report); err != nil {
					t.Fatal(err)
				}
				verified, err := historyStore.Verify(ctx)
				if err != nil || verified.TerminalReports != 1 {
					t.Fatalf("terminal history verification: %+v err=%v", verified, err)
				}
				if bytes.Contains(readFileConfigTest(t, resolved.Config.Report.Path), []byte("private-integration-value")) {
					t.Fatal("local credential reached persisted engine report")
				}
			}
			if _, err := os.Stat(resolved.Config.Target.WorkDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("preflight/configuration failure mutated target: %v", err)
			}
			if err := journal.Verify(ctx); err != nil {
				t.Fatal(err)
			}
			if err := fixture.store.Verify(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}
