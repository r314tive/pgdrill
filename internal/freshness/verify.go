package freshness

import (
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/r314tive/pgdrill/internal/evidence/sqlproof"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/recoveryproof"
	"github.com/r314tive/pgdrill/internal/report"
)

const ProbeName = "source_marker_v1"

// Query uses only validated numeric, UUID and temporal literals. Database
// names are data even if they contain quotes or psql metacharacters.
func (r Receipt) Query() (string, error) {
	if err := r.Validate(); err != nil {
		return "", err
	}
	return sqlproof.MarkerPrefix + fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM ONLY pgdrill.freshness_marker AS m JOIN pg_catalog.pg_class AS c ON c.oid = m.tableoid WHERE c.relkind = 'r' AND c.relpersistence = 'p' AND m.token = '%s'::pg_catalog.uuid AND m.marked_at = '%s'::pg_catalog.timestamptz) AND (SELECT system_identifier::pg_catalog.text FROM pg_catalog.pg_control_system()) = '%s' AND pg_catalog.encode(pg_catalog.convert_to(pg_catalog.current_database()::pg_catalog.text, 'UTF8'), 'hex') = '%x'`, r.Token, r.MarkedAt.UTC().Format(TimeLayout), r.SystemIdentifier, r.Database), nil
}

type Proof struct {
	SchemaVersion string        `json:"schema_version"`
	ReportDigest  string        `json:"report_digest"`
	RunID         string        `json:"run_id"`
	AttemptID     string        `json:"attempt_id"`
	Marker        Receipt       `json:"marker"`
	StartedAt     time.Time     `json:"started_at"`
	Age           time.Duration `json:"marker_age_nanos"`
	ClockSkew     time.Duration `json:"max_clock_skew_nanos"`
	AgeBound      time.Duration `json:"age_upper_bound_nanos"`
	Limit         time.Duration `json:"max_age_nanos"`
	EvidenceID    string        `json:"evidence_id"`
}

// Verify issues a separate positive observation. It never changes the
// terminal outcome or infers the time of any other transaction.
func Verify(r Receipt, limit, skew time.Duration, result model.DrillResult) (Proof, error) {
	query, err := r.Query()
	if err != nil {
		return Proof{}, err
	}
	id, err := report.IdentifyProduced(result)
	if err != nil {
		return Proof{}, err
	}
	return verify(r, limit, skew, result, id.Digest, query)
}

// VerifyFile binds the marker to the exact bytes accepted by the pinned reader.
func VerifyFile(r Receipt, limit, skew time.Duration, path, digest string) (Proof, error) {
	result, err := report.ReadEvidenceFile(path, digest)
	if err != nil {
		return Proof{}, err
	}
	query, err := r.Query()
	if err != nil {
		return Proof{}, err
	}
	return verify(r, limit, skew, result, digest, query)
}

func verify(r Receipt, limit, skew time.Duration, result model.DrillResult, digest, query string) (Proof, error) {
	if result.Status != model.DrillStatusPassed || result.Provider != model.ProviderWALG || result.Target.Type != model.RestoreTargetLocal || result.Spec.Mode != model.DrillModeNative {
		return Proof{}, fmt.Errorf("freshness requires a passed native local WAL-G report")
	}
	if result.Backup.SystemIdentifier != r.SystemIdentifier {
		return Proof{}, fmt.Errorf("source marker belongs to a different PostgreSQL system")
	}
	if err := validateAge(r.MarkedAt, result.StartedAt, limit, skew); err != nil {
		return Proof{}, err
	}
	evidenceID, err := match(result, query)
	if err != nil {
		return Proof{}, err
	}
	age := result.StartedAt.Sub(r.MarkedAt)
	return Proof{
		SchemaVersion: "pgdrill.marker-proof/v1", ReportDigest: digest,
		RunID: result.ID, AttemptID: result.AttemptID, Marker: r,
		StartedAt: result.StartedAt, Age: age, ClockSkew: skew, AgeBound: age + skew,
		Limit: limit, EvidenceID: evidenceID,
	}, nil
}

func validateAge(mark, start time.Time, limit, skew time.Duration) error {
	if limit <= 0 {
		return fmt.Errorf("positive marker age limit required")
	}
	if mark.After(start) {
		return fmt.Errorf("source marker is later than drill start")
	}
	// Compare instants before subtracting. A time.Duration saturates for
	// distant dates and adding the skew to a saturated value would overflow.
	if skew < 0 || skew > limit {
		return fmt.Errorf("clock skew bound must be between zero and maximum age")
	}
	if mark.Before(start.Add(skew - limit)) {
		return fmt.Errorf("source marker exceeds maximum age at drill start")
	}
	return nil
}

func match(result model.DrillResult, query string) (string, error) {
	probes := result.Spec.ProbeProfile.Probes
	if len(probes) == 0 || probes[0].Type != model.ProbeSQL || probes[0].Name != ProbeName {
		return "", fmt.Errorf("source marker must be the first required probe")
	}
	records := make(map[string]model.EvidenceRecord, len(result.Evidence))
	for _, e := range result.Evidence {
		records[e.ID] = e
	}
	var marker model.Check
	var obs recoveryproof.Observation
	var observer *model.CommandEvidence
	for _, c := range result.Checks {
		if c.Name == recoveryproof.CheckName && len(c.EvidenceIDs) == 1 {
			cmd := records[c.EvidenceIDs[0]].Command
			if cmd == nil {
				return "", fmt.Errorf("missing recovery observation")
			}
			observer = cmd
			var err error
			obs, err = recoveryproof.ParseObservation([]byte(cmd.Stdout))
			if err != nil {
				return "", err
			}
		}
		if c.Probe == "" {
			continue
		}
		if marker.Name == "" {
			if c.Name != ProbeName || c.Probe != model.ProbeSQL || c.Status != model.CheckStatusPassed || len(c.EvidenceIDs) != 1 || c.Attributes[sqlproof.FormatAttribute] != sqlproof.BoolV1 {
				return "", fmt.Errorf("missing first typed source marker assertion")
			}
			marker = c
		} else if c.Name == ProbeName {
			return "", fmt.Errorf("ambiguous source marker")
		}
	}
	if marker.Name == "" || obs.DataDirectory == "" {
		return "", fmt.Errorf("missing marker or launch identity")
	}
	e := records[marker.EvidenceIDs[0]]
	// IdentifyProduced already verified the typed assertion and its ownership.
	if e.Command == nil || e.Attributes[model.ProbeNameAttribute] != ProbeName {
		return "", fmt.Errorf("missing marker command")
	}
	if observer == nil || observer.ResolvedPath == "" || e.Command.ResolvedPath != observer.ResolvedPath {
		return "", fmt.Errorf("marker and recovery observation require the same resolved psql")
	}
	port, err := strconv.Atoi(obs.Port)
	if err != nil {
		return "", err
	}
	pg := model.RunningPostgres{DataDirectory: obs.DataDirectory, Port: port, ConnString: "[REDACTED]"}
	if result.RecoveryTarget.Type == model.RecoveryTargetTimestamp {
		pg.TimestampStartKey = e.Attributes[sqlproof.TimestampStartKey]
		if pg.TimestampStartKey == "" {
			return "", fmt.Errorf("missing timestamp guard")
		}
	}
	if !slices.Equal(e.Command.Args, sqlproof.AssertionArgs(query, pg)) {
		return "", fmt.Errorf("marker SQL does not match independent receipt and restored server")
	}
	for _, other := range result.Evidence {
		if other.ID != e.ID && other.Command != nil && other.Attributes[model.ProbeTypeAttribute] != "" && other.Command.StartedAt.Before(e.Command.FinishedAt) {
			return "", fmt.Errorf("another probe preceded or overlapped the marker")
		}
	}
	return e.ID, nil
}
