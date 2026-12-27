package checkpoint

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestAttemptOwner(t *testing.T) {
	type journal interface {
		Store
		AcquireAttempt(model.AttemptIdentity) (func(), error)
	}
	for _, s := range []journal{NewMemoryStore(), DirectoryStore{Path: privateCheckpointRoot(t)}} {
		t.Run(fmt.Sprintf("%T", s), func(t *testing.T) {
			id := admissionIntent(t).Operation.Identity
			release, err := s.AcquireAttempt(id)
			if err != nil {
				t.Fatal(err)
			}
			release()
			next, err := s.AcquireAttempt(id)
			if err != nil {
				t.Fatal(err)
			}
			defer next()
			release()
			if _, err := s.AcquireAttempt(id); !errors.Is(err, ErrAttemptBusy) {
				t.Fatalf("stale release: %v", err)
			}
			other, err := s.AcquireAttempt(testOperation(t, "other", 0).Identity)
			if err != nil {
				t.Fatal(err)
			}
			other()
		})
	}
}

func TestOwnerProcessExit(t *testing.T) {
	const key = "PGDRILL_TEST_OWNER_ROOT"
	intent := admissionIntent(t)
	id := intent.Operation.Identity
	if root := os.Getenv(key); root != "" {
		s := DirectoryStore{Path: root}
		release, err := s.AcquireAttempt(id)
		if err != nil {
			t.Fatal(err)
		}
		if prior, err := s.TryBegin(t.Context(), intent); err != nil || prior != "" {
			t.Fatal(prior, err)
		}
		fmt.Println("ready")
		_, _ = os.Stdin.Read(make([]byte, 1))
		runtime.KeepAlive(release) // Exit without unlocking.
		return
	}
	s := DirectoryStore{Path: privateCheckpointRoot(t)}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestOwnerProcessExit$")
	cmd.Env = append(os.Environ(), key+"="+s.Path)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "ready\n" {
		t.Errorf("child: %q %v", line, err)
	}
	if _, err := s.AcquireAttempt(id); !errors.Is(err, ErrAttemptBusy) {
		t.Errorf("owner: %v", err)
	}
	if rows, err := s.List(ctx, id); err != nil || len(rows) != 1 {
		t.Errorf("inspection: %v %v", rows, err)
	}
	_ = in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	release, err := s.AcquireAttempt(id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if prior, err := s.TryBegin(ctx, intent); err != nil || prior != model.OperationStateIntent {
		t.Fatal(prior, err)
	}
}
