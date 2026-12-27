package controllerstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRetiredClaimAcknowledgementClosesDeliveryWithoutAcceptingOutcome(t *testing.T) {
	store, accepted, checkpoint := retiredAcknowledgementFixture(t)
	before, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}
	result, err := store.AcknowledgeClaimOutcome(context.Background(), accepted.Acknowledgement)
	if err != nil || result.Retired == nil || result.Validate() != nil || result.Created ||
		result.Receipt != (ClaimOutcomeAcknowledgementReceipt{}) {
		t.Fatalf("retired acknowledgement = %+v, err=%v", result, err)
	}
	receipt := *result.Retired
	if receipt.Acknowledgement != accepted.Acknowledgement ||
		receipt.RetirementCheckpointID != checkpoint.CheckpointID ||
		receipt.RetiredThroughSequence != 11 || receipt.RetiredAt != checkpoint.RetiredAt {
		t.Fatalf("retired receipt = %+v", receipt)
	}
	retry, err := store.AcknowledgeClaimOutcome(context.Background(), accepted.Acknowledgement)
	if err != nil || retry.Retired == nil || *retry.Retired != receipt {
		t.Fatalf("retry = %+v, err=%v", retry, err)
	}
	after, err := os.ReadFile(store.path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("retirement response mutated database: %v", err)
	}

	// A retired response rejects the submitted position; it must not certify
	// an outcome that is no longer consulted, even when details still exist.
	changed := accepted.Acknowledgement
	changed.ClaimID = "claim-cccccccccccccccccccccccc"
	changed.OutcomeDigest = "sha256:" + strings.Repeat("e", 64)
	changed.AcknowledgementID, err = claimOutcomeAcknowledgementIdentity(changed)
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.AcknowledgeClaimOutcome(context.Background(), changed)
	if err != nil || other.Retired == nil || other.Retired.Acknowledgement != changed ||
		other.Retired.ReceiptID == receipt.ReceiptID || other.Created || other.Receipt.ReceiptID != "" {
		t.Fatalf("changed retired request = %+v, err=%v", other, err)
	}
	changed.HolderID = "executor-b"
	changed.AcknowledgementID, _ = claimOutcomeAcknowledgementIdentity(changed)
	if _, err := store.AcknowledgeClaimOutcome(context.Background(), changed); !errors.Is(err, ErrClaimStreamConflict) {
		t.Fatalf("wrong owner error = %v", err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}

	// This deliberately incomplete fixture proves lookup independence, not
	// eligibility for compaction. Current-schema Verify must still reject it.
	err = store.withDatabase(func(db *sql.DB) error {
		_, err := db.Exec(`DELETE FROM controller_claim_outcome_acknowledgements WHERE acknowledgement_id = ?`, accepted.Acknowledgement.AcknowledgementID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err = store.AcknowledgeClaimOutcome(context.Background(), accepted.Acknowledgement)
	if err != nil || result.Retired == nil || *result.Retired != receipt {
		t.Fatalf("response without detailed acceptance = %+v, err=%v", result, err)
	}
	if err := store.Verify(context.Background()); err == nil {
		t.Fatal("Verify accepted missing detailed acknowledgement")
	}
}

func TestRetiredClaimAcknowledgementCanonicalContract(t *testing.T) {
	store, accepted, _ := retiredAcknowledgementFixture(t)
	result, err := store.AcknowledgeClaimOutcome(context.Background(), accepted.Acknowledgement)
	if err != nil {
		t.Fatal(err)
	}
	receipt := *result.Retired
	payload, err := receipt.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseRetiredClaimAcknowledgementReceipt(payload)
	if err != nil || parsed != receipt {
		t.Fatalf("round trip = %+v, err=%v", parsed, err)
	}
	positive, _ := accepted.CanonicalJSON()
	for _, bad := range [][]byte{
		nil, positive, append(bytes.Clone(payload), '\n'),
		bytes.Replace(payload, []byte(`"schema_version":`), []byte(`"unexpected":true,"schema_version":`), 1),
		bytes.Replace(payload, []byte(`"receipt_id":`), []byte(`"receipt_id":"duplicate","receipt_id":`), 1),
		bytes.Replace(payload, []byte(retiredClaimAcknowledgementSchema), []byte("unknown/v1"), 1),
		bytes.Repeat([]byte("x"), maxClaimOutcomeAcknowledgementBytes+1),
	} {
		if _, err := ParseRetiredClaimAcknowledgementReceipt(bad); err == nil {
			t.Fatal("accepted noncanonical receipt")
		}
	}
	for name, mutate := range map[string]func(*RetiredClaimAcknowledgementReceipt){
		"epoch":        func(r *RetiredClaimAcknowledgementReceipt) { r.ControllerEpoch = strings.Repeat("e", 64) },
		"prefix":       func(r *RetiredClaimAcknowledgementReceipt) { r.RetiredThroughSequence++ },
		"checkpoint":   func(r *RetiredClaimAcknowledgementReceipt) { r.RetirementCheckpointID = strings.Repeat("e", 64) },
		"time":         func(r *RetiredClaimAcknowledgementReceipt) { r.RetiredAt = r.RetiredAt.Add(time.Second) },
		"uncovered":    func(r *RetiredClaimAcknowledgementReceipt) { r.RetiredThroughSequence = 1 },
		"missing time": func(r *RetiredClaimAcknowledgementReceipt) { r.RetiredAt = time.Time{} },
	} {
		t.Run(name, func(t *testing.T) {
			bad := receipt
			mutate(&bad)
			if bad.Validate() == nil {
				t.Fatal("accepted changed receipt")
			}
		})
	}
	for _, bad := range []ClaimOutcomeAcknowledgementResult{
		{}, {Retired: &receipt, Created: true}, {Receipt: accepted, Retired: &receipt},
	} {
		if bad.Validate() == nil {
			t.Fatal("accepted mixed or missing outcome")
		}
	}
	if (ClaimOutcomeAcknowledgementResult{Receipt: accepted}).Validate() != nil {
		t.Fatal("rejected acceptance")
	}

	var document map[string]any
	if err := json.Unmarshal(payload, &document); err != nil {
		t.Fatal(err)
	}
	if _, exists := document["acknowledged_at"]; exists {
		t.Fatal("retirement claims acceptance")
	}
}

func TestRetiredClaimAcknowledgementRebindsOnlyCurrentEpochAfterRestore(t *testing.T) {
	store, accepted, checkpoint := retiredAcknowledgementFixture(t)
	before, err := store.AcknowledgeClaimOutcome(context.Background(), accepted.Acknowledgement)
	if err != nil {
		t.Fatal(err)
	}
	root := store.root
	parent := t.TempDir()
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
	t.Cleanup(func() { _ = store.Close() })
	epoch, err := store.CurrentAssignmentEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	after, err := store.AcknowledgeClaimOutcome(context.Background(), accepted.Acknowledgement)
	if err != nil || after.Retired == nil || after.Retired.Acknowledgement != accepted.Acknowledgement ||
		after.Retired.RetirementCheckpointID != checkpoint.CheckpointID ||
		after.Retired.ControllerEpoch != epoch.EpochID || after.Retired.ControllerEpoch == before.Retired.ControllerEpoch ||
		after.Retired.ReceiptID == before.Retired.ReceiptID {
		t.Fatalf("restored receipt = %+v, err=%v", after, err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func retiredAcknowledgementFixture(t *testing.T) (*Store, ClaimOutcomeAcknowledgementReceipt, ClaimRetirementCheckpoint) {
	t.Helper()
	store, _ := newAttemptStore(t, "a")
	identity := claimStreamIdentityForTest(t, store, strings.Repeat("a", databaseIdentityLen*2), "executor-a")
	enrollClaimStreamForPositionTest(t, store, identity)
	first := resolveUnassignedClaimForRetirementTest(t, store,
		claimRequestAtPosition(identity, testClaimA, 10, time.Minute), testTime.Add(4*time.Minute))
	second := resolveUnassignedClaimForRetirementTest(t, store,
		claimRequestAtPosition(identity, testClaimB, 11, time.Minute), testTime.Add(5*time.Minute))
	accepted := acknowledgeResolutionForRetirementTest(t, store, first, testTime.Add(6*time.Minute))
	acknowledgeResolutionForRetirementTest(t, store, second, testTime.Add(7*time.Minute))
	request := ClaimRetirementRequest{StreamID: identity.StreamID, AssignmentEpoch: identity.AssignmentEpoch, ThroughSequence: 11}
	plan, err := store.PlanClaimRetirement(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	retired, err := store.applyClaimRetirement(context.Background(), "operator-a", "retire acknowledged prefix", request, plan.PlanDigest,
		claimRetirementOptions{now: func() time.Time { return testTime.Add(8 * time.Minute) }})
	if err != nil {
		t.Fatal(err)
	}
	return store, accepted, retired.Checkpoint
}
