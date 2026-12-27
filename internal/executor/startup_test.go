package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testStartupControllerID = "11111111111111111111111111111111"

func TestStartupReconciliationCommitsExactDispositionsAndInvalidatesOnReopen(t *testing.T) {
	_, _, firstSnapshot := controllerAssignmentFixtureForIDs(
		t,
		"attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		"claim-aaaaaaaaaaaaaaaaaaaaaaaa",
	)
	_, _, secondSnapshot := controllerAssignmentFixtureForIDs(
		t,
		"attempt-bbbbbbbbbbbbbbbbbbbbbbbb",
		"claim-bbbbbbbbbbbbbbbbbbbbbbbb",
	)
	root := filepath.Join(t.TempDir(), "executor")
	journal := openFixtureJournal(t, root, firstSnapshot)
	first, err := journal.AdmitAssignment(context.Background(), firstSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	second, err := journal.AdmitAssignment(context.Background(), secondSnapshot)
	if err != nil {
		t.Fatal(err)
	}

	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if session.Phase != StartupPhaseReconciling || session.Generation <= 1 ||
		session.Snapshot.AssignmentCount != 2 {
		t.Fatalf("BeginStartupReconciliation() = %+v", session)
	}
	active := activeStartupObservation(first.Assignment, session)
	inactive := inactiveStartupObservation(second.Assignment, session, StartupAuthorityReleased)
	ready, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{inactive, active},
	)
	if err != nil {
		t.Fatal(err)
	}
	if ready.Phase != StartupPhaseReady || ready.CommittedAt.IsZero() ||
		!validPrefixedDigest(ready.DispositionDigest) {
		t.Fatalf("CommitStartupReconciliation() = %+v", ready)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() after startup commit error = %v", err)
	}

	activePage, err := journal.StartupAssignments(
		context.Background(),
		ready,
		StartupDispositionActive,
		StartupCursor{},
		MaxStartupPageLimit,
	)
	if err != nil || !activePage.Complete || len(activePage.Assignments) != 1 ||
		activePage.Assignments[0].Assignment.ClaimID != first.Assignment.ClaimID ||
		activePage.Assignments[0].Observation != active {
		t.Fatalf("active StartupAssignments() = %+v, err=%v", activePage, err)
	}
	inactivePage, err := journal.StartupAssignments(
		context.Background(),
		ready,
		StartupDispositionInactive,
		StartupCursor{},
		MaxStartupPageLimit,
	)
	if err != nil || !inactivePage.Complete || len(inactivePage.Assignments) != 1 ||
		inactivePage.Assignments[0].Assignment.ClaimID != second.Assignment.ClaimID ||
		inactivePage.Assignments[0].Observation != inactive {
		t.Fatalf("inactive StartupAssignments() = %+v, err=%v", inactivePage, err)
	}

	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	journal, err = Open(context.Background(), root, Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	if _, err := journal.StartupAssignments(
		context.Background(),
		ready,
		StartupDispositionActive,
		StartupCursor{},
		MaxStartupPageLimit,
	); !errors.Is(err, ErrStartupSessionChanged) {
		t.Fatalf("StartupAssignments() after reopen error = %v, want ErrStartupSessionChanged", err)
	}
	var phase string
	if err := journal.database.QueryRow(`
SELECT phase FROM executor_startup_state WHERE singleton = 1
`).Scan(&phase); err != nil {
		t.Fatal(err)
	}
	if phase != "unresolved" {
		t.Fatalf("startup phase after reopen = %q, want unresolved", phase)
	}
}

func TestStartupReconciliationFailsClosedOnIncompleteStaleOrChangedInput(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	defer journal.Close() //nolint:errcheck
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		nil,
	); !errors.Is(err, ErrStartupObservationInvalid) {
		t.Fatalf("incomplete commit error = %v", err)
	}

	invalid := activeStartupObservation(admitted.Assignment, session)
	invalid.ControllerID = strings.Repeat("2", 32)
	if _, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{invalid},
	); !errors.Is(err, ErrStartupObservationInvalid) {
		t.Fatalf("wrong controller commit error = %v", err)
	}
	invalid = activeStartupObservation(admitted.Assignment, session)
	invalid.ControllerExpiresAt = invalid.ObservedAt
	if _, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{invalid},
	); !errors.Is(err, ErrStartupObservationInvalid) {
		t.Fatalf("expired authority commit error = %v", err)
	}
	invalid = activeStartupObservation(admitted.Assignment, session)
	invalid.ObservedAt = session.StartedAt.Add(-time.Nanosecond)
	if _, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{invalid},
	); !errors.Is(err, ErrStartupObservationInvalid) {
		t.Fatalf("pre-session observation error = %v", err)
	}
	invalid = inactiveStartupObservation(admitted.Assignment, session, StartupAuthorityReleased)
	assignment, err := admitted.Assignment.Snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	invalid.EventSequence = assignment.Attempt.LastEventSequence
	if _, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{invalid},
	); !errors.Is(err, ErrStartupObservationInvalid) {
		t.Fatalf("stale inactive commit error = %v", err)
	}

	if _, err := journal.PrepareHeartbeat(
		context.Background(),
		admitted.Assignment.ClaimID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{activeStartupObservation(admitted.Assignment, session)},
	); !errors.Is(err, ErrReconciliationChanged) {
		t.Fatalf("changed snapshot commit error = %v, want ErrReconciliationChanged", err)
	}

	replacement, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if replacement.Generation <= session.Generation {
		t.Fatalf("replacement generation = %d, prior = %d", replacement.Generation, session.Generation)
	}
	if _, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{activeStartupObservation(admitted.Assignment, session)},
	); !errors.Is(err, ErrStartupSessionChanged) {
		t.Fatalf("obsolete session commit error = %v, want ErrStartupSessionChanged", err)
	}
}

func TestStartupAssignmentsAreBoundedAndCursorIsSessionSpecific(t *testing.T) {
	_, _, firstSnapshot := controllerAssignmentFixtureForIDs(
		t,
		"attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		"claim-aaaaaaaaaaaaaaaaaaaaaaaa",
	)
	_, _, secondSnapshot := controllerAssignmentFixtureForIDs(
		t,
		"attempt-bbbbbbbbbbbbbbbbbbbbbbbb",
		"claim-bbbbbbbbbbbbbbbbbbbbbbbb",
	)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), firstSnapshot)
	defer journal.Close() //nolint:errcheck
	first, err := journal.AdmitAssignment(context.Background(), firstSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	second, err := journal.AdmitAssignment(context.Background(), secondSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{
			activeStartupObservation(first.Assignment, session),
			activeStartupObservation(second.Assignment, session),
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	firstPage, err := journal.StartupAssignments(
		context.Background(),
		ready,
		StartupDispositionActive,
		StartupCursor{},
		1,
	)
	if err != nil || firstPage.Complete || len(firstPage.Assignments) != 1 ||
		firstPage.Next == (StartupCursor{}) {
		t.Fatalf("first StartupAssignments() = %+v, err=%v", firstPage, err)
	}
	secondPage, err := journal.StartupAssignments(
		context.Background(),
		ready,
		StartupDispositionActive,
		firstPage.Next,
		1,
	)
	if err != nil || !secondPage.Complete || len(secondPage.Assignments) != 1 ||
		secondPage.Assignments[0].Assignment.ClaimID <= firstPage.Assignments[0].Assignment.ClaimID {
		t.Fatalf("second StartupAssignments() = %+v, err=%v", secondPage, err)
	}

	replacement, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.StartupAssignments(
		context.Background(),
		StartupSession{
			SessionID: replacement.SessionID, ControllerID: replacement.ControllerID,
			Generation: replacement.Generation, Phase: StartupPhaseReady,
			Snapshot: replacement.Snapshot, StartedAt: replacement.StartedAt,
			CommittedAt: ready.CommittedAt, DispositionDigest: ready.DispositionDigest,
		},
		StartupDispositionActive,
		firstPage.Next,
		1,
	); err == nil {
		t.Fatal("StartupAssignments() accepted cursor from another session")
	}
}

func TestStartupStateVerificationRejectsObservationCorruption(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	defer journal.Close() //nolint:errcheck
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{activeStartupObservation(admitted.Assignment, session)},
	); err != nil {
		t.Fatal(err)
	}
	payload := []byte(`{}`)
	digest := sha256.Sum256(payload)
	if _, err := journal.database.Exec(`
UPDATE executor_startup_dispositions
SET observation_payload = ?, observation_sha256 = ?
WHERE claim_id = ?
`, payload, hex.EncodeToString(digest[:]), admitted.Assignment.ClaimID); err != nil {
		t.Fatal(err)
	}
	if err := journal.Verify(context.Background()); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Verify() observation corruption error = %v, want ErrCorrupt", err)
	}
}

func TestStartupVerificationRejectsAssignmentWithoutDisposition(t *testing.T) {
	_, _, firstSnapshot := controllerAssignmentFixtureForIDs(
		t,
		"attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		"claim-aaaaaaaaaaaaaaaaaaaaaaaa",
	)
	_, _, secondSnapshot := controllerAssignmentFixtureForIDs(
		t,
		"attempt-bbbbbbbbbbbbbbbbbbbbbbbb",
		"claim-bbbbbbbbbbbbbbbbbbbbbbbb",
	)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), firstSnapshot)
	defer journal.Close() //nolint:errcheck
	admitted, err := journal.AdmitAssignment(context.Background(), firstSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{activeStartupObservation(admitted.Assignment, session)},
	)
	if err != nil {
		t.Fatal(err)
	}

	var rowGeneration int64
	var rowSessionID, disposition, observedAt, payloadSHA256 string
	var payload []byte
	if err := journal.database.QueryRow(`
SELECT generation, session_id, disposition, observed_at,
       observation_payload, observation_sha256
FROM executor_startup_dispositions
WHERE claim_id = ?
`, admitted.Assignment.ClaimID).Scan(
		&rowGeneration,
		&rowSessionID,
		&disposition,
		&observedAt,
		&payload,
		&payloadSHA256,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.database.Exec(`DELETE FROM executor_startup_dispositions`); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.database.Exec(`
UPDATE executor_startup_state
SET session_id = NULL, controller_id = NULL, phase = 'unresolved',
    snapshot_digest = NULL, assignment_count = NULL, started_at = NULL,
    committed_at = NULL, disposition_digest = NULL
WHERE singleton = 1
`); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AdmitAssignment(context.Background(), secondSnapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.database.Exec(`
UPDATE executor_startup_state
SET session_id = ?, controller_id = ?, phase = 'ready',
    snapshot_digest = ?, assignment_count = ?, started_at = ?,
    committed_at = ?, disposition_digest = ?
WHERE singleton = 1
`,
		ready.SessionID,
		ready.ControllerID,
		ready.Snapshot.StateDigest,
		ready.Snapshot.AssignmentCount,
		canonicalTime(ready.StartedAt),
		canonicalTime(ready.CommittedAt),
		ready.DispositionDigest,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.database.Exec(`
INSERT INTO executor_startup_dispositions (
    claim_id, generation, session_id, disposition, observed_at,
    observation_payload, observation_sha256
) VALUES (?, ?, ?, ?, ?, ?, ?)
`,
		admitted.Assignment.ClaimID,
		rowGeneration,
		rowSessionID,
		disposition,
		observedAt,
		payload,
		payloadSHA256,
	); err != nil {
		t.Fatal(err)
	}
	if err := journal.Verify(context.Background()); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Verify() uncovered assignment error = %v, want ErrCorrupt", err)
	}
}

func TestEmptyStartupReconciliationIsDurable(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	defer journal.Close() //nolint:errcheck
	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := journal.CommitStartupReconciliation(context.Background(), session, nil)
	if err != nil {
		t.Fatal(err)
	}
	page, err := journal.StartupAssignments(
		context.Background(),
		ready,
		StartupDispositionActive,
		StartupCursor{},
		1,
	)
	if err != nil || !page.Complete || len(page.Assignments) != 0 || page.Next != (StartupCursor{}) {
		t.Fatalf("StartupAssignments() = %+v, err=%v", page, err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStartupJournalRejectsInvalidPublicInputs(t *testing.T) {
	journal, err := Open(
		context.Background(),
		filepath.Join(t.TempDir(), "executor"),
		Config{ExecutorID: "executor-1"},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	var nilContext context.Context
	if _, err := journal.BeginStartupReconciliation(nilContext, testStartupControllerID); err == nil {
		t.Fatal("BeginStartupReconciliation(nil) succeeded")
	}
	if _, err := journal.BeginStartupReconciliation(canceled, testStartupControllerID); !errors.Is(err, context.Canceled) {
		t.Fatalf("BeginStartupReconciliation(canceled) error = %v", err)
	}
	if _, err := journal.BeginStartupReconciliation(context.Background(), "invalid"); err == nil {
		t.Fatal("BeginStartupReconciliation(invalid controller) succeeded")
	}

	session, err := journal.BeginStartupReconciliation(context.Background(), testStartupControllerID)
	if err != nil {
		t.Fatal(err)
	}
	invalidSession := session
	invalidSession.SessionID = ""
	if _, err := journal.CommitStartupReconciliation(nilContext, session, nil); err == nil {
		t.Fatal("CommitStartupReconciliation(nil) succeeded")
	}
	if _, err := journal.CommitStartupReconciliation(canceled, session, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("CommitStartupReconciliation(canceled) error = %v", err)
	}
	if _, err := journal.CommitStartupReconciliation(context.Background(), invalidSession, nil); err == nil {
		t.Fatal("CommitStartupReconciliation(invalid session) succeeded")
	}
	if _, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{{}},
	); !errors.Is(err, ErrStartupObservationInvalid) {
		t.Fatalf("CommitStartupReconciliation(wrong count) error = %v", err)
	}

	ready, err := journal.CommitStartupReconciliation(context.Background(), session, nil)
	if err != nil {
		t.Fatal(err)
	}
	startupCalls := []struct {
		name string
		call func() error
	}{
		{name: "nil context", call: func() error {
			_, err := journal.StartupAssignments(nilContext, ready, StartupDispositionActive, StartupCursor{}, 1)
			return err
		}},
		{name: "canceled context", call: func() error {
			_, err := journal.StartupAssignments(canceled, ready, StartupDispositionActive, StartupCursor{}, 1)
			return err
		}},
		{name: "invalid session", call: func() error {
			_, err := journal.StartupAssignments(context.Background(), invalidSession, StartupDispositionActive, StartupCursor{}, 1)
			return err
		}},
		{name: "invalid disposition", call: func() error {
			_, err := journal.StartupAssignments(context.Background(), ready, "unknown", StartupCursor{}, 1)
			return err
		}},
		{name: "zero limit", call: func() error {
			_, err := journal.StartupAssignments(context.Background(), ready, StartupDispositionActive, StartupCursor{}, 0)
			return err
		}},
		{name: "oversized limit", call: func() error {
			_, err := journal.StartupAssignments(
				context.Background(), ready, StartupDispositionActive, StartupCursor{}, MaxStartupPageLimit+1,
			)
			return err
		}},
		{name: "invalid cursor", call: func() error {
			_, err := journal.StartupAssignments(
				context.Background(),
				ready,
				StartupDispositionActive,
				StartupCursor{claimID: "invalid", sessionID: ready.SessionID, generation: ready.Generation},
				1,
			)
			return err
		}},
	}
	for _, test := range startupCalls {
		t.Run("assignments "+test.name, func(t *testing.T) {
			if err := test.call(); err == nil {
				t.Fatal("call succeeded")
			}
		})
	}

	if _, err := journal.ActivateStartupSession(nilContext, ready); err == nil {
		t.Fatal("ActivateStartupSession(nil) succeeded")
	}
	if _, err := journal.ActivateStartupSession(canceled, ready); !errors.Is(err, context.Canceled) {
		t.Fatalf("ActivateStartupSession(canceled) error = %v", err)
	}
	if _, err := journal.ActivateStartupSession(context.Background(), session); err == nil {
		t.Fatal("ActivateStartupSession(reconciling) succeeded")
	}
	active, err := journal.ActivateStartupSession(context.Background(), ready)
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.ReleaseStartupSession(nilContext, active); err == nil {
		t.Fatal("ReleaseStartupSession(nil) succeeded")
	}
	if err := journal.ReleaseStartupSession(canceled, active); !errors.Is(err, context.Canceled) {
		t.Fatalf("ReleaseStartupSession(canceled) error = %v", err)
	}
	if err := journal.ReleaseStartupSession(context.Background(), ready); err == nil {
		t.Fatal("ReleaseStartupSession(ready) succeeded")
	}
	if err := journal.ReleaseStartupSession(context.Background(), active); err != nil {
		t.Fatal(err)
	}

	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	); !errors.Is(err, ErrClosed) {
		t.Fatalf("BeginStartupReconciliation(closed) error = %v", err)
	}
	var nilJournal *Journal
	if _, err := nilJournal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	); !errors.Is(err, ErrClosed) {
		t.Fatalf("BeginStartupReconciliation(nil journal) error = %v", err)
	}
}

func TestStartupSessionActivationExcludesReplacementAndReleaseInvalidatesOwnership(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	defer journal.Close() //nolint:errcheck
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{activeStartupObservation(admitted.Assignment, session)},
	)
	if err != nil {
		t.Fatal(err)
	}
	active, err := journal.ActivateStartupSession(context.Background(), ready)
	if err != nil || active.Phase != StartupPhaseSupervising {
		t.Fatalf("ActivateStartupSession() = %+v, err=%v", active, err)
	}
	if _, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	); !errors.Is(err, ErrStartupSessionActive) {
		t.Fatalf("BeginStartupReconciliation() while active error = %v, want ErrStartupSessionActive", err)
	}
	if _, err := journal.ActivateStartupSession(context.Background(), ready); !errors.Is(err, ErrStartupSessionChanged) {
		t.Fatalf("second ActivateStartupSession() error = %v, want ErrStartupSessionChanged", err)
	}
	forged := active
	forged.DispositionDigest = "sha256:" + strings.Repeat("a", 64)
	if err := journal.ReleaseStartupSession(
		context.Background(),
		forged,
	); !errors.Is(err, ErrStartupSessionChanged) {
		t.Fatalf("forged ReleaseStartupSession() error = %v, want ErrStartupSessionChanged", err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := journal.ReleaseStartupSession(context.Background(), active); err != nil {
		t.Fatal(err)
	}
	if err := journal.ReleaseStartupSession(context.Background(), active); !errors.Is(err, ErrStartupSessionChanged) {
		t.Fatalf("second ReleaseStartupSession() error = %v, want ErrStartupSessionChanged", err)
	}
	if _, err := journal.StartupAssignments(
		context.Background(),
		ready,
		StartupDispositionActive,
		StartupCursor{},
		1,
	); !errors.Is(err, ErrStartupSessionChanged) {
		t.Fatalf("StartupAssignments() after release error = %v, want ErrStartupSessionChanged", err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStartupSessionActivationRejectsAuthorityThatExpiredAfterCommit(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	defer journal.Close() //nolint:errcheck
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	observation := activeStartupObservation(admitted.Assignment, session)
	ready, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{observation},
	)
	if err != nil {
		t.Fatal(err)
	}
	journal.now = func() time.Time { return observation.ControllerExpiresAt }
	if _, err := journal.ActivateStartupSession(
		context.Background(),
		ready,
	); !errors.Is(err, ErrStartupAuthorityExpired) {
		t.Fatalf("ActivateStartupSession() error = %v, want ErrStartupAuthorityExpired", err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestReadyAndSupervisingStartupSessionsFreezeTheirAssignmentSet(t *testing.T) {
	_, intake, firstSnapshot := controllerAssignmentFixtureForIDs(
		t,
		"attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		"claim-aaaaaaaaaaaaaaaaaaaaaaaa",
	)
	_, _, secondSnapshot := controllerAssignmentFixtureForIDs(
		t,
		"attempt-bbbbbbbbbbbbbbbbbbbbbbbb",
		"claim-bbbbbbbbbbbbbbbbbbbbbbbb",
	)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), firstSnapshot)
	defer journal.Close() //nolint:errcheck
	admitted, err := journal.AdmitAssignment(context.Background(), firstSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := intake.Accept(
		context.Background(),
		admitted.Assignment.HolderID,
		heartbeatRequest(pending.Heartbeat),
	)
	if err != nil {
		t.Fatal(err)
	}
	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{activeStartupObservation(admitted.Assignment, session)},
	)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := journal.AdmitAssignment(context.Background(), firstSnapshot)
	if err != nil || retry.Created {
		t.Fatalf("exact AdmitAssignment() retry = %+v, err=%v", retry, err)
	}
	if _, err := journal.PrepareHeartbeat(
		context.Background(),
		admitted.Assignment.ClaimID,
	); err != nil {
		t.Fatalf("pending PrepareHeartbeat() retry error = %v", err)
	}
	if _, err := journal.AdmitAssignment(
		context.Background(),
		secondSnapshot,
	); !errors.Is(err, ErrStartupMutationBlocked) {
		t.Fatalf("ready AdmitAssignment() error = %v, want ErrStartupMutationBlocked", err)
	}
	if _, err := journal.AcknowledgeHeartbeat(
		context.Background(),
		accepted.Receipt,
	); !errors.Is(err, ErrStartupMutationBlocked) {
		t.Fatalf("ready AcknowledgeHeartbeat() error = %v, want ErrStartupMutationBlocked", err)
	}

	active, err := journal.ActivateStartupSession(context.Background(), ready)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AdmitAssignment(
		context.Background(),
		secondSnapshot,
	); !errors.Is(err, ErrStartupMutationBlocked) {
		t.Fatalf("supervising AdmitAssignment() error = %v, want ErrStartupMutationBlocked", err)
	}
	if _, err := journal.AcknowledgeHeartbeat(
		context.Background(),
		accepted.Receipt,
	); err != nil {
		t.Fatalf("supervising AcknowledgeHeartbeat() error = %v", err)
	}
	if err := journal.ReleaseStartupSession(context.Background(), active); err != nil {
		t.Fatal(err)
	}
}

func TestReadyStartupSessionBlocksNewHeartbeatUntilActivation(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	defer journal.Close() //nolint:errcheck
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{activeStartupObservation(admitted.Assignment, session)},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.PrepareHeartbeat(
		context.Background(),
		admitted.Assignment.ClaimID,
	); !errors.Is(err, ErrStartupMutationBlocked) {
		t.Fatalf("ready PrepareHeartbeat() error = %v, want ErrStartupMutationBlocked", err)
	}
	active, err := journal.ActivateStartupSession(context.Background(), ready)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.PrepareHeartbeat(
		context.Background(),
		admitted.Assignment.ClaimID,
	); err != nil {
		t.Fatalf("supervising PrepareHeartbeat() error = %v", err)
	}
	if err := journal.ReleaseStartupSession(context.Background(), active); err != nil {
		t.Fatal(err)
	}
}

func TestSupervisingSessionRejectsHeartbeatMutationForInactiveClaims(t *testing.T) {
	_, _, firstSnapshot := controllerAssignmentFixtureForIDs(
		t,
		"attempt-aaaaaaaaaaaaaaaaaaaaaaaa",
		"claim-aaaaaaaaaaaaaaaaaaaaaaaa",
	)
	_, secondIntake, secondSnapshot := controllerAssignmentFixtureForIDs(
		t,
		"attempt-bbbbbbbbbbbbbbbbbbbbbbbb",
		"claim-bbbbbbbbbbbbbbbbbbbbbbbb",
	)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), firstSnapshot)
	defer journal.Close() //nolint:errcheck
	first, err := journal.AdmitAssignment(context.Background(), firstSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	second, err := journal.AdmitAssignment(context.Background(), secondSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := journal.PrepareHeartbeat(context.Background(), second.Assignment.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := secondIntake.Accept(
		context.Background(),
		second.Assignment.HolderID,
		heartbeatRequest(pending.Heartbeat),
	)
	if err != nil {
		t.Fatal(err)
	}
	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{
			inactiveStartupObservation(first.Assignment, session, StartupAuthorityReleased),
			inactiveStartupObservation(second.Assignment, session, StartupAuthorityReleased),
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	active, err := journal.ActivateStartupSession(context.Background(), ready)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.PrepareHeartbeat(
		context.Background(),
		first.Assignment.ClaimID,
	); !errors.Is(err, ErrStartupMutationBlocked) {
		t.Fatalf("inactive PrepareHeartbeat() error = %v, want ErrStartupMutationBlocked", err)
	}
	if retry, err := journal.PrepareHeartbeat(
		context.Background(),
		second.Assignment.ClaimID,
	); err != nil || retry.Created || retry.Heartbeat.HeartbeatID != pending.Heartbeat.HeartbeatID {
		t.Fatalf("pending PrepareHeartbeat() retry = %+v, err=%v", retry, err)
	}
	if _, err := journal.AcknowledgeHeartbeat(
		context.Background(),
		accepted.Receipt,
	); !errors.Is(err, ErrStartupMutationBlocked) {
		t.Fatalf("inactive AcknowledgeHeartbeat() error = %v, want ErrStartupMutationBlocked", err)
	}
	if err := journal.ReleaseStartupSession(context.Background(), active); err != nil {
		t.Fatal(err)
	}
}

func TestSupervisingHeartbeatMutationFailsClosedWithoutDisposition(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	defer journal.Close() //nolint:errcheck
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{activeStartupObservation(admitted.Assignment, session)},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.ActivateStartupSession(context.Background(), ready); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.database.Exec(
		`DELETE FROM executor_startup_dispositions WHERE claim_id = ?`,
		admitted.Assignment.ClaimID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.PrepareHeartbeat(
		context.Background(),
		admitted.Assignment.ClaimID,
	); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("PrepareHeartbeat() error = %v, want ErrCorrupt", err)
	}
}

func TestReopenInvalidatesCrashedSupervisingSession(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	root := filepath.Join(t.TempDir(), "executor")
	journal := openFixtureJournal(t, root, snapshot)
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{activeStartupObservation(admitted.Assignment, session)},
	)
	if err != nil {
		t.Fatal(err)
	}
	active, err := journal.ActivateStartupSession(context.Background(), ready)
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	journal, err = Open(context.Background(), root, Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	if err := journal.ReleaseStartupSession(context.Background(), active); !errors.Is(err, ErrStartupSessionChanged) {
		t.Fatalf("ReleaseStartupSession() after reopen error = %v, want ErrStartupSessionChanged", err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestProcessLossReleasesLockAndInvalidatesSupervisingSession(t *testing.T) {
	const helperEnvironment = "PGDRILL_EXECUTOR_STARTUP_HELPER"
	if os.Getenv(helperEnvironment) == "1" {
		root := os.Getenv("PGDRILL_EXECUTOR_STARTUP_ROOT")
		claimID := os.Getenv("PGDRILL_EXECUTOR_STARTUP_CLAIM")
		journal, err := Open(context.Background(), root, Config{ExecutorID: "executor-1"})
		if err != nil {
			os.Exit(84)
		}
		assignment, found, err := journal.Assignment(context.Background(), claimID)
		if err != nil || !found {
			os.Exit(85)
		}
		session, err := journal.BeginStartupReconciliation(
			context.Background(),
			testStartupControllerID,
		)
		if err != nil {
			os.Exit(86)
		}
		ready, err := journal.CommitStartupReconciliation(
			context.Background(),
			session,
			[]StartupObservation{activeStartupObservation(assignment, session)},
		)
		if err != nil {
			os.Exit(87)
		}
		if _, err := journal.ActivateStartupSession(context.Background(), ready); err != nil {
			os.Exit(88)
		}
		os.Exit(79)
	}

	_, _, snapshot := controllerAssignmentFixture(t)
	assignment, err := snapshot.Assignment()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "executor")
	journal := openFixtureJournal(t, root, snapshot)
	if _, err := journal.AdmitAssignment(context.Background(), snapshot); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}

	command := exec.Command(
		os.Args[0],
		"-test.run=^TestProcessLossReleasesLockAndInvalidatesSupervisingSession$",
	)
	command.Env = append(os.Environ(),
		helperEnvironment+"=1",
		"PGDRILL_EXECUTOR_STARTUP_ROOT="+root,
		"PGDRILL_EXECUTOR_STARTUP_CLAIM="+assignment.Proof.ClaimID,
	)
	err = command.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 79 {
		t.Fatalf("helper error = %v, want exit 79", err)
	}

	journal, err = Open(context.Background(), root, Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close() //nolint:errcheck
	diagnostics, err := journal.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if diagnostics.StartupPhase != startupPhaseUnresolved ||
		diagnostics.StartupActiveCount != 0 || diagnostics.StartupInactiveCount != 0 {
		t.Fatalf("startup diagnostics after process loss = %+v", diagnostics)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStartupReconciliationRequiresLatestAcknowledgedAuthority(t *testing.T) {
	_, intake, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	defer journal.Close() //nolint:errcheck
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := intake.Accept(
		context.Background(),
		admitted.Assignment.HolderID,
		heartbeatRequest(prepared.Heartbeat),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AcknowledgeHeartbeat(context.Background(), accepted.Receipt); err != nil {
		t.Fatal(err)
	}
	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	stale := activeStartupObservation(admitted.Assignment, session)
	if _, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{stale},
	); !errors.Is(err, ErrStartupObservationInvalid) {
		t.Fatalf("stale heartbeat authority error = %v, want ErrStartupObservationInvalid", err)
	}
	retained, found, err := journal.Assignment(context.Background(), admitted.Assignment.ClaimID)
	if err != nil || !found {
		t.Fatalf("Assignment() = %+v, found=%v, err=%v", retained, found, err)
	}
	current := activeStartupObservation(retained, session)
	current.ObservedAt = accepted.Receipt.ObservedAt
	current.ControllerExpiresAt = accepted.Receipt.RenewedExpiresAt
	current.EventSequence = accepted.Receipt.EventSequence
	ready, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{current},
	)
	if err != nil || ready.Phase != StartupPhaseReady {
		t.Fatalf("current heartbeat authority commit = %+v, err=%v", ready, err)
	}
	if err := journal.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStartupSessionActivationIsAtomicUnderConcurrency(t *testing.T) {
	_, _, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	defer journal.Close() //nolint:errcheck
	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := journal.CommitStartupReconciliation(context.Background(), session, nil)
	if err != nil {
		t.Fatal(err)
	}

	const callers = 8
	start := make(chan struct{})
	results := make(chan struct {
		session StartupSession
		err     error
	}, callers)
	var group sync.WaitGroup
	for range callers {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			active, activateErr := journal.ActivateStartupSession(context.Background(), ready)
			results <- struct {
				session StartupSession
				err     error
			}{session: active, err: activateErr}
		}()
	}
	close(start)
	group.Wait()
	close(results)

	successes := 0
	var active StartupSession
	for result := range results {
		if result.err == nil {
			successes++
			active = result.session
			continue
		}
		if !errors.Is(result.err, ErrStartupSessionChanged) {
			t.Fatalf("concurrent ActivateStartupSession() error = %v", result.err)
		}
	}
	if successes != 1 {
		t.Fatalf("successful concurrent activations = %d, want 1", successes)
	}
	if err := journal.ReleaseStartupSession(context.Background(), active); err != nil {
		t.Fatal(err)
	}
}

func TestStartupVerificationRejectsStateAndDispositionDrift(t *testing.T) {
	tests := []struct {
		name      string
		statement string
		arguments func(StartupSession, AssignmentRecord) []any
	}{
		{
			name: "aggregate digest", statement: `UPDATE executor_startup_state SET disposition_digest=?`,
			arguments: func(StartupSession, AssignmentRecord) []any { return []any{"sha256:" + strings.Repeat("0", 64)} },
		},
		{
			name: "snapshot digest", statement: `UPDATE executor_startup_state SET snapshot_digest=?`,
			arguments: func(StartupSession, AssignmentRecord) []any { return []any{"sha256:" + strings.Repeat("0", 64)} },
		},
		{
			name: "commit before observation", statement: `UPDATE executor_startup_state SET committed_at=?`,
			arguments: func(session StartupSession, _ AssignmentRecord) []any {
				return []any{canonicalTime(session.StartedAt)}
			},
		},
		{
			name: "authority expired at commit", statement: `UPDATE executor_startup_state SET committed_at=?`,
			arguments: func(session StartupSession, assignment AssignmentRecord) []any {
				observation := activeStartupObservation(assignment, session)
				return []any{canonicalTime(observation.ControllerExpiresAt)}
			},
		},
		{
			name: "observation digest", statement: `UPDATE executor_startup_dispositions SET observation_sha256=?`,
			arguments: func(StartupSession, AssignmentRecord) []any { return []any{strings.Repeat("0", 64)} },
		},
		{
			name: "observation time", statement: `UPDATE executor_startup_dispositions SET observed_at=?`,
			arguments: func(_ StartupSession, assignment AssignmentRecord) []any {
				return []any{canonicalTime(assignment.AdmittedAt.Add(2 * time.Second))}
			},
		},
		{
			name: "row generation", statement: `UPDATE executor_startup_dispositions SET generation=?`,
			arguments: func(session StartupSession, _ AssignmentRecord) []any { return []any{session.Generation + 1} },
		},
		{
			name: "row session", statement: `UPDATE executor_startup_dispositions SET session_id=?`,
			arguments: func(StartupSession, AssignmentRecord) []any {
				return []any{"startup-222222222222222222222222"}
			},
		},
		{
			name: "row disposition", statement: `UPDATE executor_startup_dispositions SET disposition='inactive'`,
			arguments: func(StartupSession, AssignmentRecord) []any { return nil },
		},
		{
			name: "missing row", statement: `DELETE FROM executor_startup_dispositions`,
			arguments: func(StartupSession, AssignmentRecord) []any { return nil },
		},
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
			session, err := journal.BeginStartupReconciliation(
				context.Background(),
				testStartupControllerID,
			)
			if err != nil {
				t.Fatal(err)
			}
			ready, err := journal.CommitStartupReconciliation(
				context.Background(),
				session,
				[]StartupObservation{activeStartupObservation(admitted.Assignment, session)},
			)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := journal.database.Exec(test.statement, test.arguments(ready, admitted.Assignment)...); err != nil {
				t.Fatal(err)
			}
			if err := journal.Verify(context.Background()); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Verify() drift error = %v, want ErrCorrupt", err)
			}
		})
	}
}

func TestReadyStartupVerificationRejectsPostCommitHeartbeatAdvance(t *testing.T) {
	_, intake, snapshot := controllerAssignmentFixture(t)
	journal := openFixtureJournal(t, filepath.Join(t.TempDir(), "executor"), snapshot)
	defer journal.Close() //nolint:errcheck
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := journal.CommitStartupReconciliation(
		context.Background(),
		session,
		[]StartupObservation{activeStartupObservation(admitted.Assignment, session)},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.ActivateStartupSession(context.Background(), ready); err != nil {
		t.Fatal(err)
	}
	prepared, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := intake.Accept(
		context.Background(),
		admitted.Assignment.HolderID,
		heartbeatRequest(prepared.Heartbeat),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.AcknowledgeHeartbeat(context.Background(), accepted.Receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.database.Exec(
		`UPDATE executor_startup_state SET phase = 'ready' WHERE singleton = 1`,
	); err != nil {
		t.Fatal(err)
	}
	if err := journal.Verify(context.Background()); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Verify() post-commit heartbeat error = %v, want ErrCorrupt", err)
	}
}

func activeStartupObservation(
	assignment AssignmentRecord,
	session StartupSession,
) StartupObservation {
	value, err := assignment.Snapshot.Assignment()
	if err != nil {
		panic(err)
	}
	observedAt := assignment.AdmittedAt.Add(time.Second).UTC()
	expiresAt := assignment.KnownExpiresAt.Add(10 * time.Minute).UTC()
	if !expiresAt.After(observedAt) {
		expiresAt = observedAt.Add(10 * time.Minute)
	}
	return StartupObservation{
		ControllerID: session.ControllerID, SessionID: session.SessionID,
		Generation: session.Generation, ClaimID: assignment.ClaimID,
		AssignmentDigest: assignment.AssignmentDigest, AttemptID: assignment.AttemptID,
		LeaseID: assignment.LeaseID, HolderID: assignment.HolderID,
		LeaseGeneration: assignment.LeaseGeneration, FencingToken: assignment.FencingToken,
		Disposition:    StartupDispositionActive,
		AuthorityState: StartupAuthorityLeased, ObservedAt: observedAt,
		ControllerExpiresAt: expiresAt, EventSequence: value.Attempt.LastEventSequence,
	}
}

func inactiveStartupObservation(
	assignment AssignmentRecord,
	session StartupSession,
	state StartupAuthorityState,
) StartupObservation {
	value, err := assignment.Snapshot.Assignment()
	if err != nil {
		panic(err)
	}
	return StartupObservation{
		ControllerID: session.ControllerID, SessionID: session.SessionID,
		Generation: session.Generation, ClaimID: assignment.ClaimID,
		AssignmentDigest: assignment.AssignmentDigest, AttemptID: assignment.AttemptID,
		LeaseID: assignment.LeaseID, HolderID: assignment.HolderID,
		LeaseGeneration: assignment.LeaseGeneration, FencingToken: assignment.FencingToken,
		Disposition:    StartupDispositionInactive,
		AuthorityState: state, ObservedAt: assignment.AdmittedAt.Add(time.Second).UTC(),
		EventSequence: value.Attempt.LastEventSequence + 1,
	}
}
