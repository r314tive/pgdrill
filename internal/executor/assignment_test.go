package executor

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
)

func TestAssignmentRecordValidate(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	valid := admitted.Assignment
	if err := valid.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	nonUTC := time.FixedZone("test", 60)
	tests := []struct {
		name   string
		mutate func(*AssignmentRecord)
	}{
		{name: "snapshot", mutate: func(record *AssignmentRecord) { record.Snapshot = attemptdispatch.AssignmentSnapshot{} }},
		{name: "assignment digest", mutate: func(record *AssignmentRecord) { record.AssignmentDigest = "sha256:" + strings.Repeat("0", 64) }},
		{name: "claim", mutate: func(record *AssignmentRecord) { record.ClaimID = "claim-000000000000000000000000" }},
		{name: "attempt", mutate: func(record *AssignmentRecord) { record.AttemptID = "attempt-000000000000000000000000" }},
		{name: "run", mutate: func(record *AssignmentRecord) { record.RunID += "-other" }},
		{name: "spec", mutate: func(record *AssignmentRecord) { record.SpecDigest = "sha256:" + strings.Repeat("0", 64) }},
		{name: "scope", mutate: func(record *AssignmentRecord) { record.MutationScope += "-other" }},
		{name: "lease", mutate: func(record *AssignmentRecord) { record.LeaseID = strings.Repeat("0", 64) }},
		{name: "holder", mutate: func(record *AssignmentRecord) { record.HolderID = "executor-2" }},
		{name: "lease generation", mutate: func(record *AssignmentRecord) { record.LeaseGeneration++ }},
		{name: "fencing token", mutate: func(record *AssignmentRecord) { record.FencingToken++ }},
		{name: "issued at", mutate: func(record *AssignmentRecord) { record.IssuedAt = record.IssuedAt.Add(time.Second) }},
		{name: "initial deadline", mutate: func(record *AssignmentRecord) { record.InitialExpiresAt = record.InitialExpiresAt.Add(time.Second) }},
		{name: "known deadline", mutate: func(record *AssignmentRecord) { record.KnownExpiresAt = record.InitialExpiresAt.Add(-time.Nanosecond) }},
		{name: "zero admission", mutate: func(record *AssignmentRecord) { record.AdmittedAt = time.Time{} }},
		{name: "non utc admission", mutate: func(record *AssignmentRecord) { record.AdmittedAt = record.AdmittedAt.In(nonUTC) }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			record := valid
			test.mutate(&record)
			if err := record.Validate(); err == nil {
				t.Fatal("Validate() succeeded")
			}
		})
	}
}
