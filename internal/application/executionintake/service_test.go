package executionintake

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/core"
	"github.com/r314tive/pgdrill/internal/history"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/policy"
	"github.com/r314tive/pgdrill/internal/report"
	"github.com/r314tive/pgdrill/internal/runspec"
)

var (
	_ Store          = history.DirectoryStore{}
	_ core.EventSink = Service{}
)

func TestServiceWriteEventValidatesCurrentProducerBeforeStore(t *testing.T) {
	store := &fakeStore{}
	service := Service{Store: store}
	valid := validEvent()

	tests := []struct {
		name  string
		event model.RunEvent
		want  string
	}{
		{name: "invalid", event: model.RunEvent{}, want: "validate history event"},
		{
			name: "legacy producer",
			event: func() model.RunEvent {
				event := valid
				event.SchemaVersion = model.LegacyRunEventSchemaVersion
				return event
			}(),
			want: model.CurrentRunEventSchemaVersion,
		},
		{
			name: "missing spec digest",
			event: func() model.RunEvent {
				event := valid
				event.SpecDigest = ""
				return event
			}(),
			want: "spec_digest is required",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := service.WriteEvent(context.Background(), tt.event); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("WriteEvent() error = %v, want %q", err, tt.want)
			}
		})
	}
	if store.eventCalls != 0 {
		t.Fatalf("WriteEvent() store calls = %d, want 0", store.eventCalls)
	}
}

func TestServiceWriteEventDelegatesUnchangedAndPropagatesStoreError(t *testing.T) {
	want := errors.New("event store failed")
	store := &fakeStore{eventErr: want}
	event := validEvent()

	err := (Service{Store: store}).WriteEvent(context.Background(), event)
	if !errors.Is(err, want) {
		t.Fatalf("WriteEvent() error = %v, want %v", err, want)
	}
	if store.eventCalls != 1 || !reflect.DeepEqual(store.event, event) {
		t.Fatalf("WriteEvent() store state = %d, %#v", store.eventCalls, store.event)
	}
}

func TestServiceSaveCandidateValidatesCurrentProducerBeforeStore(t *testing.T) {
	store := &fakeStore{}
	result := validResult(t)
	legacy := result
	legacy.SchemaVersion = model.ReportSchemaV5
	c, err := report.PrepareDecidedCandidate(legacy)
	if err != nil {
		t.Fatal(err)
	}

	err = (Service{Store: store}).SaveCandidate(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), model.CurrentReportSchemaVersion) {
		t.Fatalf("SaveCandidate() error = %v, want current schema rejection", err)
	}
	if store.reportCalls != 0 {
		t.Fatalf("SaveCandidate() store calls = %d, want 0", store.reportCalls)
	}
}

func TestServiceSaveCandidateDelegatesUnchangedAndPropagatesStoreError(t *testing.T) {
	want := errors.New("report store failed")
	store := &fakeStore{reportErr: want}
	result := validResult(t)

	c, err := report.PrepareCandidate(result)
	if err != nil {
		t.Fatal(err)
	}
	err = (Service{Store: store}).SaveCandidate(context.Background(), c)
	if !errors.Is(err, want) {
		t.Fatalf("SaveCandidate() error = %v, want %v", err, want)
	}
	if store.reportCalls != 1 || !store.result.Matches(c.Bytes()) {
		t.Fatalf("SaveCandidate() store state = %d, %#v", store.reportCalls, store.result)
	}
}

func TestServiceRequiresStore(t *testing.T) {
	if err := (Service{}).WriteEvent(context.Background(), validEvent()); !errors.Is(err, ErrStoreRequired) {
		t.Fatalf("WriteEvent() error = %v, want ErrStoreRequired", err)
	}
	if err := (Service{}).SaveCandidate(context.Background(), report.Candidate{}); !errors.Is(err, ErrStoreRequired) {
		t.Fatalf("SaveCandidate() error = %v, want ErrStoreRequired", err)
	}
}

type fakeStore struct {
	eventCalls  int
	reportCalls int
	event       model.RunEvent
	result      report.Candidate
	eventErr    error
	reportErr   error
}

func (s *fakeStore) WriteEvent(_ context.Context, event model.RunEvent) error {
	s.eventCalls++
	s.event = event
	return s.eventErr
}

func (s *fakeStore) SaveCandidate(_ context.Context, result report.Candidate) error {
	s.reportCalls++
	s.result = result
	return s.reportErr
}

func validEvent() model.RunEvent {
	return model.RunEvent{
		SchemaVersion: model.CurrentRunEventSchemaVersion,
		RunID:         "run-1",
		AttemptID:     "attempt-1",
		SpecDigest:    "sha256:" + strings.Repeat("a", 64),
		Sequence:      1,
		Type:          model.RunEventStarted,
		OccurredAt:    time.Date(2026, 8, 25, 12, 0, 0, 0, time.UTC),
	}
}

func validResult(t *testing.T) model.DrillResult {
	t.Helper()
	document := model.DrillSpec{
		SchemaVersion: model.CurrentDrillSpecSchemaVersion,
		Mode:          model.DrillModeNative,
		Cluster:       "cluster-1",
		Source: model.BackupSourceSpec{
			Ref: model.ComponentRef{
				ID:       "source-1",
				Driver:   "wal-g",
				Revision: "sha256:" + strings.Repeat("a", 64),
			},
			Provider: model.ProviderWALG,
		},
		BackupSelection: model.BackupSelection{Type: model.BackupSelectionLatestAvailable},
		Target: model.RestoreTargetSpec{
			Ref: model.ComponentRef{
				ID:       "target-1",
				Driver:   "local",
				Revision: "sha256:" + strings.Repeat("b", 64),
			},
			Spec: model.TargetSpec{Type: model.RestoreTargetLocal, WorkDir: "/tmp/restore"},
		},
		RecoveryTarget: model.RecoveryTarget{Type: model.RecoveryTargetLatest},
		ProbeProfile: model.ProbeProfileSpec{
			Ref: model.ComponentRef{
				ID:       "standard",
				Driver:   "probe-profile",
				Revision: "sha256:" + strings.Repeat("c", 64),
			},
			Probes: []model.ProbeDescriptor{{Type: model.ProbePGIsReady, Name: "pg_isready"}},
		},
	}
	spec, err := runspec.New(document)
	if err != nil {
		t.Fatal(err)
	}
	canonical := spec.Document()
	startedAt := time.Date(2026, 8, 25, 12, 0, 0, 0, time.UTC)
	finishedAt := startedAt.Add(time.Minute)
	evaluation, err := policy.Evaluate(canonical.Policy, canonical.RecoveryTarget, policy.Facts{
		StartedAt:   startedAt,
		EvaluatedAt: finishedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	result := model.DrillResult{
		SchemaVersion:    model.CurrentReportSchemaVersion,
		PGDrillVersion:   "v0.3.0-test",
		ID:               "run-1",
		AttemptID:        "attempt-1",
		SpecDigest:       spec.Digest(),
		Spec:             &canonical,
		Cluster:          canonical.Cluster,
		Provider:         model.ProviderWALG,
		Target:           canonical.Target.Spec,
		RecoveryTarget:   canonical.RecoveryTarget,
		StartedAt:        startedAt,
		FinishedAt:       finishedAt,
		Status:           model.DrillStatusFailed,
		Failure:          model.NewDrillFailure(model.DrillStagePreflight, errors.New("preflight failed"), nil),
		PolicyEvaluation: &evaluation,
	}
	if err := report.ValidateProduced(result); err != nil {
		t.Fatalf("validResult() report error = %v", err)
	}
	return result
}
