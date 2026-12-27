package executor

import (
	"bytes"
	"context"
	"encoding/hex"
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
)

func TestAssignmentClaimSurvivesRestartAndAdmitsAtomically(t *testing.T) {
	root := filepath.Join(t.TempDir(), "executor")
	journal := openAssignmentClaimJournal(t, root)
	prepared, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute)
	if err != nil || !prepared.Created {
		t.Fatalf("PrepareAssignmentClaim() = %+v, err=%v", prepared, err)
	}
	if prepared.Claim.StreamID != journal.journalID || prepared.Claim.Sequence != 1 {
		t.Fatalf("first claim stream position = %s/%d", prepared.Claim.StreamID, prepared.Claim.Sequence)
	}
	diagnostics, err := journal.Diagnostics(context.Background())
	if err != nil || diagnostics.AssignmentClaimCount != 1 ||
		diagnostics.PendingAssignmentClaimCount != 1 ||
		diagnostics.ClaimStreamID != journal.journalID || diagnostics.LastClaimSequence != 1 ||
		diagnostics.PreservedClaimSequence != 0 ||
		!diagnostics.LastClaimPreparedAt.Equal(prepared.Claim.PreparedAt) {
		t.Fatalf("pending claim diagnostics = %+v, err=%v", diagnostics, err)
	}
	retry, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 0)
	if err != nil || retry.Created || retry.Claim != prepared.Claim {
		t.Fatalf("PrepareAssignmentClaim() retry = %+v, err=%v", retry, err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}

	journal, err = Open(context.Background(), root, Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	pending, found, err := journal.PendingAssignmentClaim(context.Background())
	if err != nil || !found || pending != prepared.Claim {
		t.Fatalf("PendingAssignmentClaim() after restart = %+v, found=%v, err=%v", pending, found, err)
	}
	_, _, snapshot := controllerAssignmentFixtureForIDs(
		t,
		"attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		pending.ClaimID,
		pending,
	)
	admitted, err := journal.AdmitClaimedAssignment(context.Background(), snapshot)
	if err != nil || !admitted.Created || admitted.Assignment.ClaimID != pending.ClaimID {
		t.Fatalf("AdmitClaimedAssignment() = %+v, err=%v", admitted, err)
	}
	if _, found, err := journal.PendingAssignmentClaim(context.Background()); err != nil || found {
		t.Fatalf("pending claim after admission found=%v, err=%v", found, err)
	}
	var claimCount, resolvedCount int
	if err := journal.database.QueryRow(`
SELECT count(*), count(assignment_digest)
FROM executor_assignment_claims
`).Scan(&claimCount, &resolvedCount); err != nil {
		t.Fatal(err)
	}
	if claimCount != 1 || resolvedCount != 1 {
		t.Fatalf("assignment claim ledger counts = %d/%d, want 1/1", claimCount, resolvedCount)
	}
	diagnostics, err = journal.Diagnostics(context.Background())
	if err != nil || diagnostics.AssignmentClaimCount != 1 ||
		diagnostics.PendingAssignmentClaimCount != 0 {
		t.Fatalf("resolved claim diagnostics = %+v, err=%v", diagnostics, err)
	}
	exactRetry, err := journal.AdmitClaimedAssignment(context.Background(), snapshot)
	if err != nil || exactRetry.Created ||
		exactRetry.Assignment.AssignmentDigest != admitted.Assignment.AssignmentDigest {
		t.Fatalf("AdmitClaimedAssignment() retry = %+v, err=%v", exactRetry, err)
	}
	if _, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute); !errors.Is(err, ErrAssignmentClaimBlocked) {
		t.Fatalf("second PrepareAssignmentClaim() error = %v", err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClaimedAdmissionRequiresOutboxHistory(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	if _, err := journal.AdmitAssignment(context.Background(), snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AdmitClaimedAssignment(context.Background(), snapshot); !errors.Is(err, ErrAssignmentClaimNotFound) {
		t.Fatalf("AdmitClaimedAssignment() without history error = %v", err)
	}
}

func TestClaimedAdmissionRejectsMissingPendingRequest(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	t.Cleanup(func() { _ = journal.Close() })
	if _, err := journal.AdmitClaimedAssignment(context.Background(), snapshot); !errors.Is(err, ErrAssignmentClaimNotFound) {
		t.Fatalf("AdmitClaimedAssignment() missing request error = %v", err)
	}
}

func TestClaimedAdmissionRejectsConflictingExactRetry(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	prepared, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, _, first := controllerAssignmentFixtureForIDs(
		t,
		"attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		prepared.Claim.ClaimID,
		prepared.Claim,
	)
	if _, err := journal.AdmitClaimedAssignment(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	_, _, conflicting := controllerAssignmentFixtureForIDs(
		t,
		"attempt-bbbbbbbbbbbbbbbbbbbbbbbb",
		prepared.Claim.ClaimID,
		prepared.Claim,
	)
	if _, err := journal.AdmitClaimedAssignment(context.Background(), conflicting); !errors.Is(err, ErrAssignmentConflict) {
		t.Fatalf("AdmitClaimedAssignment() conflict error = %v", err)
	}
}

func TestAssignmentClaimRejectsLeaseDurationMismatch(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	prepared, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 4*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, _, snapshot := controllerAssignmentFixtureForIDs(
		t,
		"attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		prepared.Claim.ClaimID,
		prepared.Claim,
	)
	if _, err := journal.AdmitClaimedAssignment(context.Background(), snapshot); !errors.Is(err, ErrAssignmentClaimConflict) {
		t.Fatalf("AdmitClaimedAssignment() duration mismatch error = %v", err)
	}
}

func TestAssignmentClaimSerializesConcurrentPreparation(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	t.Cleanup(func() { _ = journal.Close() })

	const workers = 24
	results := make(chan PrepareAssignmentClaimResult, workers)
	errorsFound := make(chan error, workers)
	var group sync.WaitGroup
	for range workers {
		group.Add(1)
		go func() {
			defer group.Done()
			result, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute)
			if err != nil {
				errorsFound <- err
				return
			}
			results <- result
		}()
	}
	group.Wait()
	close(results)
	close(errorsFound)
	for err := range errorsFound {
		t.Fatal(err)
	}
	created := 0
	var claim AssignmentClaim
	for result := range results {
		if result.Created {
			created++
		}
		if claim.ClaimID == "" {
			claim = result.Claim
		} else if result.Claim != claim {
			t.Fatalf("concurrent prepare returned different claims: %+v != %+v", result.Claim, claim)
		}
	}
	if created != 1 {
		t.Fatalf("created claim results = %d, want 1", created)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAssignmentClaimRejectsMismatchedAndBypassAdmission(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	prepared, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, _, other := controllerAssignmentFixtureForIDs(
		t,
		"attempt-bbbbbbbbbbbbbbbbbbbbbbbb",
		"claim-bbbbbbbbbbbbbbbbbbbbbbbb",
	)
	if _, err := journal.AdmitClaimedAssignment(context.Background(), other); !errors.Is(err, ErrAssignmentClaimConflict) {
		t.Fatalf("mismatched AdmitClaimedAssignment() error = %v", err)
	}
	if _, err := journal.AdmitAssignment(context.Background(), other); !errors.Is(err, ErrAssignmentClaimPending) {
		t.Fatalf("bypass AdmitAssignment() error = %v", err)
	}
	pending, found, err := journal.PendingAssignmentClaim(context.Background())
	if err != nil || !found || pending != prepared.Claim {
		t.Fatalf("pending claim after rejected admission = %+v, found=%v, err=%v", pending, found, err)
	}
}

func TestAssignmentClaimMatchingSupportsEachProtocolGeneration(t *testing.T) {
	_, _, currentSnapshot := controllerAssignmentFixture(t)
	currentAssignment, err := currentSnapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	v2Snapshot := assignmentSnapshotV2(t, currentSnapshot)
	v2Assignment, err := v2Snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	lease := currentAssignment.Attempt.Lease
	v2Claim := AssignmentClaim{
		ClaimID:         lease.ClaimID,
		HolderID:        lease.HolderID,
		ControllerID:    currentAssignment.Controller.DatabaseID,
		AssignmentEpoch: currentAssignment.Controller.EpochID,
		LeaseDuration:   lease.ExpiresAt.Sub(lease.IssuedAt),
	}
	v3Claim := v2Claim
	v3Claim.StreamID = lease.StreamID
	v3Claim.Sequence = lease.ClaimSequence

	if err := matchAssignmentClaim(v2Claim, v2Assignment); err != nil {
		t.Fatalf("matchAssignmentClaim(v2) error = %v", err)
	}
	if err := matchAssignmentClaim(v3Claim, currentAssignment); err != nil {
		t.Fatalf("matchAssignmentClaim(v3) error = %v", err)
	}
	if err := matchAssignmentClaim(v2Claim, currentAssignment); !errors.Is(err, ErrAssignmentClaimConflict) {
		t.Fatalf("v2 claim with v3 assignment error = %v, want ErrAssignmentClaimConflict", err)
	}
	if err := matchAssignmentClaim(v3Claim, v2Assignment); !errors.Is(err, ErrAssignmentClaimConflict) {
		t.Fatalf("v3 claim with v2 assignment error = %v, want ErrAssignmentClaimConflict", err)
	}
}

func TestAssignmentClaimBlocksStartupReconciliation(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	if _, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.BeginStartupReconciliation(
		context.Background(),
		strings.Repeat("a", journalIdentityBytes*2),
	); !errors.Is(err, ErrAssignmentClaimPending) {
		t.Fatalf("BeginStartupReconciliation() error = %v", err)
	}
}

func TestAssignmentClaimVerificationRejectsMetadataMismatch(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	if _, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.database.Exec(`
UPDATE executor_assignment_claims SET holder_id = 'executor-2'
`); err != nil {
		t.Fatal(err)
	}
	if err := journal.Verify(context.Background()); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Verify() error = %v, want ErrCorrupt", err)
	}
}

func TestAssignmentClaimVerificationRejectsResolutionDrift(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	prepared, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, _, snapshot := controllerAssignmentFixtureForIDs(
		t,
		"attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		prepared.Claim.ClaimID,
		prepared.Claim,
	)
	if _, err := journal.AdmitClaimedAssignment(context.Background(), snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.database.Exec(`
UPDATE executor_assignment_claims
SET resolved_at = '2030-01-01T00:00:00Z'
`); err != nil {
		t.Fatal(err)
	}
	if err := journal.Verify(context.Background()); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Verify() resolution drift error = %v, want ErrCorrupt", err)
	}
}

func TestAssignmentClaimVerificationRejectsResolvedInputDrift(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	prepared, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, _, snapshot := controllerAssignmentFixtureForIDs(
		t,
		"attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		prepared.Claim.ClaimID,
		prepared.Claim,
	)
	if _, err := journal.AdmitClaimedAssignment(context.Background(), snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.database.Exec(`
UPDATE executor_assignment_claims SET lease_duration_ns = 240000000000
`); err != nil {
		t.Fatal(err)
	}
	if err := journal.Verify(context.Background()); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Verify() resolved input drift error = %v, want ErrCorrupt", err)
	}
	if _, err := journal.AdmitClaimedAssignment(context.Background(), snapshot); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("AdmitClaimedAssignment() resolved input drift error = %v", err)
	}
}

func TestAssignmentClaimVerificationRejectsMultiplePendingRows(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	prepared, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.database.Exec(`DROP INDEX executor_assignment_claims_one_pending`); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.database.Exec(`
INSERT INTO executor_assignment_claims (
	    claim_id, holder_id, lease_duration_ns, prepared_at,
	    assignment_digest, resolved_at, claim_protocol, controller_id,
	    assignment_epoch, claim_stream_id, claim_sequence
) VALUES (?, ?, ?, ?, NULL, NULL, 3, ?, ?, ?, 2)
`,
		"claim-ffffffffffffffffffffffff",
		prepared.Claim.HolderID,
		int64(prepared.Claim.LeaseDuration),
		canonicalTime(prepared.Claim.PreparedAt),
		prepared.Claim.ControllerID,
		prepared.Claim.AssignmentEpoch,
		prepared.Claim.StreamID,
	); err != nil {
		t.Fatal(err)
	}
	if err := verifyAssignmentClaim(context.Background(), journal.database, journalMetadata{
		journalID: journal.journalID, executorID: journal.executorID,
		createdAt: prepared.Claim.PreparedAt,
	}); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("verifyAssignmentClaim() error = %v, want ErrCorrupt", err)
	}
}

func TestAssignmentClaimVerificationRejectsRowsBeyondAssignmentLimit(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	if _, err := journal.database.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	tx, err := journal.database.Begin()
	if err != nil {
		t.Fatal(err)
	}
	statement, err := tx.Prepare(`
INSERT INTO executor_assignment_claims (
	    claim_id, holder_id, lease_duration_ns, prepared_at,
	    resolution_kind, assignment_digest, resolved_at, claim_protocol
) VALUES (?, 'executor-1', ?, ?, 'assignment', ?, ?, 1)
`)
	if err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	preparedAt := canonicalTime(time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC))
	for index := 0; index <= maxRetainedAssignmentClaims; index++ {
		claimID := fmt.Sprintf("claim-%024x", index)
		digest := fmt.Sprintf("sha256:%064x", index)
		if _, err := statement.Exec(
			claimID,
			int64(5*time.Minute),
			preparedAt,
			digest,
			preparedAt,
		); err != nil {
			_ = statement.Close()
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := statement.Close(); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	err = verifyAssignmentClaim(context.Background(), journal.database, journalMetadata{
		journalID:  journal.journalID,
		executorID: journal.executorID,
		createdAt:  time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC),
	})
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("verifyAssignmentClaim() error = %v, want ErrCorrupt", err)
	}
}

func TestAssignmentClaimValidationAndClosedJournal(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	//lint:ignore SA1012 exercising the explicit nil-context contract
	if _, err := journal.PrepareAssignmentClaim(nil, testAssignmentEpochIdentity, 5*time.Minute); err == nil {
		t.Fatal("PrepareAssignmentClaim(nil) error = nil")
	}
	if _, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, time.Millisecond); err == nil {
		t.Fatal("PrepareAssignmentClaim(short duration) error = nil")
	}
	if _, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 2*time.Hour); err == nil {
		t.Fatal("PrepareAssignmentClaim(long duration) error = nil")
	}
	//lint:ignore SA1012 exercising the explicit nil-context contract
	if _, _, err := journal.PendingAssignmentClaim(nil); err == nil {
		t.Fatal("PendingAssignmentClaim(nil) error = nil")
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed PrepareAssignmentClaim() error = %v", err)
	}
	if _, _, err := journal.PendingAssignmentClaim(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed PendingAssignmentClaim() error = %v", err)
	}
}

func TestAssignmentClaimValidateRejectsInvalidFields(t *testing.T) {
	valid := AssignmentClaim{
		ClaimID:         "claim-aaaaaaaaaaaaaaaaaaaaaaaa",
		HolderID:        "executor-1",
		ControllerID:    testAssignmentEpochIdentity.DatabaseID,
		AssignmentEpoch: testAssignmentEpochIdentity.EpochID,
		StreamID:        strings.Repeat("b", journalIdentityBytes*2),
		Sequence:        1,
		LeaseDuration:   5 * time.Minute,
		PreparedAt:      time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC),
	}
	tests := []struct {
		name   string
		change func(*AssignmentClaim)
	}{
		{name: "claim id", change: func(value *AssignmentClaim) { value.ClaimID = "claim" }},
		{name: "holder", change: func(value *AssignmentClaim) { value.HolderID = "bad holder" }},
		{name: "controller", change: func(value *AssignmentClaim) { value.ControllerID = "bad" }},
		{name: "epoch", change: func(value *AssignmentClaim) { value.AssignmentEpoch = "bad" }},
		{name: "stream", change: func(value *AssignmentClaim) { value.StreamID = "bad" }},
		{name: "sequence", change: func(value *AssignmentClaim) { value.Sequence = 0 }},
		{name: "duration", change: func(value *AssignmentClaim) { value.LeaseDuration = 0 }},
		{name: "zero time", change: func(value *AssignmentClaim) { value.PreparedAt = time.Time{} }},
		{
			name: "non UTC time",
			change: func(value *AssignmentClaim) {
				value.PreparedAt = value.PreparedAt.In(time.FixedZone("offset", 3600))
			},
		},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid claim error = %v", err)
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			value := valid
			test.change(&value)
			if err := value.Validate(); err == nil {
				t.Fatalf("Validate(%s) error = nil", test.name)
			}
		})
	}
}

func TestAssignmentClaimMethodsHonorCancellationAndHolder(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := journal.PrepareAssignmentClaim(canceled, testAssignmentEpochIdentity, 5*time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("PrepareAssignmentClaim(canceled) error = %v", err)
	}
	if _, _, err := journal.PendingAssignmentClaim(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("PendingAssignmentClaim(canceled) error = %v", err)
	}
	_, _, snapshot := controllerAssignmentFixture(t)
	if _, err := journal.AdmitClaimedAssignment(canceled, snapshot); !errors.Is(err, context.Canceled) {
		t.Fatalf("AdmitClaimedAssignment(canceled) error = %v", err)
	}
	//lint:ignore SA1012 exercising the explicit nil-context contract
	if _, err := journal.AdmitClaimedAssignment(nil, snapshot); err == nil {
		t.Fatal("AdmitClaimedAssignment(nil) error = nil")
	}
	var nilJournal *Journal
	if _, err := nilJournal.AdmitClaimedAssignment(context.Background(), snapshot); !errors.Is(err, ErrClosed) {
		t.Fatalf("nil AdmitClaimedAssignment() error = %v", err)
	}
	other, err := Open(
		context.Background(),
		filepath.Join(t.TempDir(), "other-executor"),
		Config{ExecutorID: "executor-2"},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if _, err := other.AdmitClaimedAssignment(context.Background(), snapshot); err == nil {
		t.Fatal("AdmitClaimedAssignment(wrong holder) error = nil")
	}
}

func TestAssignmentClaimScannerRejectsMalformedStorage(t *testing.T) {
	tests := []struct {
		name      string
		statement string
		resolved  bool
	}{
		{name: "claim id", statement: `UPDATE executor_assignment_claims SET claim_id='claim'`},
		{name: "holder", statement: `UPDATE executor_assignment_claims SET holder_id=''`},
		{name: "duration", statement: `UPDATE executor_assignment_claims SET lease_duration_ns=1`},
		{name: "prepared time", statement: `UPDATE executor_assignment_claims SET prepared_at='invalid'`},
		{name: "protocol", statement: `UPDATE executor_assignment_claims SET claim_protocol=4`},
		{name: "legacy protocol with current context", statement: `UPDATE executor_assignment_claims SET claim_protocol=1`},
		{name: "missing controller", statement: `UPDATE executor_assignment_claims SET controller_id=NULL`},
		{name: "missing epoch", statement: `UPDATE executor_assignment_claims SET assignment_epoch=NULL`},
		{name: "invalid epoch", statement: `UPDATE executor_assignment_claims SET assignment_epoch='invalid'`},
		{name: "missing stream", statement: `UPDATE executor_assignment_claims SET claim_stream_id=NULL`},
		{name: "invalid stream", statement: `UPDATE executor_assignment_claims SET claim_stream_id='invalid'`},
		{name: "missing sequence", statement: `UPDATE executor_assignment_claims SET claim_sequence=NULL`},
		{name: "invalid sequence", statement: `UPDATE executor_assignment_claims SET claim_sequence=0`},
		{
			name: "incomplete resolution",
			statement: `UPDATE executor_assignment_claims
SET assignment_digest='sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'`,
			resolved: true,
		},
		{
			name: "resolution digest",
			statement: `UPDATE executor_assignment_claims
SET assignment_digest='invalid', resolved_at='2030-01-01T00:00:00Z'`,
			resolved: true,
		},
		{
			name: "resolution time",
			statement: `UPDATE executor_assignment_claims
SET assignment_digest='sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
    resolved_at='2020-01-01T00:00:00Z'`,
			resolved: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
			defer journal.Close() //nolint:errcheck
			prepared, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := journal.database.Exec(`PRAGMA ignore_check_constraints=ON`); err != nil {
				t.Fatal(err)
			}
			if test.resolved {
				if _, err := journal.database.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := journal.database.Exec(test.statement); err != nil {
				t.Fatal(err)
			}
			if test.resolved {
				if _, _, err := loadAssignmentClaimByID(
					context.Background(), journal.database, prepared.Claim.ClaimID,
				); !errors.Is(err, ErrCorrupt) {
					t.Fatalf("loadAssignmentClaimByID() error = %v", err)
				}
				return
			}
			if _, _, err := journal.PendingAssignmentClaim(context.Background()); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("PendingAssignmentClaim() error = %v", err)
			}
		})
	}
}

func TestAssignmentClaimStorageConstraintRejectsIncompleteControllerContext(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	prepared, err := journal.PrepareAssignmentClaim(
		context.Background(), testAssignmentEpochIdentity, 5*time.Minute,
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`UPDATE executor_assignment_claims SET controller_id=NULL WHERE claim_id=?`,
		`UPDATE executor_assignment_claims SET assignment_epoch=NULL WHERE claim_id=?`,
		`UPDATE executor_assignment_claims SET claim_stream_id=NULL WHERE claim_id=?`,
		`UPDATE executor_assignment_claims SET claim_sequence=NULL WHERE claim_id=?`,
		`UPDATE executor_assignment_claims SET claim_protocol=2 WHERE claim_id=?`,
		`UPDATE executor_assignment_claims SET claim_protocol=1 WHERE claim_id=?`,
	} {
		if _, err := journal.database.Exec(statement, prepared.Claim.ClaimID); err == nil {
			t.Fatalf("storage accepted inconsistent assignment claim: %s", statement)
		}
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAssignmentClaimIdentityCollisionIsBounded(t *testing.T) {
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "executor"))
	t.Cleanup(func() { _ = journal.Close() })
	prepared, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := hex.DecodeString(strings.TrimPrefix(prepared.Claim.ClaimID, "claim-"))
	if err != nil {
		t.Fatal(err)
	}
	journal.randomMu.Lock()
	journal.random = bytes.NewReader(bytes.Repeat(identity, assignmentClaimIdentityAttempts))
	journal.randomMu.Unlock()
	if _, err := journal.uniqueAssignmentClaimID(
		context.Background(), journal.database,
	); !errors.Is(err, ErrAssignmentClaimConflict) {
		t.Fatalf("uniqueAssignmentClaimID() error = %v", err)
	}
}

func TestAssignmentClaimIdentityFailureDoesNotPublishRequest(t *testing.T) {
	root := filepath.Join(t.TempDir(), "executor")
	journal, err := open(context.Background(), root, Config{ExecutorID: "executor-1"}, openOptions{
		now:    func() time.Time { return time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC) },
		random: bytes.NewReader(make([]byte, journalIdentityBytes)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	if _, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute); err == nil {
		t.Fatal("PrepareAssignmentClaim() identity error = nil")
	}
	if _, found, err := journal.PendingAssignmentClaim(context.Background()); err != nil || found {
		t.Fatalf("PendingAssignmentClaim() found=%v, err=%v", found, err)
	}
}

func TestAssignmentClaimSurvivesProcessLossAtCommitBoundaries(t *testing.T) {
	const helperEnvironment = "PGDRILL_EXECUTOR_ASSIGNMENT_CLAIM_HELPER"
	if os.Getenv(helperEnvironment) == "1" {
		runAssignmentClaimProcessLossHelper()
		return
	}

	for _, operation := range []string{"prepare", "admit"} {
		for _, stage := range []string{"before-commit", "after-commit"} {
			t.Run(operation+"-"+stage, func(t *testing.T) {
				root := filepath.Join(t.TempDir(), "executor")
				journal := openAssignmentClaimJournal(t, root)
				snapshotPath := ""
				if operation == "admit" {
					prepared, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute)
					if err != nil {
						t.Fatal(err)
					}
					_, _, snapshot := controllerAssignmentFixtureForIDs(
						t,
						"attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
						prepared.Claim.ClaimID,
						prepared.Claim,
					)
					snapshotPath = filepath.Join(t.TempDir(), "assignment.json")
					if err := os.WriteFile(snapshotPath, snapshot.CanonicalJSON(), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := journal.Close(); err != nil {
					t.Fatal(err)
				}
				command := exec.Command(
					os.Args[0],
					"-test.run=^TestAssignmentClaimSurvivesProcessLossAtCommitBoundaries$",
				)
				command.Env = append(os.Environ(),
					helperEnvironment+"=1",
					"PGDRILL_EXECUTOR_ASSIGNMENT_CLAIM_ROOT="+root,
					"PGDRILL_EXECUTOR_ASSIGNMENT_CLAIM_OPERATION="+operation,
					"PGDRILL_EXECUTOR_ASSIGNMENT_CLAIM_STAGE="+stage,
					"PGDRILL_EXECUTOR_ASSIGNMENT_CLAIM_SNAPSHOT="+snapshotPath,
				)
				err := command.Run()
				var exitErr *exec.ExitError
				wantExit := 92
				if stage == "after-commit" {
					wantExit = 93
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
				case "prepare":
					result, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute)
					if err != nil || result.Created != wantCreated ||
						result.Claim.StreamID != journal.journalID || result.Claim.Sequence != 1 {
						t.Fatalf("PrepareAssignmentClaim() retry = %+v, err=%v", result, err)
					}
				case "admit":
					payload, err := os.ReadFile(snapshotPath)
					if err != nil {
						t.Fatal(err)
					}
					snapshot, err := attemptdispatch.ParseAssignmentSnapshot(payload)
					if err != nil {
						t.Fatal(err)
					}
					result, err := journal.AdmitClaimedAssignment(context.Background(), snapshot)
					if err != nil || result.Created != wantCreated {
						t.Fatalf("AdmitClaimedAssignment() retry = %+v, err=%v", result, err)
					}
				}
				if err := journal.Verify(context.Background()); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func runAssignmentClaimProcessLossHelper() {
	journal, err := Open(
		context.Background(),
		os.Getenv("PGDRILL_EXECUTOR_ASSIGNMENT_CLAIM_ROOT"),
		Config{ExecutorID: "executor-1"},
	)
	if err != nil {
		os.Exit(94)
	}
	stage := os.Getenv("PGDRILL_EXECUTOR_ASSIGNMENT_CLAIM_STAGE")
	fault := func(observed string) {
		if observed != stage {
			return
		}
		if stage == "before-commit" {
			os.Exit(92)
		}
		os.Exit(93)
	}
	switch os.Getenv("PGDRILL_EXECUTOR_ASSIGNMENT_CLAIM_OPERATION") {
	case "prepare":
		_, _ = journal.prepareAssignmentClaim(
			context.Background(),
			testAssignmentEpochIdentity,
			5*time.Minute,
			operationOptions{fault: fault},
		)
	case "admit":
		payload, err := os.ReadFile(os.Getenv("PGDRILL_EXECUTOR_ASSIGNMENT_CLAIM_SNAPSHOT"))
		if err != nil {
			os.Exit(95)
		}
		snapshot, err := attemptdispatch.ParseAssignmentSnapshot(payload)
		if err != nil {
			os.Exit(96)
		}
		_, _ = journal.admitClaimedAssignment(
			context.Background(),
			snapshot,
			operationOptions{fault: fault},
		)
	default:
		os.Exit(97)
	}
	os.Exit(98)
}

func openAssignmentClaimJournal(t *testing.T, root string) *Journal {
	t.Helper()
	journal, err := open(context.Background(), root, Config{ExecutorID: "executor-1"}, openOptions{
		now:    func() time.Time { return time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC) },
		random: deterministicReader(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return journal
}
