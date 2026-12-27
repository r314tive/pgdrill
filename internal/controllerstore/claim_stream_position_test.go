package controllerstore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestClaimStreamRejectsNewAuthorityWithoutValidEnrollment(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(*testing.T, *Store, ClaimStreamIdentity)
		request func(ClaimStreamIdentity) ClaimRequest
		want    error
	}{
		{
			name: "legacy request",
			request: func(identity ClaimStreamIdentity) ClaimRequest {
				return ClaimRequest{
					ClaimID: testClaimA, HolderID: identity.ExecutorID,
					AssignmentEpoch: identity.AssignmentEpoch, LeaseDuration: time.Minute,
				}
			},
			want: ErrClaimStreamRequired,
		},
		{
			name: "missing enrollment",
			request: func(identity ClaimStreamIdentity) ClaimRequest {
				return claimRequestAtPosition(identity, testClaimA, 1, time.Minute)
			},
			want: ErrClaimStreamNotEnrolled,
		},
		{
			name: "different executor",
			prepare: func(t *testing.T, store *Store, identity ClaimStreamIdentity) {
				enrollClaimStreamForPositionTest(t, store, identity)
			},
			request: func(identity ClaimStreamIdentity) ClaimRequest {
				request := claimRequestAtPosition(identity, testClaimA, 1, time.Minute)
				request.HolderID = "executor-b"
				return request
			},
			want: ErrClaimStreamConflict,
		},
		{
			name: "revoked enrollment",
			prepare: func(t *testing.T, store *Store, identity ClaimStreamIdentity) {
				enrollClaimStreamForPositionTest(t, store, identity)
				if _, err := store.revokeClaimStream(
					context.Background(), "operator-a", "remove executor", identity,
					claimStreamOptionsAt(testTime.Add(4*time.Minute)),
				); err != nil {
					t.Fatal(err)
				}
			},
			request: func(identity ClaimStreamIdentity) ClaimRequest {
				return claimRequestAtPosition(identity, testClaimA, 1, time.Minute)
			},
			want: ErrClaimStreamRevoked,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store, admitted := newAttemptStore(t, "a")
			createAttemptAt(
				t, store, admitted.Run.RunID, testAttemptA, "target:a",
				testTime.Add(3*time.Minute),
			)
			identity := claimStreamIdentityForTest(
				t, store, strings.Repeat("2", databaseIdentityLen*2), "executor-a",
			)
			if test.prepare != nil {
				test.prepare(t, store, identity)
			}
			if _, err := store.claimNextAttempt(
				context.Background(), test.request(identity),
				attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
			); !errors.Is(err, test.want) {
				t.Fatalf("ClaimNextAttempt() error = %v, want %v", err, test.want)
			}
			assertClaimStreamPosition(t, store, identity, false, 0, 0, "")
			attempt, found, err := store.Attempt(context.Background(), testAttemptA)
			if err != nil || !found || attempt.State != AttemptStateQueued || attempt.Lease != nil {
				t.Fatalf("attempt after rejected claim = %+v, found=%v, err=%v", attempt, found, err)
			}
		})
	}
}

func TestClaimStreamPositionAcceptsRestoredBaselineThenOnlyNextSequence(t *testing.T) {
	store, admitted := newAttemptStore(t, "a")
	createAttemptAt(
		t, store, admitted.Run.RunID, testAttemptA, "target:a",
		testTime.Add(3*time.Minute),
	)
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("3", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)

	firstRequest := claimRequestAtPosition(identity, testClaimA, 41, time.Minute)
	first, err := store.claimNextAttempt(
		context.Background(), firstRequest,
		attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	)
	if err != nil || !first.Created || first.Attempt.Lease == nil ||
		first.Attempt.Lease.ClaimSequence != 41 {
		t.Fatalf("first claim = %+v, err=%v", first, err)
	}
	assertClaimStreamPosition(t, store, identity, true, 41, 41, testClaimA)

	retry, err := store.claimNextAttempt(
		context.Background(), firstRequest,
		attemptOptions{now: func() time.Time { return testTime.Add(4*time.Minute + time.Second) }},
	)
	if err != nil || retry.Created || retry.Attempt.Lease == nil ||
		retry.Attempt.Lease.LeaseID != first.Attempt.Lease.LeaseID {
		t.Fatalf("exact claim retry = %+v, err=%v", retry, err)
	}

	for _, candidate := range []ClaimRequest{
		claimRequestAtPosition(identity, testClaimB, 41, time.Minute),
		claimRequestAtPosition(identity, "claim-cccccccccccccccccccccccc", 40, time.Minute),
		claimRequestAtPosition(identity, "claim-dddddddddddddddddddddddd", 43, time.Minute),
	} {
		if _, err := store.claimNextAttempt(
			context.Background(), candidate,
			attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
		); !errors.Is(err, ErrClaimStreamSequence) {
			t.Fatalf("ClaimNextAttempt(position %d) error = %v", candidate.Sequence, err)
		}
	}
	assertClaimStreamPosition(t, store, identity, true, 41, 41, testClaimA)

	transitionAt(
		t, store, proofOf(first.Attempt), eventLeaseReleased,
		testTime.Add(4*time.Minute+30*time.Second), 0, "operator-a", "",
	)
	secondRequest := claimRequestAtPosition(identity, testClaimB, 42, time.Minute)
	second, err := store.claimNextAttempt(
		context.Background(), secondRequest,
		attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
	)
	if err != nil || !second.Created || second.Attempt.Lease == nil ||
		second.Attempt.Lease.ClaimSequence != 42 {
		t.Fatalf("next claim = %+v, err=%v", second, err)
	}
	assertClaimStreamPosition(t, store, identity, true, 41, 42, testClaimB)
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClaimStreamQueueMissAdvancesOnlyWithDurableResolution(t *testing.T) {
	store, admitted := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("4", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	request := claimRequestAtPosition(identity, testClaimA, 7, time.Minute)

	if _, err := store.claimNextAttempt(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	); !errors.Is(err, ErrAttemptQueueEmpty) {
		t.Fatalf("ClaimNextAttempt(empty) error = %v", err)
	}
	assertClaimStreamPosition(t, store, identity, false, 0, 0, "")

	resolved, err := store.reconcileAttemptClaim(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	)
	if err != nil || !resolved.ResolutionCreated || resolved.Resolution == nil ||
		resolved.Resolution.Disposition != AttemptClaimUnassigned {
		t.Fatalf("ReconcileAttemptClaim() = %+v, err=%v", resolved, err)
	}
	assertClaimStreamPosition(t, store, identity, true, 7, 7, testClaimA)

	createAttemptAt(
		t, store, admitted.Run.RunID, testAttemptA, "target:a",
		testTime.Add(6*time.Minute),
	)
	if _, err := store.claimNextAttempt(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(7 * time.Minute) }},
	); !errors.Is(err, ErrAttemptClaimResolved) {
		t.Fatalf("ClaimNextAttempt(resolved) error = %v", err)
	}
	next := claimRequestAtPosition(identity, testClaimB, 8, time.Minute)
	claimed, err := store.claimNextAttempt(
		context.Background(), next,
		attemptOptions{now: func() time.Time { return testTime.Add(8 * time.Minute) }},
	)
	if err != nil || !claimed.Created || claimed.Attempt.AttemptID != testAttemptA {
		t.Fatalf("ClaimNextAttempt(next) = %+v, err=%v", claimed, err)
	}
	assertClaimStreamPosition(t, store, identity, true, 7, 8, testClaimB)
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClaimStreamExactOutcomeRemainsReadableAfterRevocation(t *testing.T) {
	store, admitted := newAttemptStore(t, "a")
	createAttemptAt(
		t, store, admitted.Run.RunID, testAttemptA, "target:a",
		testTime.Add(3*time.Minute),
	)
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("5", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	request := claimRequestAtPosition(identity, testClaimA, 1, time.Minute)
	claimed, err := store.claimNextAttempt(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.revokeClaimStream(
		context.Background(), "operator-a", "remove executor", identity,
		claimStreamOptionsAt(testTime.Add(5*time.Minute)),
	); err != nil {
		t.Fatal(err)
	}

	retry, err := store.claimNextAttempt(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
	)
	if err != nil || retry.Created || retry.Attempt.Lease == nil ||
		retry.Attempt.Lease.LeaseID != claimed.Attempt.Lease.LeaseID {
		t.Fatalf("exact claim retry after revocation = %+v, err=%v", retry, err)
	}
	next := claimRequestAtPosition(identity, testClaimB, 2, time.Minute)
	if _, err := store.claimNextAttempt(
		context.Background(), next,
		attemptOptions{now: func() time.Time { return testTime.Add(7 * time.Minute) }},
	); !errors.Is(err, ErrClaimStreamRevoked) {
		t.Fatalf("new claim after revocation error = %v", err)
	}
	transitionAt(
		t, store, proofOf(claimed.Attempt), eventLeaseReleased,
		testTime.Add(4*time.Minute+30*time.Second), 0, "operator-a", "",
	)
	resolved, err := store.reconcileAttemptClaim(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(8 * time.Minute) }},
	)
	if err != nil || resolved.Resolution == nil || !resolved.ResolutionCreated ||
		resolved.Resolution.Disposition != AttemptClaimInactive {
		t.Fatalf("inactive resolution after revocation = %+v, err=%v", resolved, err)
	}
	resolutionRetry, err := store.reconcileAttemptClaim(
		context.Background(), request,
		attemptOptions{now: func() time.Time { return testTime.Add(9 * time.Minute) }},
	)
	if err != nil || resolutionRetry.Resolution == nil ||
		resolutionRetry.ResolutionCreated ||
		resolutionRetry.Resolution.ResolutionID != resolved.Resolution.ResolutionID {
		t.Fatalf("resolution retry after revocation = %+v, err=%v", resolutionRetry, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStaleEpochClaimResolutionDoesNotAdvanceHistoricalStream(t *testing.T) {
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("6", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	first := claimRequestAtPosition(identity, testClaimA, 10, time.Minute)
	if _, err := store.reconcileAttemptClaim(
		context.Background(), first,
		attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }},
	); err != nil {
		t.Fatal(err)
	}
	assertClaimStreamPosition(t, store, identity, true, 10, 10, testClaimA)

	gate := createReconciliationGateAt(
		t, store, "aaaaaaaaaaaaaaaa", testTime.Add(5*time.Minute),
	)
	delayed := claimRequestAtPosition(
		identity, testClaimB, 11, time.Minute,
	)
	result, err := store.reconcileAttemptClaim(
		context.Background(), delayed,
		attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
	)
	if err != nil || result.Resolution == nil || !result.ResolutionCreated ||
		result.Resolution.ClaimEpoch != identity.AssignmentEpoch ||
		result.Resolution.ControllerEpoch == identity.AssignmentEpoch {
		t.Fatalf("stale claim resolution = %+v, err=%v", result, err)
	}
	assertClaimStreamPosition(t, store, identity, true, 10, 10, testClaimA)
	completeAssignmentEpochGate(t, store, gate, testTime.Add(7*time.Minute))
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClaimStreamPositionVerificationDetectsCorruption(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*testing.T, *Store)
	}{
		{
			name: "missing materialized position",
			mutate: func(t *testing.T, store *Store) {
				if _, err := store.database.Exec(`DELETE FROM controller_claim_retirement_positions`); err != nil {
					t.Fatal(err)
				}
				if _, err := store.database.Exec(`DELETE FROM controller_claim_acknowledgement_positions`); err != nil {
					t.Fatal(err)
				}
				if _, err := store.database.Exec(`DELETE FROM controller_claim_stream_positions`); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "baseline before first outcome",
			mutate: func(t *testing.T, store *Store) {
				if _, err := store.database.Exec(`
UPDATE controller_claim_stream_positions SET baseline_sequence = 4
`); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "head beyond last outcome",
			mutate: func(t *testing.T, store *Store) {
				if _, err := store.database.Exec(`
UPDATE controller_claim_stream_positions SET last_sequence = 7
`); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "wrong head claim",
			mutate: func(t *testing.T, store *Store) {
				if _, err := store.database.Exec(`
UPDATE controller_claim_stream_positions SET last_claim_id = ?
`, "claim-ffffffffffffffffffffffff"); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "accepted sequence gap",
			mutate: func(t *testing.T, store *Store) {
				if _, err := store.database.Exec(`
UPDATE controller_attempt_claim_resolutions
SET claim_sequence = 7
WHERE claim_id = ?
`, testClaimB); err != nil {
					t.Fatal(err)
				}
				if _, err := store.database.Exec(`
UPDATE controller_claim_stream_positions SET last_sequence = 7
`); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := seedResolvedClaimStreamPositions(t)
			test.mutate(t, store)
			metadata, err := validateSchemaMetadata(
				context.Background(), store.database, currentSchema,
			)
			if err != nil {
				t.Fatal(err)
			}
			if err := verifyClaimStreamPositions(
				context.Background(), store.database, metadata,
			); !errors.Is(err, ErrClaimStreamCorrupt) {
				t.Fatalf("verifyClaimStreamPositions() error = %v", err)
			}
		})
	}
}

func seedResolvedClaimStreamPositions(t *testing.T) *Store {
	t.Helper()
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(
		t, store, strings.Repeat("7", databaseIdentityLen*2), "executor-a",
	)
	enrollClaimStreamForPositionTest(t, store, identity)
	for index, claimID := range []string{testClaimA, testClaimB} {
		request := claimRequestAtPosition(identity, claimID, int64(index+5), time.Minute)
		if _, err := store.reconcileAttemptClaim(
			context.Background(), request,
			attemptOptions{now: func() time.Time {
				return testTime.Add(time.Duration(index+4) * time.Minute)
			}},
		); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

func enrollClaimStreamForPositionTest(
	t *testing.T,
	store *Store,
	identity ClaimStreamIdentity,
) {
	t.Helper()
	result, err := store.enrollClaimStream(
		context.Background(), "operator-a", "approve executor", identity,
		claimStreamOptionsAt(testTime.Add(3*time.Minute)),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Created || result.Enrollment.Identity != identity {
		t.Fatalf("EnrollClaimStream() = %+v", result)
	}
}

func claimRequestAtPosition(
	identity ClaimStreamIdentity,
	claimID string,
	sequence int64,
	duration time.Duration,
) ClaimRequest {
	return ClaimRequest{
		ClaimID: claimID, StreamID: identity.StreamID, Sequence: sequence,
		HolderID: identity.ExecutorID, AssignmentEpoch: identity.AssignmentEpoch,
		LeaseDuration: duration,
	}
}

func assertClaimStreamPosition(
	t *testing.T,
	store *Store,
	identity ClaimStreamIdentity,
	wantFound bool,
	wantBaseline int64,
	wantLast int64,
	wantClaimID string,
) {
	t.Helper()
	position, err := loadClaimStreamPosition(
		context.Background(), store.database, identity.StreamID, identity.AssignmentEpoch,
	)
	if err != nil {
		t.Fatal(err)
	}
	if position.found != wantFound ||
		(wantFound && (position.baseline != wantBaseline ||
			position.lastSequence != wantLast || position.lastClaimID != wantClaimID)) {
		t.Fatalf("claim stream position = %+v", position)
	}
}

func claimStreamPositionCount(t *testing.T, store *Store) int {
	t.Helper()
	var count int
	if err := store.database.QueryRow(
		`SELECT count(*) FROM controller_claim_stream_positions`,
	).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}
