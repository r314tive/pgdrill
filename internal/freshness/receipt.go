// Package freshness binds a source-issued marker to a restored observation.
package freshness

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/r314tive/pgdrill/internal/jsonutil"
)

const (
	SchemaVersion = "pgdrill.marker/v1"
	TimeLayout    = "2006-01-02T15:04:05.000000Z"
)

var tokenPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// Receipt is issued by the source after commit. MarkedAt records the
// pre-commit sample inside the INSERT, not the transaction's commit time.
type Receipt struct {
	SchemaVersion    string
	SystemIdentifier string
	Database         string
	Token            string
	MarkedAt         time.Time
}

// Keep the wire timestamp as text until its full precision has been checked.
// time.Time.UnmarshalJSON can silently discard digits beyond nanoseconds.
type wireReceipt struct {
	SchemaVersion    string `json:"schema_version"`
	SystemIdentifier string `json:"system_identifier"`
	Database         string `json:"database"`
	Token            string `json:"token"`
	MarkedAt         string `json:"marked_at"`
}

func Parse(data []byte) (Receipt, error) {
	var wire wireReceipt
	if err := jsonutil.DecodeOneStrict(data, &wire); err != nil {
		return Receipt{}, fmt.Errorf("decode source marker: %w", err)
	}
	stamp, err := time.Parse(TimeLayout, wire.MarkedAt)
	if err != nil || stamp.Format(TimeLayout) != wire.MarkedAt {
		return Receipt{}, fmt.Errorf("source marker marked_at must be UTC with exactly six fractional digits")
	}
	r := Receipt{
		SchemaVersion:    wire.SchemaVersion,
		SystemIdentifier: wire.SystemIdentifier,
		Database:         wire.Database,
		Token:            wire.Token,
		MarkedAt:         stamp,
	}
	if err := r.Validate(); err != nil {
		return Receipt{}, err
	}
	return r, nil
}

func (r Receipt) Validate() error {
	if r.SchemaVersion != SchemaVersion {
		return fmt.Errorf("unsupported source marker schema_version")
	}
	n, err := strconv.ParseUint(r.SystemIdentifier, 10, 64)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != r.SystemIdentifier {
		return fmt.Errorf("invalid source marker system_identifier")
	}
	if r.Database == "" || len(r.Database) > 63 || !utf8.ValidString(r.Database) || strings.ContainsRune(r.Database, 0) {
		return fmt.Errorf("invalid source marker database")
	}
	if !tokenPattern.MatchString(r.Token) {
		return fmt.Errorf("source marker token must be a lowercase version 4 UUID")
	}
	if r.MarkedAt.IsZero() || r.MarkedAt.Year() < 1 || r.MarkedAt.Year() > 9999 || r.MarkedAt.Location() != time.UTC || r.MarkedAt.Nanosecond()%1000 != 0 {
		return fmt.Errorf("invalid source marker marked_at")
	}
	return nil
}

func (r Receipt) MarshalJSON() ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(wireReceipt{
		SchemaVersion:    r.SchemaVersion,
		SystemIdentifier: r.SystemIdentifier,
		Database:         r.Database,
		Token:            r.Token,
		MarkedAt:         r.MarkedAt.Format(TimeLayout),
	})
}

func (r *Receipt) UnmarshalJSON(data []byte) error {
	parsed, err := Parse(data)
	if err != nil {
		return err
	}
	*r = parsed
	return nil
}
