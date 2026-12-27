package model

import (
	"strings"
	"testing"
)

func TestExecutionRejectsInvalidEdges(t *testing.T) {
	id := AttemptIdentity{RunID: "run", AttemptID: "one", SpecDigest: "sha256:" + strings.Repeat("a", 64)}
	state := func(phase ExecutionPhase, stage DrillStage, failed bool, status DrillStatus) Execution {
		var proof Publication
		if status != "" {
			proof = Publication{ReportSizeBytes: 1, ReportDigest: id.SpecDigest}
		}
		return Execution{Publication: proof, Schema: ExecutionSchema, Mode: DrillModeNative, Identity: id, Phase: phase, Stage: stage, Failed: failed, Status: status}
	}
	claimed := state(ExecutionClaimed, "", false, "")
	active := state(ExecutionRunning, DrillStageRequestValidation, false, "")
	completed := state(ExecutionCompleted, DrillStageRequestValidation, false, "")
	failed := state(ExecutionCompleted, DrillStageTargetPreparation, true, "")
	cleanup := state(ExecutionRunning, DrillStageTargetCleanup, true, "")
	publishing := state(ExecutionPublishing, DrillStagePolicyEvaluation, false, "")
	decided := state(ExecutionDecided, DrillStagePolicyEvaluation, false, DrillStatusPassed)
	reported := state(ExecutionReported, DrillStagePolicyEvaluation, false, DrillStatusPassed)
	finished := state(ExecutionFinished, DrillStagePolicyEvaluation, false, DrillStatusPassed)
	for _, tc := range []struct {
		name       string
		prev, next Execution
		ok         bool
	}{
		{"reserve", Execution{}, claimed, true},
		{"start", claimed, active, true},
		{"skip validation", claimed, state(ExecutionRunning, DrillStageBackupDiscovery, false, ""), false},
		{"managed stage on native", completed, state(ExecutionRunning, DrillStageTargetDiscovery, false, ""), false},
		{"skip native preflight", completed, state(ExecutionRunning, DrillStageBackupDiscovery, false, ""), false},
		{"overlap", active, active, false},
		{"repeat", completed, active, false},
		{"skip policy", completed, publishing, false},
		{"sticky failure", failed, state(ExecutionRunning, DrillStageTargetCleanup, false, ""), false},
		{"cleanup after failure", failed, cleanup, true},
		{"continue after failure", failed, state(ExecutionRunning, DrillStageRestoreExecution, true, ""), false},
		{"decide", publishing, decided, true}, {"deliver", decided, reported, true}, {"skip decision", publishing, reported, false},
		{"skip report", publishing, finished, false},
		{"rewrite verdict", reported, state(ExecutionFinished, DrillStagePolicyEvaluation, true, DrillStatusFailed), false},
		{"finish", reported, finished, true},
		{"restart", finished, claimed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.next.ValidateAfter(tc.prev); (err == nil) != tc.ok {
				t.Fatalf("allowed=%t, err=%v", tc.ok, err)
			}
		})
	}
}

func TestExecutionLegacyReadOnlyAndImmutablePublication(t *testing.T) {
	id := AttemptIdentity{RunID: "run", AttemptID: "one", SpecDigest: "sha256:" + strings.Repeat("a", 64)}
	legacy := Execution{Schema: legacyExecutionSchema, Mode: DrillModeNative, Identity: id, Phase: ExecutionReported, Status: DrillStatusPassed, Stage: DrillStagePolicyEvaluation}
	if err := legacy.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.TerminalEvent(); err == nil {
		t.Fatal("invented v1 terminal intent")
	}
	next := legacy
	next.Phase = ExecutionFinished
	if err := next.ValidateAfter(legacy); err == nil {
		t.Fatal("advanced v1 cursor")
	}
	current := legacy
	current.Schema = ExecutionSchema
	current.Publication = Publication{ReportSizeBytes: 1, ReportDigest: id.SpecDigest, PrefixDigest: id.SpecDigest, TerminalSequence: 3, TerminalTime: "2026-01-01T00:00:00Z"}
	next = current
	next.Phase = ExecutionFinished
	if err := next.ValidateAfter(current); err != nil {
		t.Fatal(err)
	}
	next.TerminalMessage = "rewritten"
	if err := next.ValidateAfter(current); err == nil {
		t.Fatal("changed terminal intent")
	}
}
