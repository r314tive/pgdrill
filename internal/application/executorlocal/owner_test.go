package executorlocal

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/assignmentacquire"
	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/executorrun"
	"github.com/r314tive/pgdrill/internal/application/executorsupervisor"
	"github.com/r314tive/pgdrill/internal/application/inventory"
	"github.com/r314tive/pgdrill/internal/application/runadmission"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/planner"
)

func TestMain(m *testing.M) {
	if os.Getenv("PGDRILL_TEST_LOCAL_PROVIDER") == "1" {
		time.Sleep(4 * time.Second)
		fmt.Fprintln(os.Stderr, "provider preflight unavailable")
		os.Exit(1)
	}
	if raw := os.Getenv("PGDRILL_TEST_LOCAL_OWNER"); raw != "" {
		var options Options
		if err := json.Unmarshal([]byte(raw), &options); err != nil {
			panic(err)
		}
		owner, err := Open(context.Background(), options)
		if err != nil {
			panic(err)
		}
		if os.Getenv("PGDRILL_TEST_LOCAL_OWNER_POISON") == "1" {
			owner.supervisor = sessionRunnerFunc(func(context.Context, executor.StartupSession) error {
				return errors.Join(context.Canceled, executorsupervisor.ErrWorkerShutdownTimeout)
			})
			if _, err := owner.Run(context.Background()); !errors.Is(err, ErrProcessTerminationRequired) {
				panic(fmt.Sprintf("termination error missing: %v", err))
			}
			if err := owner.Close(); !errors.Is(err, ErrProcessTerminationRequired) {
				panic(fmt.Sprintf("close released unproven ownership: %v", err))
			}
		}
		fmt.Println("owner ready")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestOwnerExecutesRetainedAssignmentWithRealHeartbeatAndReopens(t *testing.T) {
	fixture := localFixture(t, 6*time.Second, true)
	owner := openFixture(t, fixture.options)
	result, err := owner.Run(context.Background())
	if err != nil || result.Active != 1 || result.Observed != 1 {
		t.Fatalf("Run() = %+v, err=%v", result, err)
	}
	diagnostics, err := owner.journal.Diagnostics(context.Background())
	if err != nil || diagnostics.HeartbeatCount < 1 || diagnostics.StartupPhase != "unresolved" {
		t.Fatalf("real heartbeat/session state = %+v, err=%v", diagnostics, err)
	}
	attempt, found, err := owner.controller.Attempt(context.Background(), fixture.assignment.Attempt.AttemptID)
	if err != nil || !found || attempt.State != controllerstore.AttemptStateTerminal ||
		attempt.Terminal == nil || attempt.Terminal.Status != string(model.DrillStatusFailed) {
		t.Fatalf("terminal state = %+v found=%v err=%v", attempt, found, err)
	}
	stores, err := executorrun.NewLocalStores(fixture.options.OutputDir)
	if err != nil {
		t.Fatal(err)
	}
	report, found, err := stores.History.LoadReport(context.Background(), attempt.RunID, attempt.AttemptID)
	if err != nil || !found || report.Failure == nil || report.Failure.Stage != model.DrillStagePreflight {
		t.Fatalf("terminal history: found=%v failure=%+v err=%v", found, report.Failure, err)
	}
	if _, err := owner.Run(context.Background()); !errors.Is(err, ErrSessionUsed) {
		t.Fatalf("reused owner: %v", err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openFixture(t, fixture.options)
	result, err = reopened.Run(context.Background())
	if err != nil || result.Active != 0 || result.Inactive != 1 {
		t.Fatalf("reopen reran terminal assignment: %+v err=%v", result, err)
	}
	for _, path := range []string{fixture.target, fixture.config.Report.Path} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("preflight touched restore target or fixed report path: %v", err)
		}
	}
	if err := reopened.journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := reopened.controller.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerLeavesRunningAttemptForExpiryWithoutResolvingConfig(t *testing.T) {
	fixture := localFixture(t, 2*time.Second, false)
	store, err := controllerstore.Open(context.Background(), fixture.options.ControllerDir)
	if err != nil {
		t.Fatal(err)
	}
	dispatch, err := attemptdispatch.New(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dispatch.Start(context.Background(), fixture.options.ExecutorID, fixture.assignment.Proof); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(fixture.configPath); err != nil {
		t.Fatal(err)
	}
	owner := openFixture(t, fixture.options)
	if _, err := owner.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	retained, found, err := owner.controller.Attempt(context.Background(), fixture.assignment.Attempt.AttemptID)
	if err != nil || !found || retained.State != controllerstore.AttemptStateReconciliationRequired {
		t.Fatalf("unknown running outcome was not quarantined: state=%s found=%v err=%v", retained.State, found, err)
	}
	diagnostics, err := owner.journal.Diagnostics(context.Background())
	if err != nil || diagnostics.HeartbeatCount != 0 {
		t.Fatalf("restarted running assignment was renewed: %+v err=%v", diagnostics, err)
	}
	if _, err := os.Stat(fixture.options.OutputDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("running recovery invoked engine output: %v", err)
	}
}

func TestOwnerRefusesCloseWhileRunning(t *testing.T) {
	fixture := localFixture(t, time.Minute, false)
	owner := openFixture(t, fixture.options)
	started := make(chan struct{})
	owner.supervisor = sessionRunnerFunc(func(ctx context.Context, _ executor.StartupSession) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := owner.Run(ctx); done <- err }()
	<-started
	if err := owner.Close(); !errors.Is(err, ErrSessionRunning) {
		t.Errorf("Close() while running = %v", err)
	}
	if _, err := owner.Run(ctx); !errors.Is(err, ErrSessionUsed) {
		t.Errorf("concurrent Run() = %v", err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerLocksSurviveUnprovenShutdownUntilProcessDeath(t *testing.T) {
	for _, poison := range []bool{false, true} {
		t.Run(fmt.Sprintf("unproven=%v", poison), func(t *testing.T) {
			fixture := localFixture(t, time.Minute, false)
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(fixture.options)
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(executable)
			cmd.Env = append(os.Environ(), "PGDRILL_TEST_LOCAL_OWNER="+string(encoded))
			if poison {
				cmd.Env = append(cmd.Env, "PGDRILL_TEST_LOCAL_OWNER_POISON=1")
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer stdin.Close()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
			ready := make(chan string, 1)
			go func() { line, _ := bufio.NewReader(stdout).ReadString('\n'); ready <- line }()
			select {
			case line := <-ready:
				if line != "owner ready\n" {
					t.Fatalf("child failed to open owner: %q", line)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("child owner did not become ready")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			if other, err := Open(ctx, fixture.options); err == nil {
				_ = other.Close()
				t.Error("second owner opened locked state")
			} else if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("unexpected contention result: %v", err)
			}
			cancel()
			ctx, cancel = context.WithTimeout(context.Background(), 100*time.Millisecond)
			if other, err := executor.OpenExisting(ctx, fixture.options.JournalDir, executor.Config{ExecutorID: fixture.options.ExecutorID}); err == nil {
				_ = other.Close()
				t.Error("owner released the independent journal lock")
			} else if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("unexpected journal contention result: %v", err)
			}
			cancel()
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err == nil {
				t.Fatal("child was not killed")
			}
			owner := openFixture(t, fixture.options)
			if err := owner.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type sessionRunnerFunc func(context.Context, executor.StartupSession) error

func (f sessionRunnerFunc) Run(ctx context.Context, session executor.StartupSession) error {
	return f(ctx, session)
}

type runtimeFixture struct {
	options    Options
	assignment attemptdispatch.Assignment
	config     config.Config
	configPath string
	target     string
}

func openFixture(t *testing.T, options Options) *Owner {
	t.Helper()
	owner, err := Open(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := owner.Close(); err != nil {
			t.Error(err)
		}
	})
	return owner
}

func localFixture(t *testing.T, lease time.Duration, slowProvider bool) runtimeFixture {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	options := Options{
		ControllerDir: filepath.Join(root, "controller"), JournalDir: filepath.Join(root, "executor"),
		OutputDir: filepath.Join(root, "output"), ConfigManifest: filepath.Join(root, "bindings.json"),
		ExecutorID: "local-1", MaxWorkers: 1,
	}
	store, err := controllerstore.Open(ctx, options.ControllerDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	journal, err := executor.Open(ctx, options.JournalDir, executor.Config{ExecutorID: options.ExecutorID})
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	target := filepath.Join(root, "restore")
	fleet := planner.Fleet{
		SchemaVersion: planner.CurrentFleetSchemaVersion, MaxRuns: 1,
		Sources:          []planner.BackupSource{{ID: "source-1", Mode: model.DrillModeNative, Cluster: "cluster-1", Driver: "wal-g", Provider: model.ProviderWALG, ExecutionPool: "local"}},
		TargetPools:      []planner.TargetPool{{ID: "pool-1", ExecutionPool: "local", Targets: []planner.RestoreTarget{{ID: "target-1", Driver: "local", Type: model.RestoreTargetLocal, WorkDir: target, Capacity: 1, Modes: []model.DrillMode{model.DrillModeNative}, SourceDrivers: []string{"wal-g"}}}}},
		ProbeProfiles:    []planner.ProbeProfile{{ID: "probe-1", Probes: []planner.Probe{{Type: model.ProbeSQL, Name: "smoke"}}}},
		RecoveryPolicies: []planner.RecoveryPolicy{{ID: "policy-1", Modes: []model.DrillMode{model.DrillModeNative}, BackupSelection: planner.BackupSelection{Type: model.BackupSelectionLatestAvailable}, RecoveryTarget: planner.RecoveryTarget{Type: model.RecoveryTargetLatest}}},
		DrillSets:        []planner.DrillSet{{ID: "drill-1", SourceSelector: planner.Selector{IDs: []string{"source-1"}}, TargetPool: "pool-1", ProbeProfile: "probe-1", RecoveryPolicy: "policy-1", MaxRuns: 1}},
	}
	inventories, err := inventory.New(store)
	if err != nil {
		t.Fatal(err)
	}
	replaced, err := inventories.Replace(ctx, inventory.ReplaceRequest{Fleet: fleet, ActorID: "operator", Reason: "local runtime test"})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planner.Build(replaced.Fleet)
	if err != nil || len(plan.Runs) != 1 {
		t.Fatalf("fixture plan: runs=%d err=%v", len(plan.Runs), err)
	}
	run := plan.Runs[0]
	admissions, err := runadmission.New(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admissions.Admit(ctx, runadmission.AdmitRequest{ExpectedInventoryGeneration: replaced.Generation, ExpectedPlanDigest: plan.Digest, RunID: run.RunID, ActorID: "operator", Reason: "local runtime test"}); err != nil {
		t.Fatal(err)
	}
	dispatch, err := attemptdispatch.New(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dispatch.Create(ctx, attemptdispatch.CreateRequest{RunID: run.RunID, AttemptID: "attempt-aaaaaaaaaaaaaaaaaaaaaaaa", ActorID: "operator", Reason: "local runtime test"}); err != nil {
		t.Fatal(err)
	}
	epoch, err := store.CurrentAssignmentEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	options.ControllerID = epoch.DatabaseID
	diagnostics, err := journal.Diagnostics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollClaimStream(ctx, "operator", "local runtime test", controllerstore.ClaimStreamIdentity{StreamID: diagnostics.ClaimStreamID, ExecutorID: options.ExecutorID, AssignmentEpoch: epoch.EpochID}); err != nil {
		t.Fatal(err)
	}
	acquire, err := assignmentacquire.New(assignmentacquire.Config{ControllerID: epoch.DatabaseID, AssignmentEpoch: epoch.EpochID}, journal, dispatch)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := acquire.AcquireOne(ctx, lease)
	if err != nil {
		t.Fatal(err)
	}
	assignment, err := claimed.Assignment.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Cluster:  config.ClusterConfig{Name: "cluster-1"},
		Provider: config.ProviderConfig{Type: model.ProviderWALG, Binary: filepath.Join(root, "missing-wal-g")},
		Target:   config.TargetConfig{Type: model.RestoreTargetLocal, WorkDir: target},
		Recovery: config.RecoveryConfig{Target: model.RecoveryTargetLatest},
		Probes:   []config.ProbeConfig{{Type: model.ProbeSQL, Name: "smoke", Query: "select true", ExpectTrue: true}},
		Report:   config.ReportConfig{Format: "json", Path: filepath.Join(root, "fixed-report.json")},
	}
	if slowProvider {
		cfg.Provider.Binary, err = os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cfg.Provider.Env = map[string]string{"PGDRILL_TEST_LOCAL_PROVIDER": "1"}
	}
	configPath := filepath.Join(root, "config.json")
	payload, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(payload)
	manifest := executorrun.FileConfigManifest{SchemaVersion: executorrun.FileConfigSchemaVersion, Bindings: []executorrun.FileConfigBinding{{
		References: executorrun.RunReferences{DrillSet: run.DrillSetRef, Source: run.SourceRef, TargetPool: run.TargetPoolRef, Target: run.TargetRef, Policy: run.PolicyRef, Probe: run.ProbeRef},
		Path:       configPath, SHA256: hex.EncodeToString(digest[:]),
	}}}
	payload, err = json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(options.ConfigManifest, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	return runtimeFixture{options: options, assignment: assignment, config: cfg, configPath: configPath, target: target}
}

func TestOwnerRejectsInvalidOptionsWithoutCreatingState(t *testing.T) {
	root := t.TempDir()
	valid := Options{ControllerDir: filepath.Join(root, "controller"), JournalDir: filepath.Join(root, "journal"), OutputDir: filepath.Join(root, "output"), ConfigManifest: filepath.Join(root, "manifest.json"), ControllerID: strings.Repeat("a", 32), ExecutorID: "local-1", MaxWorkers: 1}
	for _, change := range []func(*Options){
		func(o *Options) { o.ExecutorID = "" },
		func(o *Options) { o.ControllerID = "not-an-id" },
		func(o *Options) { o.MaxWorkers = 0 },
		func(o *Options) { o.MaxWorkers = 65 },
		func(o *Options) { o.OutputDir = "relative" },
		func(o *Options) { o.OutputDir = o.ControllerDir },
		func(o *Options) { o.OutputDir = filepath.Join(o.JournalDir, "output") },
	} {
		options := valid
		change(&options)
		if owner, err := Open(context.Background(), options); err == nil {
			_ = owner.Close()
			t.Error("invalid options accepted")
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("invalid options created state: %v", err)
	}
}
