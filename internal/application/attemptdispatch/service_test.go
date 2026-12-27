package attemptdispatch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/executorprincipal"
	"github.com/r314tive/pgdrill/internal/application/inventory"
	"github.com/r314tive/pgdrill/internal/application/runadmission"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/planner"
)

func TestServiceCreatesAndClaimsPlannerBoundAttempt(t *testing.T) {
	store, service, run := configuredAttemptService(t)
	created, err := service.Create(context.Background(), CreateRequest{
		RunID: run.RunID, AttemptID: "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		ActorID: "operator-1", Reason: "manual evaluation",
	})
	if err != nil {
		t.Fatal(err)
	}
	expectedScope, err := mutationScope(run)
	if err != nil {
		t.Fatal(err)
	}
	if !created.Created || created.Attempt.RunID != run.RunID ||
		created.Attempt.SpecDigest != run.SpecDigest || created.Attempt.MutationScope != expectedScope {
		t.Fatalf("Create() = %+v", created)
	}
	retry, err := service.Create(context.Background(), CreateRequest{
		RunID: run.RunID, AttemptID: "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		ActorID: "operator-1", Reason: "manual evaluation",
	})
	if err != nil || retry.Created || retry.Attempt.AttemptID != created.Attempt.AttemptID {
		t.Fatalf("Create() retry = %+v, err=%v", retry, err)
	}

	claimRequest := claimRequestForServiceTest(
		t, service, "claim-aaaaaaaaaaaaaaaaaaaaaaaa", "executor-1", time.Minute,
	)
	claimed, err := service.ClaimNext(
		context.Background(),
		claimRequest,
	)
	if err != nil {
		t.Fatal(err)
	}
	if !claimed.Created || claimed.Assignment.Admission.Run.RunID != run.RunID ||
		claimed.Assignment.Attempt.State != controllerstore.AttemptStateLeased ||
		claimed.Assignment.Proof.FencingToken != 1 {
		t.Fatalf("ClaimNext() = %+v", claimed)
	}
	started, err := service.Start(
		context.Background(), claimed.Assignment.Proof.HolderID, claimed.Assignment.Proof,
	)
	if err != nil || started.State != controllerstore.AttemptStateRunning {
		t.Fatalf("Start() = %+v, err=%v", started, err)
	}
	startRetry, err := service.Start(
		context.Background(), claimed.Assignment.Proof.HolderID, claimed.Assignment.Proof,
	)
	if err != nil || startRetry.State != controllerstore.AttemptStateRunning ||
		startRetry.LastEventSequence != started.LastEventSequence {
		t.Fatalf("Start() retry = %+v, err=%v", startRetry, err)
	}
	claimRetry, err := service.ClaimNext(
		context.Background(),
		claimRequest,
	)
	if err != nil || claimRetry.Created ||
		claimRetry.Assignment.Attempt.State != controllerstore.AttemptStateRunning {
		t.Fatalf("ClaimNext() retry after Start = %+v, err=%v", claimRetry, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestServiceReconcilesActiveAndUnassignedClaims(t *testing.T) {
	t.Run("active", func(t *testing.T) {
		_, service, run := configuredAttemptService(t)
		if _, err := service.Create(context.Background(), CreateRequest{
			RunID: run.RunID, AttemptID: "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
			ActorID: "operator-1", Reason: "manual evaluation",
		}); err != nil {
			t.Fatal(err)
		}
		request := claimRequestForServiceTest(
			t, service, "claim-aaaaaaaaaaaaaaaaaaaaaaaa", "executor-1", time.Minute,
		)
		claimed, err := service.ClaimNext(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		result, err := service.ReconcileClaim(context.Background(), request)
		if err != nil || result.Assignment == nil || result.Resolution != nil ||
			result.ResolutionCreated || result.Assignment.Proof != claimed.Assignment.Proof ||
			result.Assignment.Admission.EventID != claimed.Assignment.Admission.EventID {
			t.Fatalf("ReconcileClaim(active) = %+v, err=%v", result, err)
		}
	})

	t.Run("unassigned", func(t *testing.T) {
		_, service, _ := configuredAttemptService(t)
		request := claimRequestForServiceTest(
			t, service, "claim-aaaaaaaaaaaaaaaaaaaaaaaa", "executor-1", time.Minute,
		)
		result, err := service.ReconcileClaim(context.Background(), request)
		if err != nil || result.Assignment != nil || result.Resolution == nil ||
			!result.ResolutionCreated ||
			result.Resolution.Disposition != controllerstore.AttemptClaimUnassigned {
			t.Fatalf("ReconcileClaim(unassigned) = %+v, err=%v", result, err)
		}
		retry, err := service.ReconcileClaim(context.Background(), request)
		if err != nil || retry.Resolution == nil || retry.ResolutionCreated ||
			retry.Resolution.ResolutionID != result.Resolution.ResolutionID {
			t.Fatalf("ReconcileClaim(unassigned retry) = %+v, err=%v", retry, err)
		}
	})
}

func TestServiceReconcilesRetiredClaimWithoutDetailedOutcome(t *testing.T) {
	store, service, _ := configuredAttemptService(t)
	request := claimRequestForServiceTest(
		t, service, "claim-aaaaaaaaaaaaaaaaaaaaaaaa", "executor-1", time.Minute,
	)
	closed, err := service.ReconcileClaim(context.Background(), request)
	if err != nil || closed.Resolution == nil {
		t.Fatalf("ReconcileClaim(unassigned) = %+v, err=%v", closed, err)
	}
	resolution := *closed.Resolution
	acknowledgement, err := controllerstore.NewClaimOutcomeAcknowledgement(
		resolution.DatabaseID, resolution.ClaimEpoch, resolution.StreamID,
		resolution.ClaimSequence, resolution.ClaimID, resolution.HolderID,
		controllerstore.ClaimOutcomeResolution, "sha256:"+resolution.ResolutionID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcknowledgeClaimOutcome(context.Background(), acknowledgement); err != nil {
		t.Fatal(err)
	}
	retirementRequest := controllerstore.ClaimRetirementRequest{
		StreamID: request.StreamID, AssignmentEpoch: request.AssignmentEpoch,
		ThroughSequence: request.Sequence,
	}
	plan, err := store.PlanClaimRetirement(context.Background(), retirementRequest)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := store.ApplyClaimRetirement(
		context.Background(), "test-operator", "test acknowledged claim retirement",
		retirementRequest, plan.PlanDigest,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ClaimNext(context.Background(), request); !errors.Is(err, controllerstore.ErrAttemptClaimRetired) {
		t.Fatalf("ClaimNext(retired) error = %v", err)
	}
	result, err := service.ReconcileClaim(context.Background(), request)
	if err != nil || result.Retired == nil || result.Assignment != nil ||
		result.Resolution != nil || result.ResolutionCreated ||
		result.Retired.RetirementCheckpointID != committed.Checkpoint.CheckpointID {
		t.Fatalf("ReconcileClaim(retired) = %+v, err=%v", result, err)
	}
}

func TestServiceStartRejectsMissingOrDifferentPrincipalBeforeTransition(t *testing.T) {
	_, service, run := configuredAttemptService(t)
	if _, err := service.Create(context.Background(), CreateRequest{
		RunID: run.RunID, AttemptID: "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		ActorID: "operator-1", Reason: "manual evaluation",
	}); err != nil {
		t.Fatal(err)
	}
	claimed, err := service.ClaimNext(
		context.Background(),
		claimRequestForServiceTest(
			t, service, "claim-aaaaaaaaaaaaaaaaaaaaaaaa", "executor-1", time.Minute,
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	for _, executorPrincipal := range []string{"", "executor-2"} {
		if _, err := service.Start(
			context.Background(), executorPrincipal, claimed.Assignment.Proof,
		); !errors.Is(err, executorprincipal.ErrLeaseHolderMismatch) {
			t.Fatalf("Start(%q) error = %v", executorPrincipal, err)
		}
	}
	attempt, found, err := service.Get(context.Background(), claimed.Assignment.Attempt.AttemptID)
	if err != nil || !found || attempt.State != controllerstore.AttemptStateLeased {
		t.Fatalf("attempt after rejected principal = %+v, found=%v, err=%v", attempt, found, err)
	}
}

func TestServiceStartChecksContextBeforeIdentity(t *testing.T) {
	_, service, _ := configuredAttemptService(t)
	var nilContext context.Context
	if _, err := service.Start(nilContext, "", controllerstore.LeaseProof{}); err == nil {
		t.Fatal("Start(nil) succeeded")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.Start(
		canceled, "", controllerstore.LeaseProof{},
	); !errors.Is(err, context.Canceled) {
		t.Fatalf("Start(canceled) error = %v, want context.Canceled", err)
	}
}

func TestAssignmentSnapshotRoundTripIsCanonicalAndDetached(t *testing.T) {
	_, service, run := configuredAttemptService(t)
	if _, err := service.Create(context.Background(), CreateRequest{
		RunID: run.RunID, AttemptID: "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		ActorID: "operator-1", Reason: "manual evaluation",
	}); err != nil {
		t.Fatal(err)
	}
	claimed, err := service.ClaimNext(
		context.Background(),
		claimRequestForServiceTest(
			t, service, "claim-aaaaaaaaaaaaaaaaaaaaaaaa", "executor-1", time.Minute,
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := SnapshotAssignment(claimed.Assignment)
	if err != nil {
		t.Fatal(err)
	}
	payload := snapshot.CanonicalJSON()
	parsed, err := ParseAssignmentSnapshot(payload)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Digest() != snapshot.Digest() ||
		!bytes.Equal(parsed.CanonicalJSON(), snapshot.CanonicalJSON()) {
		t.Fatalf("parsed snapshot differs: digest=%q", parsed.Digest())
	}
	assignment, err := parsed.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	if assignment.Attempt.AttemptID != claimed.Assignment.Attempt.AttemptID ||
		assignment.Admission.EventID != claimed.Assignment.Admission.EventID ||
		assignment.Admission.Run.RunID != run.RunID || assignment.Proof != claimed.Assignment.Proof {
		t.Fatalf("Assignment() = %+v", assignment)
	}
	assignment.Admission.Run.Spec.ProbeProfile.Probes[0].Name = "changed-copy"
	claimed.Assignment.Admission.Run.Spec.ProbeProfile.Probes[0].Name = "changed-source"
	unchanged, err := snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	if unchanged.Admission.Run.Spec.ProbeProfile.Probes[0].Name == "changed-copy" ||
		unchanged.Admission.Run.Spec.ProbeProfile.Probes[0].Name == "changed-source" {
		t.Fatal("AssignmentSnapshot shares mutable run data with a caller")
	}
	payload[0] = ' '
	if bytes.Equal(payload, snapshot.CanonicalJSON()) {
		t.Fatal("CanonicalJSON() exposed its backing buffer")
	}
	if _, err := ParseAssignmentSnapshot(append([]byte(" "), snapshot.CanonicalJSON()...)); err == nil {
		t.Fatal("ParseAssignmentSnapshot() accepted non-canonical whitespace")
	}
}

func TestAssignmentSnapshotRejectsChangedOrPostStartInput(t *testing.T) {
	_, service, run := configuredAttemptService(t)
	if _, err := service.Create(context.Background(), CreateRequest{
		RunID: run.RunID, AttemptID: "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		ActorID: "operator-1", Reason: "manual evaluation",
	}); err != nil {
		t.Fatal(err)
	}
	claimed, err := service.ClaimNext(
		context.Background(),
		claimRequestForServiceTest(
			t, service, "claim-aaaaaaaaaaaaaaaaaaaaaaaa", "executor-1", time.Minute,
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name   string
		change func(*Assignment)
	}{
		{name: "post-start state", change: func(value *Assignment) {
			value.Attempt.State = controllerstore.AttemptStateRunning
		}},
		{name: "changed proof", change: func(value *Assignment) {
			value.Proof.HolderID = "executor-2"
		}},
		{name: "changed mutation scope", change: func(value *Assignment) {
			value.Attempt.MutationScope = "target:sha256:" + strings.Repeat("f", 64)
		}},
		{name: "changed run", change: func(value *Assignment) {
			value.Admission.Run.Ordinal++
		}},
		{name: "invalid admission actor", change: func(value *Assignment) {
			value.Admission.ActorID = "bad actor"
		}},
		{name: "invalid attempt actor", change: func(value *Assignment) {
			value.Attempt.ActorID = "bad actor"
		}},
		{name: "invalid holder", change: func(value *Assignment) {
			lease := *value.Attempt.Lease
			lease.HolderID = "bad holder"
			value.Attempt.Lease = &lease
			value.Proof.HolderID = lease.HolderID
		}},
		{name: "control character in reason", change: func(value *Assignment) {
			value.Attempt.Reason = "bad\nreason"
		}},
		{name: "invalid UTF-8 in reason", change: func(value *Assignment) {
			value.Admission.Reason = string([]byte{0xff})
		}},
		{name: "oversized reason", change: func(value *Assignment) {
			value.Admission.Reason = strings.Repeat("x", assignmentReasonMaxBytes+1)
		}},
		{name: "invalid lease duration", change: func(value *Assignment) {
			lease := *value.Attempt.Lease
			lease.ExpiresAt = lease.IssuedAt.Add(controllerstore.MinAttemptLeaseDuration - time.Nanosecond)
			value.Attempt.Lease = &lease
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			value := claimed.Assignment
			test.change(&value)
			if _, err := SnapshotAssignment(value); err == nil {
				t.Fatal("SnapshotAssignment() accepted changed input")
			}
		})
	}
}

func TestParseAssignmentSnapshotPreservesCanonicalLegacySchema(t *testing.T) {
	_, service, run := configuredAttemptService(t)
	if _, err := service.Create(context.Background(), CreateRequest{
		RunID: run.RunID, AttemptID: "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		ActorID: "operator-1", Reason: "legacy snapshot fixture",
	}); err != nil {
		t.Fatal(err)
	}
	claimed, err := service.ClaimNext(
		context.Background(),
		claimRequestForServiceTest(
			t, service, "claim-aaaaaaaaaaaaaaaaaaaaaaaa", "executor-1", time.Minute,
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	current, err := SnapshotAssignment(claimed.Assignment)
	if err != nil {
		t.Fatal(err)
	}
	legacyDocument := current.document
	legacyDocument.SchemaVersion = assignmentSchemaVersionV1
	legacyDocument.Controller = nil
	legacyDocument.Lease.StreamID = ""
	legacyDocument.Lease.ClaimSequence = 0
	legacyDocument.Lease.AssignmentEpoch = ""
	legacy, err := snapshotAssignmentDocument(legacyDocument)
	if err != nil {
		t.Fatal(err)
	}
	payload := legacy.CanonicalJSON()
	if bytes.Contains(payload, []byte(`"controller"`)) ||
		!bytes.Contains(payload, []byte(`"schema_version":"pgdrill.controller-assignment/v1"`)) {
		t.Fatalf("legacy assignment payload = %s", payload)
	}
	parsed, err := ParseAssignmentSnapshot(payload)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Digest() != legacy.Digest() || !bytes.Equal(parsed.CanonicalJSON(), payload) {
		t.Fatal("legacy assignment changed during canonical round trip")
	}
	assignment, err := parsed.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	if assignment.Controller != (controllerstore.AssignmentEpochIdentity{}) ||
		assignment.Attempt.AttemptID != claimed.Assignment.Attempt.AttemptID ||
		assignment.Proof != claimed.Assignment.Proof {
		t.Fatalf("legacy assignment = %+v", assignment)
	}
}

func TestParseAssignmentSnapshotPreservesCanonicalV2Schema(t *testing.T) {
	_, service, run := configuredAttemptService(t)
	if _, err := service.Create(context.Background(), CreateRequest{
		RunID: run.RunID, AttemptID: "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		ActorID: "operator-1", Reason: "v2 snapshot fixture",
	}); err != nil {
		t.Fatal(err)
	}
	claimed, err := service.ClaimNext(
		context.Background(),
		claimRequestForServiceTest(
			t, service, "claim-aaaaaaaaaaaaaaaaaaaaaaaa", "executor-1", time.Minute,
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	current, err := SnapshotAssignment(claimed.Assignment)
	if err != nil {
		t.Fatal(err)
	}
	v2Document := current.document
	v2Document.SchemaVersion = assignmentSchemaVersionV2
	v2Document.Lease.StreamID = ""
	v2Document.Lease.ClaimSequence = 0
	v2Document.Lease.AssignmentEpoch = ""
	v2, err := snapshotAssignmentDocument(v2Document)
	if err != nil {
		t.Fatal(err)
	}
	payload := v2.CanonicalJSON()
	if !bytes.Contains(payload, []byte(`"schema_version":"pgdrill.controller-assignment/v2"`)) ||
		!bytes.Contains(payload, []byte(`"controller"`)) ||
		bytes.Contains(payload, []byte(`"claim_stream_id"`)) {
		t.Fatalf("v2 assignment payload = %s", payload)
	}
	parsed, err := ParseAssignmentSnapshot(payload)
	if err != nil {
		t.Fatal(err)
	}
	assignment, err := parsed.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	if assignment.Controller != claimed.Assignment.Controller ||
		assignment.Attempt.Lease == nil || assignment.Attempt.Lease.StreamID != "" ||
		assignment.Attempt.Lease.ClaimSequence != 0 ||
		assignment.Attempt.Lease.AssignmentEpoch != "" {
		t.Fatalf("v2 assignment = %+v", assignment)
	}
}

func TestSnapshotAssignmentUsesV2ForRetainedUnsequencedLease(t *testing.T) {
	_, service, run := configuredAttemptService(t)
	if _, err := service.Create(context.Background(), CreateRequest{
		RunID: run.RunID, AttemptID: "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		ActorID: "operator-1", Reason: "retained lease fixture",
	}); err != nil {
		t.Fatal(err)
	}
	claimed, err := service.ClaimNext(
		context.Background(),
		claimRequestForServiceTest(
			t, service, "claim-aaaaaaaaaaaaaaaaaaaaaaaa", "executor-1", time.Minute,
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	retained := claimed.Assignment
	lease := *retained.Attempt.Lease
	lease.StreamID = ""
	lease.ClaimSequence = 0
	lease.AssignmentEpoch = ""
	retained.Attempt.Lease = &lease

	snapshot, err := SnapshotAssignment(retained)
	if err != nil {
		t.Fatal(err)
	}
	payload := snapshot.CanonicalJSON()
	if snapshot.document.SchemaVersion != assignmentSchemaVersionV2 ||
		!bytes.Contains(payload, []byte(`"schema_version":"pgdrill.controller-assignment/v2"`)) ||
		bytes.Contains(payload, []byte(`"claim_stream_id"`)) {
		t.Fatalf("retained assignment payload = %s", payload)
	}
	parsed, err := ParseAssignmentSnapshot(payload)
	if err != nil {
		t.Fatal(err)
	}
	assignment, err := parsed.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	if assignment.Controller != retained.Controller || assignment.Attempt.Lease == nil ||
		assignment.Attempt.Lease.StreamID != "" || assignment.Attempt.Lease.ClaimSequence != 0 ||
		assignment.Attempt.Lease.AssignmentEpoch != "" {
		t.Fatalf("retained assignment = %+v", assignment)
	}
}

func TestClaimRequestMatchesLeaseProtocolGeneration(t *testing.T) {
	epoch := strings.Repeat("a", 64)
	stream := strings.Repeat("b", 32)
	legacyRequest := ClaimRequest{AssignmentEpoch: epoch}
	sequencedRequest := ClaimRequest{StreamID: stream, Sequence: 7, AssignmentEpoch: epoch}
	legacyLease := &controllerstore.AttemptLease{}
	sequencedLease := &controllerstore.AttemptLease{
		StreamID: stream, ClaimSequence: 7, AssignmentEpoch: epoch,
	}
	for _, test := range []struct {
		name    string
		request ClaimRequest
		lease   *controllerstore.AttemptLease
		want    bool
	}{
		{name: "legacy", request: legacyRequest, lease: legacyLease, want: true},
		{name: "sequenced", request: sequencedRequest, lease: sequencedLease, want: true},
		{name: "legacy request with sequenced lease", request: legacyRequest, lease: sequencedLease},
		{name: "sequenced request with legacy lease", request: sequencedRequest, lease: legacyLease},
		{name: "partial request", request: ClaimRequest{StreamID: stream, AssignmentEpoch: epoch}, lease: sequencedLease},
		{name: "wrong sequence", request: ClaimRequest{StreamID: stream, Sequence: 8, AssignmentEpoch: epoch}, lease: sequencedLease},
		{name: "nil lease", request: sequencedRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := claimRequestMatchesLease(test.request, test.lease); got != test.want {
				t.Fatalf("claimRequestMatchesLease() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestAssignmentSnapshotSchemasRejectInconsistentClaimStreamCoordinates(t *testing.T) {
	_, service, run := configuredAttemptService(t)
	if _, err := service.Create(context.Background(), CreateRequest{
		RunID: run.RunID, AttemptID: "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		ActorID: "operator-1", Reason: "schema boundary fixture",
	}); err != nil {
		t.Fatal(err)
	}
	claimed, err := service.ClaimNext(
		context.Background(),
		claimRequestForServiceTest(
			t, service, "claim-aaaaaaaaaaaaaaaaaaaaaaaa", "executor-1", time.Minute,
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	current, err := SnapshotAssignment(claimed.Assignment)
	if err != nil {
		t.Fatal(err)
	}

	legacyV1 := current.document
	legacyV1.SchemaVersion = assignmentSchemaVersionV1
	legacyV1.Controller = nil
	legacyV2 := current.document
	legacyV2.SchemaVersion = assignmentSchemaVersionV2
	currentWithoutPosition := current.document
	currentWithoutPosition.Lease.StreamID = ""
	currentWithoutPosition.Lease.ClaimSequence = 0
	currentWithoutPosition.Lease.AssignmentEpoch = ""
	for _, test := range []struct {
		name     string
		document assignmentDocument
	}{
		{name: "v1 with stream position", document: legacyV1},
		{name: "v2 with stream position", document: legacyV2},
		{name: "v3 without stream position", document: currentWithoutPosition},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := snapshotAssignmentDocument(test.document); err == nil {
				t.Fatal("snapshotAssignmentDocument() accepted inconsistent schema")
			}
		})
	}
}

func TestParseAssignmentSnapshotRejectsOversizedInput(t *testing.T) {
	payload := make([]byte, MaxAssignmentSnapshotBytes+1)
	if _, err := ParseAssignmentSnapshot(payload); err == nil {
		t.Fatal("ParseAssignmentSnapshot() accepted oversized input")
	}
}

func TestServiceRejectsMissingAdmissionWithoutQueueMutation(t *testing.T) {
	store, service, _ := configuredAttemptService(t)
	_, err := service.Create(context.Background(), CreateRequest{
		RunID:     "plan-ffffffffffffffffffffffff",
		AttemptID: "attempt-ffffffffffffffffffffffff",
		ActorID:   "operator-1", Reason: "manual evaluation",
	})
	if !errors.Is(err, controllerstore.ErrAttemptNotFound) {
		t.Fatalf("Create() error = %v", err)
	}
	attempts, err := store.Attempts(context.Background(), 0, 10)
	if err != nil || len(attempts) != 0 {
		t.Fatalf("attempts after rejected Create() = %+v, err=%v", attempts, err)
	}
}

func TestServiceReleaseGetAndList(t *testing.T) {
	_, service, run := configuredAttemptService(t)
	created, err := service.Create(context.Background(), CreateRequest{
		RunID: run.RunID, AttemptID: "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		ActorID: "operator-1", Reason: "manual evaluation",
	})
	if err != nil {
		t.Fatal(err)
	}
	listed, err := service.List(context.Background(), 0, 10)
	if err != nil || len(listed) != 1 || listed[0].AttemptID != created.Attempt.AttemptID {
		t.Fatalf("List() = %+v, err=%v", listed, err)
	}
	loaded, found, err := service.Get(context.Background(), created.Attempt.AttemptID)
	if err != nil || !found || loaded.State != controllerstore.AttemptStateQueued {
		t.Fatalf("Get() = %+v, found=%v, err=%v", loaded, found, err)
	}
	claimed, err := service.ClaimNext(
		context.Background(),
		claimRequestForServiceTest(
			t, service, "claim-aaaaaaaaaaaaaaaaaaaaaaaa", "executor-1", 2*time.Second,
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	released, err := service.Release(
		context.Background(), claimed.Assignment.Proof, "operator-1", "executor drain",
	)
	if err != nil || released.State != controllerstore.AttemptStateQueued || released.Lease != nil {
		t.Fatalf("Release() = %+v, err=%v", released, err)
	}
}

func TestServiceRunningExpiryRequiresReconciliation(t *testing.T) {
	_, service, run := configuredAttemptService(t)
	if _, err := service.Create(context.Background(), CreateRequest{
		RunID: run.RunID, AttemptID: "attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		ActorID: "operator-1", Reason: "manual evaluation",
	}); err != nil {
		t.Fatal(err)
	}
	claimed, err := service.ClaimNext(
		context.Background(),
		claimRequestForServiceTest(
			t, service, "claim-aaaaaaaaaaaaaaaaaaaaaaaa", "executor-1", time.Second,
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Start(
		context.Background(), claimed.Assignment.Proof.HolderID, claimed.Assignment.Proof,
	); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	sweep, err := service.SweepExpired(context.Background(), ExpirySweepRequest{
		ActorID: "controller", Reason: "heartbeat deadline exceeded", Limit: 10,
	})
	if err != nil || len(sweep.Expired) != 1 ||
		sweep.Expired[0].State != controllerstore.AttemptStateReconciliationRequired {
		t.Fatalf("SweepExpired() = %+v, err=%v", sweep, err)
	}
	requeued, err := service.RequeueReconciled(
		context.Background(), claimed.Assignment.Proof, "operator-1",
		"owned state reconciled", "sha256:8888888888888888888888888888888888888888888888888888888888888888",
	)
	if err != nil || requeued.State != controllerstore.AttemptStateQueued {
		t.Fatalf("RequeueReconciled() = %+v, err=%v", requeued, err)
	}
}

func TestServiceEmptyQueueAndMissingRead(t *testing.T) {
	_, service, _ := configuredAttemptService(t)
	if _, err := service.ClaimNext(
		context.Background(),
		claimRequestForServiceTest(
			t, service, "claim-aaaaaaaaaaaaaaaaaaaaaaaa", "executor-1", time.Second,
		),
	); !errors.Is(err, controllerstore.ErrAttemptQueueEmpty) {
		t.Fatalf("ClaimNext(empty) error = %v", err)
	}
	if _, found, err := service.Get(context.Background(), "attempt-ffffffffffffffffffffffff"); err != nil || found {
		t.Fatalf("Get(missing) found=%v, err=%v", found, err)
	}
}

func TestServiceAndScopeRejectInvalidState(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("New(nil) succeeded")
	}
	var service *Service
	if _, err := service.Create(context.Background(), CreateRequest{}); err == nil {
		t.Fatal("nil Service.Create() succeeded")
	}
	if _, err := service.ClaimNext(context.Background(), ClaimRequest{}); err == nil {
		t.Fatal("nil Service.ClaimNext() succeeded")
	}
	if _, err := service.ReconcileClaim(context.Background(), ClaimRequest{}); err == nil {
		t.Fatal("nil Service.ReconcileClaim() succeeded")
	}
	if _, err := service.Start(
		context.Background(), "executor-1", controllerstore.LeaseProof{},
	); err == nil {
		t.Fatal("nil Service.Start() succeeded")
	}
	if _, err := service.Release(context.Background(), controllerstore.LeaseProof{}, "actor", "reason"); err == nil {
		t.Fatal("nil Service.Release() succeeded")
	}
	if _, err := service.Expire(context.Background(), controllerstore.LeaseProof{}, "actor", "reason"); err == nil {
		t.Fatal("nil Service.Expire() succeeded")
	}
	if _, err := service.SweepExpired(context.Background(), ExpirySweepRequest{}); err == nil {
		t.Fatal("nil Service.SweepExpired() succeeded")
	}
	if _, err := service.RequeueReconciled(context.Background(), controllerstore.LeaseProof{}, "actor", "reason", "bad"); err == nil {
		t.Fatal("nil Service.RequeueReconciled() succeeded")
	}
	if _, _, err := service.Get(context.Background(), "attempt-ffffffffffffffffffffffff"); err == nil {
		t.Fatal("nil Service.Get() succeeded")
	}
	if _, err := service.List(context.Background(), 0, 1); err == nil {
		t.Fatal("nil Service.List() succeeded")
	}
	if _, err := mutationScope(planner.PlannedRun{}); err == nil {
		t.Fatal("mutationScope(empty) succeeded")
	}
}

func configuredAttemptService(t *testing.T) (*controllerstore.Store, *Service, planner.PlannedRun) {
	t.Helper()
	store, err := controllerstore.Open(context.Background(), filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	inventoryService, err := inventory.New(store)
	if err != nil {
		t.Fatal(err)
	}
	fleet, err := planner.LoadFile(filepath.Join("..", "..", "planner", "testdata", "fleet.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	clearFleetRevisions(&fleet)
	snapshot, err := inventoryService.Replace(context.Background(), inventory.ReplaceRequest{
		ExpectedGeneration: 0, ActorID: "operator-1", Reason: "initial fleet", Fleet: fleet,
	})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planner.Build(snapshot.Fleet)
	if err != nil {
		t.Fatal(err)
	}
	admissions, err := runadmission.New(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admissions.Admit(context.Background(), runadmission.AdmitRequest{
		ExpectedInventoryGeneration: snapshot.Generation,
		ExpectedPlanDigest:          plan.Digest,
		RunID:                       plan.Runs[0].RunID,
		ActorID:                     "operator-1", Reason: "manual evaluation",
	}); err != nil {
		t.Fatal(err)
	}
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	return store, service, plan.Runs[0]
}

func claimRequestForServiceTest(
	t testing.TB,
	service *Service,
	claimID string,
	executorID string,
	leaseDuration time.Duration,
) ClaimRequest {
	t.Helper()
	epoch, err := service.store.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("attemptdispatch-test-stream:" + executorID))
	streamID := hex.EncodeToString(sum[:16])
	if _, err := service.store.EnrollClaimStream(
		context.Background(),
		"test-operator",
		"test executor enrollment",
		controllerstore.ClaimStreamIdentity{
			StreamID: streamID, ExecutorID: executorID, AssignmentEpoch: epoch.EpochID,
		},
	); err != nil {
		t.Fatal(err)
	}
	return ClaimRequest{
		ClaimID: claimID, ExecutorID: executorID,
		StreamID: streamID, Sequence: 1,
		AssignmentEpoch: epoch.EpochID, LeaseDuration: leaseDuration,
	}
}

func clearFleetRevisions(fleet *planner.Fleet) {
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
