package controllerstore

import (
	"errors"
	"math"
	"testing"
)

func FuzzNextAttemptHeartbeatSequence(f *testing.F) {
	f.Add(int64(0), int64(1))
	f.Add(int64(1), int64(1))
	f.Add(int64(math.MaxInt64), int64(math.MaxInt64))
	f.Add(int64(-1), int64(1))
	f.Fuzz(func(t *testing.T, lastSequence, requestedSequence int64) {
		err := validateNextAttemptHeartbeatSequence(lastSequence, requestedSequence)
		switch {
		case lastSequence < 0:
			if !errors.Is(err, ErrAttemptCorrupt) {
				t.Fatalf("error = %v, want ErrAttemptCorrupt", err)
			}
		case lastSequence == math.MaxInt64:
			if err == nil || errors.Is(err, ErrAttemptHeartbeatSequence) {
				t.Fatalf("error = %v, want sequence exhaustion", err)
			}
		case requestedSequence == lastSequence+1:
			if err != nil {
				t.Fatalf("error = %v, want success", err)
			}
		default:
			if !errors.Is(err, ErrAttemptHeartbeatSequence) {
				t.Fatalf("error = %v, want ErrAttemptHeartbeatSequence", err)
			}
		}
	})
}
