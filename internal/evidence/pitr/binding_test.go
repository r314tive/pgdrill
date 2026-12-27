package pitr

import (
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/evidence/sqlproof"
	"github.com/r314tive/pgdrill/internal/model"
)

func TestBinding(t *testing.T) {
	const observationID = "replay"
	key := "sha256:" + strings.Repeat("a", 64)
	create := func() model.DrillResult {
		return model.DrillResult{
			Target:         model.TargetSpec{Type: model.RestoreTargetLocal},
			RecoveryTarget: model.RecoveryTarget{Type: model.RecoveryTargetTimestamp},
			Operations:     []model.OperationCheckpoint{{Operation: model.Operation{Kind: model.OperationPostgresStart, Key: key}, State: model.OperationStateSucceeded}},
			Evidence: []model.EvidenceRecord{
				{ID: "start", Attributes: map[string]string{model.ProofRoleAttribute: model.ProofRolePostgresStart, FormatKey: Format, StartKey: key}},
				{ID: observationID, Attributes: map[string]string{FormatKey: Format, StartKey: key, EventKey: "events"}},
				{ID: "predicate", Source: "sql", Attributes: map[string]string{sqlproof.FormatAttribute: sqlproof.BoolV1, sqlproof.TimestampStartKey: key}},
			},
		}
	}
	r := create()
	if err := ValidateBinding(r, observationID); err != nil {
		t.Fatal(err)
	}
	if err := ValidateBinding(model.DrillResult{}, observationID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*model.DrillResult)
	}{
		{"missing launch", func(r *model.DrillResult) { r.Evidence = r.Evidence[1:2] }},
		{"unrelated stop", func(r *model.DrillResult) { r.Evidence[1].ID = "other" }},
		{"mislabeled stop", func(r *model.DrillResult) { r.Evidence[1].Attributes[FormatKey] = "future" }},
		{"duplicate stop", func(r *model.DrillResult) { r.Evidence = append(r.Evidence, r.Evidence[1]) }},
		{"unknown operation", func(r *model.DrillResult) { r.Operations[0].State = model.OperationStateUnknown }},
		{"wrong query binding", func(r *model.DrillResult) { r.Evidence[2].Attributes[sqlproof.TimestampStartKey] = "other" }},
		{"missing query binding", func(r *model.DrillResult) { delete(r.Evidence[2].Attributes, sqlproof.TimestampStartKey) }},
		{"stripped assertion evidence", func(r *model.DrillResult) {
			r.Evidence[2].Attributes = nil
			r.Checks = []model.Check{{Probe: model.ProbeSQL, Status: model.CheckStatusPassed,
				Attributes: map[string]string{sqlproof.AssertionAttribute: sqlproof.BooleanTrue}}}
		}},
		{"stripped stop", func(r *model.DrillResult) { r.Evidence = r.Evidence[2:] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := create()
			tc.change(&r)
			if ValidateBinding(r, observationID) == nil {
				t.Fatal("broken binding accepted")
			}
		})
	}
}
