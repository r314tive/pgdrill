package core

import "time"

// DrillStart is process-local. Only the wall timestamp goes into the report.
// Keep the original time.Now value (including its monotonic reading) even
// when managed execution is prepared before the engine is invoked.
type DrillStart struct {
	wall   time.Time
	origin time.Time
}

func CaptureStart(clock func() time.Time) DrillStart {
	origin := time.Now()
	return DrillStart{wall: clockOrNow(clock)().UTC(), origin: origin}
}

func (s DrillStart) UTC() time.Time { return s.wall }

type recoveryProofTime struct {
	at      time.Time
	elapsed time.Duration
}

func (s DrillStart) proof(clock func() time.Time) recoveryProofTime {
	return recoveryProofTime{at: clock().UTC(), elapsed: time.Since(s.origin)}
}
