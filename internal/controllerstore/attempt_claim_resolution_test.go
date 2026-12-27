package controllerstore

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestReconcileAttemptClaimDurablyClosesUnassignedIdentity(t *testing.T) {
	store, admitted := newAttemptStore(t, "a")
	request := claimRequestForTest(t, store, testClaimA, "executor-a", 5*time.Minute)
	first, err := store.reconcileAttemptClaim(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
	)
	if err != nil {
		t.Fatal(err)
	}
	if first.Assignment != nil || first.Resolution == nil || !first.ResolutionCreated ||
		first.Resolution.Disposition != AttemptClaimUnassigned ||
		first.Resolution.ClaimID != request.ClaimID ||
		first.Resolution.HolderID != request.HolderID ||
		first.Resolution.LeaseDuration != request.LeaseDuration {
		t.Fatalf("ReconcileAttemptClaim() = %+v", first)
	}
	diagnostics, err := store.Diagnostics(context.Background())
	if err != nil || diagnostics.ClaimResolutionCount != 1 ||
		diagnostics.LastClaimResolutionSequence != 1 {
		t.Fatalf("claim resolution diagnostics = %+v, err=%v", diagnostics, err)
	}
	payload, err := first.Resolution.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseAttemptClaimResolution(payload)
	if err != nil || !reflect.DeepEqual(parsed, *first.Resolution) {
		t.Fatalf("ParseAttemptClaimResolution() = %+v, err=%v", parsed, err)
	}

	retry, err := store.reconcileAttemptClaim(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	)
	if err != nil || retry.Assignment != nil || retry.Resolution == nil ||
		retry.ResolutionCreated || !reflect.DeepEqual(*retry.Resolution, *first.Resolution) {
		t.Fatalf("ReconcileAttemptClaim() retry = %+v, err=%v", retry, err)
	}

	createAttemptAt(
		t, store, admitted.Run.RunID, testAttemptA, "target:a", testTime.Add(4*time.Minute),
	)
	if _, err := store.claimNextAttempt(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	); !errors.Is(err, ErrAttemptClaimResolved) {
		t.Fatalf("ClaimNextAttempt(resolved claim) error = %v", err)
	}
	other := claimAt(
		t, store, testClaimB, "executor-a", 5*time.Minute, testTime.Add(5*time.Minute),
	)
	if other.Attempt.AttemptID != testAttemptA {
		t.Fatalf("other claim attempt = %q, want %q", other.Attempt.AttemptID, testAttemptA)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileAttemptClaimReturnsActiveAssignment(t *testing.T) {
	store, admitted := newAttemptStore(t, "a")
	createAttemptAt(
		t, store, admitted.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute),
	)
	request := claimRequestForTest(t, store, testClaimA, "executor-a", 5*time.Minute)
	claimed := claimAt(
		t, store, request.ClaimID, request.HolderID, request.LeaseDuration,
		testTime.Add(4*time.Minute),
	)
	result, err := store.reconcileAttemptClaim(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	)
	if err != nil {
		t.Fatal(err)
	}
	if result.Assignment == nil || result.Resolution != nil || result.ResolutionCreated ||
		result.Assignment.AttemptID != claimed.Attempt.AttemptID ||
		result.Assignment.Lease == nil ||
		result.Assignment.Lease.LeaseID != claimed.Attempt.Lease.LeaseID {
		t.Fatalf("ReconcileAttemptClaim() = %+v", result)
	}
	var count int
	if err := store.database.QueryRow(`SELECT count(*) FROM controller_attempt_claim_resolutions`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("claim resolution count = %d, want 0", count)
	}
}

func TestReconcileAttemptClaimRetainsInactiveLeaseEvidence(t *testing.T) {
	tests := []struct {
		name          string
		transition    attemptEventKind
		transitionAt  time.Time
		wantEventKind string
	}{
		{name: "released", transition: eventLeaseReleased, transitionAt: testTime.Add(5 * time.Minute), wantEventKind: "lease_released"},
		{name: "expired", transition: eventLeaseExpired, transitionAt: testTime.Add(9 * time.Minute), wantEventKind: "lease_expired"},
		{name: "terminal", transition: eventTerminal, transitionAt: testTime.Add(6 * time.Minute), wantEventKind: "terminal"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store, admitted := newAttemptStore(t, "a")
			createAttemptAt(
				t, store, admitted.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute),
			)
			claimed := claimAt(
				t, store, testClaimA, "executor-a", 5*time.Minute, testTime.Add(4*time.Minute),
			)
			proof := proofOf(claimed.Attempt)
			extra := ""
			if test.transition == eventTerminal {
				transitionAt(t, store, proof, eventExecutionStarted, testTime.Add(5*time.Minute), 0, "", "")
				extra = "passed\x00sha256:" + strings.Repeat("a", 64)
			}
			transitionAt(t, store, proof, test.transition, test.transitionAt, 0, "", extra)
			request := claimRequestForTest(
				t, store, testClaimA, "executor-a", 5*time.Minute,
			)
			result, err := store.reconcileAttemptClaim(
				context.Background(), request,
				attemptOptions{now: func() time.Time { return testTime.Add(10 * time.Minute) }},
			)
			if err != nil {
				t.Fatal(err)
			}
			if result.Assignment != nil || result.Resolution == nil || !result.ResolutionCreated ||
				result.Resolution.Disposition != AttemptClaimInactive ||
				result.Resolution.Lease == nil || result.Resolution.InactiveEvent == nil ||
				result.Resolution.Lease.LeaseID != proof.LeaseID ||
				result.Resolution.InactiveEvent.Kind != test.wantEventKind {
				t.Fatalf("ReconcileAttemptClaim() = %+v", result)
			}
			if _, err := store.claimNextAttempt(
				context.Background(), request,
				attemptOptions{now: func() time.Time { return testTime.Add(11 * time.Minute) }},
			); !errors.Is(err, ErrAttemptClaimResolved) {
				t.Fatalf("ClaimNextAttempt(inactive claim) error = %v", err)
			}
			if err := store.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReconcileAttemptClaimRejectsInputReuse(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	request := claimRequestForTest(t, store, testClaimA, "executor-a", 5*time.Minute)
	if _, err := store.reconcileAttemptClaim(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
	); err != nil {
		t.Fatal(err)
	}
	changedHolder := request
	changedHolder.HolderID = "executor-b"
	changedDuration := request
	changedDuration.LeaseDuration = 6 * time.Minute
	for _, changed := range []ClaimRequest{changedHolder, changedDuration} {
		if _, err := store.ReconcileAttemptClaim(context.Background(), changed); !errors.Is(err, ErrAttemptConflict) {
			t.Fatalf("ReconcileAttemptClaim(%+v) error = %v", changed, err)
		}
		if _, err := store.ClaimNextAttempt(context.Background(), changed); !errors.Is(err, ErrAttemptConflict) {
			t.Fatalf("ClaimNextAttempt(%+v) error = %v", changed, err)
		}
	}
}

func TestAttemptClaimResolutionSerializesBeforeClaim(t *testing.T) {
	store, admitted := newAttemptStore(t, "a")
	createAttemptAt(
		t, store, admitted.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute),
	)
	request := claimRequestForTest(t, store, testClaimA, "executor-a", 5*time.Minute)
	entered := make(chan struct{})
	proceed := make(chan struct{})
	resolutionResults := make(chan AttemptClaimReconcileResult, 1)
	resolutionErrors := make(chan error, 1)
	go func() {
		result, err := store.reconcileAttemptClaim(
			context.Background(), request,
			attemptOptions{
				now: func() time.Time { return testTime.Add(4 * time.Minute) },
				fault: func(stage string) {
					if stage == "before-commit" {
						close(entered)
						<-proceed
					}
				},
			},
		)
		resolutionResults <- result
		resolutionErrors <- err
	}()
	<-entered
	claimErrors := make(chan error, 1)
	go func() {
		_, err := store.claimNextAttempt(
			context.Background(), request,
			attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
		)
		claimErrors <- err
	}()
	close(proceed)
	result := <-resolutionResults
	if err := <-resolutionErrors; err != nil || result.Resolution == nil {
		t.Fatalf("ReconcileAttemptClaim() = %+v, err=%v", result, err)
	}
	if err := <-claimErrors; !errors.Is(err, ErrAttemptClaimResolved) {
		t.Fatalf("concurrent ClaimNextAttempt() error = %v", err)
	}
}

func TestAttemptClaimAssignmentSerializesBeforeResolution(t *testing.T) {
	store, admitted := newAttemptStore(t, "a")
	createAttemptAt(
		t, store, admitted.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute),
	)
	request := claimRequestForTest(t, store, testClaimA, "executor-a", 5*time.Minute)
	entered := make(chan struct{})
	proceed := make(chan struct{})
	claimResults := make(chan ClaimResult, 1)
	claimErrors := make(chan error, 1)
	go func() {
		result, err := store.claimNextAttempt(
			context.Background(), request,
			attemptOptions{
				now: func() time.Time { return testTime.Add(4 * time.Minute) },
				fault: func(stage string) {
					if stage == "before-commit" {
						close(entered)
						<-proceed
					}
				},
			},
		)
		claimResults <- result
		claimErrors <- err
	}()
	<-entered
	resolutionResults := make(chan AttemptClaimReconcileResult, 1)
	resolutionErrors := make(chan error, 1)
	go func() {
		result, err := store.reconcileAttemptClaim(
			context.Background(), request,
			attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
		)
		resolutionResults <- result
		resolutionErrors <- err
	}()
	close(proceed)
	claimed := <-claimResults
	if err := <-claimErrors; err != nil || claimed.Attempt.Lease == nil {
		t.Fatalf("ClaimNextAttempt() = %+v, err=%v", claimed, err)
	}
	resolved := <-resolutionResults
	if err := <-resolutionErrors; err != nil || resolved.Assignment == nil || resolved.Resolution != nil {
		t.Fatalf("ReconcileAttemptClaim() = %+v, err=%v", resolved, err)
	}
	if resolved.Assignment.Lease == nil ||
		resolved.Assignment.Lease.LeaseID != claimed.Attempt.Lease.LeaseID {
		t.Fatalf("resolved assignment = %+v, claimed=%+v", resolved.Assignment, claimed.Attempt)
	}
}

func TestAttemptClaimResolutionValidationAndCorruption(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	request := claimRequestForTest(t, store, testClaimA, "executor-a", 5*time.Minute)
	result, err := store.reconcileAttemptClaim(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseAttemptClaimResolution(append(result.Resolution.CanonicalMustForTest(t), '\n')); err == nil {
		t.Fatal("ParseAttemptClaimResolution(non-canonical) error = nil")
	}
	if _, err := store.database.Exec(`PRAGMA ignore_check_constraints=ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.database.Exec(`
UPDATE controller_attempt_claim_resolutions
SET resolution_id = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
`); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(context.Background()); !errors.Is(err, ErrAttemptCorrupt) {
		t.Fatalf("Verify() corruption error = %v", err)
	}
}

func TestOpenRejectsCorruptAttemptClaimResolution(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	request := claimRequestForTest(t, store, testClaimA, "executor-a", 5*time.Minute)
	if _, err := store.reconcileAttemptClaim(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
	); err != nil {
		t.Fatal(err)
	}
	path := store.path
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	mutateDatabase(t, path, `
UPDATE controller_attempt_claim_resolutions
SET resolution_id = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
`)
	if _, err := open(context.Background(), root, deterministicOptions()); !errors.Is(err, ErrAttemptCorrupt) {
		t.Fatalf("Open() corruption error = %v, want ErrAttemptCorrupt", err)
	}
}

func TestClaimResolutionStorageRejectsIncompleteEpochPair(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	request := claimRequestForTest(t, store, testClaimA, "executor-a", 5*time.Minute)
	if _, err := store.reconcileAttemptClaim(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
	); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`UPDATE controller_attempt_claim_resolutions SET claim_epoch=NULL WHERE claim_id=?`,
		`UPDATE controller_attempt_claim_resolutions SET controller_epoch=NULL WHERE claim_id=?`,
	} {
		if _, err := store.database.Exec(statement, request.ClaimID); err == nil {
			t.Fatalf("storage accepted incomplete claim resolution epoch: %s", statement)
		}
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAttemptClaimResolutionRejectsMalformedContent(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	request := claimRequestForTest(t, store, testClaimA, "executor-a", 5*time.Minute)
	result, err := store.reconcileAttemptClaim(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
	)
	if err != nil {
		t.Fatal(err)
	}
	valid := *result.Resolution
	invalid := []struct {
		name   string
		mutate func(*AttemptClaimResolution)
	}{
		{name: "database identity", mutate: func(value *AttemptClaimResolution) { value.DatabaseID = "bad" }},
		{name: "sequence", mutate: func(value *AttemptClaimResolution) { value.Sequence = 0 }},
		{name: "resolution identity", mutate: func(value *AttemptClaimResolution) { value.ResolutionID = "bad" }},
		{name: "claim epoch", mutate: func(value *AttemptClaimResolution) { value.ClaimEpoch = "bad" }},
		{name: "controller epoch", mutate: func(value *AttemptClaimResolution) { value.ControllerEpoch = "bad" }},
		{name: "claim stream", mutate: func(value *AttemptClaimResolution) { value.StreamID = "bad" }},
		{name: "claim sequence", mutate: func(value *AttemptClaimResolution) { value.ClaimSequence = 0 }},
		{name: "claim identity", mutate: func(value *AttemptClaimResolution) { value.ClaimID = "bad" }},
		{name: "holder", mutate: func(value *AttemptClaimResolution) { value.HolderID = "bad holder" }},
		{name: "lease duration", mutate: func(value *AttemptClaimResolution) { value.LeaseDuration = time.Millisecond }},
		{name: "resolution time", mutate: func(value *AttemptClaimResolution) { value.ResolvedAt = time.Time{} }},
		{name: "disposition", mutate: func(value *AttemptClaimResolution) { value.Disposition = "unknown" }},
		{
			name: "unassigned lease evidence",
			mutate: func(value *AttemptClaimResolution) {
				value.Lease = &AttemptClaimResolutionLease{}
			},
		},
		{
			name: "inactive without evidence",
			mutate: func(value *AttemptClaimResolution) {
				value.Disposition = AttemptClaimInactive
			},
		},
	}
	for _, test := range invalid {
		t.Run(test.name, func(t *testing.T) {
			candidate := valid
			test.mutate(&candidate)
			if err := candidate.Validate(); err == nil {
				t.Fatal("Validate() error = nil")
			}
		})
	}
}

func TestParseAttemptClaimResolutionRejectsInvalidEncoding(t *testing.T) {
	invalid := []struct {
		name    string
		payload []byte
	}{
		{name: "empty"},
		{name: "oversized", payload: make([]byte, maxAttemptClaimResolutionBytes+1)},
		{name: "unknown field", payload: []byte(`{"schema_version":"pgdrill.controller-attempt-claim-resolution/v1","unknown":true}`)},
		{name: "unsupported schema", payload: []byte(`{"schema_version":"unsupported"}`)},
		{
			name:    "invalid resolution time",
			payload: []byte(`{"schema_version":"pgdrill.controller-attempt-claim-resolution/v1","resolved_at":"invalid"}`),
		},
		{
			name:    "invalid lease issue time",
			payload: []byte(`{"schema_version":"pgdrill.controller-attempt-claim-resolution/v1","resolved_at":"2026-08-29T12:00:00Z","lease":{"issued_at":"invalid"}}`),
		},
		{
			name:    "invalid lease expiry",
			payload: []byte(`{"schema_version":"pgdrill.controller-attempt-claim-resolution/v1","resolved_at":"2026-08-29T12:00:00Z","lease":{"issued_at":"2026-08-29T12:00:00Z","initial_expires_at":"invalid"}}`),
		},
		{
			name:    "invalid event time",
			payload: []byte(`{"schema_version":"pgdrill.controller-attempt-claim-resolution/v1","resolved_at":"2026-08-29T12:00:00Z","inactive_event":{"occurred_at":"invalid"}}`),
		},
	}
	for _, test := range invalid {
		t.Run(test.name, func(t *testing.T) {
			if _, err := ParseAttemptClaimResolution(test.payload); err == nil {
				t.Fatal("ParseAttemptClaimResolution() error = nil")
			}
		})
	}
}

func TestParseAttemptClaimResolutionRejectsStreamSchemaMismatch(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	request := claimRequestForTest(t, store, testClaimA, "executor-a", 5*time.Minute)
	result, err := store.reconcileAttemptClaim(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
	)
	if err != nil {
		t.Fatal(err)
	}
	current := attemptClaimResolutionDocumentFor(*result.Resolution)
	legacyV1 := current
	legacyV1.SchemaVersion = attemptClaimResolutionSchemaV1
	legacyV2 := current
	legacyV2.SchemaVersion = attemptClaimResolutionSchemaV2
	currentWithoutPosition := current
	currentWithoutPosition.StreamID = ""
	currentWithoutPosition.ClaimSequence = 0

	for _, test := range []struct {
		name     string
		document attemptClaimResolutionDocument
	}{
		{name: "v1 with epoch and stream", document: legacyV1},
		{name: "v2 with stream", document: legacyV2},
		{name: "v3 without stream", document: currentWithoutPosition},
	} {
		t.Run(test.name, func(t *testing.T) {
			payload, err := json.Marshal(test.document)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ParseAttemptClaimResolution(payload); err == nil {
				t.Fatal("ParseAttemptClaimResolution() accepted inconsistent schema")
			}
		})
	}
}

func (r AttemptClaimResolution) CanonicalMustForTest(t *testing.T) []byte {
	t.Helper()
	payload, err := r.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func TestReconcileAttemptClaimValidationAndClosedStore(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	request := claimRequestForTest(t, store, testClaimA, "executor-a", 5*time.Minute)
	//lint:ignore SA1012 exercising the explicit nil-context contract
	if _, err := store.ReconcileAttemptClaim(nil, request); err == nil {
		t.Fatal("ReconcileAttemptClaim(nil) error = nil")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.ReconcileAttemptClaim(canceled, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("ReconcileAttemptClaim(canceled) error = %v", err)
	}
	badHolder := request
	badHolder.HolderID = "bad holder"
	badDuration := request
	badDuration.LeaseDuration = time.Millisecond
	invalid := []ClaimRequest{{}, badHolder, badDuration}
	for _, candidate := range invalid {
		if _, err := store.ReconcileAttemptClaim(context.Background(), candidate); err == nil {
			t.Fatalf("ReconcileAttemptClaim(%+v) error = nil", candidate)
		}
	}
	if _, err := store.reconcileAttemptClaim(context.Background(), request, attemptOptions{}); err == nil {
		t.Fatal("reconcileAttemptClaim(nil clock) error = nil")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReconcileAttemptClaim(context.Background(), request); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed ReconcileAttemptClaim() error = %v", err)
	}
	var nilStore *Store
	if _, err := nilStore.ReconcileAttemptClaim(context.Background(), request); !errors.Is(err, ErrClosed) {
		t.Fatalf("nil ReconcileAttemptClaim() error = %v", err)
	}
}

func TestAttemptClaimResolutionConcurrentExactRetry(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	request := claimRequestForTest(t, store, testClaimA, "executor-a", 5*time.Minute)
	const workers = 16
	results := make(chan AttemptClaimReconcileResult, workers)
	errorsFound := make(chan error, workers)
	var group sync.WaitGroup
	for range workers {
		group.Add(1)
		go func() {
			defer group.Done()
			result, err := store.reconcileAttemptClaim(
				context.Background(), request,
				attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
			)
			results <- result
			errorsFound <- err
		}()
	}
	group.Wait()
	close(results)
	close(errorsFound)
	for err := range errorsFound {
		if err != nil {
			t.Fatal(err)
		}
	}
	created := 0
	var expected *AttemptClaimResolution
	for result := range results {
		if result.ResolutionCreated {
			created++
		}
		if expected == nil {
			expected = result.Resolution
		} else if result.Resolution == nil || !reflect.DeepEqual(*result.Resolution, *expected) {
			t.Fatalf("concurrent resolution = %+v, want %+v", result.Resolution, expected)
		}
	}
	if created != 1 {
		t.Fatalf("created resolutions = %d, want 1", created)
	}
}

func TestAttemptClaimResolutionRejectsClockRollbackAndSequenceExhaustion(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	first := claimRequestForTest(t, store, testClaimA, "executor-a", 5*time.Minute)
	if _, err := store.reconcileAttemptClaim(
		context.Background(), first,
		attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
	); err != nil {
		t.Fatal(err)
	}
	second := claimRequestForTest(t, store, testClaimB, "executor-a", 5*time.Minute)
	if _, err := store.reconcileAttemptClaim(
		context.Background(), second,
		attemptOptions{now: func() time.Time { return testTime.Add(2 * time.Minute) }},
	); err == nil || !strings.Contains(err.Error(), "time precedes durable state") {
		t.Fatalf("ReconcileAttemptClaim(clock rollback) error = %v", err)
	}
	var count int
	if err := store.database.QueryRow(
		`SELECT count(*) FROM controller_attempt_claim_resolutions`,
	).Scan(&count); err != nil || count != 1 {
		t.Fatalf("claim resolution count after clock rollback = %d, err=%v", count, err)
	}
	if _, err := store.database.Exec(`
UPDATE controller_attempt_claim_resolution_state
SET last_sequence = ?
WHERE singleton = 1
`, int64(math.MaxInt64)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.reconcileAttemptClaim(
		context.Background(), second,
		attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	); err == nil || !strings.Contains(err.Error(), "sequence is exhausted") {
		t.Fatalf("ReconcileAttemptClaim(exhausted sequence) error = %v", err)
	}
	if _, err := store.database.Exec(`
UPDATE controller_attempt_claim_resolution_state
SET last_sequence = 1
WHERE singleton = 1
`); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAttemptClaimResolutionBackupIsSelfVerifying(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	request := claimRequestForTest(t, store, testClaimA, "executor-a", 5*time.Minute)
	result, err := store.reconcileAttemptClaim(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
	)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := store.backup(
		context.Background(), filepath.Join(t.TempDir(), "backup"), deterministicBackupOptions(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatal(err)
	}
	database, err := openDatabase(artifact.DatabasePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	metadata, err := validateSchemaMetadata(context.Background(), database, currentSchema)
	if err != nil {
		t.Fatal(err)
	}
	retained, found, err := loadAttemptClaimResolutionByClaim(
		context.Background(), database, metadata, request.ClaimID,
	)
	if err != nil || !found || !reflect.DeepEqual(retained, *result.Resolution) {
		t.Fatalf("backup resolution = %+v, found=%v, err=%v", retained, found, err)
	}
}

func TestAttemptClaimResolutionSurvivesProcessLossAtCommitBoundary(t *testing.T) {
	const helper = "PGDRILL_ATTEMPT_CLAIM_RESOLUTION_HELPER"
	if os.Getenv(helper) == "1" {
		store, err := Open(context.Background(), os.Getenv("PGDRILL_ATTEMPT_CLAIM_RESOLUTION_ROOT"))
		if err != nil {
			os.Exit(84)
		}
		stage := os.Getenv("PGDRILL_ATTEMPT_CLAIM_RESOLUTION_STAGE")
		_, _ = store.reconcileAttemptClaim(
			context.Background(),
			claimRequestForTest(t, store, testClaimA, "executor-a", 5*time.Minute),
			attemptOptions{
				now: func() time.Time { return testTime.Add(3 * time.Minute) },
				fault: func(observed string) {
					if observed != stage {
						return
					}
					if stage == "before-commit" {
						os.Exit(82)
					}
					os.Exit(83)
				},
			},
		)
		os.Exit(85)
	}

	for _, test := range []struct {
		stage             string
		exitCode          int
		wantCreated       bool
		wantPositionsSeen int
	}{
		{stage: "before-commit", exitCode: 82, wantCreated: true},
		{stage: "after-commit", exitCode: 83, wantCreated: false, wantPositionsSeen: 1},
	} {
		t.Run(test.stage, func(t *testing.T) {
			root := prepareClosedAttemptStore(t, false)
			command := exec.Command(
				os.Args[0],
				"-test.run=^TestAttemptClaimResolutionSurvivesProcessLossAtCommitBoundary$",
			)
			command.Env = append(os.Environ(),
				helper+"=1",
				"PGDRILL_ATTEMPT_CLAIM_RESOLUTION_ROOT="+root,
				"PGDRILL_ATTEMPT_CLAIM_RESOLUTION_STAGE="+test.stage,
			)
			err := command.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != test.exitCode {
				t.Fatalf("helper error = %v, want exit %d", err, test.exitCode)
			}
			reopened, err := Open(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close() //nolint:errcheck
			if positions := claimStreamPositionCount(t, reopened); positions != test.wantPositionsSeen {
				t.Fatalf("claim stream positions after process loss = %d, want %d", positions, test.wantPositionsSeen)
			}
			result, err := reopened.reconcileAttemptClaim(
				context.Background(),
				claimRequestForTest(
					t, reopened, testClaimA, "executor-a", 5*time.Minute,
				),
				attemptOptions{now: func() time.Time { return testTime.Add(3 * time.Minute) }},
			)
			if err != nil || result.Resolution == nil ||
				result.ResolutionCreated != test.wantCreated {
				t.Fatalf("resolution after process loss = %+v, err=%v", result, err)
			}
			if err := reopened.Verify(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}
