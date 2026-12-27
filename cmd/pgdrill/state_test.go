package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/stateinspect"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
)

func TestStateInspectCLI(t *testing.T) {
	root := t.TempDir()
	croot, eroot := filepath.Join(root, "controller"), filepath.Join(root, "executor")
	controller, err := controllerstore.Open(context.Background(), croot)
	if err != nil {
		t.Fatal(err)
	}
	source, err := controller.Backup(context.Background(), filepath.Join(root, "backup"))
	if err != nil {
		t.Fatal(err)
	}
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := controllerstore.Restore(context.Background(), croot, source.ManifestPath, filepath.Join(root, "rollback")); err != nil {
		t.Fatal(err)
	}
	journal, err := executor.Open(context.Background(), eroot, executor.Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"text", "json"} {
		var stdout, stderr bytes.Buffer
		code := run([]string{"state", "inspect", "-controller", croot, "-executor", eroot, "-format", format}, &stdout, &stderr)
		if code != 0 || stderr.Len() != 0 {
			t.Fatalf("code=%d stderr=%s", code, &stderr)
		}
		if format == "json" {
			var report stateinspect.Report
			decoder := json.NewDecoder(&stdout)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&report); err != nil {
				t.Fatal(err)
			}
			if report.Controller == nil || report.Executor == nil || len(report.Attention) != 1 || report.Attention[0].Code != "restore_gate_pending" {
				t.Fatalf("report=%+v", report)
			}
		} else {
			for _, text := range []string{"Verified offline metadata", "not a recovery-readiness", "executor-1", "Restore gate", "pending", "execution_state", "owned_resources", "terminal_reports", "restore_gate_pending"} {
				if !strings.Contains(stdout.String(), text) {
					t.Fatalf("missing %q:\n%s", text, &stdout)
				}
			}
		}
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"state", "inspect", "-controller", croot, "-executor", filepath.Join(root, "missing")}, &stdout, &stderr); code != 1 || stdout.Len() != 0 {
		t.Fatalf("partial report: code=%d stdout=%s", code, &stdout)
	}
	for _, format := range []string{"text", "json"} {
		stderr.Reset()
		if code := run([]string{"state", "inspect", "-executor", eroot, "-format", format}, stateFailedWriter{}, &stderr); code != 1 {
			t.Fatalf("write error code=%d", code)
		}
	}
}

func TestStateInspectUsageAndLockDeadline(t *testing.T) {
	root := filepath.Join(t.TempDir(), "controller")
	controller, err := controllerstore.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close() //nolint:errcheck
	for _, args := range [][]string{{"state"}, {"state", "unknown"}, {"state", "inspect"}, {"state", "inspect", "unexpected"}, {"state", "inspect", "-controller", "relative"}, {"state", "inspect", "-controller", root, "-format", "yaml"}, {"state", "inspect", "-controller", root, "-timeout", "0s"}, {"state", "inspect", "-controller", root, "-limit", "100"}, {"state", "inspect", "-controller", root, "-after-claim", ""}, {"state", "inspect", "-executor", root, "-limit", "1001"}, {"state", "inspect", "-bad"}} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 2 || stdout.Len() != 0 {
			t.Fatalf("%v code=%d stdout=%s stderr=%s", args, code, &stdout, &stderr)
		}
	}
	for _, args := range [][]string{{"state", "help"}, {"state", "inspect", "-h"}} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 0 {
			t.Fatalf("help=%d", code)
		}
	}
	var stdout, stderr bytes.Buffer
	args := []string{"state", "inspect", "-controller", root, "-timeout", "25ms"}
	if code := run(args, &stdout, &stderr); code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "deadline exceeded") {
		t.Fatalf("timeout=%d, stderr=%s", code, &stderr)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if code := runContext(ctx, args, &stdout, &stderr); code != 130 {
		t.Fatalf("interruption=%d", code)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	if code := run([]string{"state", "inspect", "-executor", missing}, &stdout, &stderr); code != 1 {
		t.Fatalf("missing=%d", code)
	}
	if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("CLI created journal")
	}
}

func TestStateTextIncludesReceiptAndPagination(t *testing.T) {
	now := time.Now()
	sequence := int64(3)
	report := stateinspect.Report{
		Controller: &controllerstore.Inspection{RestoreGate: &controllerstore.InspectedRestoreGate{CompletedAt: &now, Requirements: []controllerstore.InspectedRequirement{{CompletedAt: &now, SubjectDigest: "subject-1", EvidenceDigest: "evidence-1"}}}},
		Executor:   &executor.Inspection{Claims: &executor.InspectedClaims{StreamID: "stream-1", PendingClaimID: "claim-pending", LastSequence: &sequence, PreservedThrough: &sequence}, Acknowledgements: &executor.InspectedAcknowledgements{NextAfterClaimID: "claim-next", Items: []executor.InspectedAcknowledgement{{ClaimID: "claim-1", ReceiptID: "receipt-1", ReceiptControllerEpoch: "epoch-1", State: "unavailable_after_restore"}}}},
	}
	var output bytes.Buffer
	if err := writeStateInspectionText(&output, report); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"completed", "subject-1", "evidence-1", "stream-1", "claim-pending", "receipt-1", "epoch-1", "unavailable_after_restore", "next -after-claim", "claim-next"} {
		if !strings.Contains(output.String(), text) {
			t.Fatalf("missing %q:\n%s", text, &output)
		}
	}
}

type stateFailedWriter struct{}

func (stateFailedWriter) Write([]byte) (int, error) { return 0, errors.New("output unavailable") }
