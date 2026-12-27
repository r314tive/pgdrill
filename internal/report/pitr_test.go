package report

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/evidence/pitr"
	"github.com/r314tive/pgdrill/internal/evidence/sqlproof"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/recoveryproof"
	"github.com/r314tive/pgdrill/internal/runspec"
)

// Start from an actual unmarked v3 report. Both formats must remain readable,
// but none of the links in a marked proof may disappear independently.
func TestTimestampProofRoundTrip(t *testing.T) {
	r, err := ReadJSONFile("../../examples/pitr-report.json")
	if err != nil {
		t.Fatal(err)
	}
	var launch, observation map[string]string
	var key string
	for _, op := range r.Operations {
		if op.Operation.Kind == model.OperationPostgresStart {
			key = op.Operation.Key
		}
	}
	for _, e := range r.Evidence {
		if e.Attributes[model.ProofRoleAttribute] == model.ProofRolePostgresStart {
			launch = e.Attributes
		}
		if e.Source == recoveryproof.EvidenceSource {
			observation = e.Attributes
		}
	}
	if key == "" || launch == nil || observation == nil {
		t.Fatal("missing fixture data")
	}
	target, err := r.RecoveryTarget.Timestamp()
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "pgdrill[110:startup] LOG:  "
	stamp := target.UTC().Add(time.Second).Format("2006-01-02 15:04:05.999999-07")
	events := prefix + "recovery stopping before commit of transaction 740, time " + stamp + "\n" + prefix + "pausing at the end of recovery"
	launch[pitr.FormatKey], observation[pitr.FormatKey] = pitr.Format, pitr.Format
	launch[pitr.StartKey], observation[pitr.StartKey] = key, key
	observation[pitr.EventKey] = events
	// A marked launch cannot accept a legacy SQL assertion.
	rejectPITR(t, r)
	for _, c := range r.Checks {
		if c.Probe == model.ProbeSQL {
			c.Attributes[sqlproof.FormatAttribute] = sqlproof.BoolV1
		}
	}
	for _, e := range r.Evidence {
		if e.Source != string(model.ProbeSQL) {
			continue
		}
		e.Attributes[sqlproof.FormatAttribute] = sqlproof.BoolV1
		e.Attributes[sqlproof.TimestampStartKey] = key
		e.Command.StdoutBytes = int64(len(sqlproof.BoolV1Result))
		rejectPITR(t, r)
		args := e.Command.Args
		args[len(args)-1] = "SELECT pg_catalog.pg_typeof(q.value)::pg_catalog.oid, q.* FROM (\n" + args[len(args)-1] + "\n) AS q(value)" + sqlproof.PauseGuard + " LIMIT 2"
	}
	var buf bytes.Buffer
	if err := WriteCompatibleJSON(&buf, r); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadJSON(&buf); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		attrs        map[string]string
		field, value string
	}{
		{"missing start format", launch, pitr.FormatKey, ""},
		{"missing event", observation, pitr.EventKey, ""},
		{"manual pause", observation, pitr.EventKey, prefix + "recovery has paused"},
		{"unknown format", observation, pitr.FormatKey, "v99"},
		{"missing observation format", observation, pitr.FormatKey, ""},
		{"unrelated operation", observation, pitr.StartKey, "sha256:" + strings.Repeat("b", 64)},
		{"broken launch", launch, pitr.StartKey, "bad"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := tc.attrs[tc.field]
			defer func() { tc.attrs[tc.field] = old }()
			if tc.value == "" {
				delete(tc.attrs, tc.field)
			} else {
				tc.attrs[tc.field] = tc.value
			}
			rejectPITR(t, r)
		})
	}
	launch[pitr.StartKey], observation[pitr.StartKey] = "sha256:"+strings.Repeat("b", 64), "sha256:"+strings.Repeat("b", 64)
	rejectPITR(t, r)
}

func rejectPITR(t *testing.T, r model.DrillResult) {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadJSON(bytes.NewReader(b)); err == nil {
		t.Fatal("inconsistent timestamp proof accepted")
	}
}

func TestNativeProbeCannotPrecedeRecoveryObservation(t *testing.T) {
	r, err := ReadJSONFile("../../examples/pitr-report.json")
	if err != nil {
		t.Fatal(err)
	}
	var observation *model.CommandEvidence
	for _, e := range r.Evidence {
		if e.Source == recoveryproof.EvidenceSource {
			observation = e.Command
		}
	}
	if observation == nil {
		t.Fatal("missing recovery observation")
	}
	for i := range r.Evidence {
		e := &r.Evidence[i]
		if e.Source != string(model.ProbeSQL) {
			continue
		}
		duration := e.Command.FinishedAt.Sub(e.Command.StartedAt)
		e.Command.StartedAt = observation.StartedAt
		e.Command.FinishedAt = e.Command.StartedAt.Add(duration)
		e.CollectedAt = e.Command.FinishedAt
		if err := ValidateReaderContract(r); err == nil || !strings.Contains(err.Error(), "before recovery observation") {
			t.Fatalf("expected ordering error: %v", err)
		}
		rejectPITR(t, r)
		return
	}
	t.Fatal("missing SQL probe")
}

func TestV5RequiresTimestampStopAndMicrosecondPrecision(t *testing.T) {
	r := validTestResult()
	r.RecoveryTarget = model.RecoveryTarget{Type: model.RecoveryTargetTimestamp, Value: "2026-07-20T11:58:00.123456Z"}
	r = attachTestSpec(r)
	finish := r.StartedAt.Add(-2 * time.Minute)
	r.Backup.FinishedAt = &finish
	list := bindingEvidence(t, r, model.ProofRoleBackupDiscovery).Command
	list.Stdout = strings.Replace(list.Stdout, "{", `{"finish_time":"2026-07-20T11:57:00Z",`, 1)
	list.StdoutBytes = int64(len(list.Stdout))
	r.SchemaVersion = model.ReportSchemaV4
	if err := ValidateReaderContract(r); err != nil {
		t.Fatalf("unmarked v4 timestamp: %v", err)
	}
	r.SchemaVersion = model.CurrentReportSchemaVersion
	rejectWALGReport(t, r, "startup stop evidence")
	failed := r
	failed.Status = model.DrillStatusFailed
	failed.Failure = &model.DrillFailure{Stage: model.DrillStagePolicyEvaluation, Message: "policy failed"}
	rejectWALGReport(t, failed, "startup stop evidence")
	var key string
	for _, op := range r.Operations {
		if op.Operation.Kind == model.OperationPostgresStart {
			key = op.Operation.Key
		}
	}
	obs := bindingEvidence(t, r, recoveryproof.EvidenceSource)
	obs.Attributes[pitr.FormatKey] = pitr.Format
	obs.Attributes[pitr.StartKey] = key
	obs.Attributes[pitr.EventKey] = "pgdrill[110:startup] LOG:  recovery stopping before commit of transaction 740, time 2026-07-20 11:58:01+00\npgdrill[110:startup] LOG:  pausing at the end of recovery"
	rejectWALGReport(t, r, "does not match PostgreSQL launch")
	launch := bindingEvidence(t, r, model.ProofRolePostgresStart)
	launch.Attributes[pitr.FormatKey] = pitr.Format
	launch.Attributes[pitr.StartKey] = key
	if err := ValidateProduced(r); err != nil {
		t.Fatal(err)
	}
	if err := ValidateProduced(failed); err != nil {
		t.Fatal(err)
	}
	// Even a valid pause and matching system cannot replace a required probe.
	for i, check := range failed.Checks {
		if check.Probe == model.ProbeSQL {
			failed.Checks[i].Status = model.CheckStatusFailed
			rejectWALGReport(t, failed, "failed probe")
			failed.Checks[i].Status = check.Status
			break
		}
	}
	original := obs.Command.Stdout
	obs.Command.Stdout = strings.Replace(original, testSystemIdentifier, "7667423550434684972", 1)
	rejectWALGReport(t, failed, "system_identifier")
	obs.Command.Stdout = strings.Replace(original, "123456Z", "123456001Z", 1)
	obs.Command.StdoutBytes = int64(len(obs.Command.Stdout))
	rejectWALGReport(t, r, "configured recovery_target_time")
	r.RecoveryTarget.Value = "2026-07-20T11:58:00.123456001Z"
	rejectWALGReport(t, r, "microsecond")

	// An old writer could retain an unmarked nanosecond target. Rebuild
	// its original spec and operation identities without the v5 precision gate.
	r.SchemaVersion = model.ReportSchemaV4
	r.Spec.RecoveryTarget = r.RecoveryTarget
	spec, err := runspec.NewHistorical(*r.Spec)
	if err != nil {
		t.Fatal(err)
	}
	r.SpecDigest = spec.Digest()
	r.Operations = successfulNativeTestOperations(r)
	for _, attrs := range []map[string]string{obs.Attributes, launch.Attributes} {
		delete(attrs, pitr.FormatKey)
		delete(attrs, pitr.StartKey)
		delete(attrs, pitr.EventKey)
	}
	for _, c := range r.Checks {
		if c.Name == recoveryproof.CheckName {
			c.Attributes[recoveryproof.TargetValueAttribute] = r.RecoveryTarget.Value
		}
	}
	if _, err := IdentifyDecided(r); err != nil {
		t.Fatalf("historical timestamp: %v", err)
	}
	r.SchemaVersion = model.CurrentReportSchemaVersion
	rejectWALGReport(t, r, "microsecond")
}
