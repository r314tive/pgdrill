package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/jsonutil"
)

func FuzzAssignmentClaimRow(f *testing.F) {
	controller, identity := newClaimResolutionController(f)
	validPrepared := "2026-09-04T12:00:00Z"
	validDigest := "sha256:" + string(bytes.Repeat([]byte{'a'}, 64))
	validClaim := AssignmentClaim{
		ClaimID:         "claim-000102030405060708090a0b",
		HolderID:        "executor-1",
		ControllerID:    identity.DatabaseID,
		AssignmentEpoch: identity.EpochID,
		StreamID:        "00112233445566778899aabbccddeeff",
		Sequence:        1,
		LeaseDuration:   5 * time.Minute,
		PreparedAt:      time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC),
	}
	validResolution := controllerClaimResolutionFixture(f, controller, validClaim)
	validResolutionPayload, err := validResolution.CanonicalJSON()
	if err != nil {
		f.Fatal(err)
	}
	validResolutionDigest := sha256.Sum256(validResolutionPayload)
	_, validRetirement := controllerClaimRetirementFixture(f, controller, validClaim)
	validRetirementPayload, err := validRetirement.CanonicalJSON()
	if err != nil {
		f.Fatal(err)
	}
	validRetirementDigest := sha256.Sum256(validRetirementPayload)
	f.Add(
		"claim-000102030405060708090a0b",
		"executor-1",
		int64(5*time.Minute),
		validPrepared,
		3,
		identity.DatabaseID,
		true,
		identity.EpochID,
		true,
		validClaim.StreamID,
		true,
		validClaim.Sequence,
		true,
		"",
		false,
		"",
		false,
		[]byte(nil),
		"",
		false,
		"",
		false,
		false,
	)
	f.Add(
		validClaim.ClaimID,
		validClaim.HolderID,
		int64(validClaim.LeaseDuration),
		validPrepared,
		3,
		identity.DatabaseID,
		true,
		identity.EpochID,
		true,
		validClaim.StreamID,
		true,
		validClaim.Sequence,
		true,
		assignmentClaimResolutionController,
		true,
		"",
		false,
		validResolutionPayload,
		hex.EncodeToString(validResolutionDigest[:]),
		true,
		validResolution.ResolvedAt.Format(time.RFC3339Nano),
		true,
		false,
	)
	f.Add(
		validClaim.ClaimID,
		validClaim.HolderID,
		int64(validClaim.LeaseDuration),
		validPrepared,
		3,
		identity.DatabaseID,
		true,
		identity.EpochID,
		true,
		validClaim.StreamID,
		true,
		validClaim.Sequence,
		true,
		assignmentClaimResolutionRetirement,
		true,
		"",
		false,
		validRetirementPayload,
		hex.EncodeToString(validRetirementDigest[:]),
		true,
		validRetirement.RetiredAt.Format(time.RFC3339Nano),
		true,
		false,
	)
	f.Add(
		"claim-000102030405060708090a0b",
		"executor-1",
		int64(5*time.Minute),
		validPrepared,
		3,
		identity.DatabaseID,
		true,
		identity.EpochID,
		true,
		validClaim.StreamID,
		true,
		validClaim.Sequence,
		true,
		assignmentClaimResolutionAssignment,
		true,
		validDigest,
		true,
		[]byte(nil),
		"",
		false,
		validPrepared,
		true,
		false,
	)
	f.Add("", "", int64(0), "", 0, "", false, "", false, "", false, int64(0), false, "", false, "", true, []byte(nil), "", false, "", false, false)
	f.Add("", "", int64(0), "", 0, "", false, "", false, "", false, int64(0), false, "", false, "", false, []byte(nil), "", false, "", false, true)

	f.Fuzz(func(
		t *testing.T,
		claimID string,
		holderID string,
		leaseDuration int64,
		preparedAt string,
		claimProtocol int,
		controllerID string,
		controllerIDValid bool,
		assignmentEpoch string,
		assignmentEpochValid bool,
		streamID string,
		streamIDValid bool,
		claimSequence int64,
		claimSequenceValid bool,
		resolutionKind string,
		resolutionKindValid bool,
		assignmentDigest string,
		assignmentDigestValid bool,
		resolutionPayload []byte,
		resolutionSHA256 string,
		resolutionSHA256Valid bool,
		resolvedAt string,
		resolvedAtValid bool,
		noRows bool,
	) {
		row := fuzzAssignmentClaimScanner{
			claimID: claimID, holderID: holderID,
			leaseDuration: leaseDuration, preparedAt: preparedAt,
			claimProtocol: claimProtocol,
			controllerID: sql.NullString{
				String: controllerID,
				Valid:  controllerIDValid,
			},
			assignmentEpoch: sql.NullString{
				String: assignmentEpoch,
				Valid:  assignmentEpochValid,
			},
			streamID: sql.NullString{
				String: streamID,
				Valid:  streamIDValid,
			},
			claimSequence: sql.NullInt64{
				Int64: claimSequence,
				Valid: claimSequenceValid,
			},
			resolutionKind: sql.NullString{
				String: resolutionKind,
				Valid:  resolutionKindValid,
			},
			assignmentDigest: sql.NullString{
				String: assignmentDigest,
				Valid:  assignmentDigestValid,
			},
			resolutionPayload: resolutionPayload,
			resolutionSHA256: sql.NullString{
				String: resolutionSHA256,
				Valid:  resolutionSHA256Valid,
			},
			resolvedAt: sql.NullString{String: resolvedAt, Valid: resolvedAtValid},
			noRows:     noRows,
		}
		parsed, found, err := scanAssignmentClaim(row)
		if noRows {
			if err != nil || found || !reflect.DeepEqual(parsed, assignmentClaimRow{}) {
				t.Fatalf("no-row scan = %+v, found=%v, err=%v", parsed, found, err)
			}
			return
		}
		if err != nil {
			return
		}
		if !found {
			t.Fatal("valid assignment claim row was not found")
		}
		var validationErr error
		if parsed.protocol != 3 {
			validationErr = validateLegacyAssignmentClaim(parsed.AssignmentClaim)
		} else {
			validationErr = parsed.AssignmentClaim.Validate()
		}
		if validationErr != nil {
			t.Fatalf("accepted assignment claim failed validation: %v", validationErr)
		}
		if parsed.resolutionKind == "" && !parsed.resolvedAt.IsZero() {
			t.Fatal("accepted pending assignment claim has a resolution time")
		}
		reparsed, found, err := scanAssignmentClaim(row)
		if err != nil || !found || !reflect.DeepEqual(reparsed, parsed) {
			t.Fatalf("assignment claim row round trip changed: %+v, found=%v, err=%v", reparsed, found, err)
		}
	})
}

type fuzzAssignmentClaimScanner struct {
	claimID           string
	holderID          string
	leaseDuration     int64
	preparedAt        string
	claimProtocol     int
	controllerID      sql.NullString
	assignmentEpoch   sql.NullString
	streamID          sql.NullString
	claimSequence     sql.NullInt64
	resolutionKind    sql.NullString
	assignmentDigest  sql.NullString
	resolutionPayload []byte
	resolutionSHA256  sql.NullString
	resolvedAt        sql.NullString
	noRows            bool
}

func (row fuzzAssignmentClaimScanner) Scan(destinations ...any) error {
	if row.noRows {
		return sql.ErrNoRows
	}
	*destinations[0].(*string) = row.claimID
	*destinations[1].(*string) = row.holderID
	*destinations[2].(*int64) = row.leaseDuration
	*destinations[3].(*string) = row.preparedAt
	*destinations[4].(*int) = row.claimProtocol
	*destinations[5].(*sql.NullString) = row.controllerID
	*destinations[6].(*sql.NullString) = row.assignmentEpoch
	*destinations[7].(*sql.NullString) = row.streamID
	*destinations[8].(*sql.NullInt64) = row.claimSequence
	*destinations[9].(*sql.NullString) = row.resolutionKind
	*destinations[10].(*sql.NullString) = row.assignmentDigest
	*destinations[11].(*[]byte) = bytes.Clone(row.resolutionPayload)
	*destinations[12].(*sql.NullString) = row.resolutionSHA256
	*destinations[13].(*sql.NullString) = row.resolvedAt
	return nil
}

func FuzzAssignmentSnapshotRoundTrip(f *testing.F) {
	_, _, snapshot := controllerAssignmentFixture(f)
	f.Add(snapshot.CanonicalJSON())
	f.Add([]byte(`{"schema_version":"unknown"}`))
	f.Fuzz(func(t *testing.T, payload []byte) {
		parsed, err := attemptdispatch.ParseAssignmentSnapshot(payload)
		if err != nil {
			return
		}
		if err := parsed.Validate(); err != nil {
			t.Fatalf("parsed snapshot failed validation: %v", err)
		}
		reparsed, err := attemptdispatch.ParseAssignmentSnapshot(parsed.CanonicalJSON())
		if err != nil {
			t.Fatalf("canonical snapshot failed reparse: %v", err)
		}
		if reparsed.Digest() != parsed.Digest() ||
			!bytes.Equal(reparsed.CanonicalJSON(), parsed.CanonicalJSON()) {
			t.Fatal("assignment snapshot round trip changed canonical identity")
		}
	})
}

func FuzzHeartbeatReceiptRoundTrip(f *testing.F) {
	_, intake, snapshot := controllerAssignmentFixture(f)
	journal := openFixtureJournalForFuzz(f, snapshot)
	defer journal.Close() //nolint:errcheck
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		f.Fatal(err)
	}
	prepared, err := journal.PrepareHeartbeat(context.Background(), admitted.Assignment.ClaimID)
	if err != nil {
		f.Fatal(err)
	}
	accepted, err := intake.Accept(context.Background(), "executor-1", heartbeatRequest(prepared.Heartbeat))
	if err != nil {
		f.Fatal(err)
	}
	payload, _, err := canonicalReceipt(accepted.Receipt)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(payload)
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, candidate []byte) {
		receipt, err := parseCanonicalReceipt(candidate)
		if err != nil {
			return
		}
		canonical, _, err := canonicalReceipt(receipt)
		if err != nil {
			t.Fatalf("parsed receipt failed canonical encoding: %v", err)
		}
		if !bytes.Equal(canonical, candidate) {
			t.Fatal("heartbeat receipt round trip changed canonical bytes")
		}
	})
}

func FuzzBackupManifestRoundTrip(f *testing.F) {
	valid := BackupManifest{
		Schema:        BackupManifestSchema,
		DatabaseFile:  "executor.db",
		JournalID:     "000102030405060708090a0b0c0d0e0f",
		ExecutorID:    "executor-1",
		SchemaVersion: currentSchema,
		ExecutorBuild: testExecutorBuild,
		SQLiteVersion: "3.53.4",
		CreatedAt:     testExecutorBackupTime.Format(time.RFC3339Nano),
		SizeBytes:     4096,
		SHA256:        "sha256:" + string(bytes.Repeat([]byte{'a'}, 64)),
		Integrity:     "ok",
	}
	payload, err := json.Marshal(valid)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(payload)
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, candidate []byte) {
		var parsed BackupManifest
		if err := jsonutil.DecodeOneStrict(candidate, &parsed); err != nil {
			return
		}
		if err := validateBackupManifest(parsed); err != nil {
			return
		}
		canonical, err := json.Marshal(parsed)
		if err != nil {
			t.Fatal(err)
		}
		var reparsed BackupManifest
		if err := jsonutil.DecodeOneStrict(canonical, &reparsed); err != nil {
			t.Fatalf("canonical manifest failed strict decode: %v", err)
		}
		if reparsed != parsed {
			t.Fatal("backup manifest round trip changed content")
		}
	})
}

func FuzzRestoreMarkerRoundTrip(f *testing.F) {
	valid := restoreMarker{
		Schema:            restoreMarkerSchema,
		RestoreID:         "0001020304050607",
		JournalID:         "000102030405060708090a0b0c0d0e0f",
		ExecutorID:        "executor-1",
		SchemaVersion:     currentSchema,
		CreatedAt:         testExecutorRestoreTime.Format(time.RFC3339Nano),
		SourceManifest:    filepath.Join(string(filepath.Separator), "backups", "source.json"),
		SourceSizeBytes:   4096,
		SourceSHA256:      "sha256:" + string(bytes.Repeat([]byte{'a'}, 64)),
		RollbackManifest:  filepath.Join(string(filepath.Separator), "backups", "rollback.json"),
		RollbackSizeBytes: 4096,
		RollbackSHA256:    "sha256:" + string(bytes.Repeat([]byte{'b'}, 64)),
		PreviousSizeBytes: 4096,
		PreviousSHA256:    "sha256:" + string(bytes.Repeat([]byte{'c'}, 64)),
	}
	payload, err := json.Marshal(valid)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(payload)
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, candidate []byte) {
		var parsed restoreMarker
		if err := jsonutil.DecodeOneStrict(candidate, &parsed); err != nil {
			return
		}
		if err := validateRestoreMarker(parsed); err != nil {
			return
		}
		canonical, err := json.Marshal(parsed)
		if err != nil {
			t.Fatal(err)
		}
		var reparsed restoreMarker
		if err := jsonutil.DecodeOneStrict(canonical, &reparsed); err != nil {
			t.Fatalf("canonical restore marker failed strict decode: %v", err)
		}
		if reparsed != parsed {
			t.Fatal("restore marker round trip changed content")
		}
	})
}

func FuzzStartupObservationRoundTrip(f *testing.F) {
	_, _, snapshot := controllerAssignmentFixture(f)
	journal := openFixtureJournalForFuzz(f, snapshot)
	admitted, err := journal.AdmitAssignment(context.Background(), snapshot)
	if err != nil {
		f.Fatal(err)
	}
	session, err := journal.BeginStartupReconciliation(
		context.Background(),
		testStartupControllerID,
	)
	if err != nil {
		f.Fatal(err)
	}
	active := activeStartupObservation(admitted.Assignment, session)
	activePayload, err := canonicalStartupObservation(active, admitted.Assignment, session, 0, false)
	if err != nil {
		f.Fatal(err)
	}
	absent := inactiveStartupObservation(admitted.Assignment, session, StartupAuthorityAbsent)
	absent.EventSequence = 0
	absentPayload, err := canonicalStartupObservation(absent, admitted.Assignment, session, 0, false)
	if err != nil {
		f.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		f.Fatal(err)
	}
	f.Add(activePayload)
	f.Add(absentPayload)
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, candidate []byte) {
		observation, err := parseStartupObservation(candidate)
		if err != nil {
			return
		}
		canonical, err := canonicalStartupObservation(
			observation,
			admitted.Assignment,
			session,
			0,
			false,
		)
		if err != nil {
			return
		}
		if !bytes.Equal(canonical, candidate) {
			t.Fatal("startup observation round trip changed canonical bytes")
		}
	})
}

func openFixtureJournalForFuzz(
	f *testing.F,
	snapshot attemptdispatch.AssignmentSnapshot,
) *Journal {
	f.Helper()
	assignment, err := snapshot.Assignment()
	if err != nil {
		f.Fatal(err)
	}
	journal, err := open(
		context.Background(),
		filepath.Join(f.TempDir(), "executor"),
		Config{ExecutorID: assignment.Proof.HolderID},
		openOptions{
			now:    func() time.Time { return assignment.Attempt.Lease.IssuedAt },
			random: deterministicReader(),
		},
	)
	if err != nil {
		f.Fatal(err)
	}
	return journal
}
