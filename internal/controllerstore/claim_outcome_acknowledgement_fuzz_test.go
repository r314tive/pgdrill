package controllerstore

import (
	"bytes"
	"testing"
	"time"
)

func FuzzClaimOutcomeAcknowledgementRoundTrip(f *testing.F) {
	request := claimOutcomeAcknowledgementFuzzFixture(f)
	payload, err := request.CanonicalJSON()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(payload)
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"schema_version":"unknown"}`))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, input []byte) {
		parsed, err := ParseClaimOutcomeAcknowledgement(input)
		if err != nil {
			return
		}
		canonical, err := parsed.CanonicalJSON()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(input, canonical) {
			t.Fatal("accepted acknowledgement was not canonical")
		}
		reparsed, err := ParseClaimOutcomeAcknowledgement(canonical)
		if err != nil || reparsed != parsed {
			t.Fatalf("reparse = %+v, err=%v", reparsed, err)
		}
	})
}

func FuzzClaimOutcomeAcknowledgementReceiptRoundTrip(f *testing.F) {
	request := claimOutcomeAcknowledgementFuzzFixture(f)
	receipt := ClaimOutcomeAcknowledgementReceipt{
		Acknowledgement: request,
		AcknowledgedAt:  time.Date(2026, 9, 7, 18, 0, 0, 1, time.UTC),
	}
	var err error
	receipt.ReceiptID, err = claimOutcomeReceiptIdentity(receipt)
	if err != nil {
		f.Fatal(err)
	}
	payload, err := receipt.CanonicalJSON()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(payload)
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"schema_version":"unknown"}`))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, input []byte) {
		parsed, err := ParseClaimOutcomeAcknowledgementReceipt(input)
		if err != nil {
			return
		}
		canonical, err := parsed.CanonicalJSON()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(input, canonical) {
			t.Fatal("accepted acknowledgement receipt was not canonical")
		}
		reparsed, err := ParseClaimOutcomeAcknowledgementReceipt(canonical)
		if err != nil || reparsed != parsed {
			t.Fatalf("reparse = %+v, err=%v", reparsed, err)
		}
	})
}

func claimOutcomeAcknowledgementFuzzFixture(t testing.TB) ClaimOutcomeAcknowledgement {
	t.Helper()
	request, err := NewClaimOutcomeAcknowledgement(
		"000102030405060708090a0b0c0d0e0f",
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"101112131415161718191a1b1c1d1e1f",
		1,
		"claim-aaaaaaaaaaaaaaaaaaaaaaaa",
		"executor-1",
		ClaimOutcomeResolution,
		"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func FuzzRetiredClaimAcknowledgementReceiptRoundTrip(f *testing.F) {
	request := claimOutcomeAcknowledgementFuzzFixture(f)
	receipt := RetiredClaimAcknowledgementReceipt{
		Acknowledgement: request, ControllerEpoch: request.AssignmentEpoch,
		RetiredThroughSequence: 1,
		RetirementCheckpointID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		RetiredAt:              time.Date(2026, 9, 8, 0, 0, 0, 1, time.UTC),
	}
	var err error
	receipt.ReceiptID, err = retiredClaimAcknowledgementIdentity(receipt)
	if err != nil {
		f.Fatal(err)
	}
	payload, err := receipt.CanonicalJSON()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(payload)
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"schema_version":"unknown"}`))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, input []byte) {
		parsed, err := ParseRetiredClaimAcknowledgementReceipt(input)
		if err != nil {
			return
		}
		canonical, err := parsed.CanonicalJSON()
		if err != nil || !bytes.Equal(input, canonical) {
			t.Fatalf("accepted noncanonical receipt: %v", err)
		}
		reparsed, err := ParseRetiredClaimAcknowledgementReceipt(canonical)
		if err != nil || reparsed != parsed {
			t.Fatalf("reparse=%+v, err=%v", reparsed, err)
		}
	})
}
