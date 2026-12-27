package controllerstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAdmitRunPersistsListsAndRetriesIdempotently(t *testing.T) {
	store, _ := openRunAdmissionTestStore(t)
	input := testAdmittedRunInput("a")

	created, err := store.admitRun(
		context.Background(),
		1,
		"operator-1",
		"manual evaluation",
		input,
		runAdmissionOptions{now: func() time.Time { return testTime.Add(2 * time.Minute) }},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !created.Created || created.Run.Sequence != 1 || created.Run.InventoryGeneration != 1 {
		t.Fatalf("created admission = %#v", created)
	}
	if created.Run.EventID == "" || created.Run.PayloadSHA256 == "" {
		t.Fatalf("admission lacks immutable identities: %#v", created.Run)
	}

	retryInput := input
	retryInput.Payload = json.RawMessage(fmt.Sprintf(
		` { "marker" : %q, "ordinal" : 1, "run_id" : %q } `,
		"a",
		input.RunID,
	))
	retry, err := store.admitRun(
		context.Background(),
		1,
		"operator-1",
		"manual evaluation",
		retryInput,
		runAdmissionOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
	)
	if err != nil {
		t.Fatal(err)
	}
	if retry.Created || !equalAdmittedRun(retry.Run, created.Run) {
		t.Fatalf("idempotent retry = %#v, want original %#v", retry, created)
	}

	got, found, err := store.AdmittedRun(context.Background(), input.RunID)
	if err != nil || !found || !equalAdmittedRun(got, created.Run) {
		t.Fatalf("AdmittedRun() = %#v, found=%v, err=%v", got, found, err)
	}
	if _, found, err := store.AdmittedRun(context.Background(), "plan-ffffffffffffffffffffffff"); err != nil || found {
		t.Fatalf("missing AdmittedRun() found=%v, err=%v", found, err)
	}
	listed, err := store.AdmittedRuns(context.Background(), 0, 10)
	if err != nil || len(listed) != 1 || !equalAdmittedRun(listed[0], created.Run) {
		t.Fatalf("AdmittedRuns() = %#v, err=%v", listed, err)
	}
	listed, err = store.AdmittedRuns(context.Background(), 1, 10)
	if err != nil || len(listed) != 0 {
		t.Fatalf("AdmittedRuns(after=1) = %#v, err=%v", listed, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestRunAdmissionReadValidation(t *testing.T) {
	store, _ := openRunAdmissionTestStore(t)
	validRunID := testAdmittedRunInput("a").RunID
	var nilContext context.Context
	if _, _, err := store.AdmittedRun(nilContext, validRunID); err == nil {
		t.Fatal("AdmittedRun(nil) succeeded")
	}
	if _, _, err := store.AdmittedRun(context.Background(), "bad"); err == nil {
		t.Fatal("AdmittedRun(invalid ID) succeeded")
	}
	for _, test := range []struct {
		name  string
		after int64
		limit int
	}{
		{name: "negative sequence", after: -1, limit: 1},
		{name: "zero limit", limit: 0},
		{name: "excessive limit", limit: maxAdmittedRunListLimit + 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := store.AdmittedRuns(context.Background(), test.after, test.limit); err == nil {
				t.Fatal("AdmittedRuns() succeeded")
			}
		})
	}
	if _, err := store.AdmittedRuns(nilContext, 0, 1); err == nil {
		t.Fatal("AdmittedRuns(nil) succeeded")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AdmittedRun(context.Background(), validRunID); !errors.Is(err, ErrClosed) {
		t.Fatalf("AdmittedRun() error = %v, want ErrClosed", err)
	}
}

func TestAdmitRunExactRetrySurvivesLaterInventoryGeneration(t *testing.T) {
	store, _ := openRunAdmissionTestStore(t)
	input := testAdmittedRunInput("a")
	first := admitRunForTest(t, store, 1, input, testTime.Add(2*time.Minute))

	if _, err := store.replaceInventory(
		context.Background(),
		1,
		"operator-1",
		"inventory update",
		[]InventoryResourceInput{{
			Kind:    "backup-source",
			ID:      "source-a",
			Payload: json.RawMessage(`{"value":2}`),
		}},
		func() time.Time { return testTime.Add(3 * time.Minute) },
	); err != nil {
		t.Fatal(err)
	}

	retry, err := store.admitRun(
		context.Background(),
		1,
		"operator-1",
		"manual evaluation",
		input,
		runAdmissionOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	)
	if err != nil || retry.Created || !equalAdmittedRun(retry.Run, first.Run) {
		t.Fatalf("retry after inventory change = %#v, err=%v", retry, err)
	}
	if _, err := store.admitRun(
		context.Background(),
		1,
		"operator-1",
		"manual evaluation",
		testAdmittedRunInput("b"),
		runAdmissionOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	); !errors.Is(err, ErrInventoryConflict) {
		t.Fatalf("new stale admission error = %v, want ErrInventoryConflict", err)
	}
}

func TestAdmitRunRejectsConflictingIdentityReuse(t *testing.T) {
	store, _ := openRunAdmissionTestStore(t)
	input := testAdmittedRunInput("a")
	admitRunForTest(t, store, 1, input, testTime.Add(2*time.Minute))

	tests := []struct {
		name       string
		generation int64
		actor      string
		reason     string
		mutate     func(*AdmittedRunInput)
	}{
		{name: "generation", generation: 2, actor: "operator-1", reason: "manual evaluation"},
		{name: "actor", generation: 1, actor: "operator-2", reason: "manual evaluation"},
		{name: "reason", generation: 1, actor: "operator-1", reason: "scheduled evaluation"},
		{name: "plan digest", generation: 1, actor: "operator-1", reason: "manual evaluation", mutate: func(value *AdmittedRunInput) {
			value.PlanDigest = digestOf("d")
		}},
		{name: "payload", generation: 1, actor: "operator-1", reason: "manual evaluation", mutate: func(value *AdmittedRunInput) {
			value.Payload = json.RawMessage(`{"ordinal":2}`)
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			changed := input
			changed.Payload = append(json.RawMessage(nil), input.Payload...)
			if test.mutate != nil {
				test.mutate(&changed)
			}
			_, err := store.admitRun(
				context.Background(),
				test.generation,
				test.actor,
				test.reason,
				changed,
				runAdmissionOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
			)
			if !errors.Is(err, ErrRunAdmissionConflict) {
				t.Fatalf("AdmitRun() error = %v, want ErrRunAdmissionConflict", err)
			}
		})
	}
}

func TestAdmitRunConcurrentDuplicateDeliveryCommitsOnce(t *testing.T) {
	store, _ := openRunAdmissionTestStore(t)
	input := testAdmittedRunInput("a")
	start := make(chan struct{})
	results := make(chan RunAdmissionResult, 2)
	errs := make(chan error, 2)
	var wait sync.WaitGroup
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			result, err := store.AdmitRun(
				context.Background(),
				1,
				"operator-1",
				"manual evaluation",
				input,
			)
			results <- result
			errs <- err
		}()
	}
	close(start)
	wait.Wait()
	close(results)
	close(errs)

	created := 0
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent AdmitRun() error = %v", err)
		}
	}
	for result := range results {
		if result.Created {
			created++
		}
		if result.Run.Sequence != 1 {
			t.Fatalf("concurrent result sequence = %d", result.Run.Sequence)
		}
	}
	if created != 1 {
		t.Fatalf("created results = %d, want 1", created)
	}
	listed, err := store.AdmittedRuns(context.Background(), 0, 10)
	if err != nil || len(listed) != 1 {
		t.Fatalf("admitted runs = %#v, err=%v", listed, err)
	}
}

func TestAdmitRunSurvivesProcessLossAtCommitBoundary(t *testing.T) {
	if os.Getenv("PGDRILL_RUN_ADMISSION_COMMIT_HELPER") == "1" {
		root := os.Getenv("PGDRILL_RUN_ADMISSION_COMMIT_ROOT")
		stage := os.Getenv("PGDRILL_RUN_ADMISSION_COMMIT_STAGE")
		store, err := Open(context.Background(), root)
		if err != nil {
			os.Exit(84)
		}
		_, _ = store.admitRun(
			context.Background(),
			1,
			"operator-1",
			"process loss",
			testAdmittedRunInput("a"),
			runAdmissionOptions{
				now: func() time.Time { return testTime.Add(2 * time.Minute) },
				fault: func(observed string) {
					if observed != stage {
						return
					}
					if stage == "before-commit" {
						os.Exit(82)
					}
					os.Exit(83)
				},
			},
		)
		os.Exit(85)
	}

	for _, test := range []struct {
		stage    string
		exitCode int
		wantRuns int
	}{
		{stage: "before-commit", exitCode: 82, wantRuns: 0},
		{stage: "after-commit", exitCode: 83, wantRuns: 1},
	} {
		t.Run(test.stage, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "state")
			store, err := open(context.Background(), root, deterministicOptions())
			if err != nil {
				t.Fatal(err)
			}
			prepareRunAdmissionInventory(t, store)
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}

			command := exec.Command(os.Args[0], "-test.run=^TestAdmitRunSurvivesProcessLossAtCommitBoundary$")
			command.Env = append(os.Environ(),
				"PGDRILL_RUN_ADMISSION_COMMIT_HELPER=1",
				"PGDRILL_RUN_ADMISSION_COMMIT_ROOT="+root,
				"PGDRILL_RUN_ADMISSION_COMMIT_STAGE="+test.stage,
			)
			err = command.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != test.exitCode {
				t.Fatalf("helper error = %v, want exit %d", err, test.exitCode)
			}

			reopened, err := Open(context.Background(), root)
			if err != nil {
				t.Fatalf("Open() after process loss error = %v", err)
			}
			defer reopened.Close() //nolint:errcheck
			runs, err := reopened.AdmittedRuns(context.Background(), 0, 10)
			if err != nil || len(runs) != test.wantRuns {
				t.Fatalf("runs after process loss = %#v, err=%v", runs, err)
			}
			if err := reopened.Verify(context.Background()); err != nil {
				t.Fatalf("Verify() after process loss error = %v", err)
			}
		})
	}
}

func TestOpenRejectsCorruptRunAdmissionLedger(t *testing.T) {
	tests := []struct {
		name      string
		statement string
		arguments []any
	}{
		{name: "payload", statement: `UPDATE controller_admitted_runs SET payload=? WHERE sequence=1`, arguments: []any{[]byte(`{"ordinal":2}`)}},
		{name: "payload digest", statement: `UPDATE controller_admitted_runs SET payload_sha256=? WHERE sequence=1`, arguments: []any{strings.Repeat("0", 64)}},
		{name: "event identity", statement: `UPDATE controller_admitted_runs SET event_id=? WHERE sequence=1`, arguments: []any{strings.Repeat("0", 64)}},
		{name: "sequence gap", statement: `UPDATE controller_admitted_runs SET sequence=2 WHERE sequence=1`},
		{name: "state ahead", statement: `UPDATE controller_run_admission_state SET last_sequence=2 WHERE singleton=1`},
		{name: "missing record", statement: `DELETE FROM controller_admitted_runs WHERE sequence=1`},
		{name: "admission time", statement: `UPDATE controller_admitted_runs SET admitted_at='2026-08-26T09:10:11.123456789Z' WHERE sequence=1`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store, root := openRunAdmissionTestStore(t)
			admitRunForTest(t, store, 1, testAdmittedRunInput("a"), testTime.Add(2*time.Minute))
			path := store.path
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			mutateDatabase(t, path, test.statement, test.arguments...)
			if _, err := Open(context.Background(), root); !errors.Is(err, ErrRunAdmissionCorrupt) {
				t.Fatalf("Open() error = %v, want ErrRunAdmissionCorrupt", err)
			}
		})
	}

	t.Run("hidden orphan", func(t *testing.T) {
		store, root := openRunAdmissionTestStore(t)
		admitRunForTest(t, store, 1, testAdmittedRunInput("a"), testTime.Add(2*time.Minute))
		path := store.path
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		database := openRawDatabase(t, path)
		if _, err := database.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Exec(`UPDATE controller_admitted_runs SET inventory_generation=999 WHERE sequence=1`); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Exec(`
UPDATE controller_run_admission_state
SET last_sequence=0, last_admitted_at=NULL
WHERE singleton=1
`); err != nil {
			t.Fatal(err)
		}
		if err := database.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(context.Background(), root); !errors.Is(err, ErrRunAdmissionCorrupt) {
			t.Fatalf("Open() error = %v, want ErrRunAdmissionCorrupt", err)
		}
	})
}

func TestRunAdmissionSurvivesBackupAndRestore(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	prepareRunAdmissionInventory(t, store)
	first := testAdmittedRunInput("a")
	admitRunForTest(t, store, 1, first, testTime.Add(2*time.Minute))
	artifact, err := store.backup(
		context.Background(),
		filepath.Join(parent, "backups"),
		deterministicBackupOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatalf("VerifyBackup() error = %v", err)
	}
	second := testAdmittedRunInput("b")
	admitRunForTest(t, store, 1, second, testTime.Add(3*time.Minute))
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := restore(
		context.Background(),
		root,
		artifact.ManifestPath,
		filepath.Join(parent, "rollback"),
		deterministicRestoreOptions(),
	); err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	restored, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close() //nolint:errcheck
	if _, found, err := restored.AdmittedRun(context.Background(), first.RunID); err != nil || !found {
		t.Fatalf("restored first run found=%v, err=%v", found, err)
	}
	if _, found, err := restored.AdmittedRun(context.Background(), second.RunID); err != nil || found {
		t.Fatalf("post-backup run found=%v, err=%v", found, err)
	}
	if err := restored.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() after restore error = %v", err)
	}
}

func TestAdmitRunRejectsInvalidInputs(t *testing.T) {
	store, _ := openRunAdmissionTestStore(t)
	valid := testAdmittedRunInput("a")
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	largePayload := json.RawMessage(`{"value":"` + strings.Repeat("x", maxAdmittedRunPayloadBytes) + `"}`)

	tests := []struct {
		name       string
		ctx        context.Context
		generation int64
		actor      string
		reason     string
		input      AdmittedRunInput
		options    runAdmissionOptions
		want       string
	}{
		{name: "nil context", generation: 1, actor: "operator-1", reason: "manual", input: valid, options: runAdmissionOptions{now: time.Now}, want: "context is required"},
		{name: "canceled context", ctx: canceled, generation: 1, actor: "operator-1", reason: "manual", input: valid, options: runAdmissionOptions{now: time.Now}, want: context.Canceled.Error()},
		{name: "zero generation", ctx: context.Background(), actor: "operator-1", reason: "manual", input: valid, options: runAdmissionOptions{now: time.Now}, want: "must be positive"},
		{name: "missing clock", ctx: context.Background(), generation: 1, actor: "operator-1", reason: "manual", input: valid, want: "clock is required"},
		{name: "invalid actor", ctx: context.Background(), generation: 1, actor: "bad actor", reason: "manual", input: valid, options: runAdmissionOptions{now: time.Now}, want: "actor_id"},
		{name: "empty reason", ctx: context.Background(), generation: 1, actor: "operator-1", input: valid, options: runAdmissionOptions{now: time.Now}, want: "reason is required"},
		{name: "trimmed reason", ctx: context.Background(), generation: 1, actor: "operator-1", reason: " manual", input: valid, options: runAdmissionOptions{now: time.Now}, want: "without surrounding"},
		{name: "invalid run id", ctx: context.Background(), generation: 1, actor: "operator-1", reason: "manual", input: changedRunInput(valid, func(value *AdmittedRunInput) { value.RunID = "run-a" }), options: runAdmissionOptions{now: time.Now}, want: "invalid planned run id"},
		{name: "invalid input digest", ctx: context.Background(), generation: 1, actor: "operator-1", reason: "manual", input: changedRunInput(valid, func(value *AdmittedRunInput) { value.InputDigest = "bad" }), options: runAdmissionOptions{now: time.Now}, want: "input_digest"},
		{name: "invalid plan digest", ctx: context.Background(), generation: 1, actor: "operator-1", reason: "manual", input: changedRunInput(valid, func(value *AdmittedRunInput) { value.PlanDigest = "bad" }), options: runAdmissionOptions{now: time.Now}, want: "plan_digest"},
		{name: "invalid spec digest", ctx: context.Background(), generation: 1, actor: "operator-1", reason: "manual", input: changedRunInput(valid, func(value *AdmittedRunInput) { value.SpecDigest = "bad" }), options: runAdmissionOptions{now: time.Now}, want: "spec_digest"},
		{name: "missing payload", ctx: context.Background(), generation: 1, actor: "operator-1", reason: "manual", input: changedRunInput(valid, func(value *AdmittedRunInput) { value.Payload = nil }), options: runAdmissionOptions{now: time.Now}, want: "payload is required"},
		{name: "array payload", ctx: context.Background(), generation: 1, actor: "operator-1", reason: "manual", input: changedRunInput(valid, func(value *AdmittedRunInput) { value.Payload = json.RawMessage(`[]`) }), options: runAdmissionOptions{now: time.Now}, want: "must be a JSON object"},
		{name: "large payload", ctx: context.Background(), generation: 1, actor: "operator-1", reason: "manual", input: changedRunInput(valid, func(value *AdmittedRunInput) { value.Payload = largePayload }), options: runAdmissionOptions{now: time.Now}, want: "payload exceeds"},
		{name: "zero time", ctx: context.Background(), generation: 1, actor: "operator-1", reason: "manual", input: valid, options: runAdmissionOptions{now: func() time.Time { return time.Time{} }}, want: "time is required"},
		{name: "time before inventory", ctx: context.Background(), generation: 1, actor: "operator-1", reason: "manual", input: valid, options: runAdmissionOptions{now: func() time.Time { return testTime }}, want: "precedes durable inventory"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := store.admitRun(test.ctx, test.generation, test.actor, test.reason, test.input, test.options)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("AdmitRun() error = %v, want %q", err, test.want)
			}
		})
	}
	listed, err := store.AdmittedRuns(context.Background(), 0, 10)
	if err != nil || len(listed) != 0 {
		t.Fatalf("invalid inputs mutated store: %#v, err=%v", listed, err)
	}
}

func openRunAdmissionTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	prepareRunAdmissionInventory(t, store)
	return store, root
}

func prepareRunAdmissionInventory(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.replaceInventory(
		context.Background(),
		0,
		"operator-1",
		"initial inventory",
		[]InventoryResourceInput{{
			Kind:    "backup-source",
			ID:      "source-a",
			Payload: json.RawMessage(`{"value":1}`),
		}},
		func() time.Time { return testTime.Add(time.Minute) },
	); err != nil {
		t.Fatal(err)
	}
}

func testAdmittedRunInput(marker string) AdmittedRunInput {
	runID := "plan-" + strings.Repeat(marker, 24)
	return AdmittedRunInput{
		RunID:       runID,
		InputDigest: digestOf("1"),
		PlanDigest:  digestOf("2"),
		SpecDigest:  digestOf("3"),
		Payload: json.RawMessage(fmt.Sprintf(
			`{"run_id":%q,"ordinal":1,"marker":%q}`,
			runID,
			marker,
		)),
	}
}

func digestOf(value string) string {
	return "sha256:" + strings.Repeat(value, 64)
}

func admitRunForTest(
	t *testing.T,
	store *Store,
	generation int64,
	input AdmittedRunInput,
	at time.Time,
) RunAdmissionResult {
	t.Helper()
	result, err := store.admitRun(
		context.Background(),
		generation,
		"operator-1",
		"manual evaluation",
		input,
		runAdmissionOptions{now: func() time.Time { return at }},
	)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func changedRunInput(input AdmittedRunInput, change func(*AdmittedRunInput)) AdmittedRunInput {
	cloned := input
	cloned.Payload = append(json.RawMessage(nil), input.Payload...)
	change(&cloned)
	return cloned
}

func equalAdmittedRun(left, right AdmittedRun) bool {
	return left.Sequence == right.Sequence &&
		left.EventID == right.EventID &&
		left.RunID == right.RunID &&
		left.InventoryGeneration == right.InventoryGeneration &&
		left.InputDigest == right.InputDigest &&
		left.PlanDigest == right.PlanDigest &&
		left.SpecDigest == right.SpecDigest &&
		left.ActorID == right.ActorID &&
		left.Reason == right.Reason &&
		left.AdmittedAt.Equal(right.AdmittedAt) &&
		left.PayloadSHA256 == right.PayloadSHA256 &&
		string(left.Payload) == string(right.Payload)
}
