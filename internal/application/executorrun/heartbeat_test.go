package executorrun

import (
	"errors"
	"testing"
	"time"
)

func TestCommittedTerminalPreservesHeartbeatFailure(t *testing.T) {
	s := &Service{config: Config{HeartbeatShutdownTimeout: time.Second}}
	done := make(chan heartbeatOutcome, 1)
	failure := errors.New("local journal write failed")
	done <- heartbeatOutcome{err: failure, unexpected: true, afterEngine: true}
	err := s.waitHeartbeat(done, true)
	if !errors.Is(err, failure) || !errors.Is(err, ErrHeartbeatWorkerExited) {
		t.Fatalf("lost worker failure: %v", err)
	}
}
