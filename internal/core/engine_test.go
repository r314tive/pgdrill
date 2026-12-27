package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/checkpoint"
	"github.com/r314tive/pgdrill/internal/evidence/catalog"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/recoveryproof"
	"github.com/r314tive/pgdrill/internal/report"
	"github.com/r314tive/pgdrill/internal/runspec"
)

const coreTestPGDrillBuildIdentity = "pgdrill v0.3.0-test (0123456789abcdef0123456789abcdef01234567, 2026-07-20T12:00:00Z)"

const testWALGSystemIdentifier = "7667423550434684971"

func nativeEngineForTest(engine Engine) Engine {
	if engine.PGDrillVersion == "" {
		engine.PGDrillVersion = coreTestPGDrillBuildIdentity
	}
	if engine.Clock == nil {
		engine.Clock = fixedClock("2025-01-04T00:00:00Z")
	}
	if engine.Preflight == nil {
		engine.Preflight = canonicalNativePreflight{clock: engine.Clock}
	}
	switch source := engine.Source.(type) {
	case *fakeProvider:
		source.evidenceClock = engine.Clock
	case *fakeBackupSource:
		source.evidenceClock = engine.Clock
	}
	switch target := engine.Target.(type) {
	case *fakeTarget:
		target.evidenceClock = engine.Clock
	case *validatingTarget:
		target.fakeTarget.evidenceClock = engine.Clock
	}
	for _, probe := range engine.Probes {
		if fake, ok := probe.(*fakeProbe); ok {
			fake.evidenceClock = engine.Clock
		}
	}
	return engine
}

func nativeAssuranceFixture(target *fakeTarget) (Engine, DrillRequest, *fakeProvider) {
	targetSpec := model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: "/tmp/pgdrill-assurance"}
	recoveryTarget := model.RecoveryTarget{Type: model.RecoveryTargetLatest}
	provider := &fakeProvider{
		catalog: model.BackupCatalog{
			Provider: model.ProviderWALG,
			Backups:  []model.Backup{availableBackup(model.ProviderWALG, "base_1")},
		},
		plan: testRestorePlan(model.ProviderWALG, "base_1", targetSpec, recoveryTarget, "restore"),
	}
	engine := nativeEngineForTest(Engine{
		Checkpoints:      checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Probes:           []Probe{passingProbe()},
	})
	return engine, nativeRequest(model.ProviderWALG, targetSpec, recoveryTarget), provider
}

type canonicalNativePreflight struct {
	clock func() time.Time
}

func TestEngineRejectsMissingAssuranceConfigurationBeforeLifecycle(t *testing.T) {
	tests := []struct {
		name      string
		configure func(*Engine)
		want      string
	}{
		{name: "missing build identity", configure: func(engine *Engine) { engine.PGDrillVersion = "" }, want: "build identity: is required"},
		{name: "invalid build identity", configure: func(engine *Engine) { engine.PGDrillVersion = "x" }, want: "must use version.String() form"},
		{name: "missing native preflight", configure: func(engine *Engine) { engine.Preflight = nil }, want: "provider-version preflight is required"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			target := &fakeTarget{}
			engine, request, provider := nativeAssuranceFixture(target)
			events := 0
			engine.EventSink = EventSinkFunc(func(context.Context, model.RunEvent) error {
				events++
				return nil
			})
			engine.Sink = nil
			test.configure(&engine)
			result, err := engine.Run(context.Background(), request)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Run() error = %v, want %q", err, test.want)
			}
			if !reflect.DeepEqual(result, model.DrillResult{}) || events != 0 || len(provider.calls) != 0 || len(target.calls) != 0 {
				t.Fatalf("configuration failure crossed lifecycle: result=%#v events=%d provider=%#v target=%#v", result, events, provider.calls, target.calls)
			}
		})
	}
}

func TestEngineRunStartedFailureWithoutReportSinkReturnsValidFailedReport(t *testing.T) {
	wantErr := errors.New("run journal unavailable")
	target := &fakeTarget{}
	engine, request, provider := nativeAssuranceFixture(target)
	engine.Sink = nil
	engine.EventSink = EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
		if event.Type == model.RunEventStarted {
			return wantErr
		}
		return nil
	})

	result, err := engine.Run(context.Background(), request)
	if !errors.Is(err, wantErr) {
		t.Fatalf("Run() error = %v, want run_started failure", err)
	}
	if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != model.DrillStageReportWrite {
		t.Fatalf("unexpected result %#v", result)
	}
	if len(provider.calls) != 0 || len(target.calls) != 0 {
		t.Fatalf("run_started failure crossed mutation boundary: provider=%#v target=%#v", provider.calls, target.calls)
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("ValidateProduced(run_started failure) error = %v", err)
	}
	if err := report.ValidateReaderContract(result); err != nil {
		t.Fatalf("ValidateReaderContract(run_started failure) error = %v", err)
	}
}

func TestEngineRejectsPartialPreflightWithMissingEvidenceBeforeRetention(t *testing.T) {
	wantErr := errors.New("preflight probe failed")
	target := &fakeTarget{}
	engine, request, provider := nativeAssuranceFixture(target)
	engine.Preflight = &fakePreflight{
		err: wantErr,
		report: model.CheckReport{Checks: []model.Check{{
			Name:        "tool.wal-g",
			Status:      model.CheckStatusFailed,
			EvidenceIDs: []string{"missing-version-evidence"},
		}}},
	}
	sink := &fakeSink{}
	engine.Sink = sink

	result, err := engine.Run(context.Background(), request)
	if !errors.Is(err, wantErr) || !strings.Contains(err.Error(), "references unavailable evidence") {
		t.Fatalf("Run() error = %v, want preflight and evidence-link errors", err)
	}
	if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != model.DrillStagePreflight {
		t.Fatalf("unexpected result %#v", result)
	}
	if len(result.Checks) != 0 {
		t.Fatalf("malformed partial checks were retained: %#v", result.Checks)
	}
	if len(provider.calls) != 0 || len(target.calls) != 0 {
		t.Fatalf("malformed preflight crossed mutation boundary: provider=%#v target=%#v", provider.calls, target.calls)
	}
	if !sink.called || !reflect.DeepEqual(sink.result, result) {
		t.Fatalf("valid terminal failure was not persisted: %#v", sink)
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("ValidateProduced(partial preflight failure) error = %v", err)
	}
	if err := report.ValidateReaderContract(result); err != nil {
		t.Fatalf("ValidateReaderContract(partial preflight failure) error = %v", err)
	}
}

func TestEngineClampsRegressiveTerminalClockWithoutReportSink(t *testing.T) {
	base := mustTime(t, "2025-01-04T00:00:00Z")
	run := func(clock func() time.Time) (model.DrillResult, error) {
		target := &fakeTarget{}
		engine, request, _ := nativeAssuranceFixture(target)
		engine.Clock = clock
		engine = nativeEngineForTest(engine)
		engine.Sink = nil
		return engine.Run(context.Background(), request)
	}

	count := 0
	baseline, err := run(func() time.Time {
		count++
		return base
	})
	if err != nil || baseline.Status != model.DrillStatusPassed {
		t.Fatalf("baseline Run() = (%q, %v)", baseline.Status, err)
	}
	if count < 2 {
		t.Fatalf("baseline clock calls = %d, want terminal validation and commit samples", count)
	}

	calls := 0
	result, err := run(func() time.Time {
		calls++
		if calls == count {
			return base.Add(-time.Second)
		}
		return base
	})
	if err != nil || result.Status != model.DrillStatusPassed {
		t.Fatalf("regressive-clock Run() = (%q, %v)", result.Status, err)
	}
	if calls != count {
		t.Fatalf("regressive clock calls = %d, baseline %d", calls, count)
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("ValidateProduced(regressive terminal clock) error = %v", err)
	}
	if err := report.ValidateReaderContract(result); err != nil {
		t.Fatalf("ValidateReaderContract(regressive terminal clock) error = %v", err)
	}
}

func TestEngineReportSinkCancellationPreservesDecision(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	target := &fakeTarget{}
	engine, request, _ := nativeAssuranceFixture(target)
	writes := []model.DrillResult{}
	events := []model.RunEvent{}
	engine.Sink = evidenceSinkFunc(func(_ context.Context, result model.DrillResult) error {
		writes = append(writes, result)
		if len(writes) == 1 {
			cancel()
		}
		return nil
	})
	engine.EventSink = EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
		events = append(events, event)
		return nil
	})

	result, err := engine.Run(ctx, request)
	if err != nil || result.Status != model.DrillStatusPassed || result.Failure != nil || len(writes) != 1 || !reflect.DeepEqual(writes[0], result) {
		t.Fatalf("decision=%s writes=%d error=%v", result.Status, len(writes), err)
	}
	terminal := events[len(events)-1]
	if terminal.Type != model.RunEventFinished || terminal.Status != result.Status {
		t.Fatalf("terminal=%+v", terminal)
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("ValidateProduced(report-write cancellation) error = %v", err)
	}
	if err := report.ValidateReaderContract(result); err != nil {
		t.Fatalf("ValidateReaderContract(report-write cancellation) error = %v", err)
	}
}

func TestEngineUncertainDeliverySuppressesTerminalEvent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	deliveryErr := errors.New("report outcome uncertain")
	target := &fakeTarget{}
	engine, request, _ := nativeAssuranceFixture(target)
	writes := []model.DrillResult{}
	events := []model.RunEvent{}
	engine.Sink = evidenceSinkFunc(func(_ context.Context, result model.DrillResult) error {
		writes = append(writes, result)
		cancel()
		return deliveryErr
	})
	engine.EventSink = EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
		events = append(events, event)
		return nil
	})

	result, err := engine.Run(ctx, request)
	if !errors.Is(err, deliveryErr) || result.Status != model.DrillStatusPassed || len(writes) != 1 || !reflect.DeepEqual(writes[0], result) {
		t.Fatalf("status=%s writes=%d err=%v", result.Status, len(writes), err)
	}
	for _, event := range events {
		if event.Type == model.RunEventFinished {
			t.Fatalf("unresolved report rewrite emitted contradictory terminal event: %#v", event)
		}
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("ValidateProduced(unresolved rewrite result) error = %v", err)
	}
}

func TestEngineReportSinkCannotMutateValidatedTerminalCandidate(t *testing.T) {
	target := &fakeTarget{}
	engine, request, _ := nativeAssuranceFixture(target)
	mutatedPayload := false
	events := []model.RunEvent{}
	engine.Sink = evidenceSinkFunc(func(_ context.Context, result model.DrillResult) error {
		result.Evidence[0].Attributes["version"] = "corrupted by sink"
		result.Spec.Target.Spec.Labels = map[string]string{"corrupted": "true"}
		mutatedPayload = true
		return nil
	})
	engine.EventSink = EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
		events = append(events, event)
		return nil
	})

	result, err := engine.Run(context.Background(), request)
	if err != nil || result.Status != model.DrillStatusPassed {
		t.Fatalf("Run() = (%q, %v), want passed", result.Status, err)
	}
	if !mutatedPayload {
		t.Fatal("malicious sink was not invoked")
	}
	if got := result.Evidence[0].Attributes["version"]; got != coreTestPGDrillBuildIdentity {
		t.Fatalf("sink mutation escaped clone: build identity = %q", got)
	}
	if _, corrupted := result.Spec.Target.Spec.Labels["corrupted"]; corrupted {
		t.Fatalf("sink mutation escaped clone into spec: %#v", result.Spec.Target.Spec.Labels)
	}
	terminal := events[len(events)-1]
	if terminal.Type != model.RunEventFinished || terminal.Status != model.DrillStatusPassed {
		t.Fatalf("terminal event = %#v, want passed", terminal)
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("ValidateProduced(sink mutation isolation) error = %v", err)
	}
}

func TestEngineCancellationFromStageStartedCannotCrossMutationBoundary(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	target := &fakeTarget{}
	engine, request, _ := nativeAssuranceFixture(target)
	engine.EventSink = EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
		if event.Type == model.RunEventStageStarted && event.Stage == model.DrillStageTargetPreparation {
			cancel()
		}
		return nil
	})

	result, err := engine.Run(ctx, request)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want cancellation", err)
	}
	if result.Status != model.DrillStatusAborted || result.Failure == nil ||
		result.Failure.Stage != model.DrillStageTargetPreparation {
		t.Fatalf("unexpected result %#v", result)
	}
	if len(target.calls) != 0 {
		t.Fatalf("stage_started cancellation crossed target mutation boundary: %#v", target.calls)
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("ValidateProduced(stage-start cancellation) error = %v", err)
	}
}

func TestEngineProviderVersionProofFailsInsidePreflightStage(t *testing.T) {
	target := &fakeTarget{}
	engine, request, provider := nativeAssuranceFixture(target)
	engine.Preflight = &fakePreflight{report: model.CheckReport{Checks: []model.Check{{Name: "generic", Status: model.CheckStatusPassed}}}}
	events := []model.RunEvent{}
	engine.EventSink = EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
		events = append(events, event)
		return nil
	})
	result, err := engine.Run(context.Background(), request)
	if err == nil || !strings.Contains(err.Error(), "provider-version check") {
		t.Fatalf("Run() error = %v, want provider-version proof failure", err)
	}
	if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != model.DrillStagePreflight || len(provider.calls) != 0 || len(target.calls) != 0 {
		t.Fatalf("unexpected preflight proof failure: result=%#v provider=%#v target=%#v", result, provider.calls, target.calls)
	}
	for _, event := range events {
		if event.Type == model.RunEventStageCompleted && event.Stage == model.DrillStagePreflight && event.Outcome != model.StageOutcomeFailed {
			t.Fatalf("preflight proof failure emitted successful completion: %#v", event)
		}
	}
}

func TestProviderVersionBinderTagsOnlyQualifyingCommandEvidence(t *testing.T) {
	report, _ := canonicalNativePreflight{clock: fixedClock("2025-01-04T00:00:00Z")}.Check(context.Background())
	extra := testRuntimeEvidence("diagnostic", "doctor", "diagnostic")
	report.Evidence = append(report.Evidence, extra)
	report.Checks[0].EvidenceIDs = append(report.Checks[0].EvidenceIDs, extra.ID)
	bound := bindProviderVersionProof(report, model.ProviderWALG)
	if bound.Evidence[0].Attributes[model.ProofRoleAttribute] != model.ProofRoleProviderVersion {
		t.Fatalf("qualifying version command was not tagged: %#v", bound.Evidence[0])
	}
	if got, want := bound.Evidence[0].Attributes["version"], bound.Checks[0].Attributes["version"]; got != want {
		t.Fatalf("provider-version evidence version = %q, want %q", got, want)
	}
	if got := bound.Evidence[len(bound.Evidence)-1].Attributes[model.ProofRoleAttribute]; got != "" {
		t.Fatalf("diagnostic evidence received provider-version role %q", got)
	}
}

func TestRequireNativeProviderVersionProofRejectsVersionMismatch(t *testing.T) {
	report, _ := canonicalNativePreflight{clock: fixedClock("2025-01-04T00:00:00Z")}.Check(context.Background())
	report = bindProviderVersionProof(report, model.ProviderWALG)
	report.Evidence[0].Attributes["version"] = "forged 999.0"

	if err := requireNativeProviderVersionProof(
		model.DrillResult{Checks: report.Checks, Evidence: report.Evidence},
		model.ProviderWALG,
	); err == nil || !strings.Contains(err.Error(), "does not match command output") {
		t.Fatalf("requireNativeProviderVersionProof(version mismatch) error = %v", err)
	}
}

func TestBackupDiscoveryProofAcceptsBothBarmanProfiles(t *testing.T) {
	for _, operation := range []string{"list-backups", "list-backup"} {
		t.Run(operation, func(t *testing.T) {
			evidence := testCommandEvidence("discover", string(model.ProviderBarman), operation)
			bound, err := bindBackupDiscoveryProof([]model.EvidenceRecord{evidence}, model.ProviderBarman)
			if err != nil {
				t.Fatalf("bindBackupDiscoveryProof(%q) error = %v", operation, err)
			}
			if got := bound[0].Attributes[model.ProofRoleAttribute]; got != model.ProofRoleBackupDiscovery {
				t.Fatalf("proof role = %q", got)
			}
		})
	}
}

func TestEngineSinkNilFailsClosedOnInvalidOperationProof(t *testing.T) {
	tests := []struct {
		name      string
		configure func(*fakeTarget)
		wantStage model.DrillStage
		want      string
	}{
		{name: "restore wrong source", wantStage: model.DrillStageRestoreExecution, want: "does not match target", configure: func(target *fakeTarget) {
			target.executeEvidence = func(step model.RestoreStep, at time.Time) []model.EvidenceRecord {
				return []model.EvidenceRecord{testCommandEvidenceAt("restore", "wrong-target", "restore", at)}
			}
		}},
		{name: "restore missing", wantStage: model.DrillStageRestoreExecution, want: "no qualifying restore_execution", configure: func(target *fakeTarget) {
			target.executeEvidence = func(model.RestoreStep, time.Time) []model.EvidenceRecord { return nil }
		}},
		{name: "restore empty operation", wantStage: model.DrillStageRestoreExecution, want: "must retain the target operation", configure: func(target *fakeTarget) {
			target.executeEvidence = func(step model.RestoreStep, at time.Time) []model.EvidenceRecord {
				return []model.EvidenceRecord{testCommandEvidenceAt("restore", string(model.RestoreTargetLocal), "", at)}
			}
		}},
		{name: "postgres start missing", wantStage: model.DrillStagePostgresStart, want: "no qualifying postgres_start", configure: func(target *fakeTarget) {
			target.startEvidence = func(time.Time) []model.EvidenceRecord { return nil }
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			target := &fakeTarget{}
			test.configure(target)
			engine, request, _ := nativeAssuranceFixture(target)
			engine.Sink = nil
			result, err := engine.Run(context.Background(), request)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Run() error = %v, want %q", err, test.want)
			}
			if result.Status == model.DrillStatusPassed || result.Failure == nil || result.Failure.Stage != test.wantStage {
				t.Fatalf("invalid proof returned %#v", result)
			}
		})
	}
}

func TestEngineRejectsInvalidOperationEvidenceBeforeTerminalPublication(t *testing.T) {
	target := &fakeTarget{
		executeEvidence: func(step model.RestoreStep, at time.Time) []model.EvidenceRecord {
			return []model.EvidenceRecord{testCommandEvidenceAt(
				"restore-stale",
				string(model.RestoreTargetLocal),
				"restore:"+step.Name,
				at.Add(-time.Second),
			)}
		},
	}
	engine, request, _ := nativeAssuranceFixture(target)
	sink := &fakeSink{}
	engine.Sink = sink

	result, err := engine.Run(context.Background(), request)
	if err == nil || !strings.Contains(err.Error(), "invalid chronology") {
		t.Fatalf("Run() error = %v, want ingress chronology failure", err)
	}
	if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != model.DrillStageRestoreExecution {
		t.Fatalf("Run() result = %#v, want restore_execution failure", result)
	}
	if hasEvidence(result.Evidence, "restore-stale") {
		t.Fatalf("quarantined evidence remained in fallback: %#v", result.Evidence)
	}
	if !sink.called || !reflect.DeepEqual(sink.result, result) {
		t.Fatalf("canonical terminal failure was not persisted: %#v", sink)
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("ValidateProduced(chronology rejection) error = %v", err)
	}
	if err := report.ValidateReaderContract(result); err != nil {
		t.Fatalf("ValidateReaderContract(chronology rejection) error = %v", err)
	}
}

func TestEngineSinkNilFailsClosedOnMissingDiscoveryProof(t *testing.T) {
	target := &fakeTarget{}
	engine, request, provider := nativeAssuranceFixture(target)
	provider.catalog.Evidence = []model.EvidenceRecord{testCommandEvidence(
		"unrelated",
		string(model.ProviderWALG),
		"archive-check",
	)}
	engine.Sink = nil
	result, err := engine.Run(context.Background(), request)
	if err == nil || !strings.Contains(err.Error(), "backup discovery requires successful backup-list command evidence") {
		t.Fatalf("Run() error = %v, want discovery proof failure", err)
	}
	if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != model.DrillStageBackupDiscovery || len(target.calls) != 0 {
		t.Fatalf("missing discovery proof returned %#v target=%#v", result, target.calls)
	}
}

func TestEngineRejectsFutureEvidenceBeforeTargetMutation(t *testing.T) {
	base := mustTime(t, "2025-01-04T00:00:00Z")
	tests := []struct {
		name      string
		wantStage model.DrillStage
		configure func(*Engine, *fakeProvider)
	}{
		{
			name:      "backup discovery",
			wantStage: model.DrillStageBackupDiscovery,
			configure: func(_ *Engine, provider *fakeProvider) {
				provider.catalog.Evidence = []model.EvidenceRecord{testCommandEvidenceAt(
					"future-discovery",
					string(model.ProviderWALG),
					"backup-list",
					base.Add(time.Hour),
				)}
			},
		},
		{
			name:      "restore plan",
			wantStage: model.DrillStageRestorePlanning,
			configure: func(engine *Engine, provider *fakeProvider) {
				evidence := testEvidence("future-plan")
				evidence.CollectedAt = base.Add(time.Hour)
				provider.plan.Evidence = []model.EvidenceRecord{evidence}
				engine.Planner = &fakeRestorePlanner{plan: provider.plan}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			target := &fakeTarget{}
			engine, request, provider := nativeAssuranceFixture(target)
			test.configure(&engine, provider)
			result, err := engine.Run(context.Background(), request)
			if err == nil || !strings.Contains(err.Error(), "later than the ingress observation time") {
				t.Fatalf("Run() error = %v, want future-evidence rejection", err)
			}
			if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != test.wantStage {
				t.Fatalf("unexpected result %#v", result)
			}
			if len(target.calls) != 0 {
				t.Fatalf("future evidence crossed target mutation boundary: %#v", target.calls)
			}
			if hasEvidence(result.Evidence, "future-discovery") || hasEvidence(result.Evidence, "future-plan") {
				t.Fatalf("future evidence was retained: %#v", result.Evidence)
			}
			if err := report.ValidateProduced(result); err != nil {
				t.Fatalf("ValidateProduced(future evidence rejection) error = %v", err)
			}
		})
	}
}

func TestEngineRejectsFuturePreflightAndCatalogEvidenceBeforeTargetMutation(t *testing.T) {
	base := mustTime(t, "2025-01-04T00:00:00Z")
	tests := []struct {
		name      string
		wantStage model.DrillStage
		configure func(*Engine, *fakeProvider)
	}{
		{
			name:      "preflight",
			wantStage: model.DrillStagePreflight,
			configure: func(engine *Engine, _ *fakeProvider) {
				engine.Preflight = canonicalNativePreflight{clock: func() time.Time { return base.Add(time.Hour) }}
			},
		},
		{
			name:      "catalog validation",
			wantStage: model.DrillStageCatalogValidation,
			configure: func(_ *Engine, provider *fakeProvider) {
				backup := provider.catalog.Backups[0]
				provider.validateReport = model.CheckReport{
					Checks: []model.Check{{
						Name:        "provider-validation",
						Status:      model.CheckStatusPassed,
						EvidenceIDs: []string{"future-catalog-validation"},
						Attributes: map[string]string{
							"operation":          "wal-verify",
							"wal_verify_status":  "OK",
							"check":              "integrity",
							"scope":              "selected_backup",
							"backup_provider_id": backup.ProviderID,
						},
					}},
					Evidence: []model.EvidenceRecord{testCommandEvidenceAt(
						"future-catalog-validation",
						string(model.ProviderWALG),
						"wal-verify",
						base.Add(time.Hour),
					)},
				}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			target := &fakeTarget{}
			engine, request, provider := nativeAssuranceFixture(target)
			test.configure(&engine, provider)
			result, err := engine.Run(context.Background(), request)
			if err == nil || !strings.Contains(err.Error(), "later than the ingress observation time") {
				t.Fatalf("Run() error = %v, want future-evidence rejection", err)
			}
			if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != test.wantStage {
				t.Fatalf("unexpected result %#v", result)
			}
			if len(target.calls) != 0 {
				t.Fatalf("future evidence crossed target mutation boundary: %#v", target.calls)
			}
			if hasEvidence(result.Evidence, "future-catalog-validation") {
				t.Fatalf("future evidence was retained: %#v", result.Evidence)
			}
			if err := report.ValidateProduced(result); err != nil {
				t.Fatalf("ValidateProduced(future evidence rejection) error = %v", err)
			}
		})
	}
}

func TestEngineFinalValidationRejectsInjectedProofTagWithSinkNil(t *testing.T) {
	target := &fakeTarget{}
	engine, request, _ := nativeAssuranceFixture(target)
	preflightReport, _ := canonicalNativePreflight{clock: engine.Clock}.Check(context.Background())
	extra := testRuntimeEvidenceAt("injected", "doctor", "diagnostic", engine.Clock().UTC())
	extra.Attributes[model.ProofSchemaAttribute] = model.CurrentAssuranceProofSchema
	extra.Attributes[model.ProofRoleAttribute] = model.ProofRoleProviderVersion
	extra.Attributes[model.ProofProviderAttribute] = string(model.ProviderWALG)
	preflightReport.Evidence = append(preflightReport.Evidence, extra)
	engine.Preflight = &fakePreflight{report: preflightReport}
	engine.Sink = nil
	result, err := engine.Run(context.Background(), request)
	if err == nil || !strings.Contains(err.Error(), "reserved assurance proof") {
		t.Fatalf("Run() error = %v, want reserved proof ingress failure", err)
	}
	if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != model.DrillStagePreflight {
		t.Fatalf("injected proof tag returned %#v", result)
	}
	if len(target.calls) != 0 || hasEvidence(result.Evidence, "injected") {
		t.Fatalf("reserved proof crossed preflight boundary: target=%#v evidence=%#v", target.calls, result.Evidence)
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("ValidateProduced(reserved proof rejection) error = %v", err)
	}
}

func (p canonicalNativePreflight) Check(context.Context) (model.CheckReport, error) {
	collectedAt := clockOrNow(p.clock)().UTC()
	providers := []struct {
		provider model.ProviderType
		tool     model.ToolType
	}{
		{model.ProviderWALG, model.ToolWALG},
		{model.ProviderBarman, model.ToolBarman},
		{model.ProviderPGBackRest, model.ToolPGBackRest},
		{model.ProviderPGProbackup, model.ToolPGProbackup},
	}
	report := model.CheckReport{}
	for _, item := range providers {
		id := "preflight:" + string(item.provider)
		evidence := testCommandEvidenceAt(id, "doctor", "version", collectedAt)
		evidence.Attributes["components"] = "provider." + string(item.provider)
		evidence.Attributes["tool"] = string(item.tool)
		evidence.Command.Stdout = string(item.tool) + " test\n"
		evidence.Command.StdoutBytes = int64(len(evidence.Command.Stdout))
		if item.provider == model.ProviderWALG {
			evidence.Command.Path = testWALGBinary
			evidence.Command.ResolvedPath = testWALGBinary
			evidence.Command.WorkDir = testWALGWorkDir
			evidence.Command.Args = []string{"--version"}
			evidence.Command.Stdout = "wal-g version v3.0.8\n"
			evidence.Command.StdoutBytes = int64(len(evidence.Command.Stdout))
		}
		report.Evidence = append(report.Evidence, evidence)
		report.Checks = append(report.Checks, model.Check{
			Name:        "tool." + string(item.tool),
			Status:      model.CheckStatusPassed,
			EvidenceIDs: []string{id},
			Attributes: map[string]string{
				"components": "provider." + string(item.provider),
				"tool":       string(item.tool),
				"version":    string(item.tool) + " test",
			},
		})
		if item.provider == model.ProviderWALG {
			attrs := report.Checks[len(report.Checks)-1].Attributes
			attrs["version"] = "wal-g version v3.0.8"
			attrs["binary"] = testWALGBinary
			attrs["resolved_path"] = testWALGBinary
			attrs["normalized_version"] = "3.0.8"
			attrs["version_constraint"] = ">=3.0.8,<4.0.0"
			attrs["version_profile"] = "wal_verify.selected_backup"
		}
	}
	return report, nil
}

func TestEngineRunPassesAndWritesEvidence(t *testing.T) {
	finishedAt := mustTime(t, "2025-01-03T00:00:00Z")
	provider := &fakeProvider{
		catalog: model.BackupCatalog{
			Provider: model.ProviderWALG,
			Backups: []model.Backup{{
				ID:               "wal-g:base_1",
				Provider:         model.ProviderWALG,
				ProviderID:       "base_1",
				Kind:             model.BackupKindFull,
				Status:           model.BackupStatusAvailable,
				FinishedAt:       &finishedAt,
				SystemIdentifier: testWALGSystemIdentifier,
			}},
		},
		validateReport: model.CheckReport{
			Checks: []model.Check{{
				Name:        "catalog",
				Status:      model.CheckStatusPassed,
				EvidenceIDs: []string{"validate"},
				Attributes: map[string]string{
					"operation":          "wal-verify",
					"wal_verify_status":  "OK",
					"check":              "integrity",
					"scope":              "selected_backup",
					"backup_provider_id": "base_1",
				},
			}},
			Evidence: []model.EvidenceRecord{testCommandEvidence("validate", string(model.ProviderWALG), "wal-verify")},
		},
		plan: model.RestorePlan{
			Provider: model.ProviderWALG,
			BackupID: "wal-g:base_1",
			Target:   model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: "/tmp/pgdrill"},
			RecoveryTarget: model.RecoveryTarget{
				Type: model.RecoveryTargetLatest,
			},
			Steps: []model.RestoreStep{
				{Name: "fetch", Command: testWALGFetch("/tmp/pgdrill/data", "base_1")},
				{Name: "recover", Command: fakeRestoreCommand()},
			},
			Runtime:  model.RuntimeConfig{DataDirectory: "/tmp/pgdrill/data", Environment: testWALGEnv()},
			Evidence: []model.EvidenceRecord{testEvidence("plan")},
		},
	}
	provider.catalog.Evidence = []model.EvidenceRecord{
		testWALGDiscovery("catalog", provider.catalog.Backups, fixedClock("2025-01-04T00:00:00Z")()),
	}
	target := &fakeTarget{
		destroyEvidence: []model.EvidenceRecord{testEvidence("cleanup")},
	}
	probe := &fakeProbe{
		probeType: model.ProbeSQL,
		report: model.CheckReport{
			Checks: []model.Check{{
				Name:        "select_1",
				Probe:       model.ProbeSQL,
				Status:      model.CheckStatusPassed,
				EvidenceIDs: []string{"probe"},
			}},
			Evidence: []model.EvidenceRecord{testEvidence("probe")},
		},
	}
	sink := &fakeSink{}
	tools, _ := canonicalNativePreflight{clock: fixedClock("2025-01-04T00:00:00Z")}.Check(context.Background())
	tools.Evidence[0].ID = "preflight"
	tools.Checks[0].EvidenceIDs = []string{"preflight"}
	preflight := &fakePreflight{report: model.CheckReport{
		Evidence: tools.Evidence[:1], Checks: tools.Checks[:1],
	}}
	request := nativeRequestFor(
		" production-main ",
		model.ProviderWALG,
		model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: "/tmp/pgdrill"},
		model.RecoveryTarget{Type: model.RecoveryTargetLatest},
		model.BackupSelection{Type: model.BackupSelectionLatestAvailable},
	)
	request = nativeRequestWithPolicy(t, request, model.RecoveryPolicy{
		MaximumRTO:            "30m",
		MaximumBackupAge:      "48h",
		RequireRecoveryTarget: true,
		RequireCleanup:        true,
	})
	request.ID = "drill-1"

	result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Preflight:        preflight,
		Probes:           []Probe{probe},
		Sink:             sink,
		PGDrillVersion:   coreTestPGDrillBuildIdentity,
		Clock:            fixedClock("2025-01-04T00:00:00Z"),
	}).Run(context.Background(), request)

	if err != nil {
		t.Fatalf("run drill: %v", err)
	}
	if result.Status != model.DrillStatusPassed {
		t.Fatalf("expected passed status, got %q", result.Status)
	}
	if result.Failure != nil {
		t.Fatalf("passed drill must not have failure %#v", result.Failure)
	}
	if result.SchemaVersion != model.CurrentReportSchemaVersion {
		t.Fatalf("unexpected report schema version %q", result.SchemaVersion)
	}
	if result.PGDrillVersion != coreTestPGDrillBuildIdentity {
		t.Fatalf("unexpected pgdrill version %q", result.PGDrillVersion)
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("ValidateProduced(engine result) error = %v", err)
	}
	for id, role := range map[string]string{
		"preflight": model.ProofRoleProviderVersion,
		"catalog":   model.ProofRoleBackupDiscovery,
		"validate":  model.ProofRoleCatalogValidation,
	} {
		found := false
		for _, evidence := range result.Evidence {
			if evidence.ID != id {
				continue
			}
			found = evidence.Attributes[model.ProofSchemaAttribute] == model.CurrentAssuranceProofSchema &&
				evidence.Attributes[model.ProofRoleAttribute] == role &&
				evidence.Attributes[model.ProofProviderAttribute] == string(model.ProviderWALG)
		}
		if !found {
			t.Fatalf("evidence %q missing %q proof binding: %#v", id, role, result.Evidence)
		}
	}
	if result.AttemptID != "drill-1@20250104T000000.000000000Z" {
		t.Fatalf("unexpected attempt id %q", result.AttemptID)
	}
	if result.Spec == nil || result.SpecDigest != request.Spec.Digest() || !model.IsSHA256Digest(result.SpecDigest) {
		t.Fatalf("unexpected persisted spec identity: digest=%q spec=%#v", result.SpecDigest, result.Spec)
	}
	if result.Cluster != "production-main" {
		t.Fatalf("unexpected cluster %q", result.Cluster)
	}
	if result.Backup.ID != "wal-g:base_1" {
		t.Fatalf("unexpected selected backup %q", result.Backup.ID)
	}
	if got, want := provider.calls, []string{"discover", "validate", "plan"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected provider calls: got %#v want %#v", got, want)
	}
	if got, want := target.calls, []string{"prepare", "execute:fetch", "execute:recover", "start", "verify-recovery", "destroy"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected target calls: got %#v want %#v", got, want)
	}
	if !sink.called {
		t.Fatal("expected sink to be called")
	}
	if sink.result.Status != model.DrillStatusPassed {
		t.Fatalf("expected passed sink result, got %q", sink.result.Status)
	}
	for _, id := range []string{"preflight", "catalog", "validate", "plan", "execute:fetch", "execute:recover", "start", "probe", "cleanup"} {
		if !hasEvidence(result.Evidence, id) {
			t.Fatalf("expected evidence %q in %#v", id, evidenceIDs(result.Evidence))
		}
	}
	if len(result.Checks) != 4 {
		t.Fatalf("expected preflight, catalog, recovery proof, and probe checks, got %d", len(result.Checks))
	}
	if len(result.Operations) != 5 {
		t.Fatalf("expected five mutation checkpoints, got %#v", result.Operations)
	}
	for _, operation := range result.Operations {
		if operation.State != model.OperationStateSucceeded || !model.IsSHA256Digest(operation.Operation.Key) {
			t.Fatalf("unexpected operation checkpoint %#v", operation)
		}
	}
	if result.PolicyEvaluation == nil {
		t.Fatal("expected policy evaluation")
	}
	for _, verdict := range result.PolicyEvaluation.Verdicts {
		want := model.PolicyVerdictPassed
		if verdict.Assertion == model.PolicyAssertionRPO {
			want = model.PolicyVerdictNotConfigured
		}
		if verdict.Status != want {
			t.Fatalf("unexpected policy verdict %#v", verdict)
		}
	}
}

func TestEngineRetainsProvenPrepareReconciliationOutput(t *testing.T) {
	targetSpec := model.TargetSpec{
		Type:    model.RestoreTargetLocal,
		WorkDir: "/tmp/pgdrill-prepare-reconciliation",
	}
	recoveryTarget := model.RecoveryTarget{Type: model.RecoveryTargetLatest}
	provider := &fakeProvider{
		catalog: model.BackupCatalog{
			Provider: model.ProviderWALG,
			Backups:  []model.Backup{availableBackup(model.ProviderWALG, "base_1")},
		},
		plan: testRestorePlan(
			model.ProviderWALG,
			"base_1",
			targetSpec,
			recoveryTarget,
			"restore",
		),
	}
	target := &fakeTarget{
		prepareErr: errors.New("transport closed after prepare"),
		reconciliation: model.OperationReconciliation{
			Disposition: model.ReconciliationCompleted,
			Message:     "owned marker proves preparation",
			Evidence:    []model.EvidenceRecord{testEvidence("prepare-reconcile")},
			Report: model.CheckReport{
				Checks:   []model.Check{{Name: "prepare-proof", Status: model.CheckStatusPassed}},
				Evidence: []model.EvidenceRecord{testEvidence("prepare-report")},
			},
		},
	}
	result, err := nativeEngineForTest(Engine{
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Probes:           []Probe{passingProbe()},
		Sink:             &fakeSink{},
		Checkpoints:      checkpoint.NewMemoryStore(),
		Clock:            fixedClock("2025-01-04T00:00:00Z"),
	}).Run(
		context.Background(),
		nativeRequest(model.ProviderWALG, targetSpec, recoveryTarget),
	)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if !hasEvidence(result.Evidence, "prepare-reconcile") ||
		!hasEvidence(result.Evidence, "prepare-report") {
		t.Fatalf("prepare reconciliation evidence was lost: %#v", evidenceIDs(result.Evidence))
	}
	foundCheck := false
	for _, check := range result.Checks {
		if check.Name == "prepare-proof" {
			foundCheck = true
		}
	}
	if !foundCheck {
		t.Fatalf("prepare reconciliation check was lost: %#v", result.Checks)
	}
}

func TestEnginePolicyGateFailsClosedOnUnprovenRPOAndOldBackup(t *testing.T) {
	startedAt := mustTime(t, "2026-07-21T12:00:00Z")
	backupFinishedAt := startedAt.Add(-2 * time.Hour)
	targetSpec := model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: "/tmp/pgdrill-policy"}
	recoveryTarget := model.RecoveryTarget{Type: model.RecoveryTargetLatest}
	provider := &fakeProvider{
		catalog: model.BackupCatalog{
			Provider: model.ProviderWALG,
			Backups: []model.Backup{{
				ID:               "wal-g:base_1",
				Provider:         model.ProviderWALG,
				ProviderID:       "base_1",
				Kind:             model.BackupKindFull,
				Status:           model.BackupStatusAvailable,
				FinishedAt:       &backupFinishedAt,
				SystemIdentifier: testWALGSystemIdentifier,
			}},
		},
		plan: testRestorePlan(model.ProviderWALG, "base_1", targetSpec, recoveryTarget, "restore"),
	}
	request := nativeRequestWithPolicy(t, nativeRequest(model.ProviderWALG, targetSpec, recoveryTarget), model.RecoveryPolicy{
		MaximumRTO:            "10m",
		MaximumRPO:            "30m",
		MaximumBackupAge:      "30m",
		RequireRecoveryTarget: true,
		RequireCleanup:        true,
	})
	sink := &fakeSink{}
	target := &fakeTarget{}
	result, err := nativeEngineForTest(Engine{
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Probes:           []Probe{passingProbe()},
		Sink:             sink,
		Checkpoints:      checkpoint.NewMemoryStore(),
		Clock:            func() time.Time { return startedAt },
	}).Run(context.Background(), request)
	if err == nil || !strings.Contains(err.Error(), "rpo=unknown") || !strings.Contains(err.Error(), "backup_age=failed") {
		t.Fatalf("Run() error = %v", err)
	}
	if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != model.DrillStagePolicyEvaluation {
		t.Fatalf("unexpected result %#v", result)
	}
	if result.PolicyEvaluation == nil {
		t.Fatal("policy failure has no canonical evaluation")
	}
	if got := result.PolicyEvaluation.BlockingVerdicts(); len(got) != 2 {
		t.Fatalf("blocking verdicts = %#v", got)
	}
	if got, want := target.calls, []string{"prepare", "execute:restore", "start", "verify-recovery", "destroy"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("target calls = %#v, want %#v", got, want)
	}
	if !sink.called || sink.result.Status != model.DrillStatusFailed {
		t.Fatalf("policy failure was not persisted: %#v", sink)
	}
}

func TestEngineComposesSegregatedProviderRoles(t *testing.T) {
	targetSpec := model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: "/tmp/pgdrill-segregated"}
	recoveryTarget := model.RecoveryTarget{Type: model.RecoveryTargetLatest}
	source := &fakeBackupSource{catalog: model.BackupCatalog{
		Provider: model.ProviderWALG,
		Backups:  []model.Backup{availableBackup(model.ProviderWALG, "base_1")},
	}}
	validator := &fakeCatalogValidator{report: model.CheckReport{Checks: []model.Check{{
		Name:        "catalog-valid",
		Status:      model.CheckStatusPassed,
		EvidenceIDs: []string{"catalog-valid"},
		Attributes: map[string]string{
			"operation":          "wal-verify",
			"wal_verify_status":  "OK",
			"check":              "integrity",
			"scope":              "selected_backup",
			"backup_provider_id": "base_1",
		},
	}}, Evidence: []model.EvidenceRecord{
		testCommandEvidence("catalog-valid", string(model.ProviderWALG), "wal-verify"),
	}}}
	planner := &fakeRestorePlanner{plan: testRestorePlan(model.ProviderWALG, "base_1", targetSpec, recoveryTarget, "restore")}
	target := &fakeTarget{}

	result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(),
		Source:           source,
		CatalogValidator: validator,
		Planner:          planner,
		Target:           target,
		Probes:           []Probe{passingProbe()},
	}).Run(context.Background(), nativeRequest(model.ProviderWALG, targetSpec, recoveryTarget))
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if result.Status != model.DrillStatusPassed || source.discoverCalls != 1 || validator.calls != 1 || planner.calls != 1 {
		t.Fatalf("unexpected result=%#v calls source=%d validator=%d planner=%d", result, source.discoverCalls, validator.calls, planner.calls)
	}
}

func TestEngineRequiresEverySegregatedProviderRole(t *testing.T) {
	provider := &fakeProvider{catalog: model.BackupCatalog{Provider: model.ProviderWALG}}
	target := &fakeTarget{}
	tests := []struct {
		name   string
		engine Engine
		want   string
	}{
		{
			name: "source",
			engine: Engine{Checkpoints: checkpoint.NewMemoryStore(),
				CatalogValidator: provider,
				Planner:          provider,
				Target:           target,
			},
			want: "backup source is required",
		},
		{
			name: "catalog validator",
			engine: Engine{Checkpoints: checkpoint.NewMemoryStore(),
				Source:  provider,
				Planner: provider,
				Target:  target,
			},
			want: "backup catalog validator is required",
		},
		{
			name: "planner",
			engine: Engine{Checkpoints: checkpoint.NewMemoryStore(),
				Source:           provider,
				CatalogValidator: provider,
				Target:           target,
			},
			want: "restore planner is required",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := tt.engine.Run(context.Background(), DrillRequest{})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Run() = (%#v, %v), want %q", result, err, tt.want)
			}
			if len(provider.calls) != 0 || len(target.calls) != 0 {
				t.Fatalf("missing dependency crossed execution boundary: provider=%#v target=%#v", provider.calls, target.calls)
			}
		})
	}
}

func TestEngineRequiresImmutableDrillSpecBeforeExternalWork(t *testing.T) {
	provider := &fakeProvider{catalog: model.BackupCatalog{Provider: model.ProviderWALG}}
	target := &fakeTarget{}
	sink := &fakeSink{}

	result, err := (Engine{Checkpoints: checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Probes:           []Probe{passingProbe()},
		Sink:             sink,
	}).Run(context.Background(), DrillRequest{})
	if err == nil || !strings.Contains(err.Error(), "drill spec is required") {
		t.Fatalf("Run() error = %v, want missing spec error", err)
	}
	if !reflect.DeepEqual(result, model.DrillResult{}) {
		t.Fatalf("unexpected result %#v", result)
	}
	if len(provider.calls) != 0 || len(target.calls) != 0 {
		t.Fatalf("missing spec crossed execution boundary: provider=%#v target=%#v", provider.calls, target.calls)
	}
	if sink.called {
		t.Fatal("invalid request must not enter the report lifecycle")
	}
}

func TestEngineRunEmitsOrderedLifecycleEvents(t *testing.T) {
	targetSpec := model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: "/tmp/pgdrill-events"}
	recoveryTarget := model.RecoveryTarget{Type: model.RecoveryTargetLatest}
	provider := &fakeProvider{
		catalog: model.BackupCatalog{
			Provider: model.ProviderWALG,
			Backups:  []model.Backup{availableBackup(model.ProviderWALG, "base_1")},
		},
		plan: testRestorePlan(model.ProviderWALG, "base_1", targetSpec, recoveryTarget, "restore"),
	}
	target := &fakeTarget{}
	events := []model.RunEvent{}
	request := nativeRequest(model.ProviderWALG, targetSpec, recoveryTarget)
	request.ID = "run-events"
	request.AttemptID = "attempt-events"

	result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Probes:           []Probe{passingProbe()},
		EventSink: EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
			events = append(events, event)
			return nil
		}),
		PGDrillVersion: coreTestPGDrillBuildIdentity,
		Clock:          fixedClock("2026-07-21T01:00:00Z"),
	}).Run(context.Background(), request)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if result.Status != model.DrillStatusPassed {
		t.Fatalf("result status = %q, want passed", result.Status)
	}

	wantStages := []model.DrillStage{
		model.DrillStageRequestValidation,
		model.DrillStagePreflight,
		model.DrillStageBackupDiscovery,
		model.DrillStageBackupSelection,
		model.DrillStageCatalogValidation,
		model.DrillStageRestorePlanning,
		model.DrillStageTargetPreparation,
		model.DrillStageRestoreExecution,
		model.DrillStagePostgresStart,
		model.DrillStageProbeExecution,
		model.DrillStageTargetCleanup,
		model.DrillStagePolicyEvaluation,
	}
	gotStages := []model.DrillStage{}
	for i, event := range events {
		if event.Sequence != uint64(i+1) {
			t.Fatalf("event %d sequence = %d, want %d", i, event.Sequence, i+1)
		}
		if event.RunID != "run-events" || event.AttemptID != "attempt-events" {
			t.Fatalf("event %d identity = %q/%q", i, event.RunID, event.AttemptID)
		}
		if event.SpecDigest != request.Spec.Digest() {
			t.Fatalf("event %d spec digest = %q, want %q", i, event.SpecDigest, request.Spec.Digest())
		}
		if event.Type == model.RunEventStageStarted {
			gotStages = append(gotStages, event.Stage)
		}
	}
	if !reflect.DeepEqual(gotStages, wantStages) {
		t.Fatalf("stage order = %#v, want %#v", gotStages, wantStages)
	}
	if len(events) != 2+2*len(wantStages) {
		t.Fatalf("event count = %d, want %d", len(events), 2+2*len(wantStages))
	}
	if events[0].Type != model.RunEventStarted {
		t.Fatalf("first event = %#v, want run_started", events[0])
	}
	if last := events[len(events)-1]; last.Type != model.RunEventFinished || last.Status != model.DrillStatusPassed {
		t.Fatalf("last event = %#v, want passed run_finished", last)
	}
}

func TestEngineKeepsSpecDigestAcrossDistinctAttempts(t *testing.T) {
	targetSpec := testWALGTarget()
	recovery := model.RecoveryTarget{Type: model.RecoveryTargetLatest}
	request := nativeRequest(model.ProviderWALG, targetSpec, recovery)
	request.ID = "logical-run"

	runAttempt := func(attemptID string) model.DrillResult {
		provider := &fakeProvider{
			catalog: model.BackupCatalog{
				Provider: model.ProviderWALG,
				Backups:  []model.Backup{availableBackup(model.ProviderWALG, "base_1")},
			},
			plan: testRestorePlan(model.ProviderWALG, "base_1", targetSpec, recovery, "restore"),
		}
		attempt := request
		attempt.AttemptID = attemptID
		result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(),
			Source:           provider,
			CatalogValidator: provider,
			Planner:          provider,
			Target:           &fakeTarget{},
			Probes:           []Probe{passingProbe()},
		}).Run(context.Background(), attempt)
		if err != nil {
			t.Fatalf("Run(%s) error = %v", attemptID, err)
		}
		return result
	}

	first := runAttempt("attempt-1")
	second := runAttempt("attempt-2")
	if first.ID != second.ID || first.SpecDigest != second.SpecDigest {
		t.Fatalf("retry identity drifted: first=%q/%q second=%q/%q", first.ID, first.SpecDigest, second.ID, second.SpecDigest)
	}
	if first.AttemptID == second.AttemptID {
		t.Fatalf("distinct attempts share attempt id %q", first.AttemptID)
	}
}

func TestEngineRunStopsBeforeStageOperationWhenEventDeliveryFails(t *testing.T) {
	wantErr := errors.New("journal unavailable")
	provider := &fakeProvider{
		catalog: model.BackupCatalog{Provider: model.ProviderWALG},
	}
	target := &fakeTarget{}
	sink := &fakeSink{}
	request := nativeRequest(model.ProviderWALG, model.TargetSpec{Type: model.RestoreTargetLocal}, model.RecoveryTarget{Type: model.RecoveryTargetLatest})
	request.ID = "event-failure"

	result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Probes:           []Probe{passingProbe()},
		Sink:             sink,
		EventSink: EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
			if event.Type == model.RunEventStageStarted && event.Stage == model.DrillStageBackupDiscovery {
				return wantErr
			}
			return nil
		}),
	}).Run(context.Background(), request)
	if !errors.Is(err, wantErr) {
		t.Fatalf("Run() error = %v, want event sink failure", err)
	}
	if result.ID != "" {
		t.Fatal("uncommitted failure escaped as a report")
	}
	if len(provider.calls) != 0 {
		t.Fatalf("provider calls = %#v, want none", provider.calls)
	}
	if sink.called {
		t.Fatal("published despite unresolved event prefix")
	}
}

func TestDrillIDPreservesExplicitValueAndIsNanosecondUnique(t *testing.T) {
	startedAt := time.Date(2026, 7, 20, 12, 34, 56, 123456789, time.UTC)

	if got, want := drillID("explicit-id", startedAt), "explicit-id"; got != want {
		t.Fatalf("drillID() = %q, want %q", got, want)
	}
	if got, want := drillID("", startedAt), "drill-20260720T123456.123456789Z"; got != want {
		t.Fatalf("drillID() = %q, want %q", got, want)
	}
	if first, second := drillID("", startedAt), drillID("", startedAt.Add(time.Nanosecond)); first == second {
		t.Fatalf("generated drill IDs must distinguish concurrent starts, both were %q", first)
	}
}

func TestEngineStopsBeforeDiscoveryOnPreflightFailure(t *testing.T) {
	provider := &fakeProvider{catalog: model.BackupCatalog{Provider: model.ProviderWALG}}
	target := &fakeTarget{}
	sink := &fakeSink{}
	preflight := &fakePreflight{report: model.CheckReport{
		Checks:   []model.Check{{Name: "tool.wal-g", Status: model.CheckStatusFailed, Message: "not found"}},
		Evidence: []model.EvidenceRecord{testEvidence("preflight")},
	}}

	result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Preflight:        preflight,
		Probes:           []Probe{passingProbe()},
		Sink:             sink,
	}).Run(context.Background(), nativeRequest(model.ProviderWALG, model.TargetSpec{Type: model.RestoreTargetLocal}, model.RecoveryTarget{Type: model.RecoveryTargetLatest}))

	if err == nil || !strings.Contains(err.Error(), "preflight failed") {
		t.Fatalf("expected preflight failure, got %v", err)
	}
	if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != model.DrillStagePreflight {
		t.Fatalf("unexpected preflight result %#v", result)
	}
	if len(provider.calls) != 0 || len(target.calls) != 0 {
		t.Fatalf("preflight failure must stop before external drill work: provider=%#v target=%#v", provider.calls, target.calls)
	}
	if !sink.called || !hasEvidence(sink.result.Evidence, "preflight") {
		t.Fatalf("expected durable preflight failure, got %#v", sink.result)
	}
}

func TestEngineCleansUpAndWritesFailureOnRestoreStepError(t *testing.T) {
	provider := &fakeProvider{
		catalog: model.BackupCatalog{
			Provider: model.ProviderWALG,
			Backups:  []model.Backup{availableBackup(model.ProviderWALG, "base_1")},
		},
		plan: testRestorePlan(model.ProviderWALG, "base_1", testWALGTarget(), model.RecoveryTarget{Type: model.RecoveryTargetLatest}, "fetch", "recover"),
	}
	target := &fakeTarget{
		executeErrStep:  "recover",
		destroyEvidence: []model.EvidenceRecord{testEvidence("cleanup")},
	}
	sink := &fakeSink{}

	result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Probes:           []Probe{passingProbe()},
		Sink:             sink,
		Clock:            fixedClock("2025-01-04T00:00:00Z"),
	}).Run(context.Background(), nativeRequest(model.ProviderWALG, testWALGTarget(), model.RecoveryTarget{Type: model.RecoveryTargetLatest}))

	if err == nil || !strings.Contains(err.Error(), `execute restore step "recover"`) {
		t.Fatalf("expected restore step error, got %v", err)
	}
	if result.Status != model.DrillStatusFailed {
		t.Fatalf("expected failed status, got %q", result.Status)
	}
	if result.Failure == nil || result.Failure.Stage != model.DrillStageRestoreExecution {
		t.Fatalf("expected restore execution failure, got %#v", result.Failure)
	}
	if got, want := target.calls, []string{"prepare", "execute:fetch", "execute:recover", "destroy"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected target calls: got %#v want %#v", got, want)
	}
	if !hasEvidence(result.Evidence, "cleanup") {
		t.Fatalf("expected cleanup evidence, got %#v", evidenceIDs(result.Evidence))
	}
	if !sink.called || sink.result.Status != model.DrillStatusFailed {
		t.Fatalf("expected failed result written to sink, got called=%v status=%q", sink.called, sink.result.Status)
	}
}

func TestEngineCleansUpAndFailsOnProbeFailure(t *testing.T) {
	provider := &fakeProvider{
		catalog: model.BackupCatalog{
			Provider: model.ProviderBarman,
			Backups:  []model.Backup{availableBackup(model.ProviderBarman, "main/1")},
		},
		plan: testRestorePlan(model.ProviderBarman, "main/1", model.TargetSpec{Type: model.RestoreTargetLocal}, model.RecoveryTarget{Type: model.RecoveryTargetLatest}, "restore"),
	}
	target := &fakeTarget{
		destroyEvidence: []model.EvidenceRecord{testEvidence("cleanup")},
	}
	probe := &fakeProbe{
		probeType: model.ProbeSQL,
		report: model.CheckReport{
			Checks: []model.Check{{Name: "application_invariant", Probe: model.ProbeSQL, Status: model.CheckStatusFailed}},
		},
	}
	sink := &fakeSink{}

	result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Probes:           []Probe{probe},
		Sink:             sink,
		Clock:            fixedClock("2025-01-04T00:00:00Z"),
	}).Run(context.Background(), nativeRequest(model.ProviderBarman, model.TargetSpec{Type: model.RestoreTargetLocal}, model.RecoveryTarget{Type: model.RecoveryTargetLatest}))

	if err == nil || !strings.Contains(err.Error(), "one or more probes failed") {
		t.Fatalf("expected probe failure error, got %v", err)
	}
	if result.Status != model.DrillStatusFailed {
		t.Fatalf("expected failed status, got %q", result.Status)
	}
	if result.Failure == nil || result.Failure.Stage != model.DrillStageProbeExecution {
		t.Fatalf("expected probe execution failure, got %#v", result.Failure)
	}
	if got, want := target.calls, []string{"prepare", "execute:restore", "start", "verify-recovery", "destroy"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected target calls: got %#v want %#v", got, want)
	}
	if !sink.called || sink.result.Status != model.DrillStatusFailed {
		t.Fatalf("expected failed result written to sink, got called=%v status=%q", sink.called, sink.result.Status)
	}
}

func TestEngineFailsClosedBeforeProbesWhenRecoveryTargetIsNotProven(t *testing.T) {
	provider := &fakeProvider{
		catalog: model.BackupCatalog{
			Provider: model.ProviderWALG,
			Backups:  []model.Backup{availableBackup(model.ProviderWALG, "base_1")},
		},
		plan: testRestorePlan(
			model.ProviderWALG,
			"base_1",
			testWALGTarget(),
			model.RecoveryTarget{Type: model.RecoveryTargetLatest},
			"restore",
		),
	}
	target := &fakeTarget{
		verifyReport: model.CheckReport{Checks: []model.Check{{
			Name:    recoveryproof.CheckName,
			Status:  model.CheckStatusFailed,
			Message: "latest recovery is still in progress",
		}}},
		destroyEvidence: []model.EvidenceRecord{testEvidence("cleanup")},
	}
	probe := &fakeProbe{probeType: model.ProbeSQL}
	sink := &fakeSink{}

	result, err := nativeEngineForTest(Engine{
		Checkpoints:      checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Probes:           []Probe{probe},
		Sink:             sink,
	}).Run(
		context.Background(),
		nativeRequest(
			model.ProviderWALG,
			testWALGTarget(),
			model.RecoveryTarget{Type: model.RecoveryTargetLatest},
		),
	)

	if err == nil || !strings.Contains(err.Error(), "recovery target proof check did not pass") {
		t.Fatalf("expected recovery target proof failure, got %v", err)
	}
	if result.Status != model.DrillStatusFailed ||
		result.Failure == nil ||
		result.Failure.Stage != model.DrillStageProbeExecution {
		t.Fatalf("unexpected recovery proof failure result %#v", result)
	}
	if probe.calls != 0 {
		t.Fatalf("ordinary probes ran after failed recovery proof: %d calls", probe.calls)
	}
	if got, want := target.calls, []string{
		"prepare",
		"execute:restore",
		"start",
		"verify-recovery",
		"destroy",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected target calls: got %#v want %#v", got, want)
	}
	if !hasEvidence(result.Evidence, "cleanup") {
		t.Fatalf("failed recovery proof did not retain cleanup evidence: %#v", result.Evidence)
	}
	if !sink.called || sink.result.Status != model.DrillStatusFailed {
		t.Fatalf("failed recovery proof was not persisted: %#v", sink)
	}
}

func TestEngineFailsWhenProbeReturnsNoChecks(t *testing.T) {
	provider := &fakeProvider{
		catalog: model.BackupCatalog{
			Provider: model.ProviderWALG,
			Backups:  []model.Backup{availableBackup(model.ProviderWALG, "base_1")},
		},
		plan: testRestorePlan(model.ProviderWALG, "base_1", testWALGTarget(), model.RecoveryTarget{Type: model.RecoveryTargetLatest}, "restore"),
	}
	target := &fakeTarget{destroyEvidence: []model.EvidenceRecord{testEvidence("cleanup")}}
	sink := &fakeSink{}

	result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Probes:           []Probe{&fakeProbe{probeType: model.ProbeSQL}},
		Sink:             sink,
	}).Run(context.Background(), nativeRequest(model.ProviderWALG, testWALGTarget(), model.RecoveryTarget{Type: model.RecoveryTargetLatest}))

	if err == nil || !strings.Contains(err.Error(), "one or more probes failed") {
		t.Fatalf("expected empty probe report failure, got %v", err)
	}
	if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != model.DrillStageProbeExecution {
		t.Fatalf("unexpected empty probe result %#v", result)
	}
	if len(result.Checks) == 0 || result.Checks[len(result.Checks)-1].Status != model.CheckStatusFailed || result.Checks[len(result.Checks)-1].Message != "invalid probe report: report returned no checks" {
		t.Fatalf("expected synthesized failed check, got %#v", result.Checks)
	}
	if got, want := target.calls, []string{"prepare", "execute:restore", "start", "verify-recovery", "destroy"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected target calls: got %#v want %#v", got, want)
	}
	if !sink.called || sink.result.Status != model.DrillStatusFailed {
		t.Fatalf("expected durable failed result, got called=%v result=%#v", sink.called, sink.result)
	}
}

func TestEngineRejectsMalformedCatalogBeforeSelection(t *testing.T) {
	tests := []struct {
		name     string
		provider model.ProviderType
		catalog  model.BackupCatalog
		want     string
	}{
		{
			name:     "provider mismatch",
			provider: model.ProviderWALG,
			catalog:  model.BackupCatalog{Provider: model.ProviderBarman},
			want:     "does not match adapter provider",
		},
		{
			name:     "backup provider mismatch",
			provider: model.ProviderWALG,
			catalog: model.BackupCatalog{Provider: model.ProviderWALG, Backups: []model.Backup{{
				ID:         "wal-g:base_1",
				Provider:   model.ProviderBarman,
				ProviderID: "base_1",
				Kind:       model.BackupKindFull,
				Status:     model.BackupStatusAvailable,
			}}},
			want: "does not match catalog provider",
		},
		{
			name:     "duplicate id",
			provider: model.ProviderWALG,
			catalog: model.BackupCatalog{Provider: model.ProviderWALG, Backups: []model.Backup{
				availableBackup(model.ProviderWALG, "base_1"),
				availableBackup(model.ProviderWALG, "base_1"),
			}},
			want: "duplicate backup id",
		},
		{
			name:     "unknown status value",
			provider: model.ProviderWALG,
			catalog: model.BackupCatalog{Provider: model.ProviderWALG, Backups: []model.Backup{{
				ID:         "wal-g:base_1",
				Provider:   model.ProviderWALG,
				ProviderID: "base_1",
				Kind:       model.BackupKindFull,
				Status:     "future-status",
			}}},
			want: "unsupported status",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := &fakeProvider{providerType: tt.provider, catalog: tt.catalog}
			target := &fakeTarget{}
			sink := &fakeSink{}

			result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(), Source: provider, CatalogValidator: provider, Planner: provider, Target: target, Probes: []Probe{passingProbe()}, Sink: sink}).Run(
				context.Background(),
				nativeRequest(tt.provider, model.TargetSpec{Type: model.RestoreTargetLocal}, model.RecoveryTarget{Type: model.RecoveryTargetLatest}),
			)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected %q protocol error, got %v", tt.want, err)
			}
			if result.Failure == nil || result.Failure.Stage != model.DrillStageBackupDiscovery {
				t.Fatalf("unexpected protocol failure %#v", result.Failure)
			}
			if got, want := provider.calls, []string{"discover"}; !reflect.DeepEqual(got, want) || len(target.calls) != 0 {
				t.Fatalf("malformed catalog crossed boundary: provider=%#v target=%#v", provider.calls, target.calls)
			}
			if !sink.called || sink.result.Status != model.DrillStatusFailed {
				t.Fatalf("expected durable protocol failure, got called=%v result=%#v", sink.called, sink.result)
			}
		})
	}
}

func TestEngineRejectsSelectedBackupOutsideCatalog(t *testing.T) {
	provider := &fakeProvider{
		catalog: model.BackupCatalog{
			Provider: model.ProviderWALG,
			Backups:  []model.Backup{availableBackup(model.ProviderWALG, "base_1")},
		},
	}
	target := &fakeTarget{}
	sink := &fakeSink{}

	result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(), Source: provider, CatalogValidator: provider, Planner: provider, Target: target, Probes: []Probe{passingProbe()}, Sink: sink}).Run(
		context.Background(),
		nativeRequestFor(
			"test-cluster",
			model.ProviderWALG,
			model.TargetSpec{Type: model.RestoreTargetLocal},
			model.RecoveryTarget{Type: model.RecoveryTargetLatest},
			model.BackupSelection{Type: model.BackupSelectionByID, BackupID: "wal-g:not-discovered"},
		),
	)

	if err == nil || !strings.Contains(err.Error(), "not in the wal-g catalog") {
		t.Fatalf("expected canonical selection error, got %v", err)
	}
	if result.Failure == nil || result.Failure.Stage != model.DrillStageBackupSelection {
		t.Fatalf("unexpected selector failure %#v", result.Failure)
	}
	if got, want := provider.calls, []string{"discover"}; !reflect.DeepEqual(got, want) || len(target.calls) != 0 {
		t.Fatalf("invalid selection crossed boundary: provider=%#v target=%#v", provider.calls, target.calls)
	}
}

func TestEngineRejectsMalformedCatalogCheckReport(t *testing.T) {
	tests := []struct {
		name   string
		report model.CheckReport
		want   string
	}{
		{name: "empty", report: model.CheckReport{Checks: []model.Check{}}, want: "report returned no checks"},
		{name: "missing name", report: model.CheckReport{Checks: []model.Check{{Status: model.CheckStatusPassed}}}, want: "name is required"},
		{name: "unknown status", report: model.CheckReport{Checks: []model.Check{{Name: "catalog", Status: model.CheckStatusUnknown}}}, want: "non-terminal status"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := &fakeProvider{
				catalog: model.BackupCatalog{
					Provider: model.ProviderWALG,
					Backups:  []model.Backup{availableBackup(model.ProviderWALG, "base_1")},
				},
				validateReport: tt.report,
			}
			target := &fakeTarget{}

			result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(), Source: provider, CatalogValidator: provider, Planner: provider, Target: target, Probes: []Probe{passingProbe()}}).Run(
				context.Background(),
				nativeRequest(model.ProviderWALG, model.TargetSpec{Type: model.RestoreTargetLocal}, model.RecoveryTarget{Type: model.RecoveryTargetLatest}),
			)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected %q check protocol error, got %v", tt.want, err)
			}
			if result.Failure == nil || result.Failure.Stage != model.DrillStageCatalogValidation {
				t.Fatalf("unexpected check report failure %#v", result.Failure)
			}
			if got, want := provider.calls, []string{"discover", "validate"}; !reflect.DeepEqual(got, want) || len(target.calls) != 0 {
				t.Fatalf("malformed checks crossed boundary: provider=%#v target=%#v", provider.calls, target.calls)
			}
		})
	}
}

func TestEngineRejectsUnprovenCatalogValidationBeforeTargetMutation(t *testing.T) {
	tests := []struct {
		name   string
		report model.CheckReport
	}{
		{
			name: "skipped only",
			report: model.CheckReport{Checks: []model.Check{{
				Name:   "wal-g-catalog-validation",
				Status: model.CheckStatusSkipped,
			}}},
		},
		{
			name: "passed without command evidence",
			report: model.CheckReport{Checks: []model.Check{{
				Name:   "wal-g-catalog-validation",
				Status: model.CheckStatusPassed,
				Attributes: map[string]string{
					"operation":          "wal-verify",
					"wal_verify_status":  "OK",
					"check":              "integrity",
					"scope":              "selected_backup",
					"backup_provider_id": "base_1",
				},
			}}},
		},
		{
			name: "current cluster is not selected backup proof",
			report: model.CheckReport{
				Checks: []model.Check{{
					Name:        "wal-g-catalog-validation",
					Status:      model.CheckStatusPassed,
					EvidenceIDs: []string{"wal-verify"},
					Attributes: map[string]string{
						"operation": "wal-verify",
						"scope":     "current_cluster",
					},
				}},
				Evidence: []model.EvidenceRecord{
					testCommandEvidence("wal-verify", string(model.ProviderWALG), "wal-verify"),
				},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			provider := &fakeProvider{
				catalog: model.BackupCatalog{
					Provider: model.ProviderWALG,
					Backups:  []model.Backup{availableBackup(model.ProviderWALG, "base_1")},
				},
				validateReport: test.report,
			}
			target := &fakeTarget{}
			result, err := nativeEngineForTest(Engine{
				Source:           provider,
				CatalogValidator: provider,
				Planner:          provider,
				Target:           target,
				Probes:           []Probe{passingProbe()},
				Checkpoints:      checkpoint.NewMemoryStore(),
			}).Run(
				context.Background(),
				nativeRequest(
					model.ProviderWALG,
					model.TargetSpec{Type: model.RestoreTargetLocal},
					model.RecoveryTarget{Type: model.RecoveryTargetLatest},
				),
			)
			if err == nil || !strings.Contains(err.Error(), "enable selected-backup provider validation") {
				t.Fatalf("Engine.Run() error = %v, want canonical catalog proof failure", err)
			}
			if result.Failure == nil || result.Failure.Stage != model.DrillStageCatalogValidation {
				t.Fatalf("failure = %#v, want catalog_validation", result.Failure)
			}
			if len(target.calls) != 0 {
				t.Fatalf("catalog proof failure mutated target: %#v", target.calls)
			}
		})
	}
}

func TestEngineRejectsMalformedRestorePlanBeforeTargetMutation(t *testing.T) {
	targetSpec := model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: "/tmp/pgdrill"}
	recovery := model.RecoveryTarget{Type: model.RecoveryTargetLatest}
	tests := []struct {
		name   string
		mutate func(*model.RestorePlan)
		want   string
	}{
		{name: "provider", mutate: func(plan *model.RestorePlan) { plan.Provider = model.ProviderBarman }, want: "plan provider"},
		{name: "backup", mutate: func(plan *model.RestorePlan) { plan.BackupID = "wal-g:other" }, want: "plan backup_id"},
		{name: "target", mutate: func(plan *model.RestorePlan) { plan.Target.WorkDir = "/tmp/other" }, want: "plan target"},
		{name: "recovery", mutate: func(plan *model.RestorePlan) { plan.RecoveryTarget.Type = model.RecoveryTargetImmediate }, want: "plan recovery_target"},
		{name: "runtime", mutate: func(plan *model.RestorePlan) { plan.Runtime.DataDirectory = "" }, want: "runtime data_directory"},
		{name: "steps", mutate: func(plan *model.RestorePlan) { plan.Steps = nil }, want: "no restore steps"},
		{name: "step whitespace", mutate: func(plan *model.RestorePlan) { plan.Steps[0].Name = " restore " }, want: "surrounding whitespace"},
		{name: "step oversized", mutate: func(plan *model.RestorePlan) { plan.Steps[0].Name = strings.Repeat("x", 257) }, want: "exceeds 256 bytes"},
		{name: "step invalid utf8", mutate: func(plan *model.RestorePlan) { plan.Steps[0].Name = string([]byte{0xff}) }, want: "valid UTF-8"},
		{name: "empty step", mutate: func(plan *model.RestorePlan) { plan.Steps[0].Command = nil }, want: "has no command or file operations"},
		{name: "unknown tool", mutate: func(plan *model.RestorePlan) { plan.Steps[0].Command.Tool = "future-tool" }, want: "unsupported command tool"},
		{name: "duplicate step", mutate: func(plan *model.RestorePlan) { plan.Steps = append(plan.Steps, plan.Steps[0]) }, want: "duplicate restore step"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan := testRestorePlan(model.ProviderWALG, "base_1", targetSpec, recovery, "restore")
			tt.mutate(&plan)
			provider := &fakeProvider{
				catalog: model.BackupCatalog{
					Provider: model.ProviderWALG,
					Backups:  []model.Backup{availableBackup(model.ProviderWALG, "base_1")},
				},
				plan: plan,
			}
			target := &fakeTarget{}

			result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(), Source: provider, CatalogValidator: provider, Planner: provider, Target: target, Probes: []Probe{passingProbe()}}).Run(
				context.Background(),
				nativeRequest(model.ProviderWALG, targetSpec, recovery),
			)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected %q plan protocol error, got %v", tt.want, err)
			}
			if result.Failure == nil || result.Failure.Stage != model.DrillStageRestorePlanning {
				t.Fatalf("unexpected restore plan failure %#v", result.Failure)
			}
			if got, want := provider.calls, []string{"discover", "validate", "plan"}; !reflect.DeepEqual(got, want) || len(target.calls) != 0 {
				t.Fatalf("malformed plan crossed mutation boundary: provider=%#v target=%#v", provider.calls, target.calls)
			}
		})
	}
}

func TestEngineRejectsTargetImplementationMismatchBeforePreflight(t *testing.T) {
	provider := &fakeProvider{catalog: model.BackupCatalog{Provider: model.ProviderWALG}}
	target := &fakeTarget{}
	preflight := &fakePreflight{}

	result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(), Source: provider, CatalogValidator: provider, Planner: provider, Target: target, Preflight: preflight, Probes: []Probe{passingProbe()}}).Run(
		context.Background(),
		nativeRequest(model.ProviderWALG, model.TargetSpec{Type: model.RestoreTargetKubernetes}, model.RecoveryTarget{Type: model.RecoveryTargetLatest}),
	)

	if err == nil || !strings.Contains(err.Error(), "does not match drill spec target type") {
		t.Fatalf("expected target type protocol error, got %v", err)
	}
	if result.Failure == nil || result.Failure.Stage != model.DrillStageRequestValidation {
		t.Fatalf("unexpected target mismatch failure %#v", result.Failure)
	}
	if preflight.called || len(provider.calls) != 0 || len(target.calls) != 0 {
		t.Fatalf("target mismatch crossed request boundary: preflight=%v provider=%#v target=%#v", preflight.called, provider.calls, target.calls)
	}
}

func TestEngineSnapshotsAndValidatesProviderIdentityBeforePreflight(t *testing.T) {
	provider := &changingTypeProvider{
		fakeProvider: fakeProvider{providerType: "future-provider"},
	}
	target := &fakeTarget{}
	preflight := &fakePreflight{}
	sink := &fakeSink{}

	result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Preflight:        preflight,
		Probes:           []Probe{passingProbe()},
		Sink:             sink,
	}).Run(context.Background(), nativeRequest(model.ProviderWALG, model.TargetSpec{Type: model.RestoreTargetLocal}, model.RecoveryTarget{Type: model.RecoveryTargetLatest}))

	if err == nil || !strings.Contains(err.Error(), "provider type") {
		t.Fatalf("Run() error = %v, want provider identity error", err)
	}
	if provider.typeCalls != 1 {
		t.Fatalf("Provider.Type() calls = %d, want one immutable snapshot", provider.typeCalls)
	}
	if result.Provider != model.ProviderWALG || result.Failure == nil || result.Failure.Stage != model.DrillStageRequestValidation {
		t.Fatalf("unexpected result %#v", result)
	}
	if preflight.called || len(provider.calls) != 0 || len(target.calls) != 0 {
		t.Fatalf("invalid provider crossed request boundary: preflight=%v provider=%#v target=%#v", preflight.called, provider.calls, target.calls)
	}
	if !sink.called || sink.result.Provider != model.ProviderWALG {
		t.Fatalf("canonical failure result was not persisted: %#v", sink)
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("ValidateProduced(unknown provider failure) error = %v", err)
	}
	if err := report.ValidateReaderContract(result); err != nil {
		t.Fatalf("ValidateReaderContract(unknown provider failure) error = %v", err)
	}
}

func TestEngineUsesRequestedProviderIdentityForImplementationMismatchFailure(t *testing.T) {
	provider := &changingTypeProvider{
		fakeProvider: fakeProvider{providerType: model.ProviderBarman},
	}
	target := &fakeTarget{}
	preflight := &fakePreflight{}
	sink := &fakeSink{}

	result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Preflight:        preflight,
		Probes:           []Probe{passingProbe()},
		Sink:             sink,
	}).Run(context.Background(), nativeRequest(model.ProviderWALG, model.TargetSpec{Type: model.RestoreTargetLocal}, model.RecoveryTarget{Type: model.RecoveryTargetLatest}))

	if err == nil || !strings.Contains(err.Error(), "does not match drill spec provider") {
		t.Fatalf("Run() error = %v, want provider implementation mismatch", err)
	}
	if provider.typeCalls != 1 {
		t.Fatalf("Provider.Type() calls = %d, want one immutable snapshot", provider.typeCalls)
	}
	if result.Provider != model.ProviderWALG || result.Failure == nil || result.Failure.Stage != model.DrillStageRequestValidation {
		t.Fatalf("unexpected result %#v", result)
	}
	if preflight.called || len(provider.calls) != 0 || len(target.calls) != 0 {
		t.Fatalf("provider mismatch crossed request boundary: preflight=%v provider=%#v target=%#v", preflight.called, provider.calls, target.calls)
	}
	if !sink.called || !reflect.DeepEqual(sink.result, result) {
		t.Fatalf("canonical mismatch failure was not persisted: %#v", sink)
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("ValidateProduced(provider mismatch failure) error = %v", err)
	}
	if err := report.ValidateReaderContract(result); err != nil {
		t.Fatalf("ValidateReaderContract(provider mismatch failure) error = %v", err)
	}
}

func TestEngineCancellationUsesFinalizationContextForCleanupAndSink(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	provider := &fakeProvider{
		catalog: model.BackupCatalog{
			Provider: model.ProviderWALG,
			Backups:  []model.Backup{availableBackup(model.ProviderWALG, "base_1")},
		},
		plan: testRestorePlan(model.ProviderWALG, "base_1", testWALGTarget(), model.RecoveryTarget{Type: model.RecoveryTargetLatest}, "fetch"),
	}
	target := &fakeTarget{
		executeHook: func() error {
			cancel()
			return ctx.Err()
		},
		destroyEvidence: []model.EvidenceRecord{testEvidence("cleanup")},
	}
	sink := &fakeSink{}

	result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Probes:           []Probe{passingProbe()},
		Sink:             sink,
	}).Run(ctx, nativeRequest(model.ProviderWALG, testWALGTarget(), model.RecoveryTarget{Type: model.RecoveryTargetLatest}))

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation error, got %v", err)
	}
	if result.Status != model.DrillStatusAborted {
		t.Fatalf("expected aborted status, got %q", result.Status)
	}
	if result.Failure == nil || result.Failure.Stage != model.DrillStageRestoreExecution {
		t.Fatalf("expected restore execution cancellation, got %#v", result.Failure)
	}
	if got, want := target.calls, []string{"prepare", "execute:fetch", "destroy"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected target calls: got %#v want %#v", got, want)
	}
	if target.destroyContextErr != nil {
		t.Fatalf("cleanup inherited canceled context: %v", target.destroyContextErr)
	}
	if !hasEvidence(result.Evidence, "cleanup") {
		t.Fatalf("expected cleanup evidence, got %#v", evidenceIDs(result.Evidence))
	}
	if !sink.called || sink.contextErr != nil {
		t.Fatalf("expected sink with live context, got called=%v context_err=%v", sink.called, sink.contextErr)
	}
	if sink.result.Status != model.DrillStatusAborted {
		t.Fatalf("expected aborted result in sink, got %q", sink.result.Status)
	}
}

func TestEngineCancellationDuringCleanupCannotPass(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	provider := &fakeProvider{
		catalog: model.BackupCatalog{
			Provider: model.ProviderWALG,
			Backups:  []model.Backup{availableBackup(model.ProviderWALG, "base_1")},
		},
		plan: testRestorePlan(model.ProviderWALG, "base_1", testWALGTarget(), model.RecoveryTarget{Type: model.RecoveryTargetLatest}, "fetch"),
	}
	target := &fakeTarget{destroyHook: cancel}
	sink := &fakeSink{}

	result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Probes:           []Probe{passingProbe()},
		Sink:             sink,
	}).Run(ctx, nativeRequest(model.ProviderWALG, testWALGTarget(), model.RecoveryTarget{Type: model.RecoveryTargetLatest}))

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want cancellation", err)
	}
	if result.Status != model.DrillStatusAborted || result.Failure == nil || result.Failure.Stage != model.DrillStageTargetCleanup {
		t.Fatalf("unexpected result %#v", result)
	}
	if !sink.called || sink.result.Status != model.DrillStatusAborted {
		t.Fatalf("aborted cleanup result was not persisted: %#v", sink)
	}
}

func TestEngineCancellationFromCompletedCleanupEventCannotPass(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	provider := &fakeProvider{
		catalog: model.BackupCatalog{
			Provider: model.ProviderWALG,
			Backups:  []model.Backup{availableBackup(model.ProviderWALG, "base_1")},
		},
		plan: testRestorePlan(model.ProviderWALG, "base_1", testWALGTarget(), model.RecoveryTarget{Type: model.RecoveryTargetLatest}, "fetch"),
	}
	sink := &fakeSink{}
	eventSink := EventSinkFunc(func(_ context.Context, event model.RunEvent) error {
		if event.Type == model.RunEventStageCompleted && event.Stage == model.DrillStageTargetCleanup {
			cancel()
		}
		return nil
	})

	result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           &fakeTarget{},
		Probes:           []Probe{passingProbe()},
		Sink:             sink,
		EventSink:        eventSink,
	}).Run(ctx, nativeRequest(model.ProviderWALG, testWALGTarget(), model.RecoveryTarget{Type: model.RecoveryTargetLatest}))

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want late cancellation", err)
	}
	if result.Status != model.DrillStatusAborted || result.Failure == nil || result.Failure.Stage != model.DrillStageTargetCleanup {
		t.Fatalf("late cleanup cancellation produced %#v", result)
	}
	if !sink.called || sink.result.Status != model.DrillStatusAborted {
		t.Fatalf("aborted late-cancellation result was not persisted: %#v", sink)
	}
}

func TestEngineRejectsInvalidRecoveryTargetBeforeDiscovery(t *testing.T) {
	provider := &fakeProvider{catalog: model.BackupCatalog{Provider: model.ProviderWALG}}
	target := &fakeTarget{}
	sink := &fakeSink{}

	result, err := Engine{Checkpoints: checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Sink:             sink,
	}.Run(context.Background(), nativeRequest(
		model.ProviderWALG,
		model.TargetSpec{Type: model.RestoreTargetLocal},
		model.RecoveryTarget{
			Type:  model.RecoveryTargetTimestamp,
			Value: "2026-07-20 01:02:03",
		},
	))

	if err == nil || !strings.Contains(err.Error(), "invalid recovery target") {
		t.Fatalf("expected recovery target validation error, got %v", err)
	}
	if !reflect.DeepEqual(result, model.DrillResult{}) {
		t.Fatalf("invalid executable spec returned a report result %#v", result)
	}
	if len(provider.calls) != 0 || len(target.calls) != 0 {
		t.Fatalf("invalid target must fail before external work: provider=%#v target=%#v", provider.calls, target.calls)
	}
	if sink.called {
		t.Fatalf("invalid executable spec entered the report lifecycle: %#v", sink.result)
	}
}

func TestEngineRejectsInvalidTargetBeforePreflightAndDiscovery(t *testing.T) {
	provider := &fakeProvider{catalog: model.BackupCatalog{Provider: model.ProviderWALG}}
	baseTarget := &fakeTarget{}
	target := &validatingTarget{fakeTarget: baseTarget, err: errors.New("work_dir is not empty")}
	preflight := &fakePreflight{}
	sink := &fakeSink{}

	result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Preflight:        preflight,
		Sink:             sink,
	}).Run(context.Background(), nativeRequest(model.ProviderWALG, model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: "/tmp/existing"}, model.RecoveryTarget{Type: model.RecoveryTargetLatest}))

	if err == nil || !strings.Contains(err.Error(), "validate restore target") {
		t.Fatalf("expected target validation error, got %v", err)
	}
	if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != model.DrillStageRequestValidation {
		t.Fatalf("unexpected target validation result %#v", result)
	}
	if target.validateCalls != 1 || len(baseTarget.calls) != 0 {
		t.Fatalf("unexpected target calls: validate=%d lifecycle=%#v", target.validateCalls, baseTarget.calls)
	}
	if preflight.called || len(provider.calls) != 0 {
		t.Fatalf("invalid target must fail before external work: preflight=%v provider=%#v", preflight.called, provider.calls)
	}
	if !sink.called || sink.result.Status != model.DrillStatusFailed {
		t.Fatalf("expected durable failed result, got called=%v result=%#v", sink.called, sink.result)
	}
}

func TestEngineRejectsInvalidProbeSetBeforePreflightAndDiscovery(t *testing.T) {
	tests := []struct {
		name   string
		probes []Probe
		want   string
	}{
		{name: "missing", want: "at least one probe is required"},
		{name: "nil", probes: []Probe{nil}, want: "probe 0 is nil"},
		{name: "descriptor mismatch", probes: []Probe{&fakeProbe{
			probeType:  model.ProbeSQL,
			descriptor: model.ProbeDescriptor{Type: model.ProbeSQL, Name: "other"},
		}}, want: "does not match drill spec descriptor"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			provider := &fakeProvider{catalog: model.BackupCatalog{Provider: model.ProviderWALG}}
			target := &fakeTarget{}
			preflight := &fakePreflight{}
			sink := &fakeSink{}

			result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(),
				Source:           provider,
				CatalogValidator: provider,
				Planner:          provider,
				Target:           target,
				Preflight:        preflight,
				Probes:           test.probes,
				Sink:             sink,
			}).Run(context.Background(), nativeRequest(model.ProviderWALG, model.TargetSpec{Type: model.RestoreTargetLocal}, model.RecoveryTarget{Type: model.RecoveryTargetLatest}))

			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("expected %q error, got %v", test.want, err)
			}
			if result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != model.DrillStageRequestValidation {
				t.Fatalf("unexpected probe validation result %#v", result)
			}
			if preflight.called || len(provider.calls) != 0 || len(target.calls) != 0 {
				t.Fatalf("invalid probes must fail before external work: preflight=%v provider=%#v target=%#v", preflight.called, provider.calls, target.calls)
			}
			if !sink.called || sink.result.Status != model.DrillStatusFailed {
				t.Fatalf("expected durable failed result, got called=%v result=%#v", sink.called, sink.result)
			}
		})
	}
}

func TestEngineReturnsReportWriteFailure(t *testing.T) {
	provider := &fakeProvider{
		catalog: model.BackupCatalog{
			Provider: model.ProviderWALG,
			Backups:  []model.Backup{availableBackup(model.ProviderWALG, "base_1")},
		},
		plan: testRestorePlan(model.ProviderWALG, "base_1", testWALGTarget(), model.RecoveryTarget{Type: model.RecoveryTargetLatest}, "restore"),
	}
	sink := &fakeSink{err: errors.New("disk full")}

	result, err := nativeEngineForTest(Engine{Checkpoints: checkpoint.NewMemoryStore(),
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           &fakeTarget{},
		Probes:           []Probe{passingProbe()},
		Sink:             sink,
	}).Run(context.Background(), nativeRequest(model.ProviderWALG, testWALGTarget(), model.RecoveryTarget{Type: model.RecoveryTargetLatest}))

	if err == nil || !strings.Contains(err.Error(), "write evidence") {
		t.Fatalf("expected report write error, got %v", err)
	}
	if result.Status != model.DrillStatusPassed || result.Failure != nil {
		t.Fatalf("delivery changed verdict: %s", result.Status)
	}
}

func TestEngineRejectsImpossibleProbeEvidenceCapacityBeforeMutation(t *testing.T) {
	evidence := make([]model.EvidenceRecord, model.MaxEvidenceRecordsPerReport-2)
	for index := range evidence {
		evidence[index] = testEvidence(fmt.Sprintf("catalog-%d", index))
	}
	provider := &fakeProvider{catalog: model.BackupCatalog{
		Provider: model.ProviderWALG,
		Backups: []model.Backup{{
			ID:         "wal-g:base",
			Provider:   model.ProviderWALG,
			ProviderID: "base",
			Kind:       model.BackupKindFull,
			Status:     model.BackupStatusAvailable,
		}},
		Evidence: evidence,
	}}
	target := &fakeTarget{}

	_, err := nativeEngineForTest(Engine{
		Source:           provider,
		CatalogValidator: provider,
		Planner:          provider,
		Target:           target,
		Probes:           []Probe{passingProbe()},
		Checkpoints:      checkpoint.NewMemoryStore(),
	}).Run(
		context.Background(),
		nativeRequest(
			model.ProviderWALG,
			model.TargetSpec{Type: model.RestoreTargetLocal},
			model.RecoveryTarget{Type: model.RecoveryTargetLatest},
		),
	)
	if err == nil || !strings.Contains(err.Error(), "evidence exceed maximum count") {
		t.Fatalf("Engine.Run() error = %v, want evidence-capacity rejection", err)
	}
	if len(target.calls) != 0 {
		t.Fatalf("capacity failure mutated target: %#v", target.calls)
	}
}

type fakeBackupSource struct {
	catalog       model.BackupCatalog
	discoverCalls int
	evidenceClock func() time.Time
}

func (s *fakeBackupSource) Type() model.ProviderType {
	return s.catalog.Provider
}

func (s *fakeBackupSource) DiscoverBackups(context.Context) (model.BackupCatalog, error) {
	s.discoverCalls++
	return catalogWithTestDiscoveryEvidence(s.catalog, s.catalog.Provider, s.evidenceClock), nil
}

type fakeCatalogValidator struct {
	report model.CheckReport
	calls  int
}

func (v *fakeCatalogValidator) ValidateCatalog(context.Context, model.BackupCatalog, model.Backup, model.RecoveryTarget) (model.CheckReport, error) {
	v.calls++
	return v.report, nil
}

type fakeRestorePlanner struct {
	plan  model.RestorePlan
	calls int
}

func (p *fakeRestorePlanner) PlanRestore(context.Context, model.Backup, model.RecoveryTarget, model.TargetSpec) (model.RestorePlan, error) {
	p.calls++
	return p.plan, nil
}

type fakeProvider struct {
	providerType   model.ProviderType
	catalog        model.BackupCatalog
	validateReport model.CheckReport
	plan           model.RestorePlan
	discoverErr    error
	validateErr    error
	planErr        error
	calls          []string
	evidenceClock  func() time.Time
}

type changingTypeProvider struct {
	fakeProvider
	typeCalls int
}

func (p *changingTypeProvider) Type() model.ProviderType {
	p.typeCalls++
	return p.fakeProvider.Type()
}

func passingProbe() Probe {
	return &fakeProbe{
		probeType: model.ProbeSQL,
		report: model.CheckReport{
			Checks: []model.Check{{
				Name:        "select_1",
				Probe:       model.ProbeSQL,
				Status:      model.CheckStatusPassed,
				EvidenceIDs: []string{"probe:select-1"},
			}},
			Evidence: []model.EvidenceRecord{testEvidence("probe:select-1")},
		},
	}
}

type fakePreflight struct {
	report model.CheckReport
	err    error
	called bool
}

func (p *fakePreflight) Check(context.Context) (model.CheckReport, error) {
	p.called = true
	return p.report, p.err
}

func (p *fakeProvider) Type() model.ProviderType {
	if p.providerType != "" {
		return p.providerType
	}
	return p.catalog.Provider
}

func (p *fakeProvider) DiscoverBackups(context.Context) (model.BackupCatalog, error) {
	p.calls = append(p.calls, "discover")
	return catalogWithTestDiscoveryEvidence(p.catalog, p.Type(), p.evidenceClock), p.discoverErr
}

func catalogWithTestDiscoveryEvidence(
	catalog model.BackupCatalog,
	provider model.ProviderType,
	clock func() time.Time,
) model.BackupCatalog {
	if catalog.Evidence != nil {
		return catalog
	}
	if provider == model.ProviderWALG {
		catalog.Evidence = []model.EvidenceRecord{
			testWALGDiscovery("backup-discovery", catalog.Backups, clockOrNow(clock)().UTC()),
		}
		return catalog
	}
	operation := expectedBackupDiscoveryOperation(provider)
	if provider == model.ProviderBarman {
		operation = "list-backups"
	}
	catalog.Evidence = []model.EvidenceRecord{
		testCommandEvidenceAt("backup-discovery", string(provider), operation, clockOrNow(clock)().UTC()),
	}
	return catalog
}

func (p *fakeProvider) ValidateCatalog(_ context.Context, _ model.BackupCatalog, backup model.Backup, _ model.RecoveryTarget) (model.CheckReport, error) {
	p.calls = append(p.calls, "validate")
	if p.validateReport.Checks == nil && p.validateReport.Evidence == nil && p.validateErr == nil {
		provider := p.Type()
		operation := ""
		check := model.Check{
			Name:        "provider-validation",
			Status:      model.CheckStatusPassed,
			EvidenceIDs: []string{"provider-validation"},
			Attributes:  map[string]string{},
		}
		switch provider {
		case model.ProviderWALG:
			operation = "wal-verify"
			check.Attributes["check"] = "integrity"
			check.Attributes["wal_verify_status"] = "OK"
			check.Attributes["operation"] = operation
			check.Attributes["scope"] = "selected_backup"
			check.Attributes["backup_provider_id"] = backup.ProviderID
		case model.ProviderBarman:
			operation = "barman-show-backup"
			check.Attributes["operation"] = operation
			check.Attributes["backup_provider_id"] = backup.ProviderID
		case model.ProviderPGBackRest:
			operation = "verify"
			check.Attributes["operation"] = "pgbackrest-verify"
			check.Attributes["backup_provider_id"] = backup.ProviderID
		case model.ProviderPGProbackup:
			operation = "validate"
			check.Attributes["operation"] = operation
			check.Attributes["backup_provider_id"] = backup.ProviderID
		}
		record := testCommandEvidenceAt("provider-validation", string(provider), operation, clockOrNow(p.evidenceClock)().UTC())
		if provider == model.ProviderWALG {
			record.Attributes["backup_provider_id"] = backup.ProviderID
			record.Command.Args[3] = backup.ProviderID
		}
		return model.CheckReport{
			Checks:   []model.Check{check},
			Evidence: []model.EvidenceRecord{record},
		}, nil
	}
	return p.validateReport, p.validateErr
}

func (p *fakeProvider) PlanRestore(context.Context, model.Backup, model.RecoveryTarget, model.TargetSpec) (model.RestorePlan, error) {
	p.calls = append(p.calls, "plan")
	plan := p.plan
	plan.Evidence = testEvidenceRecordsAt(plan.Evidence, clockOrNow(p.evidenceClock)().UTC())
	return plan, p.planErr
}

type fakeTarget struct {
	calls             []string
	executeErrStep    string
	executeHook       func() error
	prepareErr        error
	startErr          error
	destroyErr        error
	destroyHook       func()
	destroyContextErr error
	destroyEvidence   []model.EvidenceRecord
	reconciliation    model.OperationReconciliation
	reconcileErr      error
	operation         model.Operation
	verifyReport      model.CheckReport
	verifyErr         error
	evidenceClock     func() time.Time
	executeEvidence   func(model.RestoreStep, time.Time) []model.EvidenceRecord
	startEvidence     func(time.Time) []model.EvidenceRecord
}

type validatingTarget struct {
	*fakeTarget
	err           error
	validateCalls int
}

func (t *validatingTarget) Validate(context.Context, model.TargetSpec) error {
	t.validateCalls++
	return t.err
}

func (t *fakeTarget) Type() model.RestoreTargetType {
	return model.RestoreTargetLocal
}

func (t *fakeTarget) BindAttempt(model.AttemptContext) error {
	return nil
}

func (t *fakeTarget) BeginOperation(operation model.Operation) error {
	t.operation = operation
	return nil
}

func (t *fakeTarget) Reconcile(context.Context, model.OperationCheckpoint) (model.OperationReconciliation, error) {
	if t.reconciliation.Disposition != "" || t.reconcileErr != nil {
		return t.reconciliation, t.reconcileErr
	}
	return model.OperationReconciliation{Disposition: model.ReconciliationNotApplied}, nil
}

func (t *fakeTarget) Prepare(context.Context, model.TargetSpec) error {
	t.calls = append(t.calls, "prepare")
	return t.prepareErr
}

func (t *fakeTarget) Execute(_ context.Context, step model.RestoreStep) ([]model.EvidenceRecord, error) {
	t.calls = append(t.calls, "execute:"+step.Name)
	collectedAt := clockOrNow(t.evidenceClock)().UTC()
	evidence := []model.EvidenceRecord{testExecutedCommand(step, collectedAt)}
	if t.executeEvidence != nil {
		evidence = t.executeEvidence(step, collectedAt)
	}
	if t.executeHook != nil {
		return evidence, t.executeHook()
	}
	if step.Name == t.executeErrStep {
		return evidence, errors.New("restore step failed")
	}
	return evidence, nil
}

func (t *fakeTarget) StartPostgres(_ context.Context, runtime model.RuntimeConfig) (model.RunningPostgres, []model.EvidenceRecord, error) {
	t.calls = append(t.calls, "start")
	collectedAt := clockOrNow(t.evidenceClock)().UTC()
	if t.startErr != nil {
		evidence := testRuntimeEvidenceAt("start", string(model.RestoreTargetLocal), "postgres-start", collectedAt)
		evidence.Attributes["error"] = t.startErr.Error()
		return model.RunningPostgres{}, []model.EvidenceRecord{evidence}, t.startErr
	}
	pg := model.RunningPostgres{ConnString: "postgres://verify", DataDirectory: runtime.DataDirectory, Port: 55432}
	evidence := []model.EvidenceRecord{testRuntimeEvidenceAt("start", string(model.RestoreTargetLocal), "postgres-start", collectedAt)}
	evidence[0].Attributes["data_directory"] = pg.DataDirectory
	evidence[0].Attributes["port"] = strconv.Itoa(pg.Port)
	if repo, err := catalog.WALGRepository(runtime.Environment); err == nil && repo != nil {
		evidence[0].Attributes["archive_digest"] = catalog.RepositoryDigest(repo)
	}
	if t.startEvidence != nil {
		evidence = t.startEvidence(collectedAt)
	}
	return pg, evidence, nil
}

func (t *fakeTarget) VerifyRecoveryTarget(
	_ context.Context,
	pg model.RunningPostgres,
	target model.RecoveryTarget,
) (model.CheckReport, error) {
	t.calls = append(t.calls, "verify-recovery")
	if len(t.verifyReport.Checks) > 0 ||
		len(t.verifyReport.Evidence) > 0 ||
		len(t.verifyReport.Artifacts) > 0 ||
		t.verifyErr != nil {
		return t.verifyReport, t.verifyErr
	}
	return testRecoveryProof(
		target,
		clockOrNow(t.evidenceClock)().UTC(),
		pg,
	), nil
}

func (t *fakeTarget) Destroy(ctx context.Context) ([]model.EvidenceRecord, error) {
	t.calls = append(t.calls, "destroy")
	t.destroyContextErr = ctx.Err()
	if t.destroyHook != nil {
		t.destroyHook()
	}
	return t.destroyEvidence, t.destroyErr
}

type fakeProbe struct {
	probeType     model.ProbeType
	descriptor    model.ProbeDescriptor
	report        model.CheckReport
	err           error
	calls         int
	evidenceClock func() time.Time
}

func (p *fakeProbe) Type() model.ProbeType {
	return p.probeType
}

func (p *fakeProbe) Descriptor() model.ProbeDescriptor {
	if p.descriptor.Type != "" || p.descriptor.Name != "" {
		return p.descriptor
	}
	return model.ProbeDescriptor{Type: p.probeType, Name: model.DefaultProbeName(p.probeType)}
}

func (p *fakeProbe) Run(context.Context, model.RunningPostgres) (model.CheckReport, error) {
	p.calls++
	report := p.report
	if p.evidenceClock != nil {
		report.Evidence = testEvidenceRecordsAt(report.Evidence, p.evidenceClock().UTC())
	}
	return report, p.err
}

type fakeSink struct {
	called     bool
	result     model.DrillResult
	err        error
	contextErr error
}

func (s *fakeSink) Write(ctx context.Context, result model.DrillResult) error {
	s.called = true
	s.result = result
	s.contextErr = ctx.Err()
	return s.err
}

func testEvidence(id string) model.EvidenceRecord {
	return model.EvidenceRecord{
		ID:          id,
		Kind:        model.EvidencePlan,
		Source:      "test",
		CollectedAt: time.Date(2025, 1, 4, 0, 0, 0, 0, time.UTC),
	}
}

func testCommandEvidence(id, source, operation string) model.EvidenceRecord {
	collectedAt := time.Date(2025, 1, 4, 0, 0, 0, 0, time.UTC)
	return testCommandEvidenceAt(id, source, operation, collectedAt)
}

func testCommandEvidenceAt(id, source, operation string, collectedAt time.Time) model.EvidenceRecord {
	record := model.EvidenceRecord{
		ID:          id,
		Kind:        model.EvidenceCommand,
		Source:      source,
		CollectedAt: collectedAt,
		Command: &model.CommandEvidence{
			Path:           source,
			StartedAt:      collectedAt,
			FinishedAt:     collectedAt,
			DurationMillis: 0,
			ExitStatus: model.ExitStatus{
				Started:  true,
				Exited:   true,
				Success:  true,
				ExitCode: 0,
			},
		},
		Attributes: map[string]string{"operation": operation},
	}
	if operation == "wal-verify" {
		record.Command.Path = testWALGBinary
		record.Command.ResolvedPath = testWALGBinary
		record.Command.WorkDir = testWALGWorkDir
		record.Command.Env = testWALGEnv()
		record.Attributes["scope"] = "selected_backup"
		record.Attributes["backup_provider_id"] = "base_1"
		record.Command.Args = []string{"wal-verify", "--json", "--backup-name", "base_1", "integrity"}
		record.Command.Stdout = `{"integrity":{"status":"OK"}}`
		record.Command.StdoutBytes = int64(len(record.Command.Stdout))
	}
	return record
}

func testRuntimeEvidence(id, source, operation string) model.EvidenceRecord {
	return testRuntimeEvidenceAt(id, source, operation, time.Date(2025, 1, 4, 0, 0, 0, 0, time.UTC))
}

func testRuntimeEvidenceAt(id, source, operation string, collectedAt time.Time) model.EvidenceRecord {
	return model.EvidenceRecord{
		ID:          id,
		Kind:        model.EvidenceRuntime,
		Source:      source,
		CollectedAt: collectedAt,
		Attributes:  map[string]string{"operation": operation},
	}
}

func testEvidenceRecordsAt(records []model.EvidenceRecord, collectedAt time.Time) []model.EvidenceRecord {
	updated := append([]model.EvidenceRecord(nil), records...)
	for index := range updated {
		updated[index].CollectedAt = collectedAt
		if updated[index].Command != nil {
			command := *updated[index].Command
			command.StartedAt = collectedAt
			command.FinishedAt = collectedAt
			command.DurationMillis = 0
			updated[index].Command = &command
		}
	}
	return updated
}

func testRecoveryProof(
	target model.RecoveryTarget,
	observedAt time.Time,
	pg model.RunningPostgres,
) model.CheckReport {
	target = target.Normalized()
	observation := recoveryproof.Observation{
		SchemaVersion:           recoveryproof.ObservationSchema,
		ReplayPauseState:        "not paused",
		RecoveryTargetTimeline:  "latest",
		RecoveryTargetInclusive: "on",
		RecoveryTargetAction:    "pause",
	}
	var args []string
	if pg.ObserveSystem {
		observation.SystemIdentifier = testWALGSystemIdentifier
		observation.DataDirectory = pg.DataDirectory
		observation.Port = strconv.Itoa(pg.Port)
		args = recoveryproof.SystemObservationArgs("[REDACTED]")
	}
	if target.Type != model.RecoveryTargetLatest {
		observation.InRecovery = true
		observation.ReplayPaused = true
		observation.ReplayPauseState = "paused"
	}
	switch target.Type {
	case model.RecoveryTargetImmediate:
		observation.RecoveryTarget = "immediate"
	case model.RecoveryTargetTimestamp:
		timestamp, _ := target.Timestamp()
		observation.RecoveryTargetTime = timestamp.UTC().Format(
			"2006-01-02 15:04:05.999999999-07:00",
		)
	case model.RecoveryTargetLSN:
		observation.RecoveryTargetLSN = target.Value
	case model.RecoveryTargetXID:
		observation.RecoveryTargetXID = target.Value
	case model.RecoveryTargetRestorePoint:
		observation.RecoveryTargetName = target.Value
	}
	if target.Timeline != "" {
		observation.RecoveryTargetTimeline = target.Timeline
	}
	inclusive := "default"
	if target.Inclusive != nil {
		inclusive = fmt.Sprintf("%t", *target.Inclusive)
		if !*target.Inclusive {
			observation.RecoveryTargetInclusive = "off"
		}
	}
	state, err := recoveryproof.Evaluate(target, observation)
	if err != nil {
		panic(fmt.Sprintf("invalid test recovery proof: %v", err))
	}
	payload, _ := json.Marshal(observation)
	evidenceID := "recovery-target:observe:" + observedAt.Format(time.RFC3339Nano)
	return model.CheckReport{
		Checks: []model.Check{{
			Name:        recoveryproof.CheckName,
			Status:      model.CheckStatusPassed,
			Message:     "test recovery proof",
			EvidenceIDs: []string{evidenceID},
			Attributes: map[string]string{
				recoveryproof.ProofProtocolAttribute:    recoveryproof.ObservationSchema,
				recoveryproof.RecoveryStateAttribute:    state,
				recoveryproof.TargetTypeAttribute:       string(target.Type),
				recoveryproof.TargetValueAttribute:      target.Value,
				recoveryproof.TargetTimelineAttribute:   target.Timeline,
				recoveryproof.TargetInclusiveAttribute:  inclusive,
				recoveryproof.ConfiguredActionAttribute: observation.RecoveryTargetAction,
			},
		}},
		Evidence: []model.EvidenceRecord{{
			ID:          evidenceID,
			Kind:        model.EvidenceCommand,
			Source:      recoveryproof.EvidenceSource,
			CollectedAt: observedAt,
			Command: &model.CommandEvidence{
				Path:           "psql",
				Args:           args,
				StartedAt:      observedAt,
				FinishedAt:     observedAt,
				DurationMillis: 0,
				ExitStatus: model.ExitStatus{
					Started:  true,
					Exited:   true,
					Success:  true,
					ExitCode: 0,
				},
				Stdout:      string(payload),
				StdoutBytes: int64(len(payload)),
			},
			Attributes: map[string]string{
				"operation": "observe-recovery-target",
			},
		}},
	}
}

type fakeRecoveryTargetVerifier struct {
	report model.CheckReport
	err    error
	calls  int
}

func (v *fakeRecoveryTargetVerifier) VerifyRecoveryTarget(
	context.Context,
	model.RunningPostgres,
	model.RecoveryTarget,
) (model.CheckReport, error) {
	v.calls++
	return v.report, v.err
}

func nativeRequest(provider model.ProviderType, target model.TargetSpec, recovery model.RecoveryTarget) DrillRequest {
	return nativeRequestFor("test-cluster", provider, target, recovery, model.BackupSelection{Type: model.BackupSelectionLatestAvailable})
}

func nativeRequestFor(cluster string, provider model.ProviderType, target model.TargetSpec, recovery model.RecoveryTarget, selection model.BackupSelection) DrillRequest {
	targetID := strings.TrimSpace(target.WorkDir)
	if targetID == "" {
		targetID = "test-target"
	}
	document := model.DrillSpec{
		Mode:    model.DrillModeNative,
		Cluster: cluster,
		Source: model.BackupSourceSpec{
			Ref: model.ComponentRef{
				ID:       "test-source",
				Driver:   string(provider),
				Revision: "sha256:" + strings.Repeat("a", 64),
			},
			Provider: provider,
		},
		BackupSelection: selection,
		Target: model.RestoreTargetSpec{
			Ref: model.ComponentRef{
				ID:       targetID,
				Driver:   string(target.Type),
				Revision: "sha256:" + strings.Repeat("b", 64),
			},
			Spec: target,
		},
		RecoveryTarget: recovery,
		ProbeProfile: model.ProbeProfileSpec{
			Ref: model.ComponentRef{
				ID:       "test-probes",
				Driver:   "inline",
				Revision: "sha256:" + strings.Repeat("c", 64),
			},
			Probes: []model.ProbeDescriptor{{Type: model.ProbeSQL, Name: "sql"}},
		},
	}
	if provider == model.ProviderWALG {
		document.Source.ArchiveDigest = catalog.RepositoryDigest(testWALGEnv())
	}
	spec, err := runspec.Snapshot(document)
	if err != nil {
		panic(err)
	}
	return DrillRequest{Spec: spec}
}

func nativeRequestWithPolicy(t *testing.T, request DrillRequest, recoveryPolicy model.RecoveryPolicy) DrillRequest {
	t.Helper()
	document := request.Spec.Document()
	document.Policy = recoveryPolicy
	spec, err := runspec.New(document)
	if err != nil {
		t.Fatalf("runspec.New(policy) error = %v", err)
	}
	request.Spec = spec
	return request
}

func availableBackup(provider model.ProviderType, providerID string) model.Backup {
	b := model.Backup{
		ID:         model.ProviderScopedID(provider, providerID),
		Provider:   provider,
		ProviderID: providerID,
		Kind:       model.BackupKindUnknown,
		Status:     model.BackupStatusAvailable,
	}
	if provider == model.ProviderWALG {
		b.SystemIdentifier = testWALGSystemIdentifier
		if strings.HasPrefix(providerID, "base_") {
			b.Kind = model.BackupKindFull
		}
	}
	return b
}

func testRestorePlan(provider model.ProviderType, providerID string, target model.TargetSpec, recovery model.RecoveryTarget, stepNames ...string) model.RestorePlan {
	steps := make([]model.RestoreStep, 0, len(stepNames))
	for _, name := range stepNames {
		steps = append(steps, model.RestoreStep{Name: name, Command: fakeRestoreCommand()})
	}
	runtime := model.RuntimeConfig{DataDirectory: target.WorkDir + "/data"}
	if provider == model.ProviderWALG && len(steps) != 0 {
		steps[0].Command = testWALGFetch(runtime.DataDirectory, providerID)
		runtime.Environment = testWALGEnv()
	}
	return model.RestorePlan{
		Provider:       provider,
		BackupID:       model.ProviderScopedID(provider, providerID),
		Target:         target,
		RecoveryTarget: recovery,
		Steps:          steps,
		Runtime:        runtime,
	}
}

func fakeRestoreCommand() *model.CommandSpec {
	return &model.CommandSpec{Tool: model.ToolPostgres, Path: "fake-restore"}
}

const testWALGBinary = "/usr/local/bin/wal-g"
const testWALGWorkDir = "/var/lib/pgdrill"

func testWALGTarget() model.TargetSpec {
	return model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: "/var/lib/pgdrill/restore"}
}

func testWALGEnv() map[string]string {
	return map[string]string{"WALG_FILE_PREFIX": "/archives/source-a"}
}

func testWALGDiscovery(id string, backups []model.Backup, at time.Time) model.EvidenceRecord {
	// Match the native JSON wire format, including the numeric system id.
	type entry struct {
		Name             string      `json:"backup_name"`
		FinishedAt       *time.Time  `json:"finish_time,omitempty"`
		SystemIdentifier json.Number `json:"system_identifier,omitempty"`
	}
	rows := make([]entry, len(backups))
	for i, b := range backups {
		rows[i] = entry{b.ProviderID, b.FinishedAt, json.Number(b.SystemIdentifier)}
	}
	payload, err := json.Marshal(rows)
	if err != nil {
		panic(err)
	}
	r := testCommandEvidenceAt(id, string(model.ProviderWALG), "backup-list", at)
	r.Command.Path = testWALGBinary
	r.Command.ResolvedPath = testWALGBinary
	r.Command.WorkDir = testWALGWorkDir
	r.Command.Args = []string{"backup-list", "--detail", "--json"}
	r.Command.Env = testWALGEnv()
	r.Command.Stdout = string(payload)
	r.Command.StdoutBytes = int64(len(payload))
	return r
}

func testWALGFetch(dataDir, providerID string) *model.CommandSpec {
	return &model.CommandSpec{
		Path:    testWALGBinary,
		WorkDir: testWALGWorkDir,
		Tool:    model.ToolWALG,
		Args:    []string{"backup-fetch", dataDir, providerID},
		Env:     testWALGEnv(),
	}
}

func testExecutedCommand(step model.RestoreStep, at time.Time) model.EvidenceRecord {
	name := "execute:" + step.Name
	r := testCommandEvidenceAt(name, string(model.RestoreTargetLocal), name, at)
	if cmd := step.Command; cmd != nil {
		r.Command.Path = cmd.Path
		r.Command.ResolvedPath = cmd.Path
		r.Command.Args = slices.Clone(cmd.Args)
		r.Command.Env = maps.Clone(cmd.Env)
		r.Command.WorkDir = cmd.WorkDir
	}
	return r
}

func fixedClock(value string) func() time.Time {
	return func() time.Time {
		parsed, err := time.Parse(time.RFC3339, value)
		if err != nil {
			panic(err)
		}
		return parsed
	}
}

func hasEvidence(records []model.EvidenceRecord, id string) bool {
	for _, record := range records {
		if record.ID == id {
			return true
		}
	}
	return false
}

func evidenceIDs(records []model.EvidenceRecord) []string {
	ids := make([]string, 0, len(records))
	for _, record := range records {
		ids = append(ids, record.ID)
	}
	return ids
}

func TestEngineRejectsConflictingWALVerifyBeforeMutation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*model.CheckReport)
	}{
		{"truncated", func(r *model.CheckReport) { r.Evidence[0].Command.StdoutTruncated = true }},
		{"wrong argument", func(r *model.CheckReport) { r.Evidence[0].Command.Args[3] = "other" }},
		{"second command", func(r *model.CheckReport) {
			extra := r.Evidence[0]
			extra.ID = "detached"
			r.Evidence = append(r.Evidence, extra)
		}},
		{"native failure", func(r *model.CheckReport) { r.Checks[0].Attributes["wal_verify_status"] = "FAILURE" }},
		{"wrong subject", func(r *model.CheckReport) { r.Evidence[0].Attributes["backup_provider_id"] = "other" }},
		{"missing subject", func(r *model.CheckReport) {
			delete(r.Evidence[0].Attributes, "backup_provider_id")
			delete(r.Evidence[0].Attributes, "scope")
		}},
		{"missing check", func(r *model.CheckReport) { delete(r.Checks[0].Attributes, "check") }},
		{"wrong stdout", func(r *model.CheckReport) {
			cmd := r.Evidence[0].Command
			cmd.Stdout = `{"integrity":{"status":"FAILURE"}}`
			cmd.StdoutBytes = int64(len(cmd.Stdout))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := &fakeTarget{}
			engine, req, provider := nativeAssuranceFixture(target)
			r, err := provider.ValidateCatalog(t.Context(), provider.catalog, provider.catalog.Backups[0], model.RecoveryTarget{Type: model.RecoveryTargetLatest})
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(&r)
			provider.validateReport = r
			result, err := engine.Run(t.Context(), req)
			if err == nil || result.Failure == nil || result.Failure.Stage != model.DrillStageCatalogValidation || len(target.calls) != 0 {
				t.Fatalf("status=%s target=%v err=%v", result.Status, target.calls, err)
			}
		})
	}
}

func TestEngineRejectsFetchMismatchBeforeStartingPostgres(t *testing.T) {
	for _, name := range []string{"wal-g-backup-fetch", "restore"} {
		t.Run(name, func(t *testing.T) {
			target := &fakeTarget{}
			engine, req, provider := nativeAssuranceFixture(target)
			step := &provider.plan.Steps[0]
			step.Name = name
			dataDir := provider.plan.Runtime.DataDirectory
			target.executeEvidence = func(s model.RestoreStep, at time.Time) []model.EvidenceRecord {
				e := testExecutedCommand(s, at)
				e.Command.Args = []string{"backup-fetch", dataDir, "other"}
				return []model.EvidenceRecord{e}
			}
			r, err := engine.Run(t.Context(), req)
			if err == nil || r.Failure == nil || r.Failure.Stage != model.DrillStageRestoreExecution || !reflect.DeepEqual(target.calls, []string{"prepare", "execute:" + name, "destroy"}) {
				t.Fatalf("calls=%v status=%s err=%v", target.calls, r.Status, err)
			}
		})
	}
}

func (*fakeTarget) AcquireTarget(ctx context.Context, _ model.TargetSpec) (context.Context, func(), error) {
	return ctx, func() {}, nil
}
