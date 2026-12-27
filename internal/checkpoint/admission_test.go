package checkpoint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/model"
)

func admissionIntent(t *testing.T) model.OperationCheckpoint {
	t.Helper()
	now := time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)
	return model.OperationCheckpoint{
		SchemaVersion: model.CurrentOperationCheckpointSchemaVersion,
		Operation:     testOperation(t, "attempt-admission", 0),
		State:         model.OperationStateIntent,
		StartedAt:     now,
		UpdatedAt:     now,
	}
}

func TestTryBeginSingleWinner(t *testing.T) {
	for _, store := range []Store{NewMemoryStore(), DirectoryStore{Path: privateCheckpointRoot(t)}} {
		t.Run(fmt.Sprintf("%T", store), func(t *testing.T) {
			ctx := t.Context()
			intent := admissionIntent(t)
			const contenders = 12
			start := make(chan struct{})
			type result struct {
				state model.OperationState
				err   error
			}
			results := make(chan result, contenders)
			for range contenders {
				go func() {
					<-start
					state, err := store.TryBegin(ctx, intent)
					results <- result{state, err}
				}()
			}
			close(start)
			winners := 0
			for range contenders {
				r := <-results
				if r.err != nil {
					t.Errorf("TryBegin: %v", r.err)
					continue
				}
				switch r.state {
				case "":
					winners++
				case model.OperationStateIntent:
				default:
					t.Errorf("unexpected existing state %q", r.state)
				}
			}
			if winners != 1 {
				t.Fatalf("got %d admissions, want 1", winners)
			}

			// Save of the same intent remains idempotent. TryBegin must still
			// report an existing record, even when the contender's clock differs.
			if err := store.Save(ctx, intent); err != nil {
				t.Fatal(err)
			}
			later := intent
			later.StartedAt = later.StartedAt.Add(time.Second)
			later.UpdatedAt = later.StartedAt
			for _, state := range []model.OperationState{model.OperationStateIntent, model.OperationStateUnknown, model.OperationStateSucceeded} {
				cp := intent
				cp.State = state
				cp.Reconciled = state == model.OperationStateSucceeded
				if err := store.Save(ctx, cp); err != nil {
					t.Fatal(err)
				}
				if got, err := store.TryBegin(ctx, later); err != nil || got != state {
					t.Fatalf("TryBegin after %q = (%q, %v)", state, got, err)
				}
				if got, found, err := store.Load(ctx, cp.Operation); err != nil || !found || got != cp {
					t.Fatalf("contender changed checkpoint: %+v, %t, %v", got, found, err)
				}
			}
		})
	}
}

func TestTryBeginRejectsInvalidInput(t *testing.T) {
	for _, store := range []Store{NewMemoryStore(), DirectoryStore{Path: privateCheckpointRoot(t)}} {
		intent := admissionIntent(t)
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		if got, err := store.TryBegin(canceled, intent); got != "" || !errors.Is(err, context.Canceled) {
			t.Fatalf("%T canceled admission: %v", store, err)
		}
		terminal := intent
		terminal.State = model.OperationStateSucceeded
		invalid := intent
		invalid.Operation.Key = "invalid"
		for _, cp := range []model.OperationCheckpoint{terminal, invalid} {
			if got, err := store.TryBegin(t.Context(), cp); got != "" || err == nil {
				t.Fatalf("%T admitted %+v", store, cp)
			}
		}
		if got, err := store.List(t.Context(), intent.Operation.Identity); err != nil || len(got) != 0 {
			t.Fatalf("invalid admission changed %T: %+v, %v", store, got, err)
		}
	}
}

func TestDirectoryTryBeginRejectsCorruptJournal(t *testing.T) {
	store := DirectoryStore{Path: privateCheckpointRoot(t)}
	intent := admissionIntent(t)
	if err := store.Save(t.Context(), intent); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.Path, attemptDirectoryName(intent.Operation.Identity), operationFileName(intent.Operation))
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := store.TryBegin(t.Context(), intent); got != "" || err == nil {
		t.Fatal("corrupt intent treated as absent")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "{" {
		t.Fatalf("corrupt record overwritten: %q, %v", data, err)
	}
}

// Start independent executors on the same initially empty directory. Closing
// the pipe releases all started processes. The winner exits with only intent
// published; a fresh store must still refuse to start the operation again.
func TestTryBeginAcrossProcesses(t *testing.T) {
	const helper = "PGDRILL_TEST_TRY_BEGIN_ROOT"
	intent := admissionIntent(t)
	if root := os.Getenv(helper); root != "" {
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		state, err := (DirectoryStore{Path: root}).TryBegin(t.Context(), intent)
		if err != nil {
			t.Fatal(err)
		}
		switch state {
		case "":
			fmt.Println("admitted")
		case model.OperationStateIntent:
			fmt.Println("existing")
		default:
			t.Fatalf("unexpected existing state %q", state)
		}
		return
	}
	root := privateCheckpointRoot(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	reader, gate, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer gate.Close()
	var commands []*exec.Cmd
	var output [3]bytes.Buffer
	for i := range output {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTryBeginAcrossProcesses$")
		cmd.Env = append(os.Environ(), helper+"="+root)
		cmd.Stdin = reader
		cmd.Stdout = &output[i]
		cmd.Stderr = &output[i]
		if err := cmd.Start(); err != nil {
			cancel()
			for _, running := range commands {
				_ = running.Wait()
			}
			t.Fatal(err)
		}
		commands = append(commands, cmd)
	}
	if err := gate.Close(); err != nil {
		cancel()
		t.Error(err)
	}
	winners := 0
	for i, cmd := range commands {
		if err := cmd.Wait(); err != nil {
			t.Errorf("child %d: %v: %s", i, err, output[i].String())
			continue
		}
		if bytes.Contains(output[i].Bytes(), []byte("admitted\n")) {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("got %d process admissions, want 1", winners)
	}
	if got, err := (DirectoryStore{Path: root}).TryBegin(ctx, intent); err != nil || got != model.OperationStateIntent {
		t.Fatalf("admission after process exit: %q, %v", got, err)
	}
}
