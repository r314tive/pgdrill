package controllerstore

import (
	"bytes"
	"testing"
	"time"
)

func FuzzClaimRetirementPlanRoundTrip(f *testing.F) {
	plan, _, _ := claimRetirementFuzzFixtures(f)
	payload, err := plan.CanonicalJSON()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(payload)
	f.Add([]byte(`{}`))
	f.Add(append(append([]byte(nil), payload...), '\n'))
	f.Fuzz(func(t *testing.T, input []byte) {
		parsed, err := ParseClaimRetirementPlan(input)
		if err != nil {
			return
		}
		canonical, err := parsed.CanonicalJSON()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(input, canonical) {
			t.Fatal("accepted claim retirement plan was not canonical")
		}
		reparsed, err := ParseClaimRetirementPlan(canonical)
		if err != nil || reparsed != parsed {
			t.Fatalf("reparse = %+v, err=%v", reparsed, err)
		}
	})
}

func FuzzClaimRetirementCheckpointRoundTrip(f *testing.F) {
	_, checkpoint, _ := claimRetirementFuzzFixtures(f)
	payload, err := checkpoint.CanonicalJSON()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(payload)
	f.Add([]byte(`{}`))
	f.Add(append(append([]byte(nil), payload...), '\n'))
	f.Fuzz(func(t *testing.T, input []byte) {
		parsed, err := ParseClaimRetirementCheckpoint(input)
		if err != nil {
			return
		}
		canonical, err := parsed.CanonicalJSON()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(input, canonical) {
			t.Fatal("accepted claim retirement checkpoint was not canonical")
		}
		reparsed, err := ParseClaimRetirementCheckpoint(canonical)
		if err != nil || reparsed != parsed {
			t.Fatalf("reparse = %+v, err=%v", reparsed, err)
		}
	})
}

func FuzzRetiredClaimReceiptRoundTrip(f *testing.F) {
	_, _, receipt := claimRetirementFuzzFixtures(f)
	payload, err := receipt.CanonicalJSON()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(payload)
	f.Add([]byte(`{}`))
	f.Add(append(append([]byte(nil), payload...), '\n'))
	f.Fuzz(func(t *testing.T, input []byte) {
		parsed, err := ParseRetiredClaimReceipt(input)
		if err != nil {
			return
		}
		canonical, err := parsed.CanonicalJSON()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(input, canonical) {
			t.Fatal("accepted retired claim receipt was not canonical")
		}
		reparsed, err := ParseRetiredClaimReceipt(canonical)
		if err != nil || reparsed != parsed {
			t.Fatalf("reparse = %+v, err=%v", reparsed, err)
		}
	})
}

func claimRetirementFuzzFixtures(
	t testing.TB,
) (ClaimRetirementPlan, ClaimRetirementCheckpoint, RetiredClaimReceipt) {
	t.Helper()
	plan := ClaimRetirementPlan{
		SchemaVersion:                  claimRetirementPlanSchema,
		DatabaseID:                     "000102030405060708090a0b0c0d0e0f",
		ControllerEpoch:                "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		StreamID:                       "101112131415161718191a1b1c1d1e1f",
		ExecutorID:                     "executor-1",
		AssignmentEpoch:                "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789",
		BaselineSequence:               1,
		ClaimStreamLastSequence:        2,
		PreviousRetiredThroughSequence: 0,
		ThroughSequence:                1,
		AcknowledgedThroughSequence:    2,
		BoundaryAcknowledgementID:      "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ClaimCount:                     1,
	}
	var err error
	plan.PlanDigest, err = claimRetirementPlanDigest(plan)
	if err != nil {
		t.Fatal(err)
	}
	retiredAt := time.Date(2026, 9, 8, 12, 0, 0, 1, time.UTC)
	checkpoint := ClaimRetirementCheckpoint{
		Sequence: 1, Plan: plan, ActorID: "operator-1",
		Reason: "verified fuzz fixture", RetiredAt: retiredAt,
	}
	checkpoint.CheckpointID, err = claimRetirementCheckpointIdentity(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	receipt := RetiredClaimReceipt{
		DatabaseID: plan.DatabaseID, ClaimEpoch: plan.AssignmentEpoch,
		ControllerEpoch: plan.ControllerEpoch, StreamID: plan.StreamID,
		ClaimSequence: 1, ClaimID: "claim-aaaaaaaaaaaaaaaaaaaaaaaa",
		HolderID: "executor-1", LeaseDuration: 5 * time.Minute,
		RetiredThroughSequence: 1, RetirementCheckpointID: checkpoint.CheckpointID,
		RetiredAt: retiredAt,
	}
	receipt.ReceiptID, err = retiredClaimReceiptIdentity(receipt)
	if err != nil {
		t.Fatal(err)
	}
	return plan, checkpoint, receipt
}
