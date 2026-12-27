package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/history"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/policy"
)

func TestReportInterpretationKeepsStatusPolicyAndCleanupDistinct(t *testing.T) {
	for _, status := range []model.DrillStatus{model.DrillStatusPassed, model.DrillStatusFailed, model.DrillStatusAborted, model.DrillStatusUnknown} {
		for _, cleanupStatus := range []model.PolicyVerdictStatus{model.PolicyVerdictPassed, model.PolicyVerdictFailed, model.PolicyVerdictUnknown, model.PolicyVerdictNotConfigured} {
			t.Run(string(status)+"/"+string(cleanupStatus), func(t *testing.T) {
				result := model.DrillResult{Status: status, SchemaVersion: model.CurrentReportSchemaVersion,
					PolicyEvaluation: &model.RecoveryPolicyEvaluation{Verdicts: []model.PolicyVerdict{
						{Assertion: model.PolicyAssertionRTO, Status: model.PolicyVerdictNotConfigured},
						{Assertion: model.PolicyAssertionRPO, Status: model.PolicyVerdictUnknown},
						{Assertion: model.PolicyAssertionCleanup, Status: cleanupStatus, Basis: model.PolicyBasisCleanupCheckpoint},
					}},
				}
				before, err := json.Marshal(result)
				if err != nil {
					t.Fatal(err)
				}
				rows := reportInterpretationRows(result)
				values := map[string]string{}
				for _, row := range rows {
					values[row[0]] = row[1]
				}
				wantNotSet := "rto"
				if cleanupStatus == model.PolicyVerdictNotConfigured {
					wantNotSet += ", cleanup"
				}
				if values["Not set"] != wantNotSet || !strings.HasPrefix(values["Cleanup"], string(cleanupStatus)+" (") {
					t.Fatalf("changed policy meaning: %v", rows)
				}
				if !strings.Contains(values["Cleanup"], "not proof all data was deleted") || !strings.Contains(values["Scope"], "not proof for every backup") {
					t.Fatalf("missing claim boundary: %v", rows)
				}
				wantMeaning := map[model.DrillStatus]string{
					model.DrillStatusPassed: "Recorded attempt passed.", model.DrillStatusFailed: "Recorded attempt failed.",
					model.DrillStatusAborted: "Recorded attempt was interrupted.", model.DrillStatusUnknown: "No accepted terminal outcome.",
				}[status]
				if !strings.HasPrefix(values["Meaning"], wantMeaning) || values["Read mode"] != "" {
					t.Fatalf("unexpected meaning: %v", rows)
				}
				after, err := json.Marshal(result)
				if err != nil || !bytes.Equal(before, after) {
					t.Fatal("presentation changed recorded result")
				}
			})
		}
	}
}

func TestReportInterpretationDoesNotInventMissingPolicyOrHistoricalProof(t *testing.T) {
	for _, schema := range []string{
		model.CurrentReportSchemaVersion, model.PreviousReportSchemaVersion, model.ReportSchemaV2,
		model.PriorReportSchemaVersion, model.LegacyReportSchemaVersion,
	} {
		rows := reportInterpretationRows(model.DrillResult{SchemaVersion: schema, Status: model.DrillStatusPassed})
		if !reflect.DeepEqual(rows[len(rows)-2:], [][2]string{{"Not set", "not recorded"}, {"Cleanup", "not recorded"}}) {
			t.Fatalf("missing policy was interpreted as success: %v", rows)
		}
		var historical bool
		for _, row := range rows {
			historical = historical || row[0] == "Read mode"
		}
		if historical != (schema != model.CurrentReportSchemaVersion) {
			t.Fatalf("wrong historical mode for %s", schema)
		}
	}
	rows := reportInterpretationRows(model.DrillResult{PolicyEvaluation: &model.RecoveryPolicyEvaluation{Verdicts: []model.PolicyVerdict{
		{Assertion: model.PolicyAssertionCleanup, Status: model.PolicyVerdictPassed, Basis: model.PolicyBasisNoOwnedTarget},
	}}})
	if rows[len(rows)-2][1] != "none recorded" || !strings.Contains(rows[len(rows)-1][1], "no_owned_target") {
		t.Fatalf("no-owned-target cleanup lost its basis: %v", rows)
	}
}

func TestReportShowTextExplainsLegacyResultWithoutChangingJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.json")
	payload := `{"schema_version":"pgdrill.report/v1alpha1","id":"legacy-failed","target":{"type":"local"},"recovery_target":{"type":"latest"},"started_at":"2026-07-20T11:59:00Z","finished_at":"2026-07-20T12:00:00Z","status":"failed","failure":{"stage":"backup_selection","message":"no backup"}}`
	writeFile(t, path, payload)
	var output, stderr bytes.Buffer
	if code := run([]string{"report", "show", path}, &output, &stderr); code != 0 {
		t.Fatalf("code=%d stderr=%s", code, &stderr)
	}
	for _, want := range []string{"Recorded attempt failed", "Historical schema; not upgraded", "not recorded"} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("missing %q: %s", want, &output)
		}
	}
	output.Reset()
	if code := run([]string{"report", "show", "-format", "json", path}, &output, &stderr); code != 0 {
		t.Fatalf("code=%d stderr=%s", code, &stderr)
	}
	var before, after model.DrillResult
	if err := json.Unmarshal([]byte(payload), &before); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(output.Bytes(), &after); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("JSON changed: %s", &output)
	}
}

func TestHistoryTextPreservesEachAttemptsRecoveryAndPolicyEvidence(t *testing.T) {
	started := mustTime(t, "2026-09-09T10:00:00Z")
	proofAt := started.Add(2 * time.Minute)
	policyConfig := model.RecoveryPolicy{MaximumRTO: "5m", MaximumRPO: "15m"}
	record := history.RunRecord{RunID: "recurring-run"}
	for index, age := range []time.Duration{2 * time.Hour, 5 * time.Minute} {
		backupFinished := started.Add(-age)
		backupID := []string{"pgbackrest:older-backup", "pgbackrest:newer-backup"}[index]
		result := model.DrillResult{
			ID: record.RunID, AttemptID: []string{"first", "second"}[index],
			SchemaVersion: model.ReportSchemaV4, PGDrillVersion: cliTestPGDrillBuildIdentity,
			Provider:       model.ProviderPGBackRest,
			Backup:         model.Backup{ID: backupID, FinishedAt: &backupFinished},
			Target:         model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: "/restore/cluster-a"},
			RecoveryTarget: model.RecoveryTarget{Type: model.RecoveryTargetLatest},
			StartedAt:      started, FinishedAt: proofAt.Add(time.Minute),
			Status: []model.DrillStatus{model.DrillStatusFailed, model.DrillStatusPassed}[index],
		}
		evaluation, err := policy.EvaluateHistorical(policyConfig, result.RecoveryTarget, policy.Facts{
			StartedAt: started, EvaluatedAt: result.FinishedAt, RecoveryProvenAt: proofAt, Backup: result.Backup,
		})
		if err != nil {
			t.Fatal(err)
		}
		result.PolicyEvaluation = &evaluation
		record.Attempts = append(record.Attempts, history.AttemptRecord{AttemptID: result.AttemptID, Report: &result})
	}
	record.Attempts = append(record.Attempts, history.AttemptRecord{AttemptID: "unfinished"})
	before, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := writeHistoryShowText(&output, "history", record); err != nil {
		t.Fatal(err)
	}
	attempts := strings.Split(output.String(), "\nAttempt:")
	if len(attempts) != 4 {
		t.Fatalf("attempt sections: %s", &output)
	}
	for index, attempt := range record.Attempts[:2] {
		text := attempts[index+1]
		for _, field := range []string{
			"pgdrill:", cliTestPGDrillBuildIdentity, "Provider:", "pgbackrest",
			"Backup:", attempt.Report.Backup.ID, "Target:", "local /restore/cluster-a",
			"Recovery:", "latest", "Proof at:", "2026-09-09T10:02:00Z",
		} {
			if !strings.Contains(text, field) {
				t.Fatalf("attempt %s missing %q: %s", attempt.AttemptID, field, text)
			}
		}
		other := record.Attempts[1-index].Report.Backup.ID
		if strings.Contains(text, other) {
			t.Fatalf("attempt %s contains another attempt's backup: %s", attempt.AttemptID, text)
		}
		var reportText bytes.Buffer
		if err := writeReportShowText(&reportText, *attempt.Report); err != nil {
			t.Fatal(err)
		}
		for _, assertion := range append([]string{"POLICY"}, "rto", "rpo", "backup_age", "recovery_target", "cleanup") {
			historyRow, reportRow := policyTextRow(text, assertion), policyTextRow(reportText.String(), assertion)
			if historyRow == "" || historyRow != reportRow {
				t.Fatalf("%s policy differs: history=%q report=%q", assertion, historyRow, reportRow)
			}
		}
	}
	for _, text := range attempts[1:3] {
		if !strings.Contains(text, "Historical RPO estimate") {
			t.Fatal("missing historical RPO warning")
		}
	}
	if got := policyTextRow(attempts[1], "rpo"); !strings.HasPrefix(got, "rpo true unknown 15m0s 2h0m0s backup_finish_lower_bound") {
		t.Fatalf("older bound was promoted or lost: %s", got)
	}
	if got := policyTextRow(attempts[2], "rpo"); !strings.HasPrefix(got, "rpo true passed 15m0s 5m0s backup_finish_lower_bound") {
		t.Fatalf("newer bound was changed: %s", got)
	}
	if strings.Contains(attempts[3], "Backup:") || strings.Contains(attempts[3], "Proof at:") || strings.Contains(attempts[3], "POLICY") {
		t.Fatalf("unfinished attempt inherited report evidence: %s", attempts[3])
	}
	after, err := json.Marshal(record)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("history presentation changed recorded results")
	}
}

func policyTextRow(text, assertion string) string {
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == assertion {
			return strings.Join(fields, " ")
		}
	}
	return ""
}

func TestHistoryDoesNotAcceptAFinishedEventWithoutAReport(t *testing.T) {
	record := history.RunRecord{RunID: "reportless-run", Attempts: []history.AttemptRecord{{
		AttemptID: "attempt-1",
		Events:    []model.RunEvent{{Type: model.RunEventFinished, Status: model.DrillStatusPassed}},
	}}}
	var output bytes.Buffer
	if err := writeHistoryShowText(&output, "history", record); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "No terminal report retained") || strings.Contains(output.String(), "Recorded attempt passed") {
		t.Fatalf("terminal event substituted for a validated report: %s", &output)
	}
}

func TestPolicyTextPropagatesOutputFailureAndMissingData(t *testing.T) {
	if err := writePolicyVerdictsText(failingOutputWriter{}, nil); err != nil {
		t.Fatal("missing evaluation must not produce output")
	}
	evaluation := &model.RecoveryPolicyEvaluation{Verdicts: []model.PolicyVerdict{
		{Assertion: model.PolicyAssertionRTO, Status: model.PolicyVerdictUnknown, Basis: model.PolicyBasisMissingRecoveryProof, Required: true},
	}}
	for _, remaining := range []int{0, 1} {
		if err := writePolicyVerdictsText(&doctorFailAfterWriter{remaining: remaining}, evaluation); err == nil {
			t.Fatal("policy table ignored an output failure")
		}
	}
	var output bytes.Buffer
	if err := writePolicyVerdictsText(&output, evaluation); err != nil {
		t.Fatal(err)
	}
	if got := policyTextRow(output.String(), "rto"); got != "rto true unknown - - missing_recovery_proof -" {
		t.Fatalf("missing duration was interpreted as zero or success: %s", got)
	}
}

func TestRecoveryTextKeepsExplicitTimelineAndInclusivity(t *testing.T) {
	yes, no := true, false
	for _, test := range []struct {
		target model.RecoveryTarget
		want   string
	}{
		{model.RecoveryTarget{}, "-"},
		{model.RecoveryTarget{Type: model.RecoveryTargetLatest}, "latest"},
		{model.RecoveryTarget{Type: model.RecoveryTargetLatest, Timeline: "7"}, "latest (timeline=7)"},
		{model.RecoveryTarget{Type: model.RecoveryTargetTimestamp, Value: "2026-09-09T10:00:00Z"}, "timestamp 2026-09-09T10:00:00Z"},
		{model.RecoveryTarget{Type: model.RecoveryTargetTimestamp, Value: "2026-09-09T10:00:00Z", Timeline: "latest", Inclusive: &yes}, "timestamp 2026-09-09T10:00:00Z (timeline=latest, inclusive=true)"},
		{model.RecoveryTarget{Type: model.RecoveryTargetLSN, Value: "0/1234", Inclusive: &no}, "lsn 0/1234 (inclusive=false)"},
		{model.RecoveryTarget{Type: model.RecoveryTargetXID, Value: "123", Timeline: "current", Inclusive: &yes}, "xid 123 (timeline=current, inclusive=true)"},
		{model.RecoveryTarget{Type: model.RecoveryTargetRestorePoint, Value: "release-check", Timeline: "7"}, "restore_point release-check (timeline=7)"},
	} {
		t.Run(test.want, func(t *testing.T) {
			before, err := json.Marshal(test.target)
			if err != nil {
				t.Fatal(err)
			}
			result := model.DrillResult{RecoveryTarget: test.target}
			for _, render := range []func(*bytes.Buffer) error{
				func(w *bytes.Buffer) error { return writeReportShowText(w, result) },
				func(w *bytes.Buffer) error {
					return writeHistoryShowText(w, "history", history.RunRecord{Attempts: []history.AttemptRecord{{Report: &result}}})
				},
			} {
				var output bytes.Buffer
				if err := render(&output); err != nil {
					t.Fatal(err)
				}
				line := policyTextRow(strings.ReplaceAll(output.String(), "Recovery:", "Recovery"), "Recovery")
				if line != "Recovery "+test.want {
					t.Fatalf("recovery request changed: %q, want %q", line, test.want)
				}
			}
			after, err := json.Marshal(test.target)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("recovery presentation changed the request")
			}
		})
	}
}

func TestTimestampInterpretationSeparatesStateFromCause(t *testing.T) {
	r := model.DrillResult{Status: model.DrillStatusPassed, RecoveryTarget: model.RecoveryTarget{Type: model.RecoveryTargetTimestamp},
		Checks: []model.Check{{Probe: model.ProbeSQL, Status: model.CheckStatusPassed, Attributes: map[string]string{"assertion": "boolean_true"}}}}
	detail := func() string {
		var rows []string
		for _, row := range reportInterpretationRows(r) {
			rows = append(rows, row[1])
		}
		return strings.Join(rows, "\n")
	}
	if got := detail(); !strings.Contains(got, "No startup stop reason") || !strings.Contains(got, "Legacy assertion") {
		t.Fatal(got)
	}
	r.Evidence = []model.EvidenceRecord{{Source: "postgres-recovery", Attributes: map[string]string{"pitr_stop_format": "local-timestamp/v1"}}}
	r.Checks[0].Attributes["assertion_format"] = "bool-v1"
	if got := detail(); !strings.Contains(got, "confirmed by local startup events") || strings.Contains(got, "Legacy assertion") {
		t.Fatal(got)
	}
}

func TestHistoricalSubmicrosecondBoundaryIsUnproven(t *testing.T) {
	rows := reportInterpretationRows(model.DrillResult{
		SchemaVersion: model.ReportSchemaV4, Status: model.DrillStatusPassed,
		RecoveryTarget: model.RecoveryTarget{Type: model.RecoveryTargetTimestamp, Value: "2026-07-20T11:58:00.1234564Z"},
	})
	for _, row := range rows {
		if row[0] == "PITR proof" && strings.Contains(row[1], "boundary unproven") {
			return
		}
	}
	t.Fatalf("missing precision warning: %v", rows)
}
