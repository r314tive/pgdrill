package stateinspect

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
)

func TestInspectSeparateSourcesAndNoPartialReport(t *testing.T) {
	root := t.TempDir()
	croot, eroot := filepath.Join(root, "controller"), filepath.Join(root, "executor")
	controller, err := controllerstore.Open(context.Background(), croot)
	if err != nil {
		t.Fatal(err)
	}
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	journal, err := executor.Open(context.Background(), eroot, executor.Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	options := Options{ControllerRoot: croot, ExecutorRoot: eroot, Acknowledgements: executor.InspectionOptions{Limit: 10}}
	result, err := Inspect(context.Background(), options)
	if err != nil || result.SchemaVersion != SchemaVersion || result.Controller == nil || result.Executor == nil || result.Attention == nil || len(result.Attention) != 0 {
		t.Fatalf("report=%+v, err=%v", result, err)
	}
	options.ExecutorRoot = filepath.Join(root, "missing")
	result, err = Inspect(context.Background(), options)
	if err == nil || !reflect.DeepEqual(result, Report{}) {
		t.Fatalf("partial report=%+v, err=%v", result, err)
	}
	options.ExecutorRoot = eroot
	options.ControllerRoot = filepath.Join(root, "missing")
	if result, err := Inspect(context.Background(), options); err == nil || !reflect.DeepEqual(result, Report{}) {
		t.Fatalf("invalid controller=%+v, err=%v", result, err)
	}
	var nilContext context.Context
	if _, err := Inspect(nilContext, options); err == nil {
		t.Fatal("accepted nil context")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Inspect(ctx, options); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
}

func TestOptionsRejectInvalidUsage(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	for _, options := range []Options{{}, {ControllerRoot: "relative"}, {ExecutorRoot: string(filepath.Separator)}, {ControllerRoot: root, Acknowledgements: executor.InspectionOptions{Limit: 1}}, {ExecutorRoot: root}, {ExecutorRoot: root, Acknowledgements: executor.InspectionOptions{Limit: 1, AfterClaimID: "bad"}}} {
		if _, err := Inspect(context.Background(), options); err == nil {
			t.Fatalf("accepted %+v", options)
		}
	}
}

func TestStoredAttentionDoesNotTurnPendingWorkIntoFailure(t *testing.T) {
	unavailable := int64(3)
	report := Report{
		Controller: &controllerstore.Inspection{RestoreGate: &controllerstore.InspectedRestoreGate{}, Attempts: map[controllerstore.AttemptState]int64{controllerstore.AttemptStateReconciliationRequired: 2}},
		Executor:   &executor.Inspection{Acknowledgements: &executor.InspectedAcknowledgements{Pending: 4, UnavailableAfterRestore: &unavailable}},
	}
	want := []Attention{{Scope: "controller", Code: "restore_gate_pending", Count: 1}, {Scope: "controller", Code: "attempt_reconciliation_required", Count: 2}, {Scope: "executor", Code: "outcome_unavailable_after_restore", Count: 3}}
	if got := storedAttention(report); !reflect.DeepEqual(got, want) {
		t.Fatalf("attention=%+v", got)
	}
	now := time.Now()
	report.Controller.RestoreGate.CompletedAt = &now
	report.Controller.Attempts[controllerstore.AttemptStateReconciliationRequired] = 0
	unavailable = 0
	if got := storedAttention(report); got == nil || len(got) != 0 {
		t.Fatalf("pending work marked as failure=%+v", got)
	}
	report.Executor.Acknowledgements.UnavailableAfterRestore = nil
	if got := storedAttention(report); len(got) != 0 {
		t.Fatalf("invented attention in historical state=%+v", got)
	}
}
