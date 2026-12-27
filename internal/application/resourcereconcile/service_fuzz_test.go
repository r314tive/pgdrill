package resourcereconcile

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/model"
)

func FuzzObservationValidation(f *testing.F) {
	identity := model.AttemptIdentity{
		RunID:      "plan-aaaaaaaaaaaaaaaaaaaaaaaa",
		AttemptID:  "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		SpecDigest: digest("1"),
	}
	ownershipID, err := identity.OwnershipID()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(
		identity.AttemptID,
		identity.RunID,
		identity.SpecDigest,
		ownershipID,
		"target:sha256:"+strings.Repeat("a", 64),
		"pool-a/target-a",
		string(model.RestoreTargetLocal),
		string(DispositionAbsent),
		0,
		digest("2"),
		digest("3"),
		true,
	)
	f.Add("", "", "", "", "", "", "", "invalid", -1, "", "", false)
	f.Fuzz(func(
		t *testing.T,
		attemptID string,
		runID string,
		specDigest string,
		observedOwnershipID string,
		mutationScope string,
		targetID string,
		targetType string,
		disposition string,
		resourceCount int,
		inventoryDigest string,
		evidenceDigest string,
		coverageComplete bool,
	) {
		createdAt := time.Date(2026, 8, 27, 10, 0, 0, 0, time.UTC)
		gate := controllerstore.ReconciliationGate{
			Generation:   1,
			RestoreID:    "1111111111111111",
			DatabaseID:   "11111111111111111111111111111111",
			SourceSHA256: digest("4"),
			CreatedAt:    createdAt,
		}
		owner := Owner{
			AttemptID: identity.AttemptID, RunID: identity.RunID, SpecDigest: identity.SpecDigest,
			OwnershipID: ownershipID, MutationScope: "target:sha256:" + strings.Repeat("a", 64),
			TargetID: "pool-a/target-a", TargetType: model.RestoreTargetLocal,
		}
		snapshot := ObservationSnapshot{
			DatabaseID:       gate.DatabaseID,
			GateGeneration:   gate.Generation,
			RestoreID:        gate.RestoreID,
			SubjectDigest:    digest("5"),
			ObserverID:       "observer-1",
			ObservedAt:       createdAt.Add(time.Second),
			CoverageComplete: coverageComplete,
			CoverageDigest:   digest("6"),
			Observations: []Observation{{
				AttemptID: attemptID, RunID: runID, SpecDigest: specDigest,
				OwnershipID: observedOwnershipID, MutationScope: mutationScope,
				TargetID: targetID, TargetType: model.RestoreTargetType(targetType),
				Disposition: Disposition(disposition), ResourceCount: resourceCount,
				InventoryDigest: inventoryDigest, EvidenceDigest: evidenceDigest,
			}},
		}
		firstObservations, firstFindings, firstErr := validateObservation(
			gate, snapshot.SubjectDigest, []Owner{owner}, snapshot, createdAt.Add(time.Minute),
		)
		secondObservations, secondFindings, secondErr := validateObservation(
			gate, snapshot.SubjectDigest, []Owner{owner}, snapshot, createdAt.Add(time.Minute),
		)
		if (firstErr == nil) != (secondErr == nil) ||
			(firstErr != nil && firstErr.Error() != secondErr.Error()) ||
			!reflect.DeepEqual(firstObservations, secondObservations) ||
			!reflect.DeepEqual(firstFindings, secondFindings) {
			t.Fatal("owned resource observation validation is not deterministic")
		}
	})
}
