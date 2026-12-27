package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/heartbeatintake"
	"github.com/r314tive/pgdrill/internal/application/inventory"
	"github.com/r314tive/pgdrill/internal/application/runadmission"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/planner"
)

func TestJournalPreservesHeartbeatAcrossResponseLossAndRestart(t *testing.T) {
	_, intake, snapshot := controllerAssignmentFixture(t)
	root := filepath.Join(t.TempDir(), "executor")
	journal := openFixtureJournal(t, root, snapshot)

	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil || !admitted.Created {
		t.Fatalf("AdmitAssignment() = %+v, err=%v", admitted, err)
	}
	retry, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil || retry.Created || retry.Assignment.AssignmentDigest != admitted.Assignment.AssignmentDigest {
		t.Fatalf("AdmitAssignment() retry = %+v, err=%v", retry, err)
	}
	prepared, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil || !prepared.Created || prepared.Heartbeat.Sequence != 1 {
		t.Fatalf("PrepareHeartbeat() = %+v, err=%v", prepared, err)
	}
	pendingRetry, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil || pendingRetry.Created || pendingRetry.Heartbeat != prepared.Heartbeat {
		t.Fatalf("PrepareHeartbeat() retry = %+v, err=%v", pendingRetry, err)
	}

	accepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(prepared.Heartbeat))
	if err != nil || !accepted.Created {
		t.Fatalf("controller Accept() = %+v, err=%v", accepted, err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	journal, err = Open(context.Background(), root, Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	pending, found, err := journal.PendingHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil || !found || pending.HeartbeatID != prepared.Heartbeat.HeartbeatID ||
		pending.Sequence != prepared.Heartbeat.Sequence {
		t.Fatalf("PendingHeartbeat() after restart = %+v, found=%v, err=%v", pending, found, err)
	}
	controllerRetry, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(pending))
	if err != nil || controllerRetry.Created || controllerRetry.Receipt != accepted.Receipt {
		t.Fatalf("controller Accept() retry = %+v, err=%v", controllerRetry, err)
	}
	acknowledged, err := journal.AcknowledgeHeartbeat(context.Background(), controllerRetry.Receipt)
	if err != nil || !acknowledged.Created || acknowledged.Heartbeat.Receipt == nil {
		t.Fatalf("AcknowledgeHeartbeat() = %+v, err=%v", acknowledged, err)
	}
	ackRetry, err := journal.AcknowledgeHeartbeat(context.Background(), controllerRetry.Receipt)
	if err != nil || ackRetry.Created || ackRetry.Heartbeat.Receipt == nil ||
		ackRetry.Heartbeat.Proof != pending.Proof {
		t.Fatalf("AcknowledgeHeartbeat() retry = %+v, err=%v", ackRetry, err)
	}
	if _, found, err := journal.PendingHeartbeat(context.Background(), admitted.Assignment.ClaimID); err != nil || found {
		t.Fatalf("PendingHeartbeat() after acknowledgement found=%v, err=%v", found, err)
	}
	assignment, found, err := journal.Assignment(context.Background(), admitted.Assignment.ClaimID)
	if err != nil || !found || !assignment.KnownExpiresAt.Equal(controllerRetry.Receipt.RenewedExpiresAt) {
		t.Fatalf("Assignment() after acknowledgement = %+v, found=%v, err=%v", assignment, found, err)
	}
	second, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil || !second.Created || second.Heartbeat.Sequence != 2 ||
		second.Heartbeat.HeartbeatID == pending.HeartbeatID {
		t.Fatalf("second PrepareHeartbeat() = %+v, err=%v", second, err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestJournalSerializesConcurrentPrepareAndAcknowledge(t *testing.T) {
	_, intake, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}

	const workers = 24
	prepared := make(chan PrepareHeartbeatResult, workers)
	errorsFound := make(chan error, workers)
	var group sync.WaitGroup
	for range workers {
		group.Add(1)
		go func() {
			defer group.Done()
			result, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
			if err != nil {
				errorsFound <- err
				return
			}
			prepared <- result
		}()
	}
	group.Wait()
	close(prepared)
	close(errorsFound)
	for err := range errorsFound {
		t.Fatal(err)
	}
	created := 0
	var heartbeat Heartbeat
	for result := range prepared {
		if result.Created {
			created++
		}
		if heartbeat.HeartbeatID == "" {
			heartbeat = result.Heartbeat
		} else if result.Heartbeat != heartbeat {
			t.Fatalf("concurrent prepare returned different requests: %+v != %+v", result.Heartbeat, heartbeat)
		}
	}
	if created != 1 {
		t.Fatalf("created prepare results = %d, want 1", created)
	}
	accepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(heartbeat))
	if err != nil {
		t.Fatal(err)
	}

	acknowledged := make(chan AcknowledgeHeartbeatResult, workers)
	errorsFound = make(chan error, workers)
	for range workers {
		group.Add(1)
		go func() {
			defer group.Done()
			result, err := journal.AcknowledgeHeartbeat(context.Background(), accepted.Receipt)
			if err != nil {
				errorsFound <- err
				return
			}
			acknowledged <- result
		}()
	}
	group.Wait()
	close(acknowledged)
	close(errorsFound)
	for err := range errorsFound {
		t.Fatal(err)
	}
	created = 0
	for result := range acknowledged {
		if result.Created {
			created++
		}
		if result.Heartbeat.Receipt == nil || *result.Heartbeat.Receipt != accepted.Receipt {
			t.Fatalf("concurrent acknowledgement = %+v", result)
		}
	}
	if created != 1 {
		t.Fatalf("created acknowledgement results = %d, want 1", created)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestJournalRejectsReceiptConflictWithoutAdvancing(t *testing.T) {
	_, intake, snapshot := controllerAssignmentFixture(t)
	assignment, err := snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(prepared.Heartbeat))
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		wantErr error
		change  func(*controllerstore.AttemptHeartbeatReceipt)
	}{
		{name: "sequence", wantErr: ErrHeartbeatConflict, change: func(value *controllerstore.AttemptHeartbeatReceipt) {
			value.Sequence++
		}},
		{name: "holder", wantErr: ErrHeartbeatConflict, change: func(value *controllerstore.AttemptHeartbeatReceipt) {
			value.HolderID = "executor-2"
		}},
		{name: "heartbeat", wantErr: ErrHeartbeatNotFound, change: func(value *controllerstore.AttemptHeartbeatReceipt) {
			value.HeartbeatID = "heartbeat-ffffffffffffffffffffffff"
		}},
		{name: "deadline chain", wantErr: ErrHeartbeatConflict, change: func(value *controllerstore.AttemptHeartbeatReceipt) {
			value.PreviousExpiresAt = value.PreviousExpiresAt.Add(time.Second)
		}},
		{name: "event before assignment", wantErr: ErrHeartbeatConflict, change: func(value *controllerstore.AttemptHeartbeatReceipt) {
			value.EventSequence = assignment.Attempt.LastEventSequence
		}},
		{name: "observation before assignment", wantErr: ErrHeartbeatConflict, change: func(value *controllerstore.AttemptHeartbeatReceipt) {
			value.ObservedAt = assignment.Attempt.Lease.IssuedAt.Add(-time.Minute)
			value.RenewedExpiresAt = value.ObservedAt.Add(value.RenewalDuration)
		}},
		{name: "malformed duration", wantErr: ErrHeartbeatConflict, change: func(value *controllerstore.AttemptHeartbeatReceipt) {
			value.RenewalDuration = 0
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			changed := accepted.Receipt
			test.change(&changed)
			if _, err := journal.AcknowledgeHeartbeat(context.Background(), changed); !errors.Is(err, test.wantErr) {
				t.Fatalf("AcknowledgeHeartbeat() error = %v", err)
			}
			pending, found, err := journal.PendingHeartbeat(context.Background(), admitted.Assignment.ClaimID)
			if err != nil || !found || pending.HeartbeatID != prepared.Heartbeat.HeartbeatID {
				t.Fatalf("pending after conflict = %+v, found=%v, err=%v", pending, found, err)
			}
		})
	}
	if _, err := journal.AcknowledgeHeartbeat(context.Background(), accepted.Receipt); err != nil {
		t.Fatal(err)
	}
	changed := accepted.Receipt
	changed.ReceiptID = strings.Repeat("f", 64)
	if _, err := journal.AcknowledgeHeartbeat(context.Background(), changed); !errors.Is(err, ErrHeartbeatConflict) {
		t.Fatalf("changed exact retry error = %v", err)
	}
}

func TestJournalRejectsRegressedControllerReceiptOrder(t *testing.T) {
	_, intake, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	first, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	firstAccepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(first.Heartbeat))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AcknowledgeHeartbeat(context.Background(), firstAccepted.Receipt); err != nil {
		t.Fatal(err)
	}
	second, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	secondAccepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(second.Heartbeat))
	if err != nil {
		t.Fatal(err)
	}
	regressed := secondAccepted.Receipt
	regressed.EventSequence = firstAccepted.Receipt.EventSequence
	if _, err := journal.AcknowledgeHeartbeat(context.Background(), regressed); !errors.Is(err, ErrHeartbeatConflict) {
		t.Fatalf("AcknowledgeHeartbeat() regressed event error = %v", err)
	}
	if _, err := journal.AcknowledgeHeartbeat(context.Background(), secondAccepted.Receipt); err != nil {
		t.Fatal(err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestJournalTreatsLocalClockAsDiagnostic(t *testing.T) {
	_, intake, snapshot := controllerAssignmentFixture(t)
	assignment, err := snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	localTime := assignment.Attempt.Lease.IssuedAt.Add(-time.Hour)
	journal, err := open(
		context.Background(),
		filepath.Join(t.TempDir(), "executor"),
		Config{ExecutorID: assignment.Proof.HolderID},
		openOptions{now: func() time.Time { return localTime }, random: deterministicReader()},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil || !admitted.Assignment.AdmittedAt.Equal(localTime) {
		t.Fatalf("AdmitAssignment() = %+v, err=%v", admitted, err)
	}
	prepared, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(prepared.Heartbeat))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AcknowledgeHeartbeat(context.Background(), accepted.Receipt); err != nil {
		t.Fatal(err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestJournalClampsRegressedLocalClock(t *testing.T) {
	_, intake, snapshot := controllerAssignmentFixture(t)
	assignment, err := snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	localTime := assignment.Attempt.Lease.IssuedAt
	journal, err := open(
		context.Background(),
		filepath.Join(t.TempDir(), "executor"),
		Config{ExecutorID: assignment.Proof.HolderID},
		openOptions{now: func() time.Time { return localTime }, random: deterministicReader()},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	localTime = time.Time{}
	if _, err := journal.AdmitAssignment(context.Background(), snapshot); err == nil {
		t.Fatal("AdmitAssignment() accepted a zero local time")
	}
	localTime = assignment.Attempt.Lease.IssuedAt.Add(10 * time.Second)
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	localTime = assignment.Attempt.Lease.IssuedAt.Add(-time.Hour)
	prepared, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	if !prepared.Heartbeat.CreatedAt.Equal(admitted.Assignment.AdmittedAt) {
		t.Fatalf(
			"regressed clock created_at = %s, want floor %s",
			prepared.Heartbeat.CreatedAt,
			admitted.Assignment.AdmittedAt,
		)
	}
	accepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(prepared.Heartbeat))
	if err != nil {
		t.Fatal(err)
	}
	acknowledged, err := journal.AcknowledgeHeartbeat(context.Background(), accepted.Receipt)
	if err != nil {
		t.Fatal(err)
	}
	if !acknowledged.Heartbeat.AcknowledgedAt.Equal(prepared.Heartbeat.CreatedAt) {
		t.Fatalf("regressed clock acknowledged_at = %s", acknowledged.Heartbeat.AcknowledgedAt)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestHeartbeatReceiptCanonicalValidation(t *testing.T) {
	_, intake, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(prepared.Heartbeat))
	if err != nil {
		t.Fatal(err)
	}
	payload, _, err := canonicalReceipt(accepted.Receipt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseCanonicalReceipt(append(payload, ' ')); err == nil {
		t.Fatal("parseCanonicalReceipt() accepted non-canonical bytes")
	}
	var document receiptDocument
	if err := json.Unmarshal(payload, &document); err != nil {
		t.Fatal(err)
	}
	document.SchemaVersion = "unknown"
	unknownSchema, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseCanonicalReceipt(unknownSchema); err == nil {
		t.Fatal("parseCanonicalReceipt() accepted an unknown schema")
	}

	tests := []struct {
		name   string
		change func(*controllerstore.AttemptHeartbeatReceipt)
	}{
		{name: "identity", change: func(value *controllerstore.AttemptHeartbeatReceipt) {
			value.HeartbeatID = "invalid"
		}},
		{name: "duration", change: func(value *controllerstore.AttemptHeartbeatReceipt) {
			value.RenewalDuration = 0
		}},
		{name: "timezone", change: func(value *controllerstore.AttemptHeartbeatReceipt) {
			value.ObservedAt = value.ObservedAt.In(time.FixedZone("offset", 0))
		}},
		{name: "timestamp arithmetic", change: func(value *controllerstore.AttemptHeartbeatReceipt) {
			value.RenewedExpiresAt = value.RenewedExpiresAt.Add(time.Nanosecond)
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			changed := accepted.Receipt
			test.change(&changed)
			if _, _, err := canonicalReceipt(changed); err == nil {
				t.Fatal("canonicalReceipt() accepted invalid content")
			}
		})
	}
}

func TestJournalVerificationChecksConnectionPolicy(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	if _, err := journal.database.Exec(`PRAGMA synchronous=OFF`); err != nil {
		t.Fatal(err)
	}
	if err := journal.Verify(context.Background()); err == nil || !strings.Contains(err.Error(), "synchronous") {
		t.Fatalf("Verify() connection policy error = %v", err)
	}
	if _, err := journal.database.Exec(`PRAGMA synchronous=EXTRA`); err != nil {
		t.Fatal(err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestJournalBindsExecutorIdentityAndExclusiveOwner(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	root := filepath.Join(t.TempDir(), "executor")
	assignment, err := snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	journal, err := open(
		context.Background(),
		root,
		Config{ExecutorID: "executor-2"},
		openOptions{now: func() time.Time { return assignment.Attempt.Lease.IssuedAt }, random: deterministicReader()},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AdmitAssignment(context.Background(), snapshot); err == nil {
		t.Fatal("AdmitAssignment() accepted a different holder")
	}
	contextWithTimeout, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := Open(contextWithTimeout, root, Config{ExecutorID: "executor-2"}); err == nil {
		t.Fatal("second Open() acquired an owned journal")
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), root, Config{ExecutorID: "executor-1"}); !errors.Is(err, ErrWrongJournal) {
		t.Fatalf("Open() with changed identity error = %v", err)
	}
}

func TestJournalRejectsAssignmentAndHeartbeatIdentityCollisions(t *testing.T) {
	_, intake, first := controllerAssignmentFixture(t)
	_, _, second := controllerAssignmentFixtureForIDs(
		t,
		"attempt-bbbbbbbbbbbbbbbbbbbbbbbb",
		"claim-aaaaaaaaaaaaaaaaaaaaaaaa",
	)
	firstAssignment, err := first.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "executor")
	identity := bytes.Repeat([]byte{0x5a}, heartbeatIdentityBytes)
	randomPayload := append(make([]byte, journalIdentityBytes), identity...)
	for range heartbeatIdentityAttempts {
		randomPayload = append(randomPayload, identity...)
	}
	journal, err := open(
		context.Background(),
		root,
		Config{ExecutorID: "executor-1"},
		openOptions{
			now:    func() time.Time { return firstAssignment.Attempt.Lease.IssuedAt },
			random: bytes.NewReader(randomPayload),
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	admitted, err := journal.AdmitAssignment(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AdmitAssignment(context.Background(), second); !errors.Is(err, ErrAssignmentConflict) {
		t.Fatalf("changed claim assignment error = %v", err)
	}
	prepared, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(prepared.Heartbeat))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AcknowledgeHeartbeat(context.Background(), accepted.Receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID); !errors.Is(err, ErrHeartbeatConflict) {
		t.Fatalf("reused random heartbeat identity error = %v", err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestJournalVerificationRejectsCorruption(t *testing.T) {
	tests := []struct {
		name      string
		statement string
		arguments func(AdmissionResult, controllerstore.AttemptHeartbeatReceipt) []any
	}{
		{
			name:      "assignment payload digest",
			statement: `UPDATE executor_assignments SET payload_sha256=? WHERE claim_id=?`,
			arguments: func(admission AdmissionResult, _ controllerstore.AttemptHeartbeatReceipt) []any {
				return []any{strings.Repeat("0", 64), admission.Assignment.ClaimID}
			},
		},
		{
			name:      "assignment digest",
			statement: `UPDATE executor_assignments SET assignment_digest=? WHERE claim_id=?`,
			arguments: func(admission AdmissionResult, _ controllerstore.AttemptHeartbeatReceipt) []any {
				return []any{"sha256:" + strings.Repeat("0", 64), admission.Assignment.ClaimID}
			},
		},
		{
			name:      "known deadline head",
			statement: `UPDATE executor_assignments SET known_expires_at=? WHERE claim_id=?`,
			arguments: func(admission AdmissionResult, receipt controllerstore.AttemptHeartbeatReceipt) []any {
				return []any{receipt.RenewedExpiresAt.Add(time.Minute).UTC().Format(time.RFC3339Nano), admission.Assignment.ClaimID}
			},
		},
		{
			name:      "heartbeat state head",
			statement: `UPDATE executor_heartbeat_state SET acknowledged_sequence=0 WHERE claim_id=?`,
			arguments: func(admission AdmissionResult, _ controllerstore.AttemptHeartbeatReceipt) []any {
				return []any{admission.Assignment.ClaimID}
			},
		},
		{
			name:      "receipt digest",
			statement: `UPDATE executor_heartbeats SET receipt_sha256=? WHERE heartbeat_id=?`,
			arguments: func(_ AdmissionResult, receipt controllerstore.AttemptHeartbeatReceipt) []any {
				return []any{strings.Repeat("0", 64), receipt.HeartbeatID}
			},
		},
		{
			name:      "receipt payload",
			statement: `UPDATE executor_heartbeats SET receipt_payload=? WHERE heartbeat_id=?`,
			arguments: func(_ AdmissionResult, receipt controllerstore.AttemptHeartbeatReceipt) []any {
				return []any{[]byte(`{}`), receipt.HeartbeatID}
			},
		},
		{
			name:      "missing heartbeat state",
			statement: `DELETE FROM executor_heartbeat_state WHERE claim_id=?`,
			arguments: func(admission AdmissionResult, _ controllerstore.AttemptHeartbeatReceipt) []any {
				return []any{admission.Assignment.ClaimID}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, intake, snapshot := controllerAssignmentFixture(t)
			root := filepath.Join(t.TempDir(), "executor")
			journal := openFixtureJournal(t, root, snapshot)
			admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
			if err != nil {
				t.Fatal(err)
			}
			prepared, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
			if err != nil {
				t.Fatal(err)
			}
			accepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(prepared.Heartbeat))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := journal.AcknowledgeHeartbeat(context.Background(), accepted.Receipt); err != nil {
				t.Fatal(err)
			}
			if err := journal.Close(); err != nil {
				t.Fatal(err)
			}
			database, err := openDatabase(filepath.Join(root, journalFileName))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := database.Exec(test.statement, test.arguments(admitted, accepted.Receipt)...); err != nil {
				t.Fatal(err)
			}
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(context.Background(), root, Config{ExecutorID: "executor-1"}); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Open() corrupted journal error = %v", err)
			}
		})
	}
}

func TestJournalRejectsLiveMetadataIdentityDrift(t *testing.T) {
	tests := []struct {
		name      string
		statement string
	}{
		{name: "executor identity", statement: `UPDATE executor_metadata SET executor_id='executor-2'`},
		{name: "journal identity", statement: `UPDATE executor_metadata SET journal_id='00000000000000000000000000000000'`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, _, snapshot := controllerAssignmentFixture(t)
			journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
			defer journal.Close() //nolint:errcheck
			admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := journal.database.Exec(test.statement); err != nil {
				t.Fatal(err)
			}
			if _, _, err := journal.Assignment(context.Background(), admitted.Assignment.ClaimID); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Assignment() identity drift error = %v", err)
			}
		})
	}
}

func TestJournalRejectsUnsupportedOrUnidentifiedSchema(t *testing.T) {
	tests := []struct {
		name      string
		statement string
		want      error
	}{
		{name: "application identity", statement: `PRAGMA application_id=123`, want: ErrWrongJournal},
		{
			name:      "schema version",
			statement: fmt.Sprintf("PRAGMA user_version=%d", currentSchema+1),
			want:      ErrUnsupportedJournalSchema,
		},
		{
			name:      "migration checksum",
			statement: `UPDATE executor_schema_migrations SET checksum='0000000000000000000000000000000000000000000000000000000000000000'`,
			want:      ErrWrongJournal,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, _, snapshot := controllerAssignmentFixture(t)
			root := filepath.Join(t.TempDir(), "executor")
			journal := openFixtureJournal(t, root, snapshot)
			if err := journal.Close(); err != nil {
				t.Fatal(err)
			}
			database, err := openDatabase(filepath.Join(root, journalFileName))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := database.Exec(test.statement); err != nil {
				t.Fatal(err)
			}
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(context.Background(), root, Config{ExecutorID: "executor-1"}); !errors.Is(err, test.want) {
				t.Fatalf("Open() schema drift error = %v, want %v", err, test.want)
			}
		})
	}

	t.Run("unidentified non-empty database", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "executor")
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, journalFileName)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		database, err := openDatabase(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Exec(`CREATE TABLE unrelated (value INTEGER)`); err != nil {
			t.Fatal(err)
		}
		if err := database.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(context.Background(), root, Config{ExecutorID: "executor-1"}); !errors.Is(err, ErrWrongJournal) {
			t.Fatalf("Open() unidentified database error = %v", err)
		}
	})

	t.Run("short identity source", func(t *testing.T) {
		_, err := open(
			context.Background(),
			filepath.Join(t.TempDir(), "executor"),
			Config{ExecutorID: "executor-1"},
			openOptions{now: time.Now, random: bytes.NewReader(nil)},
		)
		if err == nil {
			t.Fatal("open(short identity source) succeeded")
		}
	})

	t.Run("zero creation time", func(t *testing.T) {
		_, err := open(
			context.Background(),
			filepath.Join(t.TempDir(), "executor"),
			Config{ExecutorID: "executor-1"},
			openOptions{now: func() time.Time { return time.Time{} }, random: deterministicReader()},
		)
		if err == nil {
			t.Fatal("open(zero creation time) succeeded")
		}
	})
}

func TestJournalSurvivesProcessLossAtCommitBoundaries(t *testing.T) {
	if os.Getenv("PGDRILL_EXECUTOR_JOURNAL_HELPER") == "1" {
		runExecutorJournalProcessLossHelper()
		return
	}

	_, intake, snapshot := controllerAssignmentFixture(t)
	assignment, err := snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	fixtureRoot := t.TempDir()
	snapshotPath := filepath.Join(fixtureRoot, "assignment.json")
	if err := os.WriteFile(snapshotPath, snapshot.CanonicalJSON(), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, operation := range []string{"admit", "prepare", "acknowledge"} {
		for _, stage := range []string{"before-commit", "after-commit"} {
			t.Run(operation+"-"+stage, func(t *testing.T) {
				root := filepath.Join(t.TempDir(), "executor")
				journal := openFixtureJournal(t, root, snapshot)
				var receipt controllerstore.AttemptHeartbeatReceipt
				if operation != "admit" {
					if _, err := journal.AdmitAssignment(context.Background(), snapshot); err != nil {
						t.Fatal(err)
					}
				}
				if operation == "acknowledge" {
					prepared, err := journal.PrepareHeartbeat(context.Background(), assignment.Proof.ClaimID)
					if err != nil {
						t.Fatal(err)
					}
					accepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(prepared.Heartbeat))
					if err != nil {
						t.Fatal(err)
					}
					receipt = accepted.Receipt
				}
				if err := journal.Close(); err != nil {
					t.Fatal(err)
				}

				receiptPath := filepath.Join(t.TempDir(), "receipt.json")
				if operation == "acknowledge" {
					payload, err := json.Marshal(receipt)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(receiptPath, payload, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				command := exec.Command(
					os.Args[0],
					"-test.run=^TestJournalSurvivesProcessLossAtCommitBoundaries$",
				)
				command.Env = append(os.Environ(),
					"PGDRILL_EXECUTOR_JOURNAL_HELPER=1",
					"PGDRILL_EXECUTOR_JOURNAL_ROOT="+root,
					"PGDRILL_EXECUTOR_JOURNAL_OPERATION="+operation,
					"PGDRILL_EXECUTOR_JOURNAL_STAGE="+stage,
					"PGDRILL_EXECUTOR_JOURNAL_SNAPSHOT="+snapshotPath,
					"PGDRILL_EXECUTOR_JOURNAL_RECEIPT="+receiptPath,
					"PGDRILL_EXECUTOR_JOURNAL_CLAIM="+assignment.Proof.ClaimID,
				)
				err := command.Run()
				var exitErr *exec.ExitError
				wantExit := 82
				if stage == "after-commit" {
					wantExit = 83
				}
				if !errors.As(err, &exitErr) || exitErr.ExitCode() != wantExit {
					t.Fatalf("helper error = %v, want exit %d", err, wantExit)
				}

				journal, err = Open(context.Background(), root, Config{ExecutorID: "executor-1"})
				if err != nil {
					t.Fatal(err)
				}
				defer journal.Close() //nolint:errcheck
				wantCreated := stage == "before-commit"
				switch operation {
				case "admit":
					result, err := journal.AdmitAssignment(context.Background(), snapshot)
					if err != nil || result.Created != wantCreated {
						t.Fatalf("AdmitAssignment() retry = %+v, err=%v", result, err)
					}
				case "prepare":
					result, err := journal.PrepareHeartbeat(context.Background(), assignment.Proof.ClaimID)
					if err != nil || result.Created != wantCreated {
						t.Fatalf("PrepareHeartbeat() retry = %+v, err=%v", result, err)
					}
				case "acknowledge":
					result, err := journal.AcknowledgeHeartbeat(context.Background(), receipt)
					if err != nil || result.Created != wantCreated {
						t.Fatalf("AcknowledgeHeartbeat() retry = %+v, err=%v", result, err)
					}
				}
				if err := journal.Verify(context.Background()); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestJournalRejectsInvalidInputsAndClosedUse(t *testing.T) {
	var nilContext context.Context
	if _, err := Open(nilContext, "/tmp/executor", Config{ExecutorID: "executor-1"}); err == nil {
		t.Fatal("Open(nil) succeeded")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Open(canceled, filepath.Join(t.TempDir(), "executor"), Config{ExecutorID: "executor-1"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Open(canceled) error = %v", err)
	}
	if _, err := Open(context.Background(), "", Config{ExecutorID: "executor-1"}); err == nil {
		t.Fatal("Open(empty root) succeeded")
	}
	if _, err := Open(context.Background(), "relative", Config{ExecutorID: "executor-1"}); err == nil {
		t.Fatal("Open(relative) succeeded")
	}
	if _, err := Open(context.Background(), string(filepath.Separator), Config{ExecutorID: "executor-1"}); err == nil {
		t.Fatal("Open(filesystem root) succeeded")
	}
	if _, err := Open(context.Background(), filepath.Join(t.TempDir(), "state"), Config{}); err == nil {
		t.Fatal("Open(empty executor) succeeded")
	}
	if _, err := open(
		context.Background(), filepath.Join(t.TempDir(), "state"), Config{ExecutorID: "executor-1"},
		openOptions{random: deterministicReader()},
	); err == nil {
		t.Fatal("open(missing clock) succeeded")
	}
	if _, err := open(
		context.Background(), filepath.Join(t.TempDir(), "state"), Config{ExecutorID: "executor-1"},
		openOptions{now: time.Now},
	); err == nil {
		t.Fatal("open(missing random source) succeeded")
	}

	var nilJournal *Journal
	if _, _, err := nilJournal.Assignment(context.Background(), "claim-aaaaaaaaaaaaaaaaaaaaaaaa"); !errors.Is(err, ErrClosed) {
		t.Fatalf("nil Assignment() error = %v", err)
	}
	_, _, snapshot := controllerAssignmentFixture(t)
	if _, err := nilJournal.AdmitAssignment(context.Background(), snapshot); !errors.Is(err, ErrClosed) {
		t.Fatalf("nil AdmitAssignment() error = %v", err)
	}
	if err := nilJournal.Close(); err != nil {
		t.Fatal(err)
	}

	_, intake, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	if _, err := journal.AdmitAssignment(nilContext, snapshot); err == nil {
		t.Fatal("AdmitAssignment(nil) succeeded")
	}
	if _, err := journal.AdmitAssignment(canceled, snapshot); !errors.Is(err, context.Canceled) {
		t.Fatalf("AdmitAssignment(canceled) error = %v", err)
	}
	if _, err := journal.AdmitAssignment(context.Background(), attemptdispatch.AssignmentSnapshot{}); err == nil {
		t.Fatal("AdmitAssignment(empty snapshot) succeeded")
	}
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	unknownClaim := "claim-bbbbbbbbbbbbbbbbbbbbbbbb"
	if _, found, err := journal.Assignment(context.Background(), unknownClaim); err != nil || found {
		t.Fatalf("Assignment(unknown) found=%v, err=%v", found, err)
	}
	if _, _, err := journal.Assignment(nilContext, admitted.Assignment.ClaimID); err == nil {
		t.Fatal("Assignment(nil) succeeded")
	}
	if _, _, err := journal.Assignment(context.Background(), "invalid"); err == nil {
		t.Fatal("Assignment(invalid) succeeded")
	}
	if _, err := journal.PrepareHeartbeat(nilContext, admitted.Assignment.ClaimID); err == nil {
		t.Fatal("PrepareHeartbeat(nil) succeeded")
	}
	if _, err := journal.PrepareHeartbeat(canceled, admitted.Assignment.ClaimID); !errors.Is(err, context.Canceled) {
		t.Fatalf("PrepareHeartbeat(canceled) error = %v", err)
	}
	if _, err := journal.PrepareHeartbeat(context.Background(), unknownClaim); !errors.Is(err, ErrAssignmentNotFound) {
		t.Fatalf("PrepareHeartbeat(unknown) error = %v", err)
	}
	if _, _, err := journal.PendingHeartbeat(nilContext, admitted.Assignment.ClaimID); err == nil {
		t.Fatal("PendingHeartbeat(nil) succeeded")
	}
	if _, _, err := journal.PendingHeartbeat(context.Background(), "invalid"); err == nil {
		t.Fatal("PendingHeartbeat(invalid) succeeded")
	}
	if _, _, err := journal.PendingHeartbeat(context.Background(), unknownClaim); !errors.Is(err, ErrAssignmentNotFound) {
		t.Fatalf("PendingHeartbeat(unknown) error = %v", err)
	}
	prepared, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(prepared.Heartbeat))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AcknowledgeHeartbeat(nilContext, accepted.Receipt); err == nil {
		t.Fatal("AcknowledgeHeartbeat(nil) succeeded")
	}
	if _, err := journal.AcknowledgeHeartbeat(canceled, accepted.Receipt); !errors.Is(err, context.Canceled) {
		t.Fatalf("AcknowledgeHeartbeat(canceled) error = %v", err)
	}
	if _, err := journal.AcknowledgeHeartbeat(context.Background(), controllerstore.AttemptHeartbeatReceipt{}); err == nil {
		t.Fatal("AcknowledgeHeartbeat(empty receipt) succeeded")
	}
	unknownReceipt := accepted.Receipt
	unknownReceipt.HeartbeatID = "heartbeat-ffffffffffffffffffffffff"
	if _, err := journal.AcknowledgeHeartbeat(context.Background(), unknownReceipt); !errors.Is(err, ErrHeartbeatNotFound) {
		t.Fatalf("AcknowledgeHeartbeat(unknown) error = %v", err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if err := journal.Verify(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed Verify() error = %v", err)
	}
	if _, err := journal.AdmitAssignment(context.Background(), snapshot); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed AdmitAssignment() error = %v", err)
	}
	if _, _, err := journal.Assignment(context.Background(), admitted.Assignment.ClaimID); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed Assignment() error = %v", err)
	}
	if _, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed PrepareHeartbeat() error = %v", err)
	}
	if _, _, err := journal.PendingHeartbeat(context.Background(), admitted.Assignment.ClaimID); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed PendingHeartbeat() error = %v", err)
	}
	if _, err := journal.AcknowledgeHeartbeat(context.Background(), accepted.Receipt); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed AcknowledgeHeartbeat() error = %v", err)
	}
}

func controllerAssignmentFixture(
	t testing.TB,
) (*controllerstore.Store, *heartbeatintake.Service, attemptdispatch.AssignmentSnapshot) {
	return controllerAssignmentFixtureForIDs(
		t,
		"attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		"claim-aaaaaaaaaaaaaaaaaaaaaaaa",
	)
}

func controllerAssignmentFixtureForIDs(
	t testing.TB,
	attemptID string,
	claimID string,
	expectedClaims ...AssignmentClaim,
) (*controllerstore.Store, *heartbeatintake.Service, attemptdispatch.AssignmentSnapshot) {
	t.Helper()
	if len(expectedClaims) > 1 {
		t.Fatal("controller assignment fixture accepts at most one expected claim")
	}
	store, err := controllerstore.Open(context.Background(), filepath.Join(t.TempDir(), "controller"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	inventoryService, err := inventory.New(store)
	if err != nil {
		t.Fatal(err)
	}
	fleet, err := planner.LoadFile(filepath.Join("..", "planner", "testdata", "fleet.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	clearFixtureRevisions(&fleet)
	inventorySnapshot, err := inventoryService.Replace(context.Background(), inventory.ReplaceRequest{
		ExpectedGeneration: 0,
		ActorID:            "operator-1",
		Reason:             "initial fleet",
		Fleet:              fleet,
	})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planner.Build(inventorySnapshot.Fleet)
	if err != nil {
		t.Fatal(err)
	}
	admissions, err := runadmission.New(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admissions.Admit(context.Background(), runadmission.AdmitRequest{
		ExpectedInventoryGeneration: inventorySnapshot.Generation,
		ExpectedPlanDigest:          plan.Digest,
		RunID:                       plan.Runs[0].RunID,
		ActorID:                     "operator-1",
		Reason:                      "manual evaluation",
	}); err != nil {
		t.Fatal(err)
	}
	dispatch, err := attemptdispatch.New(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dispatch.Create(context.Background(), attemptdispatch.CreateRequest{
		RunID:     plan.Runs[0].RunID,
		AttemptID: attemptID,
		ActorID:   "operator-1",
		Reason:    "manual evaluation",
	}); err != nil {
		t.Fatal(err)
	}
	assignmentEpoch := currentAssignmentEpochID(t, store)
	streamID := strings.Repeat("e", journalIdentityBytes*2)
	if _, err := store.EnrollClaimStream(
		context.Background(),
		"test-operator",
		"test executor enrollment",
		controllerstore.ClaimStreamIdentity{
			StreamID:        streamID,
			ExecutorID:      "executor-1",
			AssignmentEpoch: assignmentEpoch,
		},
	); err != nil {
		t.Fatal(err)
	}
	claimed, err := dispatch.ClaimNext(context.Background(), attemptdispatch.ClaimRequest{
		ClaimID:         claimID,
		StreamID:        streamID,
		Sequence:        1,
		ExecutorID:      "executor-1",
		AssignmentEpoch: assignmentEpoch,
		LeaseDuration:   5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(expectedClaims) == 1 {
		expected := expectedClaims[0]
		if expected.ClaimID != claimID {
			t.Fatalf("expected claim id %q does not match fixture claim id %q", expected.ClaimID, claimID)
		}
		claimed.Assignment.Controller = controllerstore.AssignmentEpochIdentity{
			DatabaseID: expected.ControllerID,
			EpochID:    expected.AssignmentEpoch,
		}
		lease := *claimed.Assignment.Attempt.Lease
		lease.StreamID = expected.StreamID
		lease.ClaimSequence = expected.Sequence
		lease.AssignmentEpoch = expected.AssignmentEpoch
		claimed.Assignment.Attempt.Lease = &lease
	}
	assignmentSnapshot, err := attemptdispatch.SnapshotAssignment(claimed.Assignment)
	if err != nil {
		t.Fatal(err)
	}
	intake, err := heartbeatintake.New(store)
	if err != nil {
		t.Fatal(err)
	}
	return store, intake, assignmentSnapshot
}

func currentAssignmentEpochID(t testing.TB, store *controllerstore.Store) string {
	t.Helper()
	epoch, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return epoch.EpochID
}

func openFixtureJournal(
	t *testing.T,
	root string,
	snapshot attemptdispatch.AssignmentSnapshot,
) *Journal {
	t.Helper()
	assignment, err := snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	journal, err := open(
		context.Background(),
		root,
		Config{ExecutorID: assignment.Proof.HolderID},
		openOptions{
			now:    func() time.Time { return assignment.Attempt.Lease.IssuedAt },
			random: deterministicReader(),
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return journal
}

func deterministicReader() *bytes.Reader {
	payload := make([]byte, 1024)
	for index := range payload {
		payload[index] = byte(index)
	}
	return bytes.NewReader(payload)
}

func heartbeatRequest(value Heartbeat) heartbeatintake.Request {
	return heartbeatintake.Request{
		HeartbeatID: value.HeartbeatID,
		Sequence:    value.Sequence,
		Proof:       value.Proof,
	}
}

func runExecutorJournalProcessLossHelper() {
	journal, err := Open(
		context.Background(),
		os.Getenv("PGDRILL_EXECUTOR_JOURNAL_ROOT"),
		Config{ExecutorID: "executor-1"},
	)
	if err != nil {
		os.Exit(84)
	}
	stage := os.Getenv("PGDRILL_EXECUTOR_JOURNAL_STAGE")
	fault := func(observed string) {
		if observed != stage {
			return
		}
		if stage == "before-commit" {
			os.Exit(82)
		}
		os.Exit(83)
	}
	operation := os.Getenv("PGDRILL_EXECUTOR_JOURNAL_OPERATION")
	switch operation {
	case "admit":
		payload, err := os.ReadFile(os.Getenv("PGDRILL_EXECUTOR_JOURNAL_SNAPSHOT"))
		if err != nil {
			os.Exit(86)
		}
		snapshot, err := attemptdispatch.ParseAssignmentSnapshot(payload)
		if err != nil {
			os.Exit(87)
		}
		_, _ = journal.admitAssignment(
			context.Background(), snapshot, operationOptions{fault: fault},
		)
	case "prepare":
		_, _ = journal.prepareHeartbeat(
			context.Background(),
			os.Getenv("PGDRILL_EXECUTOR_JOURNAL_CLAIM"),
			operationOptions{fault: fault},
		)
	case "acknowledge":
		payload, err := os.ReadFile(os.Getenv("PGDRILL_EXECUTOR_JOURNAL_RECEIPT"))
		if err != nil {
			os.Exit(88)
		}
		var receipt controllerstore.AttemptHeartbeatReceipt
		if err := json.Unmarshal(payload, &receipt); err != nil {
			os.Exit(89)
		}
		_, _ = journal.acknowledgeHeartbeat(
			context.Background(), receipt, operationOptions{fault: fault},
		)
	default:
		os.Exit(90)
	}
	os.Exit(85)
}

func clearFixtureRevisions(fleet *planner.Fleet) {
	for index := range fleet.Sources {
		fleet.Sources[index].Revision = ""
	}
	for poolIndex := range fleet.TargetPools {
		fleet.TargetPools[poolIndex].Revision = ""
		for targetIndex := range fleet.TargetPools[poolIndex].Targets {
			fleet.TargetPools[poolIndex].Targets[targetIndex].Revision = ""
		}
	}
	for index := range fleet.ProbeProfiles {
		fleet.ProbeProfiles[index].Revision = ""
	}
	for index := range fleet.RecoveryPolicies {
		fleet.RecoveryPolicies[index].Revision = ""
	}
	for index := range fleet.DrillSets {
		fleet.DrillSets[index].Revision = ""
	}
}
