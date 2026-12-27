package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/nativedrill"
	"github.com/r314tive/pgdrill/internal/core"
	"github.com/r314tive/pgdrill/internal/history"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

func TestHistoryCanInspectAnAttemptBeforePreflightCompletes(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "history")
	cfg, _, err := starterConfig(model.ProviderWALG)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Provider.Binary = filepath.Join(dir, "missing-walg")
	cfg.Target.WorkDir = filepath.Join(dir, "restore")
	cfg.Target.PostgresBinary = filepath.Join(dir, "missing-postgres")
	cfg.Target.PSQLBinary = filepath.Join(dir, "missing-psql")
	cfg.Report.Path = filepath.Join(dir, "report.json")
	for i := range cfg.Probes {
		cfg.Probes[i].Binary = filepath.Join(dir, fmt.Sprintf("missing-probe-%d", i))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	paused, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	sink := historyEventSink(storePath)
	output := &runOutput{JSONFileSink: report.JSONFileSink{Path: cfg.Report.Path}}
	service := nativedrill.Service{Sink: output, EventSink: core.EventSinkFunc(func(ctx context.Context, event model.RunEvent) error {
		if err := sink.WriteEvent(ctx, event); err != nil {
			return err
		}
		if event.Type == model.RunEventStageStarted && event.Stage == model.DrillStagePreflight {
			close(paused)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})}
	var result model.DrillResult
	var runErr error
	go func() {
		result, runErr = service.Run(ctx, cfg, nativedrill.Options{RunID: "observed-run", AttemptID: "attempt-1"})
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("native attempt did not stop after test cancellation")
		}
	})
	select {
	case <-paused:
	case <-done:
		t.Fatalf("attempt finished before the observation boundary: %v", runErr)
	case <-ctx.Done():
		t.Fatal("attempt did not reach preflight")
	}
	store := history.DirectoryStore{Path: storePath}
	before, err := store.ShowAttempt(ctx, "observed-run", "attempt-1")
	if err != nil || len(before.Attempts) != 1 || before.Attempts[0].Report != nil {
		t.Fatalf("expected a reportless attempt: %#v, %v", before, err)
	}
	if events := before.Attempts[0].Events; len(events) == 0 || events[len(events)-1].Stage != model.DrillStagePreflight {
		t.Fatalf("preflight event not available during execution: %#v", events)
	}
	args := []string{"history", "show", "-store", storePath, "-attempt-id", "attempt-1", "observed-run"}
	var stdout, stderr bytes.Buffer
	if code := runContext(ctx, args, &stdout, &stderr); code != 0 {
		t.Fatalf("live history read: code=%d stderr=%s", code, &stderr)
	}
	for _, want := range []string{"does not check executor liveness", "No terminal report retained", "preflight"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("missing %q in in-flight history: %s", want, &stdout)
		}
	}
	if strings.Contains(stdout.String(), "Recorded attempt passed") || strings.Contains(stdout.String(), "Proof at:") {
		t.Fatalf("reportless attempt promoted to a recovery claim: %s", &stdout)
	}
	after, err := store.ShowAttempt(ctx, "observed-run", "attempt-1")
	if err != nil {
		t.Fatal(err)
	}
	beforeJSON, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	afterJSON, err := json.Marshal(after)
	if err != nil || !bytes.Equal(beforeJSON, afterJSON) {
		t.Fatal("history observation changed the stored attempt")
	}
	for _, path := range []string{cfg.Report.Path, cfg.Target.WorkDir} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("observation or preflight boundary created %s: %v", path, err)
		}
	}
	close(release)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("native preflight did not finish")
	}
	if runErr == nil || result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != model.DrillStagePreflight {
		t.Fatalf("unexpected terminal result: %#v, %v", result, runErr)
	}
	if err := persistHistory(ctx, storePath, output.selected); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	if code := runContext(ctx, args, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "Recorded attempt failed") || strings.Contains(stdout.String(), "No terminal report retained") {
		t.Fatalf("terminal history interpretation: code=%d stdout=%s stderr=%s", code, &stdout, &stderr)
	}
}

func TestRecurringRunKeepsDistinctAttemptsAndDoesNotReuseStaleReport(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "pgdrill.yaml")
	reportPath := filepath.Join(dir, "current.json")
	storePath := filepath.Join(dir, "history")
	workPath := filepath.Join(dir, "restore")
	// All executables are absent: exercise real preflight/history, never a repository or restore.
	configuration := fmt.Sprintf(`provider:
  type: wal-g
  binary: %q
target:
  type: local
  work_dir: %q
  postgres_binary: %q
  psql_binary: %q
probes:
  - type: pg_isready
    binary: %q
report:
  format: json
  path: %q
`, filepath.Join(dir, "wal-g"), workPath, filepath.Join(dir, "postgres"), filepath.Join(dir, "psql"), filepath.Join(dir, "pg_isready"), reportPath)
	writeFile(t, configPath, configuration)
	var results []model.DrillResult
	for range 2 {
		var stdout, stderr bytes.Buffer
		code := run([]string{"run", "-f", configPath, "-history-dir", storePath}, &stdout, &stderr)
		if code != 1 || strings.Contains(stderr.String(), preRunFailureNote) {
			t.Fatalf("code=%d stdout=%s stderr=%s", code, &stdout, &stderr)
		}
		result, err := report.ReadJSONFile(reportPath)
		if err != nil {
			t.Fatal(err)
		}
		if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != model.DrillStagePreflight || result.Backup.ID != "" {
			t.Fatalf("unexpected preflight-only result: %#v", result)
		}
		if !strings.Contains(stdout.String(), result.ID) || !strings.Contains(stdout.String(), result.AttemptID) {
			t.Fatalf("run summary omits the identity to correlate: %s", &stdout)
		}
		results = append(results, result)
	}
	if results[0].ID == results[1].ID || results[0].AttemptID == results[1].AttemptID {
		t.Fatal("distinct invocations reused a run or attempt ID")
	}
	if _, err := os.Stat(workPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preflight-only run touched restore target: %v", err)
	}
	store := history.DirectoryStore{Path: storePath}
	for _, result := range results {
		record, err := store.ShowAttempt(context.Background(), result.ID, result.AttemptID)
		if err != nil || len(record.Attempts) != 1 || record.Attempts[0].Report == nil || record.Attempts[0].Report.ID != result.ID {
			t.Fatalf("exact attempt not retained: %#v, %v", record, err)
		}
		var stdout, stderr bytes.Buffer
		code := run([]string{"history", "show", "-store", storePath, "-attempt-id", result.AttemptID, result.ID}, &stdout, &stderr)
		if code != 0 || !strings.Contains(stdout.String(), "Recorded attempt failed") || !strings.Contains(stdout.String(), "Only this recorded attempt") {
			t.Fatalf("history interpretation differs: code=%d stdout=%s stderr=%s", code, &stdout, &stderr)
		}
	}
	before, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, rejected := range []string{
		configuration + "unknown_field: true\n",
		strings.Replace(configuration, "type: pg_isready", "type: unsupported_probe", 1),
		strings.Replace(configuration, "type: local", "type: kubernetes", 1),
	} {
		writeFile(t, configPath, rejected)
		var stdout, stderr bytes.Buffer
		if code := run([]string{"run", "-f", configPath, "-history-dir", storePath}, &stdout, &stderr); code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), preRunFailureNote) {
			t.Fatalf("early failure misrepresented invocation: code=%d stdout=%s stderr=%s", code, &stdout, &stderr)
		}
		after, err := os.ReadFile(reportPath)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("preparation failure replaced previous report: %v", err)
		}
	}
	summaries, err := store.List(context.Background())
	if err != nil || len(summaries) != 2 || summaries[0].RunID != results[1].ID {
		t.Fatalf("history must contain two engine attempts, newest first: %#v, %v", summaries, err)
	}
	if _, err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryReadRejectsFormatBeforeStoreAccess(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "not-a-directory")
	writeFile(t, storePath, "do not open as a store")
	for _, args := range [][]string{
		{"history", "list", "-store", storePath, "-format", "yaml"},
		{"history", "show", "-store", storePath, "-format", "yaml", "run-1"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "unsupported format") {
			t.Fatalf("invalid format reached storage: code=%d stdout=%s stderr=%s", code, &stdout, &stderr)
		}
	}
}

func TestHistoryEmptyOutputDoesNotClaimSchedulerSuccess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent")
	for _, format := range []string{"text", "json"} {
		var stdout, stderr bytes.Buffer
		if code := run([]string{"history", "list", "-store", path, "-format", format}, &stdout, &stderr); code != 0 {
			t.Fatalf("code=%d stderr=%s", code, &stderr)
		}
		if format == "text" {
			if !strings.Contains(stdout.String(), "No recorded attempts") || !strings.Contains(stdout.String(), "not proof that every scheduled invocation was recorded") {
				t.Fatalf("missing empty history boundary: %s", &stdout)
			}
		} else {
			var output map[string]json.RawMessage
			if err := json.Unmarshal(stdout.Bytes(), &output); err != nil || len(output) != 3 {
				t.Fatalf("changed JSON contract: %s, %v", &stdout, err)
			}
		}
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only history lookup created a store: %v", err)
	}
	if err := writeHistoryListText(failingOutputWriter{}, path, nil); err == nil {
		t.Fatal("ignored output failure")
	}
}
