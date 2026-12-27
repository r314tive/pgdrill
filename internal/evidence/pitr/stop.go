// Package pitr verifies the cause of a local timestamp recovery pause.
// The SQL pause state alone cannot distinguish manual from target pauses.
package pitr

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/r314tive/pgdrill/internal/model"
)

const (
	Format    = "local-timestamp/v1"
	FormatKey = "pitr_stop_format"
	EventKey  = "pitr_stop_events"
	StartKey  = "pitr_start_key"
	LogPrefix = "pgdrill[%p:%b] "
	// Never accept a tail without its preceding startup history.
	MaxLogBytes = 8 << 20
)

var (
	startup      = regexp.MustCompile(`^pgdrill\[([1-9][0-9]*):startup\] LOG:  (.*)$`)
	boundary     = regexp.MustCompile(`^recovery stopping before (commit|abort) of transaction ([0-9]+), time ([0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,6})?\+00)$`)
	operationKey = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

type Stop struct {
	Operation string
	Events    string
}

// Observe consumes a bounded snapshot of the private log for one postmaster.
// Keep only the two matched server messages, never arbitrary log contents.
func Observe(log io.Reader, operation string, target model.RecoveryTarget) (Stop, error) {
	if !operationKey.MatchString(operation) {
		return Stop{}, errors.New("invalid PITR start operation")
	}
	if target.Type != model.RecoveryTargetTimestamp {
		return Stop{}, errors.New("timestamp recovery target required")
	}
	requested, err := target.Timestamp()
	if err != nil {
		return Stop{}, err
	}
	r := &io.LimitedReader{R: log, N: MaxLogBytes + 1}
	scanner := bufio.NewScanner(r)
	var pid, stop, pause string
	for scanner.Scan() {
		m := startup.FindStringSubmatch(scanner.Text())
		if m == nil {
			continue
		}
		if pid != "" && pid != m[1] {
			return Stop{}, errors.New("multiple startup processes in PITR log")
		}
		pid = m[1]
		if _, err := strconv.ParseInt(pid, 10, 32); err != nil {
			return Stop{}, errors.New("invalid startup PID")
		}
		msg := m[2]
		switch {
		case msg == "recovery has paused":
			return Stop{}, errors.New("manual WAL replay pause is not a timestamp stop")
		case strings.HasPrefix(msg, "recovery stopping "):
			b := boundary.FindStringSubmatch(msg)
			if stop != "" || b == nil {
				return Stop{}, errors.New("unexpected or repeated timestamp boundary")
			}
			if _, err := strconv.ParseUint(b[2], 10, 32); err != nil {
				return Stop{}, errors.New("invalid stopping transaction ID")
			}
			observed, err := time.Parse("2006-01-02 15:04:05.999999Z07", b[3])
			if err != nil {
				return Stop{}, errors.New("invalid stopping transaction time")
			}
			// PostgreSQL stops before the first transaction strictly beyond an
			// inclusive target, or at/beyond an exclusive target.
			if observed.Before(requested) || (observed.Equal(requested) && (target.Inclusive == nil || *target.Inclusive)) {
				return Stop{}, errors.New("stopping transaction does not cross the requested timestamp")
			}
			stop = scanner.Text()
		case msg == "pausing at the end of recovery":
			if stop == "" || pause != "" {
				return Stop{}, errors.New("missing or ambiguous stop before recovery pause")
			}
			pause = scanner.Text()
		}
	}
	if err := scanner.Err(); err != nil {
		return Stop{}, fmt.Errorf("read PITR startup events: %w", err)
	}
	if r.N == 0 {
		return Stop{}, errors.New("PITR startup log exceeds proof limit")
	}
	if pause == "" {
		return Stop{}, errors.New("timestamp recovery stop and final pause not observed")
	}
	return Stop{Operation: operation, Events: stop + "\n" + pause}, nil
}

// Validate checks the retained event pair, including its canonical ordering.
func (s Stop) Validate(target model.RecoveryTarget) error {
	observed, err := Observe(strings.NewReader(s.Events), s.Operation, target)
	if err != nil {
		return err
	}
	if observed != s {
		return errors.New("noncanonical timestamp stop evidence")
	}
	return nil
}
