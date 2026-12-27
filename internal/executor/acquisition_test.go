package executor

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestAcquisitionPreservesFrozenSnapshotUntilAdmission(t *testing.T) {
	ctx := context.Background()
	journal, first, ready := acquisitionFixture(t)
	prepared, err := journal.PrepareAssignmentClaim(ctx, testAssignmentEpochIdentity, 5*time.Minute)
	if err != nil || !prepared.Created || prepared.Claim.PreparedAt.Before(ready.CommittedAt) {
		t.Fatalf("prepare: %+v err=%v", prepared, err)
	}
	if err := journal.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.ActivateStartupSession(ctx, ready); !errors.Is(err, ErrStartupSessionChanged) {
		t.Fatalf("acquiring session activated: %v", err)
	}
	if _, err := journal.BeginStartupReconciliation(ctx, testAssignmentEpochIdentity.DatabaseID); !errors.Is(err, ErrAssignmentClaimPending) {
		t.Fatalf("pending boundary discarded: %v", err)
	}
	if _, err := journal.PrepareHeartbeat(ctx, first.ClaimID); !errors.Is(err, ErrStartupMutationBlocked) {
		t.Fatalf("acquisition renewed prior work: %v", err)
	}
	root := journal.root
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenExisting(ctx, root, Config{ExecutorID: "executor-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	retried, err := reopened.PrepareAssignmentClaim(ctx, testAssignmentEpochIdentity, time.Second)
	if err != nil || retried.Created || retried.Claim != prepared.Claim {
		t.Fatalf("request changed after reopen: %+v err=%v", retried, err)
	}
	diagnostics, err := reopened.Diagnostics(ctx)
	if err != nil || diagnostics.StartupPhase != string(StartupPhaseAcquiring) || diagnostics.StartupGeneration != ready.Generation {
		t.Fatalf("frozen startup lost: %+v err=%v", diagnostics, err)
	}
	_, _, snapshot := controllerAssignmentFixtureForIDs(t, "attempt-bbbbbbbbbbbbbbbbbbbbbbbb", prepared.Claim.ClaimID, prepared.Claim)
	admitted, err := reopened.AdmitClaimedAssignment(ctx, snapshot)
	if err != nil || !admitted.Created {
		t.Fatalf("admit: %+v err=%v", admitted, err)
	}
	diagnostics, err = reopened.Diagnostics(ctx)
	if err != nil || diagnostics.StartupPhase != startupPhaseUnresolved || diagnostics.AssignmentCount != 2 || diagnostics.PendingAssignmentClaimCount != 0 || diagnostics.StartupGeneration != ready.Generation+1 {
		t.Fatalf("admission boundary not invalidated: %+v err=%v", diagnostics, err)
	}
	if _, err := reopened.PrepareAssignmentClaim(ctx, testAssignmentEpochIdentity, time.Minute); !errors.Is(err, ErrAssignmentClaimBlocked) {
		t.Fatalf("fresh reconciliation bypassed: %v", err)
	}
	if err := reopened.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAcquisitionRejectsWrongControllerAndSupervisingState(t *testing.T) {
	ctx := context.Background()
	journal, _, ready := acquisitionFixture(t)
	wrong := testAssignmentEpochIdentity
	wrong.DatabaseID = "22222222222222222222222222222222"
	if _, err := journal.PrepareAssignmentClaim(ctx, wrong, time.Minute); !errors.Is(err, ErrAssignmentClaimBlocked) {
		t.Fatal(err)
	}
	if _, err := journal.PrepareAssignmentClaim(ctx, testAssignmentEpochIdentity, 0); err == nil {
		t.Fatal("invalid duration accepted")
	}
	active, err := journal.ActivateStartupSession(ctx, ready)
	if err != nil {
		t.Fatalf("failed prepare changed ready session: %v", err)
	}
	if _, err := journal.PrepareAssignmentClaim(ctx, testAssignmentEpochIdentity, time.Minute); !errors.Is(err, ErrAssignmentClaimBlocked) {
		t.Fatalf("acquired during worker ownership: %v", err)
	}
	if err := journal.ReleaseStartupSession(ctx, active); err != nil {
		t.Fatal(err)
	}
}

func TestAcquisitionAndActivationCannotOwnTheSameSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	journal, _, ready := acquisitionFixture(t)
	start := make(chan struct{})
	acquired := make(chan error, 1)
	activated := make(chan error, 1)
	go func() {
		<-start
		_, err := journal.PrepareAssignmentClaim(ctx, testAssignmentEpochIdentity, time.Minute)
		acquired <- err
	}()
	go func() {
		<-start
		_, err := journal.ActivateStartupSession(ctx, ready)
		activated <- err
	}()
	close(start)
	claimErr, activationErr := <-acquired, <-activated
	if claimErr == nil {
		if !errors.Is(activationErr, ErrStartupSessionChanged) {
			t.Fatalf("acquisition won, activation error = %v", activationErr)
		}
	} else if activationErr != nil || !errors.Is(claimErr, ErrAssignmentClaimBlocked) {
		t.Fatalf("no exclusive winner: claim=%v activation=%v", claimErr, activationErr)
	}
	if err := journal.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAcquisitionCorruptionCannotBeErasedByAdmission(t *testing.T) {
	for _, statement := range []string{
		`DELETE FROM executor_startup_dispositions`,
		`UPDATE executor_startup_state SET phase = 'ready'`,
		`UPDATE executor_startup_state SET controller_id = '22222222222222222222222222222222'`,
		`UPDATE executor_startup_state SET committed_at = '2099-01-01T00:00:00Z'`,
	} {
		t.Run(statement, func(t *testing.T) {
			journal, _, _ := acquisitionFixture(t)
			prepared, err := journal.PrepareAssignmentClaim(context.Background(), testAssignmentEpochIdentity, 5*time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			_, _, snapshot := controllerAssignmentFixtureForIDs(t, "attempt-bbbbbbbbbbbbbbbbbbbbbbbb", prepared.Claim.ClaimID, prepared.Claim)
			if _, err := journal.database.Exec(statement); err != nil {
				t.Fatal(err)
			}
			if err := journal.Verify(context.Background()); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Verify accepted corrupt acquisition: %v", err)
			}
			if _, err := journal.AdmitClaimedAssignment(context.Background(), snapshot); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("admission erased corruption: %v", err)
			}
		})
	}
}

func acquisitionFixture(t *testing.T) (*Journal, AssignmentRecord, StartupSession) {
	t.Helper()
	ctx := context.Background()
	journal := openAssignmentClaimJournal(t, filepath.Join(t.TempDir(), "journal"))
	t.Cleanup(func() { _ = journal.Close() })
	prepared, err := journal.PrepareAssignmentClaim(ctx, testAssignmentEpochIdentity, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, _, snapshot := controllerAssignmentFixtureForIDs(t, "attempt-aaaaaaaaaaaaaaaaaaaaaaaa", prepared.Claim.ClaimID, prepared.Claim)
	first, err := journal.AdmitClaimedAssignment(ctx, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	ready := reconcileAcquisitionFixture(t, journal, first.Assignment)
	return journal, first.Assignment, ready
}

func reconcileAcquisitionFixture(t *testing.T, journal *Journal, assignments ...AssignmentRecord) StartupSession {
	t.Helper()
	ctx := context.Background()
	session, err := journal.BeginStartupReconciliation(ctx, testAssignmentEpochIdentity.DatabaseID)
	if err != nil {
		t.Fatal(err)
	}
	observations := make([]StartupObservation, 0, len(assignments))
	for _, assignment := range assignments {
		observation := activeStartupObservation(assignment, session)
		observation.ObservedAt = maxTime(observation.ObservedAt, session.StartedAt)
		observation.ControllerExpiresAt = maxTime(observation.ControllerExpiresAt, observation.ObservedAt.Add(time.Hour))
		observations = append(observations, observation)
	}
	ready, err := journal.CommitStartupReconciliation(ctx, session, observations)
	if err != nil {
		t.Fatal(err)
	}
	return ready
}

func maxTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}
