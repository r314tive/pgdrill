package controllerstore

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUnavailableAcknowledgementRequiresRestoredMissingOutcome(t *testing.T) {
	for _, kind := range []ClaimOutcomeKind{ClaimOutcomeResolution, ClaimOutcomeAssignment} {
		for _, stage := range []string{"before-enrollment", "before-claim", "before-acknowledgement", "after-acknowledgement"} {
			t.Run(string(kind)+"/"+stage, func(t *testing.T) {
				store, request := unavailableAcknowledgementStore(t, stage, kind)
				before, err := os.ReadFile(store.path)
				if err != nil {
					t.Fatal(err)
				}
				result, err := store.AcknowledgeClaimOutcome(context.Background(), request)
				if err != nil || result.Validate() != nil {
					t.Fatalf("response=%+v, err=%v", result, err)
				}
				missing := stage == "before-enrollment" || stage == "before-claim"
				if !missing {
					if result.Unavailable != nil || result.Retired != nil || result.Receipt.Acknowledgement != request || result.Created != (stage == "before-acknowledgement") {
						t.Fatalf("retained outcome response=%+v", result)
					}
					return
				}
				if result.Unavailable == nil || result.Retired != nil || result.Created || result.Receipt != (ClaimOutcomeAcknowledgementReceipt{}) || result.Unavailable.Acknowledgement != request {
					t.Fatalf("unavailable response=%+v", result)
				}
				epoch, err := store.CurrentAssignmentEpoch(context.Background())
				if err != nil || result.Unavailable.ControllerEpoch != epoch || epoch.GateGeneration == 0 {
					t.Fatalf("restored epoch=%+v, err=%v", epoch, err)
				}
				retry, err := store.AcknowledgeClaimOutcome(context.Background(), request)
				if err != nil || retry.Unavailable == nil || *retry.Unavailable != *result.Unavailable {
					t.Fatalf("retry=%+v, err=%v", retry, err)
				}
				after, err := os.ReadFile(store.path)
				if err != nil || !bytes.Equal(before, after) {
					t.Fatalf("negative response mutated controller: %v", err)
				}
				if err := store.Verify(context.Background()); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestUnavailableAcknowledgementDoesNotHideConflictsOrCorruption(t *testing.T) {
	for _, variant := range []string{"current epoch", "wrong owner", "claim collision", "unrelated corruption"} {
		t.Run(variant, func(t *testing.T) {
			store, request := unavailableAcknowledgementStore(t, "before-claim", ClaimOutcomeAssignment)
			switch variant {
			case "current epoch":
				epoch, err := store.CurrentAssignmentEpoch(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				request.AssignmentEpoch = epoch.EpochID
			case "wrong owner":
				request.HolderID = "executor-b"
			case "claim collision":
				if _, err := store.ReconcileAttemptClaim(context.Background(), ClaimRequest{ClaimID: request.ClaimID, StreamID: request.StreamID, Sequence: request.ClaimSequence, AssignmentEpoch: request.AssignmentEpoch, HolderID: request.HolderID, LeaseDuration: time.Minute}); err != nil {
					t.Fatal(err)
				}
			case "unrelated corruption":
				if _, err := store.database.Exec(`DELETE FROM controller_claim_retirement_state`); err != nil {
					t.Fatal(err)
				}
			}
			var err error
			request.AcknowledgementID, err = claimOutcomeAcknowledgementIdentity(request)
			if err != nil {
				t.Fatal(err)
			}
			result, err := store.AcknowledgeClaimOutcome(context.Background(), request)
			if err == nil || result.Unavailable != nil || result.Created {
				t.Fatalf("accepted %s: %+v, err=%v", variant, result, err)
			}
		})
	}
	store, _ := newAttemptStore(t, "a")
	request := claimOutcomeAcknowledgementFuzzFixture(t)
	metadata, err := validateSchemaMetadata(context.Background(), store.database, currentSchema)
	if err != nil {
		t.Fatal(err)
	}
	request.DatabaseID = metadata.databaseID
	request.AcknowledgementID, _ = claimOutcomeAcknowledgementIdentity(request)
	if result, err := store.AcknowledgeClaimOutcome(context.Background(), request); !errors.Is(err, ErrClaimOutcomeNotFound) || result.Unavailable != nil {
		t.Fatalf("genesis response=%+v, err=%v", result, err)
	}
}

func TestUnavailableAcknowledgementCanonicalAndExclusive(t *testing.T) {
	receipt := unavailableAcknowledgementFuzzFixture(t)
	payload, err := receipt.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseUnavailableClaimAcknowledgementReceipt(payload)
	if err != nil || parsed != receipt {
		t.Fatalf("round trip=%+v, err=%v", parsed, err)
	}
	for _, bad := range [][]byte{nil, []byte(`{}`), append(bytes.Clone(payload), '\n'),
		bytes.Replace(payload, []byte(`"receipt_id":`), []byte(`"receipt_id":"duplicate","receipt_id":`), 1),
		bytes.Replace(payload, []byte(assignmentEpochSchema), []byte("unknown/v1"), 1),
		bytes.Replace(payload, []byte(`"controller_epoch":`), []byte(`"extra":true,"controller_epoch":`), 1),
		bytes.Repeat([]byte("x"), maxClaimOutcomeAcknowledgementBytes+1),
	} {
		if _, err := ParseUnavailableClaimAcknowledgementReceipt(bad); err == nil {
			t.Fatal("accepted malformed receipt")
		}
	}
	for name, mutate := range map[string]func(*UnavailableClaimAcknowledgementReceipt){
		"genesis": func(r *UnavailableClaimAcknowledgementReceipt) {
			r.ControllerEpoch.GateGeneration = 0
			r.ControllerEpoch.RestoreID = ""
			r.ControllerEpoch.SourceSHA256 = ""
		},
		"same epoch": func(r *UnavailableClaimAcknowledgementReceipt) {
			r.Acknowledgement.AssignmentEpoch = r.ControllerEpoch.EpochID
		},
		"database": func(r *UnavailableClaimAcknowledgementReceipt) {
			r.Acknowledgement.DatabaseID = strings.Repeat("b", 32)
		},
		"restore": func(r *UnavailableClaimAcknowledgementReceipt) { r.ControllerEpoch.RestoreID = "" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := receipt
			mutate(&bad)
			bad.ControllerEpoch.EpochID, _ = assignmentEpochIdentity(bad.ControllerEpoch)
			bad.Acknowledgement.AcknowledgementID, _ = claimOutcomeAcknowledgementIdentity(bad.Acknowledgement)
			bad.ReceiptID, _ = unavailableClaimAcknowledgementIdentity(bad)
			if bad.Validate() == nil {
				t.Fatal("accepted invalid restore semantics")
			}
		})
	}
	for _, bad := range []ClaimOutcomeAcknowledgementResult{
		{Unavailable: &receipt, Created: true},
		{Unavailable: &receipt, Retired: &RetiredClaimAcknowledgementReceipt{}},
		{Unavailable: &receipt, Receipt: ClaimOutcomeAcknowledgementReceipt{ReceiptID: strings.Repeat("a", 64)}},
	} {
		if bad.Validate() == nil {
			t.Fatal("accepted mixed unavailable response")
		}
	}
}

func unavailableAcknowledgementStore(t *testing.T, stage string, kind ClaimOutcomeKind) (*Store, ClaimOutcomeAcknowledgement) {
	t.Helper()
	store, run := newAttemptStore(t, "a")
	if kind == ClaimOutcomeAssignment {
		createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	}
	parent := t.TempDir()
	var source BackupArtifact
	snapshot := func(at string) {
		if stage != at {
			return
		}
		var err error
		source, err = store.backup(context.Background(), filepath.Join(parent, "source"), deterministicBackupOptions())
		if err != nil {
			t.Fatal(err)
		}
	}
	snapshot("before-enrollment")
	identity := claimStreamIdentityForTest(t, store, strings.Repeat("b", 32), "executor-a")
	enrollClaimStreamForPositionTest(t, store, identity)
	snapshot("before-claim")
	claim := claimRequestAtPosition(identity, testClaimA, 7, time.Minute)
	var request ClaimOutcomeAcknowledgement
	if kind == ClaimOutcomeAssignment {
		result, err := store.claimNextAttempt(context.Background(), claim, attemptOptions{now: func() time.Time { return testTime.Add(4 * time.Minute) }})
		if err != nil {
			t.Fatal(err)
		}
		request = acknowledgementForLease(t, store, result.Attempt.Lease)
	} else {
		resolution := resolveUnassignedClaimForRetirementTest(t, store, claim, testTime.Add(4*time.Minute))
		request = acknowledgementForResolution(t, resolution)
	}
	snapshot("before-acknowledgement")
	if _, err := store.acknowledgeClaimOutcome(context.Background(), request, attemptOptions{now: func() time.Time { return testTime.Add(5 * time.Minute) }}); err != nil {
		t.Fatal(err)
	}
	snapshot("after-acknowledgement")
	root := store.root
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := restore(context.Background(), root, source.ManifestPath, filepath.Join(parent, "rollback"), deterministicRestoreOptions()); err != nil {
		t.Fatal(err)
	}
	var err error
	store, err = open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, request
}

func unavailableAcknowledgementFuzzFixture(t testing.TB) UnavailableClaimAcknowledgementReceipt {
	t.Helper()
	request := claimOutcomeAcknowledgementFuzzFixture(t)
	epoch := AssignmentEpoch{DatabaseID: request.DatabaseID, GateGeneration: 1, RestoreID: "0123456789abcdef", SourceSHA256: "sha256:" + strings.Repeat("a", 64), ActivatedAt: time.Date(2026, 9, 8, 0, 0, 0, 0, time.UTC)}
	var err error
	epoch.EpochID, err = assignmentEpochIdentity(epoch)
	if err != nil {
		t.Fatal(err)
	}
	receipt := UnavailableClaimAcknowledgementReceipt{Acknowledgement: request, ControllerEpoch: epoch}
	receipt.ReceiptID, err = unavailableClaimAcknowledgementIdentity(receipt)
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

func FuzzUnavailableClaimAcknowledgementReceiptRoundTrip(f *testing.F) {
	receipt := unavailableAcknowledgementFuzzFixture(f)
	payload, err := receipt.CanonicalJSON()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(payload)
	f.Add([]byte(`{}`))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, input []byte) {
		parsed, err := ParseUnavailableClaimAcknowledgementReceipt(input)
		if err != nil {
			return
		}
		canonical, err := parsed.CanonicalJSON()
		if err != nil || !bytes.Equal(input, canonical) {
			t.Fatalf("accepted noncanonical receipt: %v", err)
		}
		reparsed, err := ParseUnavailableClaimAcknowledgementReceipt(canonical)
		if err != nil || reparsed != parsed {
			t.Fatalf("reparse=%+v, err=%v", reparsed, err)
		}
	})
}
