package controllerstore

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testControllerBuild = "pgdrill 0.0.0 (unknown, unknown)"

func TestUpgradeRequiresVerifiedBackupAndMigratesLegacyStore(t *testing.T) {
	root, _ := createLegacyV1Store(t)
	if _, err := open(context.Background(), root, deterministicOptions()); !errors.Is(err, ErrMigrationRequired) {
		t.Fatalf("Open() error = %v, want ErrMigrationRequired", err)
	}

	backupDirectory := filepath.Join(t.TempDir(), "pre-upgrade")
	artifact, err := Upgrade(context.Background(), root, backupDirectory)
	if err != nil {
		t.Fatalf("Upgrade() error = %v", err)
	}
	if artifact.Manifest.SchemaVersion != 1 {
		t.Fatalf("backup schema = %d, want 1", artifact.Manifest.SchemaVersion)
	}
	verified, err := VerifyBackup(context.Background(), artifact.ManifestPath)
	if err != nil {
		t.Fatalf("VerifyBackup() error = %v", err)
	}
	if verified.SHA256 != artifact.Manifest.SHA256 || verified.DatabaseID != artifact.Manifest.DatabaseID {
		t.Fatalf("verified backup does not match artifact: %+v != %+v", verified, artifact.Manifest)
	}

	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatalf("Open() after Upgrade error = %v", err)
	}
	defer store.Close() //nolint:errcheck
	diagnostics, err := store.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if diagnostics.SchemaVersion != currentSchema || diagnostics.DatabaseID != artifact.Manifest.DatabaseID {
		t.Fatalf("migrated diagnostics = %+v", diagnostics)
	}
	inventory, err := store.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if inventory.Generation != 0 || len(inventory.Heads) != 0 {
		t.Fatalf("migrated inventory = %+v, want empty", inventory)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}

	var version int
	if err := store.database.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != currentSchema {
		t.Fatalf("user_version = %d, want %d", version, currentSchema)
	}
	var migrationCount int
	if err := store.database.QueryRow(`SELECT count(*) FROM controller_schema_migrations`).Scan(&migrationCount); err != nil {
		t.Fatal(err)
	}
	if migrationCount != currentSchema {
		t.Fatalf("migration count = %d, want %d", migrationCount, currentSchema)
	}
}

func TestUpgradeFromSchemaTwoPreservesInventoryAndCreatesEmptyAdmissionLedger(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	committed, err := store.replaceInventory(
		context.Background(),
		0,
		"operator-1",
		"legacy inventory",
		[]InventoryResourceInput{{
			Kind:    "backup-source",
			ID:      "source-a",
			Payload: []byte(`{"value":1}`),
		}},
		func() time.Time { return testTime.Add(time.Minute) },
	)
	if err != nil {
		t.Fatal(err)
	}
	path := store.path
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	mutateDatabase(t, path, `
DROP TABLE controller_claim_retirement_positions;
DROP TABLE controller_claim_retirement_checkpoints;
DROP TABLE controller_claim_retirement_state;
DROP TABLE controller_claim_acknowledgement_positions;
DROP TABLE controller_claim_outcome_acknowledgements;
DROP TABLE controller_claim_stream_positions;
DROP TABLE controller_claim_streams;
DROP TABLE controller_claim_stream_events;
DROP TABLE controller_claim_stream_event_state;
DROP TABLE controller_attempt_claim_resolutions;
DROP TABLE controller_attempt_claim_resolution_state;
DROP TABLE controller_attempt_heartbeats;
DROP TABLE controller_attempt_heartbeat_state;
DROP TABLE controller_reconciliation_state;
DROP TABLE controller_reconciliation_requirements;
DROP TABLE controller_reconciliation_gates;
DROP TABLE controller_attempt_events;
DROP TABLE controller_attempt_leases;
DROP TABLE controller_attempts;
DROP TABLE controller_attempt_state;
DROP TABLE controller_admitted_runs;
DROP TABLE controller_run_admission_state;
DELETE FROM controller_schema_migrations WHERE version>=3;
UPDATE controller_metadata SET schema_version=2 WHERE singleton=1;
`)
	mutateDatabase(t, path, `PRAGMA user_version=2`)
	assertDatabaseSchemaVersion(t, path, 2)

	artifact, err := upgrade(
		context.Background(),
		root,
		filepath.Join(t.TempDir(), "pre-upgrade"),
		deterministicUpgradeOptions(21),
	)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Manifest.SchemaVersion != 2 {
		t.Fatalf("pre-upgrade backup schema = %d, want 2", artifact.Manifest.SchemaVersion)
	}

	migrated, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close() //nolint:errcheck
	inventory, err := migrated.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if inventory.Generation != committed.Generation || len(inventory.Heads) != len(committed.Heads) ||
		inventory.Heads[0].Revision != committed.Heads[0].Revision {
		t.Fatalf("migrated inventory = %+v, want %+v", inventory, committed)
	}
	runs, err := migrated.AdmittedRuns(context.Background(), 0, 10)
	if err != nil || len(runs) != 0 {
		t.Fatalf("migrated admission ledger = %+v, err=%v", runs, err)
	}
	if err := migrated.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestUpgradeFromSchemaThreePreservesAdmissionsAndCreatesEmptyAttemptLedger(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	prepareRunAdmissionInventory(t, store)
	admitted := admitRunForTest(
		t,
		store,
		1,
		testAdmittedRunInput("a"),
		testTime.Add(2*time.Minute),
	)
	path := store.path
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	mutateDatabase(t, path, `
DROP TABLE controller_claim_retirement_positions;
DROP TABLE controller_claim_retirement_checkpoints;
DROP TABLE controller_claim_retirement_state;
DROP TABLE controller_claim_acknowledgement_positions;
DROP TABLE controller_claim_outcome_acknowledgements;
DROP TABLE controller_claim_stream_positions;
DROP TABLE controller_claim_streams;
DROP TABLE controller_claim_stream_events;
DROP TABLE controller_claim_stream_event_state;
DROP TABLE controller_attempt_claim_resolutions;
DROP TABLE controller_attempt_claim_resolution_state;
DROP TABLE controller_attempt_heartbeats;
DROP TABLE controller_attempt_heartbeat_state;
DROP TABLE controller_reconciliation_state;
DROP TABLE controller_reconciliation_requirements;
DROP TABLE controller_reconciliation_gates;
DROP TABLE controller_attempt_events;
DROP TABLE controller_attempt_leases;
DROP TABLE controller_attempts;
DROP TABLE controller_attempt_state;
DELETE FROM controller_schema_migrations WHERE version>=4;
UPDATE controller_metadata SET schema_version=3 WHERE singleton=1;
`)
	mutateDatabase(t, path, `PRAGMA user_version=3`)
	assertDatabaseSchemaVersion(t, path, 3)

	backupDirectory := filepath.Join(t.TempDir(), "pre-upgrade")
	artifact, err := upgrade(
		context.Background(),
		root,
		backupDirectory,
		deterministicUpgradeOptions(22),
	)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Manifest.SchemaVersion != 3 {
		t.Fatalf("pre-upgrade backup schema = %d, want 3", artifact.Manifest.SchemaVersion)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatalf("VerifyBackup(schema v3) error = %v", err)
	}

	migrated, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close() //nolint:errcheck
	run, found, err := migrated.AdmittedRun(context.Background(), admitted.Run.RunID)
	if err != nil || !found || !equalAdmittedRun(run, admitted.Run) {
		t.Fatalf("migrated admission = %+v, found=%v, err=%v", run, found, err)
	}
	attempts, err := migrated.Attempts(context.Background(), 0, 10)
	if err != nil || len(attempts) != 0 {
		t.Fatalf("migrated attempts = %+v, err=%v", attempts, err)
	}
	if err := migrated.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestUpgradeFromSchemaFourPreservesAttemptLedgerAndCreatesEmptyRestoreGate(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	prepareRunAdmissionInventory(t, store)
	admitted := admitRunForTest(
		t, store, 1, testAdmittedRunInput("a"), testTime.Add(2*time.Minute),
	)
	createAttemptAt(
		t, store, admitted.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute),
	)
	claimed := claimAt(t, store, testClaimA, "executor-a", 10*time.Minute, testTime.Add(4*time.Minute))
	expected := transitionAt(
		t, store, proofOf(claimed.Attempt), eventExecutionStarted,
		testTime.Add(5*time.Minute), 0, "", "",
	)
	path := store.path
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	rewriteSequencedAttemptStateAsLegacy(t, path)
	mutateDatabase(t, path, `
DROP TABLE controller_claim_retirement_positions;
DROP TABLE controller_claim_retirement_checkpoints;
DROP TABLE controller_claim_retirement_state;
DROP TABLE controller_claim_acknowledgement_positions;
DROP TABLE controller_claim_outcome_acknowledgements;
DROP TABLE controller_claim_stream_positions;
DROP TABLE controller_claim_streams;
DROP TABLE controller_claim_stream_events;
DROP TABLE controller_claim_stream_event_state;
DROP TABLE controller_attempt_claim_resolutions;
DROP TABLE controller_attempt_claim_resolution_state;
DROP TABLE controller_attempt_heartbeats;
DROP TABLE controller_attempt_heartbeat_state;
DROP TABLE controller_reconciliation_state;
DROP TABLE controller_reconciliation_requirements;
DROP TABLE controller_reconciliation_gates;
DROP INDEX controller_attempt_leases_claim_stream_position_idx;
ALTER TABLE controller_attempt_leases DROP COLUMN claim_sequence;
ALTER TABLE controller_attempt_leases DROP COLUMN claim_epoch;
ALTER TABLE controller_attempt_leases DROP COLUMN claim_stream_id;
DELETE FROM controller_schema_migrations WHERE version>=5;
UPDATE controller_metadata SET schema_version=4 WHERE singleton=1;
`)
	mutateDatabase(t, path, `PRAGMA user_version=4`)
	assertDatabaseSchemaVersion(t, path, 4)

	artifact, err := upgrade(
		context.Background(), root, filepath.Join(t.TempDir(), "pre-upgrade"),
		deterministicUpgradeOptions(23),
	)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Manifest.SchemaVersion != 4 {
		t.Fatalf("pre-upgrade backup schema = %d, want 4", artifact.Manifest.SchemaVersion)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatalf("VerifyBackup(schema v4) error = %v", err)
	}

	migrated, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close() //nolint:errcheck
	attempt, found, err := migrated.Attempt(context.Background(), testAttemptA)
	if err != nil || !found || attempt.State != expected.State ||
		attempt.Lease == nil || attempt.Lease.FencingToken != expected.Lease.FencingToken {
		t.Fatalf("migrated attempt = %+v, found=%v, err=%v, want %+v", attempt, found, err, expected)
	}
	if gate, found, err := migrated.CurrentReconciliationGate(context.Background()); err != nil || found {
		t.Fatalf("CurrentReconciliationGate() = %+v, found=%v, err=%v", gate, found, err)
	}
	if err := migrated.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestUpgradeFromSchemaFivePreservesLegacyRenewalsAndStartsHeartbeatReceipts(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	prepareRunAdmissionInventory(t, store)
	admitted := admitRunForTest(
		t, store, 1, testAdmittedRunInput("a"), testTime.Add(2*time.Minute),
	)
	createAttemptAt(
		t, store, admitted.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute),
	)
	claimed := claimAt(t, store, testClaimA, "executor-a", time.Hour, testTime.Add(4*time.Minute))
	proof := proofOf(claimed.Attempt)
	transitionAt(t, store, proof, eventExecutionStarted, testTime.Add(5*time.Minute), 0, "", "")
	legacy := transitionAt(
		t, store, proof, eventLeaseRenewed, testTime.Add(6*time.Minute), time.Hour, "", "",
	)
	path := store.path
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	legacyIDs := rewriteSequencedAttemptStateAsLegacy(t, path)
	proof.LeaseID = legacyIDs.leaseByClaim[proof.ClaimID]
	mutateDatabase(t, path, `
DROP TABLE controller_claim_retirement_positions;
DROP TABLE controller_claim_retirement_checkpoints;
DROP TABLE controller_claim_retirement_state;
DROP TABLE controller_claim_acknowledgement_positions;
DROP TABLE controller_claim_outcome_acknowledgements;
DROP TABLE controller_claim_stream_positions;
DROP TABLE controller_claim_streams;
DROP TABLE controller_claim_stream_events;
DROP TABLE controller_claim_stream_event_state;
DROP TABLE controller_attempt_claim_resolutions;
DROP TABLE controller_attempt_claim_resolution_state;
DROP TABLE controller_attempt_heartbeats;
DROP TABLE controller_attempt_heartbeat_state;
DROP INDEX controller_attempt_leases_claim_stream_position_idx;
ALTER TABLE controller_attempt_leases DROP COLUMN claim_sequence;
ALTER TABLE controller_attempt_leases DROP COLUMN claim_epoch;
ALTER TABLE controller_attempt_leases DROP COLUMN claim_stream_id;
DELETE FROM controller_schema_migrations WHERE version>=6;
UPDATE controller_metadata SET schema_version=5 WHERE singleton=1;
`)
	mutateDatabase(t, path, `PRAGMA user_version=5`)
	assertDatabaseSchemaVersion(t, path, 5)

	artifact, err := upgrade(
		context.Background(), root, filepath.Join(t.TempDir(), "pre-upgrade"),
		deterministicUpgradeOptions(24),
	)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Manifest.SchemaVersion != 5 {
		t.Fatalf("pre-upgrade backup schema = %d, want 5", artifact.Manifest.SchemaVersion)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatalf("VerifyBackup(schema v5) error = %v", err)
	}

	migrated, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close() //nolint:errcheck
	var boundary int64
	var boundaryEventID string
	if err := migrated.database.QueryRow(`
SELECT required_after_event_sequence, required_after_event_id
FROM controller_attempt_heartbeat_state
WHERE singleton = 1
`).Scan(&boundary, &boundaryEventID); err != nil {
		t.Fatal(err)
	}
	if boundary != legacy.LastEventSequence {
		t.Fatalf("heartbeat receipt boundary = %d, want %d", boundary, legacy.LastEventSequence)
	}
	var legacyEventID string
	if err := migrated.database.QueryRow(`
SELECT event_id
FROM controller_attempt_events
WHERE sequence = ?
`, legacy.LastEventSequence).Scan(&legacyEventID); err != nil {
		t.Fatal(err)
	}
	if boundaryEventID != legacyEventID {
		t.Fatalf("heartbeat receipt boundary ID = %q, want %q", boundaryEventID, legacyEventID)
	}
	heartbeat := heartbeatAt(
		t, migrated, proof, testHeartbeatA, 1, testTime.Add(61*time.Minute),
	)
	if !heartbeat.Created || heartbeat.Receipt.EventSequence != legacy.LastEventSequence+1 ||
		!heartbeat.Receipt.PreviousExpiresAt.Equal(legacy.Lease.ExpiresAt) {
		t.Fatalf("first post-upgrade heartbeat = %+v, legacy=%+v", heartbeat, legacy)
	}
	if err := migrated.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestUpgradeFromSchemaSixPreservesHeartbeatsAndCreatesClaimResolutionLedger(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	prepareRunAdmissionInventory(t, store)
	admitted := admitRunForTest(
		t, store, 1, testAdmittedRunInput("a"), testTime.Add(2*time.Minute),
	)
	createAttemptAt(
		t, store, admitted.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute),
	)
	claimed := claimAt(
		t, store, testClaimA, "executor-a", time.Hour, testTime.Add(4*time.Minute),
	)
	proof := proofOf(claimed.Attempt)
	heartbeat := heartbeatAt(
		t, store, proof, testHeartbeatA, 1, testTime.Add(5*time.Minute),
	)
	path := store.path
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	legacyIDs := rewriteSequencedAttemptStateAsLegacy(t, path)
	proof.LeaseID = legacyIDs.leaseByClaim[proof.ClaimID]
	heartbeat.Receipt.ReceiptID = legacyIDs.receiptByHeartbeat[heartbeat.Receipt.HeartbeatID]
	mutateDatabase(t, path, `
DROP TABLE controller_claim_retirement_positions;
DROP TABLE controller_claim_retirement_checkpoints;
DROP TABLE controller_claim_retirement_state;
DROP TABLE controller_claim_acknowledgement_positions;
DROP TABLE controller_claim_outcome_acknowledgements;
DROP TABLE controller_claim_stream_positions;
DROP TABLE controller_claim_streams;
DROP TABLE controller_claim_stream_events;
DROP TABLE controller_claim_stream_event_state;
DROP TABLE controller_attempt_claim_resolutions;
DROP TABLE controller_attempt_claim_resolution_state;
DROP INDEX controller_attempt_leases_claim_stream_position_idx;
ALTER TABLE controller_attempt_leases DROP COLUMN claim_sequence;
ALTER TABLE controller_attempt_leases DROP COLUMN claim_epoch;
ALTER TABLE controller_attempt_leases DROP COLUMN claim_stream_id;
DELETE FROM controller_schema_migrations WHERE version>=7;
UPDATE controller_metadata SET schema_version=6 WHERE singleton=1;
`)
	mutateDatabase(t, path, `PRAGMA user_version=6`)
	assertDatabaseSchemaVersion(t, path, 6)

	artifact, err := upgrade(
		context.Background(), root, filepath.Join(t.TempDir(), "pre-upgrade"),
		deterministicUpgradeOptions(25),
	)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Manifest.SchemaVersion != 6 {
		t.Fatalf("pre-upgrade backup schema = %d, want 6", artifact.Manifest.SchemaVersion)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatalf("VerifyBackup(schema v6) error = %v", err)
	}

	migrated, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close() //nolint:errcheck
	retained, err := migrated.acceptAttemptHeartbeat(
		context.Background(),
		AttemptHeartbeatRequest{HeartbeatID: testHeartbeatA, Sequence: 1, Proof: proof},
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	)
	if err != nil || retained.Created || retained.Receipt.ReceiptID != heartbeat.Receipt.ReceiptID {
		t.Fatalf("retained heartbeat = %+v, err=%v", retained, err)
	}
	resolution, err := migrated.reconcileAttemptClaim(
		context.Background(),
		claimRequestForTest(t, migrated, testClaimB, "executor-b", 5*time.Minute),
		attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
	)
	if err != nil || resolution.Resolution == nil ||
		resolution.Resolution.Disposition != AttemptClaimUnassigned {
		t.Fatalf("post-upgrade resolution = %+v, err=%v", resolution, err)
	}
	if err := migrated.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestUpgradeFromSchemaSevenPreservesLegacyResolutionAndCreatesEpochBoundReceipts(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, databaseFileName)
	database := openRawDatabase(t, path)
	if err := initializeSchemaThrough(
		context.Background(), database, deterministicOptions(), 7,
	); err != nil {
		t.Fatal(err)
	}
	metadata, err := validateSchemaMetadata(context.Background(), database, 7)
	if err != nil {
		t.Fatal(err)
	}
	legacy := AttemptClaimResolution{
		DatabaseID:    metadata.databaseID,
		Sequence:      1,
		ClaimID:       testClaimA,
		HolderID:      "executor-a",
		LeaseDuration: 5 * time.Minute,
		Disposition:   AttemptClaimUnassigned,
		ResolvedAt:    testTime.Add(5 * time.Minute),
	}
	legacy.ResolutionID, err = attemptClaimResolutionIdentity(legacy)
	if err != nil {
		t.Fatal(err)
	}
	legacyPayload, err := legacy.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(legacyPayload, []byte(`"schema_version":"pgdrill.controller-attempt-claim-resolution/v1"`)) {
		t.Fatalf("legacy resolution payload = %s", legacyPayload)
	}
	if _, err := database.Exec(`
INSERT INTO controller_attempt_claim_resolutions (
    sequence, resolution_id, claim_id, holder_id, lease_duration_ns,
    disposition, attempt_id, lease_id, inactive_event_sequence, resolved_at
) VALUES (?, ?, ?, ?, ?, ?, NULL, NULL, NULL, ?)
`, legacy.Sequence, legacy.ResolutionID, legacy.ClaimID, legacy.HolderID,
		int64(legacy.LeaseDuration), string(legacy.Disposition),
		legacy.ResolvedAt.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`
UPDATE controller_attempt_claim_resolution_state
SET last_sequence = ?, last_resolved_at = ?
WHERE singleton = 1
`, legacy.Sequence, legacy.ResolvedAt.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	artifact, err := upgrade(
		context.Background(), root, filepath.Join(t.TempDir(), "pre-upgrade"),
		deterministicUpgradeOptions(26),
	)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Manifest.SchemaVersion != 7 {
		t.Fatalf("pre-upgrade backup schema = %d, want 7", artifact.Manifest.SchemaVersion)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatalf("VerifyBackup(schema v7) error = %v", err)
	}

	migrated, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close() //nolint:errcheck
	epoch, err := migrated.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	metadata, err = validateSchemaMetadata(context.Background(), migrated.database, currentSchema)
	if err != nil {
		t.Fatal(err)
	}
	retained, found, err := loadAttemptClaimResolutionByClaim(
		context.Background(), migrated.database, metadata, legacy.ClaimID,
	)
	if err != nil || !found || retained.ClaimEpoch != "" || retained.ControllerEpoch != "" {
		t.Fatalf("retained legacy resolution = %+v, found=%v, err=%v", retained, found, err)
	}
	retainedPayload, err := retained.CanonicalJSON()
	if err != nil || !bytes.Equal(retainedPayload, legacyPayload) {
		t.Fatalf("retained legacy payload changed: %s, err=%v", retainedPayload, err)
	}
	if _, err := migrated.ReconcileAttemptClaim(context.Background(), ClaimRequest{
		ClaimID: legacy.ClaimID, HolderID: legacy.HolderID,
		AssignmentEpoch: epoch.EpochID, LeaseDuration: legacy.LeaseDuration,
	}); !errors.Is(err, ErrAttemptConflict) {
		t.Fatalf("current claim reused legacy resolution: %v", err)
	}
	current, err := migrated.ReconcileAttemptClaim(context.Background(), ClaimRequest{
		ClaimID: testClaimB, HolderID: "executor-b",
		AssignmentEpoch: epoch.EpochID, LeaseDuration: 5 * time.Minute,
	})
	if err != nil || current.Resolution == nil || !current.ResolutionCreated ||
		current.Resolution.ClaimEpoch != epoch.EpochID ||
		current.Resolution.ControllerEpoch != epoch.EpochID {
		t.Fatalf("current resolution = %+v, err=%v", current, err)
	}
	currentPayload, err := current.Resolution.CanonicalJSON()
	if err != nil || !bytes.Contains(currentPayload, []byte(`"schema_version":"pgdrill.controller-attempt-claim-resolution/v2"`)) {
		t.Fatalf("current resolution payload = %s, err=%v", currentPayload, err)
	}
	if err := migrated.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeFromSchemaEightCreatesEmptyClaimStreamEnrollmentLedger(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, databaseFileName)
	database := openRawDatabase(t, path)
	if err := initializeSchemaThrough(
		context.Background(), database, deterministicOptions(), 8,
	); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	artifact, err := upgrade(
		context.Background(), root, filepath.Join(t.TempDir(), "pre-upgrade"),
		deterministicUpgradeOptions(27),
	)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Manifest.SchemaVersion != 8 {
		t.Fatalf("pre-upgrade backup schema = %d, want 8", artifact.Manifest.SchemaVersion)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatalf("VerifyBackup(schema v8) error = %v", err)
	}

	migrated, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close() //nolint:errcheck
	diagnostics, err := migrated.Diagnostics(context.Background())
	if err != nil || diagnostics.ClaimStreamEnrollmentCount != 0 ||
		diagnostics.CurrentActiveClaimStreams != 0 || diagnostics.CurrentRevokedClaimStreams != 0 ||
		diagnostics.LastClaimStreamEventSequence != 0 {
		t.Fatalf("migrated claim stream diagnostics = %+v, err=%v", diagnostics, err)
	}
	if err := migrated.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestUpgradeFromSchemaNinePreservesLegacyLeaseAndStartsSequencedClaims(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	prepareRunAdmissionInventory(t, store)
	admitted := admitRunForTest(
		t, store, 1, testAdmittedRunInput("a"), testTime.Add(2*time.Minute),
	)
	createAttemptAt(
		t, store, admitted.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute),
	)
	claimAt(t, store, testClaimA, "executor-a", time.Hour, testTime.Add(4*time.Minute))
	path := store.path
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	legacyIDs := rewriteSequencedAttemptStateAsLegacy(t, path)
	mutateDatabase(t, path, `
DROP TABLE controller_claim_retirement_positions;
DROP TABLE controller_claim_retirement_checkpoints;
DROP TABLE controller_claim_retirement_state;
DROP TABLE controller_claim_acknowledgement_positions;
DROP TABLE controller_claim_outcome_acknowledgements;
DROP TABLE controller_claim_stream_positions;
DROP INDEX controller_attempt_leases_claim_stream_position_idx;
DROP INDEX controller_attempt_claim_resolutions_claim_stream_position_idx;
ALTER TABLE controller_attempt_leases DROP COLUMN claim_sequence;
ALTER TABLE controller_attempt_leases DROP COLUMN claim_epoch;
ALTER TABLE controller_attempt_leases DROP COLUMN claim_stream_id;
ALTER TABLE controller_attempt_claim_resolutions DROP COLUMN claim_sequence;
ALTER TABLE controller_attempt_claim_resolutions DROP COLUMN claim_stream_id;
DELETE FROM controller_schema_migrations WHERE version>=10;
UPDATE controller_metadata SET schema_version=9 WHERE singleton=1;
`)
	mutateDatabase(t, path, `PRAGMA user_version=9`)
	assertDatabaseSchemaVersion(t, path, 9)

	artifact, err := upgrade(
		context.Background(), root, filepath.Join(t.TempDir(), "pre-upgrade"),
		deterministicUpgradeOptions(28),
	)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Manifest.SchemaVersion != 9 {
		t.Fatalf("pre-upgrade backup schema = %d, want 9", artifact.Manifest.SchemaVersion)
	}
	if _, err := VerifyBackup(context.Background(), artifact.ManifestPath); err != nil {
		t.Fatalf("VerifyBackup(schema v9) error = %v", err)
	}

	migrated, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close() //nolint:errcheck
	epoch, err := migrated.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	legacyRequest := ClaimRequest{
		ClaimID: testClaimA, HolderID: "executor-a",
		AssignmentEpoch: epoch.EpochID, LeaseDuration: time.Hour,
	}
	retry, err := migrated.claimNextAttempt(
		context.Background(), legacyRequest,
		attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }},
	)
	if err != nil || retry.Created || retry.Attempt.Lease == nil ||
		retry.Attempt.Lease.LeaseID != legacyIDs.leaseByClaim[testClaimA] ||
		retry.Attempt.Lease.StreamID != "" || retry.Attempt.Lease.ClaimSequence != 0 {
		t.Fatalf("legacy claim retry after migration = %+v, err=%v", retry, err)
	}
	proof := proofOf(retry.Attempt)
	transitionAt(
		t, migrated, proof, eventLeaseReleased,
		testTime.Add(6*time.Minute), 0, "operator-a", "",
	)
	resolution, err := migrated.reconcileAttemptClaim(
		context.Background(), legacyRequest,
		attemptOptions{now: func() time.Time { return testTime.Add(6*time.Minute + time.Second) }},
	)
	if err != nil || resolution.Resolution == nil || resolution.Assignment != nil ||
		!resolution.ResolutionCreated ||
		resolution.Resolution.Disposition != AttemptClaimInactive ||
		resolution.Resolution.StreamID != "" || resolution.Resolution.ClaimSequence != 0 {
		t.Fatalf("legacy claim resolution after migration = %+v, err=%v", resolution, err)
	}
	resolutionRetry, err := migrated.reconcileAttemptClaim(
		context.Background(), legacyRequest,
		attemptOptions{now: func() time.Time { return testTime.Add(6*time.Minute + 2*time.Second) }},
	)
	if err != nil || resolutionRetry.Resolution == nil || resolutionRetry.ResolutionCreated ||
		resolutionRetry.Resolution.ResolutionID != resolution.Resolution.ResolutionID {
		t.Fatalf("legacy claim resolution retry = %+v, err=%v", resolutionRetry, err)
	}

	currentRequest := claimRequestForTest(
		t, migrated, testClaimB, "executor-a", time.Hour,
	)
	current, err := migrated.claimNextAttempt(
		context.Background(), currentRequest,
		attemptOptions{now: func() time.Time { return testTime.Add(7 * time.Minute) }},
	)
	if err != nil || !current.Created || current.Attempt.Lease == nil ||
		current.Attempt.Lease.StreamID == "" || current.Attempt.Lease.ClaimSequence != 1 {
		t.Fatalf("first sequenced claim after migration = %+v, err=%v", current, err)
	}
	if claimStreamPositionCount(t, migrated) != 1 {
		t.Fatal("first sequenced claim did not create its materialized position")
	}
	if err := migrated.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeCurrentStoreIsNoOp(t *testing.T) {
	root, _ := createClosedStore(t)
	backupDirectory := filepath.Join(t.TempDir(), "must-not-exist")
	if _, err := upgrade(
		context.Background(),
		root,
		backupDirectory,
		deterministicUpgradeOptions(1),
	); !errors.Is(err, ErrNoUpgradeRequired) {
		t.Fatalf("Upgrade() error = %v, want ErrNoUpgradeRequired", err)
	}
	if _, err := os.Lstat(backupDirectory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no-op Upgrade() created backup directory: %v", err)
	}
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatalf("Open() after no-op Upgrade error = %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeBackupFailurePreventsMigration(t *testing.T) {
	root, path := createLegacyV1Store(t)
	if _, err := upgrade(
		context.Background(),
		root,
		filepath.Join(root, "backup"),
		deterministicUpgradeOptions(1),
	); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("Upgrade() error = %v, want outside-state rejection", err)
	}
	assertDatabaseSchemaVersion(t, path, 1)
	if _, err := open(context.Background(), root, deterministicOptions()); !errors.Is(err, ErrMigrationRequired) {
		t.Fatalf("Open() error = %v, want ErrMigrationRequired", err)
	}
}

func TestUpgradePublishedBackupVerificationFailurePreventsMigration(t *testing.T) {
	root, path := createLegacyV1Store(t)
	backupDirectory := filepath.Join(t.TempDir(), "pre-upgrade")
	options := deterministicUpgradeOptions(1)
	options.fault = func(stage string) {
		if stage != "after-backup" {
			return
		}
		entries, err := os.ReadDir(backupDirectory)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if filepath.Ext(entry.Name()) != ".db" {
				continue
			}
			if err := os.WriteFile(filepath.Join(backupDirectory, entry.Name()), []byte("corrupt"), 0o600); err != nil {
				t.Fatal(err)
			}
			return
		}
		t.Fatal("published backup database not found")
	}
	artifact, err := upgrade(context.Background(), root, backupDirectory, options)
	if err == nil || !strings.Contains(err.Error(), "verify published pre-upgrade") {
		t.Fatalf("Upgrade() error = %v, want published backup verification failure", err)
	}
	if artifact.ManifestPath == "" || artifact.DatabasePath == "" {
		t.Fatalf("Upgrade() did not return the failed published artifact: %+v", artifact)
	}
	assertDatabaseSchemaVersion(t, path, 1)
}

func TestUpgradeMigrationFailureRollsBackAndRetainsBackup(t *testing.T) {
	root, path := createLegacyV1Store(t)
	mutateDatabase(t, path, `CREATE TABLE controller_inventory_state (conflict INTEGER) STRICT`)
	backupDirectory := filepath.Join(t.TempDir(), "pre-upgrade")
	artifact, err := upgrade(
		context.Background(),
		root,
		backupDirectory,
		deterministicUpgradeOptions(1),
	)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("Upgrade() error = %v, want migration failure", err)
	}
	if artifact.ManifestPath == "" || artifact.Manifest.SchemaVersion != 1 {
		t.Fatalf("failed Upgrade() did not return retained rollback artifact: %+v", artifact)
	}
	entries, err := os.ReadDir(backupDirectory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("retained pre-upgrade files = %d, want 2", len(entries))
	}
	assertDatabaseSchemaVersion(t, path, 1)
}

func TestUpgradeRejectsInvalidInputsBeforeMutation(t *testing.T) {
	root, path := createLegacyV1Store(t)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	tests := []struct {
		name    string
		ctx     context.Context
		root    string
		options upgradeOptions
		want    string
	}{
		{name: "nil context", root: root, options: deterministicUpgradeOptions(1), want: "context is required"},
		{name: "canceled context", ctx: canceled, root: root, options: deterministicUpgradeOptions(1), want: context.Canceled.Error()},
		{name: "relative root", ctx: context.Background(), root: "state", options: deterministicUpgradeOptions(1), want: "must be absolute"},
		{name: "missing clock", ctx: context.Background(), root: root, options: upgradeOptions{random: bytes.NewReader(make([]byte, 8)), controllerBuild: testControllerBuild}, want: "clock is required"},
		{name: "missing random", ctx: context.Background(), root: root, options: upgradeOptions{now: func() time.Time { return testTime }, controllerBuild: testControllerBuild}, want: "random source is required"},
		{name: "invalid build", ctx: context.Background(), root: root, options: upgradeOptions{now: func() time.Time { return testTime }, random: bytes.NewReader(make([]byte, 8)), controllerBuild: "bad"}, want: "build identity"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := test.ctx
			if test.name == "nil context" {
				ctx = nil
			}
			_, err := upgrade(ctx, test.root, filepath.Join(t.TempDir(), "backup"), test.options)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Upgrade() error = %v, want %q", err, test.want)
			}
		})
	}
	assertDatabaseSchemaVersion(t, path, 1)
}

func TestUpgradeRejectsClockBeforeExistingStateAfterBackup(t *testing.T) {
	root, path := createLegacyV1Store(t)
	options := deterministicUpgradeOptions(1)
	options.now = func() time.Time { return testTime.Add(-time.Second) }
	backupDirectory := filepath.Join(t.TempDir(), "pre-upgrade")
	if _, err := upgrade(context.Background(), root, backupDirectory, options); err == nil ||
		!strings.Contains(err.Error(), "precedes") {
		t.Fatalf("Upgrade() error = %v, want clock rejection", err)
	}
	assertDatabaseSchemaVersion(t, path, 1)
	entries, err := os.ReadDir(backupDirectory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("verified backup files = %d, want 2", len(entries))
	}
}

func TestUpgradeSurvivesProcessLossAtCommitBoundary(t *testing.T) {
	if os.Getenv("PGDRILL_CONTROLLER_UPGRADE_HELPER") == "1" {
		root := os.Getenv("PGDRILL_CONTROLLER_UPGRADE_ROOT")
		backup := os.Getenv("PGDRILL_CONTROLLER_UPGRADE_BACKUP")
		wantedStage := os.Getenv("PGDRILL_CONTROLLER_UPGRADE_STAGE")
		options := deterministicUpgradeOptions(1)
		options.fault = func(stage string) {
			if stage != wantedStage {
				return
			}
			if stage == "before-migration-commit" {
				os.Exit(79)
			}
			os.Exit(81)
		}
		_, _ = upgrade(context.Background(), root, backup, options)
		os.Exit(80)
	}

	for _, test := range []struct {
		stage      string
		exitCode   int
		wantSchema int
	}{
		{stage: "before-migration-commit", exitCode: 79, wantSchema: 1},
		{stage: "after-migration-commit", exitCode: 81, wantSchema: currentSchema},
	} {
		t.Run(test.stage, func(t *testing.T) {
			root, path := createLegacyV1Store(t)
			backupDirectory := filepath.Join(t.TempDir(), "pre-upgrade")
			command := exec.Command(os.Args[0], "-test.run=^TestUpgradeSurvivesProcessLossAtCommitBoundary$")
			command.Env = append(os.Environ(),
				"PGDRILL_CONTROLLER_UPGRADE_HELPER=1",
				"PGDRILL_CONTROLLER_UPGRADE_ROOT="+root,
				"PGDRILL_CONTROLLER_UPGRADE_BACKUP="+backupDirectory,
				"PGDRILL_CONTROLLER_UPGRADE_STAGE="+test.stage,
			)
			err := command.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != test.exitCode {
				t.Fatalf("helper error = %v, want exit %d", err, test.exitCode)
			}
			assertDatabaseSchemaVersion(t, path, test.wantSchema)

			if test.wantSchema == 1 {
				if _, err := open(context.Background(), root, deterministicOptions()); !errors.Is(err, ErrMigrationRequired) {
					t.Fatalf("Open() after pre-commit process loss error = %v, want ErrMigrationRequired", err)
				}
				options := deterministicUpgradeOptions(9)
				options.now = func() time.Time { return testTime.Add(2 * time.Hour) }
				if _, err := upgrade(
					context.Background(),
					root,
					filepath.Join(t.TempDir(), "retry-backup"),
					options,
				); err != nil {
					t.Fatalf("retry Upgrade() error = %v", err)
				}
			}
			store, err := open(context.Background(), root, deterministicOptions())
			if err != nil {
				t.Fatalf("Open() after process loss error = %v", err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type legacyAttemptStateIDs struct {
	leaseByClaim       map[string]string
	receiptByHeartbeat map[string]string
}

func rewriteSequencedAttemptStateAsLegacy(t *testing.T, path string) legacyAttemptStateIDs {
	t.Helper()
	ctx := context.Background()
	database := openRawDatabase(t, path)
	metadata, err := validateSchemaMetadata(ctx, database, currentSchema)
	if err != nil {
		t.Fatal(err)
	}

	rows, err := database.QueryContext(ctx, `
SELECT claim_id, lease_id, attempt_id, lease_generation, fencing_token,
       holder_id, issued_at, initial_expires_at,
       claim_stream_id, claim_epoch, claim_sequence
FROM controller_attempt_leases
ORDER BY fencing_token
`)
	if err != nil {
		t.Fatal(err)
	}
	var leases []attemptLeaseRecord
	for rows.Next() {
		lease, err := scanLeaseForSchema(rows, currentSchema)
		if err != nil {
			rows.Close() //nolint:errcheck
			t.Fatal(err)
		}
		if err := validateLease(metadata.databaseID, lease); err != nil {
			rows.Close() //nolint:errcheck
			t.Fatal(err)
		}
		leases = append(leases, lease)
	}
	if err := rows.Err(); err != nil {
		rows.Close() //nolint:errcheck
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}

	heartbeatRows, err := database.QueryContext(ctx, `
SELECT heartbeat_id
FROM controller_attempt_heartbeats
ORDER BY heartbeat_id
`)
	if err != nil {
		t.Fatal(err)
	}
	var heartbeatIDs []string
	for heartbeatRows.Next() {
		var heartbeatID string
		if err := heartbeatRows.Scan(&heartbeatID); err != nil {
			heartbeatRows.Close() //nolint:errcheck
			t.Fatal(err)
		}
		heartbeatIDs = append(heartbeatIDs, heartbeatID)
	}
	if err := heartbeatRows.Err(); err != nil {
		heartbeatRows.Close() //nolint:errcheck
		t.Fatal(err)
	}
	if err := heartbeatRows.Close(); err != nil {
		t.Fatal(err)
	}
	heartbeats := make(map[string]attemptHeartbeatRecord, len(heartbeatIDs))
	for _, heartbeatID := range heartbeatIDs {
		record, found, err := loadAttemptHeartbeatByID(
			ctx, database, metadata.databaseID, heartbeatID,
		)
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			t.Fatalf("heartbeat %q disappeared while preparing legacy fixture", heartbeatID)
		}
		heartbeats[heartbeatID] = record
	}

	result := legacyAttemptStateIDs{
		leaseByClaim:       make(map[string]string, len(leases)),
		receiptByHeartbeat: make(map[string]string, len(heartbeats)),
	}
	legacyLeases := make(map[string]attemptLeaseRecord, len(leases))
	for _, lease := range leases {
		legacy := lease
		legacy.StreamID = ""
		legacy.AssignmentEpoch = ""
		legacy.ClaimSequence = 0
		legacy.LeaseID, err = leaseIdentity(metadata.databaseID, legacy)
		if err != nil {
			t.Fatal(err)
		}
		legacyLeases[legacy.ClaimID] = legacy
		result.leaseByClaim[legacy.ClaimID] = legacy.LeaseID
	}
	for heartbeatID, record := range heartbeats {
		lease, found := legacyLeases[record.ClaimID]
		if !found {
			t.Fatalf("heartbeat %q references unknown claim %q", heartbeatID, record.ClaimID)
		}
		receiptID, err := attemptHeartbeatIdentity(metadata.databaseID, record, lease)
		if err != nil {
			t.Fatal(err)
		}
		result.receiptByHeartbeat[heartbeatID] = receiptID
	}

	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback() //nolint:errcheck
	for heartbeatID, receiptID := range result.receiptByHeartbeat {
		if _, err := tx.ExecContext(ctx, `
UPDATE controller_attempt_heartbeats
SET receipt_id = ?
WHERE heartbeat_id = ?
`, receiptID, heartbeatID); err != nil {
			t.Fatal(err)
		}
	}
	for claimID, leaseID := range result.leaseByClaim {
		if _, err := tx.ExecContext(ctx, `
UPDATE controller_attempt_leases
SET lease_id = ?, claim_stream_id = NULL, claim_epoch = NULL, claim_sequence = NULL
WHERE claim_id = ?
`, leaseID, claimID); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	return result
}

func createLegacyV1Store(t *testing.T) (string, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, databaseFileName)
	database := openRawDatabase(t, path)
	if err := initializeSchemaThrough(
		context.Background(),
		database,
		deterministicOptions(),
		1,
	); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	return root, path
}

func deterministicUpgradeOptions(seed byte) upgradeOptions {
	return upgradeOptions{
		now: func() time.Time { return testTime.Add(time.Hour) },
		random: bytes.NewReader([]byte{
			seed, seed + 1, seed + 2, seed + 3,
			seed + 4, seed + 5, seed + 6, seed + 7,
		}),
		controllerBuild: testControllerBuild,
	}
}

func assertDatabaseSchemaVersion(t *testing.T, path string, want int) {
	t.Helper()
	database := openRawDatabase(t, path)
	var got int
	if err := database.QueryRow(`PRAGMA user_version`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("schema version = %d, want %d", got, want)
	}
}
