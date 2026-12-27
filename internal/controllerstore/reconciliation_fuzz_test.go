package controllerstore

import (
	"testing"
	"time"
)

func FuzzReconciliationGateValidation(f *testing.F) {
	f.Add(
		int64(1),
		"1111111111111111",
		"11111111111111111111111111111111",
		digestOf("1"),
		uint8(0),
	)
	f.Add(int64(0), "", "", "", uint8(7))
	f.Fuzz(func(
		t *testing.T,
		generation int64,
		restoreID string,
		databaseID string,
		sourceDigest string,
		completedMask uint8,
	) {
		createdAt := time.Date(2026, 8, 27, 9, 0, 0, 0, time.UTC)
		gate := ReconciliationGate{
			Generation:   generation,
			RestoreID:    restoreID,
			DatabaseID:   databaseID,
			SourceSHA256: sourceDigest,
			CreatedAt:    createdAt,
			Requirements: make([]ReconciliationRequirementState, 0, len(reconciliationRequirements)),
		}
		for index, requirement := range reconciliationRequirements {
			state := ReconciliationRequirementState{Requirement: requirement}
			if completedMask&(1<<index) != 0 {
				completedAt := createdAt.Add(time.Duration(index+1) * time.Second)
				state.SubjectDigest = digestOf("2")
				state.EvidenceDigest = digestOf("3")
				state.ActorID = "operator-1"
				state.Reason = "restore reconciliation verified"
				state.CompletedAt = &completedAt
			}
			gate.Requirements = append(gate.Requirements, state)
		}
		if completedMask&7 == 7 {
			completedAt := createdAt.Add(3 * time.Second)
			gate.CompletedAt = &completedAt
		}

		first := validateReconciliationGate(gate)
		second := validateReconciliationGate(gate)
		if (first == nil) != (second == nil) {
			t.Fatal("reconciliation gate validation is not deterministic")
		}
		if first != nil && first.Error() != second.Error() {
			t.Fatal("reconciliation gate validation returned different errors")
		}
	})
}
