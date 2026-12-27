package controllerstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestClaimCompactionAssessmentTracksAcknowledgementAndRetirementDependencies(t *testing.T) {
	store, identity, resolutions := compactionResolutionFixture(t)
	request := ClaimCompactionRequest{identity.StreamID, identity.AssignmentEpoch, 10, 11}
	unacknowledged := assessCompactionForTest(t, store, request)
	for _, claim := range unacknowledged.Claims {
		assertCompactionReasons(t, claim, "claim_not_retired", "outcome_not_acknowledged", "outside_acknowledged_prefix")
	}
	acknowledgeResolutionForRetirementTest(t, store, resolutions[1], testTime.Add(6*time.Minute))
	gap := assessCompactionForTest(t, store, request)
	assertCompactionReasons(t, gap.Claims[1], "claim_not_retired", "outside_acknowledged_prefix")
	if gap.Claims[1].AcknowledgementReceiptID == "" || gap.AcknowledgedThroughSequence != 9 {
		t.Fatalf("acknowledgement gap = %+v", gap)
	}
	acknowledgeResolutionForRetirementTest(t, store, resolutions[0], testTime.Add(7*time.Minute))
	acknowledged := assessCompactionForTest(t, store, request)
	assertCompactionReasons(t, acknowledged.Claims[0], "claim_not_retired")
	assertCompactionReasons(t, acknowledged.Claims[1], "acknowledgement_head_reference", "claim_not_retired")
	retireCompactionIntervalForTest(t, store, request, testTime.Add(8*time.Minute))
	retired := assessCompactionForTest(t, store, request)
	assertCompactionReasons(t, retired.Claims[0])
	assertCompactionReasons(t, retired.Claims[1], "acknowledgement_head_reference", "retirement_boundary_reference")
	if retired.ProtectedClaims != 1 || retired.Claims[0].OutcomeDigest != "sha256:"+resolutions[0].ResolutionID ||
		retired.Claims[1].RetirementBoundaries.Count != 1 || retired.Claims[0].RetirementBoundaries.Count != 0 {
		t.Fatalf("retired dependencies = %+v", retired)
	}
	seen := map[string]bool{}
	for _, value := range []ClaimCompactionAssessment{unacknowledged, gap, acknowledged, retired} {
		if seen[value.Digest] {
			t.Fatal("changed protocol state reused assessment digest")
		}
		seen[value.Digest] = true
	}
}

func TestClaimCompactionAssessmentRetainsAssignmentLifecycle(t *testing.T) {
	for _, state := range []string{"leased", "released", "reassigned", "running", "uncertain", "terminal"} {
		t.Run(state, func(t *testing.T) {
			store, admitted := newAttemptStore(t, "a")
			createAttemptAt(t, store, admitted.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
			identity := claimStreamIdentityForTest(t, store, strings.Repeat("a", databaseIdentityLen*2), "executor-a")
			enrollClaimStreamForPositionTest(t, store, identity)
			request := claimRequestAtPosition(identity, testClaimA, 30, 10*time.Minute)
			claimed, err := store.claimNextAttempt(context.Background(), request,
				attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.acknowledgeClaimOutcome(context.Background(), acknowledgementForLease(t, store, claimed.Attempt.Lease),
				attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }}); err != nil {
				t.Fatal(err)
			}
			proof := proofOf(claimed.Attempt)
			heartbeat := heartbeatAt(t, store, proof, testHeartbeatA, 1, testTime.Add(6*time.Minute))
			interval := ClaimCompactionRequest{identity.StreamID, identity.AssignmentEpoch, 30, 30}
			before := assessCompactionForTest(t, store, interval)
			switch state {
			case "released", "reassigned":
				transitionAt(t, store, proof, eventLeaseReleased, testTime.Add(7*time.Minute), 0, "operator-a", "")
				result, err := store.reconcileAttemptClaim(context.Background(), request,
					attemptOptions{now: func() time.Time { return testTime.Add(8 * time.Minute) }})
				if err != nil || result.Resolution == nil {
					t.Fatalf("inactive resolution = %+v, err=%v", result, err)
				}
				retireCompactionIntervalForTest(t, store, interval, testTime.Add(9*time.Minute))
				if state == "reassigned" {
					if _, err := store.claimNextAttempt(context.Background(), claimRequestAtPosition(identity, testClaimB, 31, 10*time.Minute),
						attemptOptions{now: func() time.Time { return testTime.Add(10 * time.Minute) }}); err != nil {
						t.Fatal(err)
					}
				}
			case "running", "uncertain", "terminal":
				transitionAt(t, store, proof, eventExecutionStarted, testTime.Add(7*time.Minute), 0, "", "")
				if state == "uncertain" {
					transitionAt(t, store, proof, eventLeaseExpired, testTime.Add(20*time.Minute), 0, "operator-a", "")
				}
				if state == "terminal" {
					transitionAt(t, store, proof, eventTerminal, testTime.Add(8*time.Minute), 0, "", "passed\x00"+digestOf("9"))
					retireCompactionIntervalForTest(t, store, interval, testTime.Add(9*time.Minute))
				}
			}
			after := assessCompactionForTest(t, store, interval)
			claim := after.Claims[0]
			heartbeatHash := sha256.Sum256([]byte("\"pgdrill.controller-claim-compaction-references/v1:heartbeats\"\n\"" + heartbeat.Receipt.ReceiptID + "\"\n"))
			if claim.Heartbeats.Digest != "sha256:"+hex.EncodeToString(heartbeatHash[:]) {
				t.Fatal("heartbeat dependency hash does not bind the content-addressed receipt")
			}
			if claim.OutcomeKind != ClaimOutcomeAssignment || claim.OutcomeDigest != "sha256:"+proof.LeaseID ||
				claim.AttemptID != testAttemptA || claim.RunID != admitted.Run.RunID ||
				claim.Heartbeats.Count != 1 || claim.AttemptEvents.Count < 3 || after.ProtectedClaims != 1 {
				t.Fatalf("assignment dependencies = %+v", claim)
			}
			if !slices.Contains(claim.RetainReasons, "assignment_lifecycle_retained") {
				t.Fatal("assignment lifecycle was not retained")
			}
			wantAuthority := state == "leased" || state == "running" || state == "uncertain"
			if slices.Contains(claim.RetainReasons, "execution_authority_retained") != wantAuthority {
				t.Fatalf("authority retention = %v, want %v", claim.RetainReasons, wantAuthority)
			}
			wantOwnership := state == "running" || state == "uncertain" || state == "terminal"
			if slices.Contains(claim.RetainReasons, "owned_resource_subject_retained") != wantOwnership ||
				slices.Contains(claim.RetainReasons, "terminal_report_subject_retained") != (state == "terminal") {
				t.Fatalf("restore subjects = %v", claim.RetainReasons)
			}
			if (state == "released" || state == "reassigned") && claim.ResolutionID == "" {
				t.Fatal("inactive resolution dependency is missing")
			}
			if state != "leased" && (before.Digest == after.Digest || before.Claims[0].AttemptEvents.Digest == claim.AttemptEvents.Digest) {
				t.Fatal("changed attempt lifecycle did not change dependency digest")
			}
		})
	}
}

func TestClaimCompactionAssessmentRejectsCorruptionOutsideSelection(t *testing.T) {
	store, identity, _ := compactionResolutionFixture(t)
	if _, err := store.database.Exec(`UPDATE controller_attempt_claim_resolutions SET resolution_id = ? WHERE claim_id = ?`, strings.Repeat("0", 64), testClaimB); err != nil {
		t.Fatal(err)
	}
	result, err := store.AssessClaimCompaction(context.Background(), ClaimCompactionRequest{identity.StreamID, identity.AssignmentEpoch, 10, 10})
	if err == nil || !reflect.DeepEqual(result, ClaimCompactionAssessment{}) {
		t.Fatalf("corrupt assessment = %+v, err=%v", result, err)
	}
}

func TestClaimCompactionAssessmentBindsRevocationWithoutGrantingDeletion(t *testing.T) {
	store, identity, _ := compactionResolutionFixture(t)
	request := ClaimCompactionRequest{identity.StreamID, identity.AssignmentEpoch, 10, 11}
	before := assessCompactionForTest(t, store, request)
	if _, err := store.revokeClaimStream(context.Background(), "operator-a", "revoke stream", identity,
		claimStreamMutationOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }}); err != nil {
		t.Fatal(err)
	}
	after := assessCompactionForTest(t, store, request)
	if after.StreamStatus != ClaimStreamRevoked || after.RevocationEventID == "" ||
		before.Digest == after.Digest || before.EnrollmentEventID != after.EnrollmentEventID ||
		!reflect.DeepEqual(before.Claims, after.Claims) || after.ProtectedClaims != 2 {
		t.Fatalf("revocation assessment = %+v", after)
	}
}

func TestClaimCompactionAssessmentAtMaximumSequence(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(t, store, strings.Repeat("a", databaseIdentityLen*2), "executor-a")
	enrollClaimStreamForPositionTest(t, store, identity)
	resolveUnassignedClaimForRetirementTest(t, store,
		claimRequestAtPosition(identity, testClaimA, math.MaxInt64, time.Minute), testTime.Add(4*time.Minute))
	result := assessCompactionForTest(t, store, ClaimCompactionRequest{identity.StreamID, identity.AssignmentEpoch, math.MaxInt64, math.MaxInt64})
	if len(result.Claims) != 1 || result.Claims[0].Sequence != math.MaxInt64 {
		t.Fatalf("maximum sequence assessment = %+v", result)
	}
}

func TestClaimCompactionAssessmentRestoreChangesEpochBinding(t *testing.T) {
	store, checkpoint := newRetiredClaimStoreForTest(t)
	request := ClaimCompactionRequest{checkpoint.Plan.StreamID, checkpoint.Plan.AssignmentEpoch, 1, 1}
	before := assessCompactionForTest(t, store, request)
	root, parent := store.root, filepath.Dir(store.root)
	source, err := store.backup(context.Background(), filepath.Join(parent, "source"), deterministicBackupOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := restore(context.Background(), root, source.ManifestPath, filepath.Join(parent, "rollback"), deterministicRestoreOptions()); err != nil {
		t.Fatal(err)
	}
	store, err = open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck
	after := assessCompactionForTest(t, store, request)
	if before.Digest == after.Digest || before.ControllerEpoch == after.ControllerEpoch ||
		before.ReconciliationGateDigest == after.ReconciliationGateDigest || !reflect.DeepEqual(before.Claims, after.Claims) {
		t.Fatalf("assessment did not preserve claims and replace restore binding: before=%+v after=%+v", before, after)
	}
}

func TestClaimCompactionAssessmentUsesOneVerifiedSnapshot(t *testing.T) {
	store, identity, resolutions := compactionResolutionFixture(t)
	request := ClaimCompactionRequest{identity.StreamID, identity.AssignmentEpoch, 10, 10}
	paused, resume := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-resume:
		default:
			close(resume)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	type outcome struct {
		assessment ClaimCompactionAssessment
		err        error
	}
	done := make(chan outcome, 1)
	go func() {
		assessment, err := store.assessClaimCompaction(ctx, request, verifyOptions{checkpoint: func(string) {
			close(paused)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		}})
		done <- outcome{assessment, err}
	}()
	select {
	case <-paused:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	ack, err := NewClaimOutcomeAcknowledgement(resolutions[0].DatabaseID, identity.AssignmentEpoch,
		identity.StreamID, 10, testClaimA, identity.ExecutorID, ClaimOutcomeResolution, "sha256:"+resolutions[0].ResolutionID)
	if err != nil {
		t.Fatal(err)
	}
	waitCount := store.database.Stats().WaitCount
	writeDone := make(chan error, 1)
	go func() {
		_, err := store.acknowledgeClaimOutcome(ctx, ack, attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }})
		writeDone <- err
	}()
	for store.database.Stats().WaitCount == waitCount && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	close(resume)
	result := <-done
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
	if result.err != nil || result.assessment.Claims[0].AcknowledgementID != "" {
		t.Fatalf("assessment mixed snapshots: %+v, err=%v", result.assessment, result.err)
	}
	after := assessCompactionForTest(t, store, request)
	if after.Claims[0].AcknowledgementID == "" || after.Digest == result.assessment.Digest {
		t.Fatal("next assessment did not observe committed acknowledgement")
	}
}

func TestClaimCompactionRequestAndStoreValidation(t *testing.T) {
	valid := ClaimCompactionRequest{strings.Repeat("a", databaseIdentityLen*2), strings.Repeat("b", 64), 10, 11}
	for _, bounds := range [][2]int64{{1, 1000}, {math.MaxInt64, math.MaxInt64}, {math.MaxInt64 - 999, math.MaxInt64}} {
		value := valid
		value.FromSequence, value.ThroughSequence = bounds[0], bounds[1]
		if err := value.Validate(); err != nil {
			t.Fatalf("Validate(%v) = %v", bounds, err)
		}
	}
	for _, bounds := range [][2]int64{{0, 1}, {-1, 1}, {2, 1}, {1, 1001}, {1, math.MaxInt64}, {math.MinInt64, math.MaxInt64}} {
		value := valid
		value.FromSequence, value.ThroughSequence = bounds[0], bounds[1]
		if err := value.Validate(); err == nil {
			t.Fatalf("Validate(%v) succeeded", bounds)
		}
	}
	var absent *Store
	if _, err := absent.AssessClaimCompaction(context.Background(), valid); !errors.Is(err, ErrClosed) {
		t.Fatalf("nil store error = %v", err)
	}
	//lint:ignore SA1012 Exercise the explicit nil-context rejection contract.
	if _, err := absent.AssessClaimCompaction(nil, valid); err == nil {
		t.Fatal("nil context accepted")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := absent.AssessClaimCompaction(canceled, valid); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context error = %v", err)
	}
	store, identity, _ := compactionResolutionFixture(t)
	for _, request := range []ClaimCompactionRequest{
		valid,
		{identity.StreamID, identity.AssignmentEpoch, 9, 10},
		{identity.StreamID, identity.AssignmentEpoch, 10, 12},
		{"", identity.AssignmentEpoch, 10, 10},
		{identity.StreamID, "", 10, 10},
	} {
		if _, err := store.AssessClaimCompaction(context.Background(), request); err == nil {
			t.Fatalf("invalid or unaccepted interval succeeded: %+v", request)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AssessClaimCompaction(context.Background(), valid); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed store error = %v", err)
	}
}

func compactionResolutionFixture(t *testing.T) (*Store, ClaimStreamIdentity, []*AttemptClaimResolution) {
	t.Helper()
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(t, store, strings.Repeat("a", databaseIdentityLen*2), "executor-a")
	enrollClaimStreamForPositionTest(t, store, identity)
	var resolutions []*AttemptClaimResolution
	for index, claimID := range []string{testClaimA, testClaimB} {
		resolution := resolveUnassignedClaimForRetirementTest(t, store,
			claimRequestAtPosition(identity, claimID, 10+int64(index), time.Minute), testTime.Add(time.Duration(4+index)*time.Minute))
		resolutions = append(resolutions, resolution)
	}
	return store, identity, resolutions
}

func assessCompactionForTest(t *testing.T, store *Store, request ClaimCompactionRequest) ClaimCompactionAssessment {
	t.Helper()
	before, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}
	value, err := store.AssessClaimCompaction(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := store.AssessClaimCompaction(context.Background(), request)
	if err != nil || !reflect.DeepEqual(value, retry) {
		t.Fatalf("assessment is not deterministic: %v", err)
	}
	if !validRunDigest(value.Digest) || int64(len(value.Claims)) != request.ThroughSequence-request.FromSequence+1 {
		t.Fatalf("invalid assessment: %+v", value)
	}
	unsigned := value
	unsigned.Digest = ""
	digest, err := claimCompactionDigest(unsigned)
	if err != nil || digest != value.Digest {
		t.Fatalf("assessment digest does not bind content: %v", err)
	}
	payload, err := json.Marshal(value)
	if err != nil || !json.Valid(payload) {
		t.Fatalf("assessment JSON is invalid: %v", err)
	}
	after, err := os.ReadFile(store.path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("read-only assessment changed database: %v", err)
	}
	return value
}

func retireCompactionIntervalForTest(t *testing.T, store *Store, request ClaimCompactionRequest, at time.Time) {
	t.Helper()
	retirement := ClaimRetirementRequest{request.StreamID, request.AssignmentEpoch, request.ThroughSequence}
	plan, err := store.PlanClaimRetirement(context.Background(), retirement)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.applyClaimRetirement(context.Background(), "operator-a", "retire acknowledged claims",
		retirement, plan.PlanDigest, claimRetirementOptions{now: func() time.Time { return at }}); err != nil {
		t.Fatal(err)
	}
}

func assertCompactionReasons(t *testing.T, claim ClaimCompactionClaim, want ...string) {
	t.Helper()
	if !slices.Equal(claim.RetainReasons, want) {
		t.Fatalf("claim %s retain reasons = %v, want %v", claim.ClaimID, claim.RetainReasons, want)
	}
}
