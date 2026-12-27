package executionreconcile

import (
	"reflect"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/controllerstore"
)

func FuzzObservationValidation(f *testing.F) {
	f.Add(
		"attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		"claim-aaaaaaaaaaaaaaaaaaaaaaaa",
		string(DispositionStopped),
		"executor-1",
		"target:a",
		stringsOf("a", 64),
		digest("e"),
		int64(1),
		int64(1),
		true,
	)
	f.Add("", "", "invalid", "", "", "", "", int64(-1), int64(-1), false)
	f.Fuzz(func(
		t *testing.T,
		attemptID string,
		claimID string,
		disposition string,
		holderID string,
		mutationScope string,
		leaseID string,
		evidenceDigest string,
		leaseGeneration int64,
		fencingToken int64,
		coverageComplete bool,
	) {
		createdAt := time.Date(2026, 8, 27, 10, 0, 0, 0, time.UTC)
		gate := controllerstore.ReconciliationGate{
			Generation:   1,
			RestoreID:    "1111111111111111",
			DatabaseID:   "11111111111111111111111111111111",
			SourceSHA256: digest("1"),
			CreatedAt:    createdAt,
		}
		subject := controllerstore.ExecutionStateSnapshot{Digest: digest("2")}
		snapshot := ObservationSnapshot{
			DatabaseID:       gate.DatabaseID,
			GateGeneration:   gate.Generation,
			RestoreID:        gate.RestoreID,
			SubjectDigest:    subject.Digest,
			ObserverID:       "observer-1",
			ObservedAt:       createdAt.Add(time.Second),
			CoverageComplete: coverageComplete,
			CoverageDigest:   digest("3"),
			Observations: []Observation{{
				AttemptID:       attemptID,
				ClaimID:         claimID,
				LeaseID:         leaseID,
				LeaseGeneration: leaseGeneration,
				FencingToken:    fencingToken,
				HolderID:        holderID,
				MutationScope:   mutationScope,
				Disposition:     Disposition(disposition),
				EvidenceDigest:  evidenceDigest,
			}},
		}
		firstObservations, firstFindings, firstErr := validateObservation(
			gate,
			subject,
			snapshot,
			createdAt.Add(time.Minute),
		)
		secondObservations, secondFindings, secondErr := validateObservation(
			gate,
			subject,
			snapshot,
			createdAt.Add(time.Minute),
		)
		if (firstErr == nil) != (secondErr == nil) ||
			(firstErr != nil && firstErr.Error() != secondErr.Error()) ||
			!reflect.DeepEqual(firstObservations, secondObservations) ||
			!reflect.DeepEqual(firstFindings, secondFindings) {
			t.Fatal("observation validation is not deterministic")
		}
	})
}

func stringsOf(value string, count int) string {
	result := ""
	for range count {
		result += value
	}
	return result
}
