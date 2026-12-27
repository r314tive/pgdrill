package controllerstore

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	sqlite3driver "github.com/ncruces/go-sqlite3/driver"
	"github.com/r314tive/pgdrill/internal/filelock"
)

var testTime = time.Date(2026, 8, 26, 9, 10, 11, 123456789, time.UTC)

func TestOpenInitializesAndVerifiesStore(t *testing.T) {
	root := filepath.Join(t.TempDir(), "controller state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})

	diagnostics, err := store.Diagnostics(context.Background())
	if err != nil {
		t.Fatalf("Diagnostics() error = %v", err)
	}
	wantID := "000102030405060708090a0b0c0d0e0f"
	if diagnostics.DatabaseID != wantID {
		t.Errorf("DatabaseID = %q, want %q", diagnostics.DatabaseID, wantID)
	}
	if diagnostics.SchemaVersion != currentSchema {
		t.Errorf("SchemaVersion = %d, want %d", diagnostics.SchemaVersion, currentSchema)
	}
	if !diagnostics.CreatedAt.Equal(testTime) {
		t.Errorf("CreatedAt = %s, want %s", diagnostics.CreatedAt, testTime)
	}
	if diagnostics.SQLiteVersion != "3.53.4" {
		t.Errorf("SQLiteVersion = %q, want 3.53.4", diagnostics.SQLiteVersion)
	}
	if diagnostics.ApplicationID != applicationID {
		t.Errorf("ApplicationID = %d, want %d", diagnostics.ApplicationID, applicationID)
	}
	if diagnostics.JournalMode != "delete" {
		t.Errorf("JournalMode = %q, want delete", diagnostics.JournalMode)
	}
	if diagnostics.Synchronous != "extra" {
		t.Errorf("Synchronous = %q, want extra", diagnostics.Synchronous)
	}
	if !diagnostics.ForeignKeys {
		t.Error("ForeignKeys = false, want true")
	}
	if diagnostics.TrustedSchema {
		t.Error("TrustedSchema = true, want false")
	}
	if diagnostics.BusyTimeout != busyTimeout {
		t.Errorf("BusyTimeout = %s, want %s", diagnostics.BusyTimeout, busyTimeout)
	}
	if diagnostics.MaxConnections != 1 {
		t.Errorf("MaxConnections = %d, want 1", diagnostics.MaxConnections)
	}
	if got := store.database.Stats().MaxOpenConnections; got != 1 {
		t.Errorf("database MaxOpenConnections = %d, want 1", got)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Lstat(store.path + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("unexpected SQLite sidecar %s: %v", suffix, err)
		}
	}
}

func TestOpenRejectsCorruptClaimProtocolState(t *testing.T) {
	for _, tc := range []struct {
		name string
		sql  string
	}{
		{"missing acknowledgement position", "DELETE FROM controller_claim_acknowledgement_positions"},
		{"missing retirement position", "DELETE FROM controller_claim_retirement_positions"},
		{"changed retirement checkpoint", "UPDATE controller_claim_retirement_checkpoints SET reason = 'changed reason'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, _ := newAttemptStore(t, "a")
			identity := claimStreamIdentityForTest(t, store, strings.Repeat("a", databaseIdentityLen*2), "executor-a")
			enrollClaimStreamForPositionTest(t, store, identity)
			resolution := resolveUnassignedClaimForRetirementTest(t, store,
				claimRequestAtPosition(identity, testClaimA, 10, time.Minute), testTime.Add(4*time.Minute))
			acknowledgeResolutionForRetirementTest(t, store, resolution, testTime.Add(5*time.Minute))
			request := ClaimRetirementRequest{StreamID: identity.StreamID, AssignmentEpoch: identity.AssignmentEpoch, ThroughSequence: 10}
			plan, err := store.PlanClaimRetirement(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.applyClaimRetirement(context.Background(), "operator-a", "retire acknowledged claim",
				request, plan.PlanDigest, claimRetirementOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }}); err != nil {
				t.Fatal(err)
			}
			if _, err := store.database.Exec(tc.sql); err != nil {
				t.Fatal(err)
			}
			if err := store.Verify(context.Background()); err == nil {
				t.Fatal("Verify() accepted corrupt protocol state")
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(store.path)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				reopened, err := Open(ctx, store.root)
				cancel()
				if reopened != nil {
					reopened.Close() //nolint:errcheck
				}
				if err == nil || errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("Open(corrupt protocol state) error = %v", err)
				}
			}
			after, err := os.ReadFile(store.path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("rejected Open changed database: %v", err)
			}
		})
	}
}

func TestVerifyUsesOneTransactionSnapshot(t *testing.T) {
	store, run := newAttemptStore(t, "c")
	createAttemptAt(t, store, run.Run.RunID, testAttemptA, "target:a", testTime.Add(3*time.Minute))
	claimed := claimAt(t, store, testClaimA, "executor-a", 10*time.Minute, testTime.Add(4*time.Minute))

	verificationPaused := make(chan struct{})
	resumeVerification := make(chan struct{})
	verificationResumed := false
	defer func() {
		if !verificationResumed {
			close(resumeVerification)
		}
	}()
	verificationDone := make(chan error, 1)
	go func() {
		verificationDone <- store.verify(context.Background(), verifyOptions{
			checkpoint: func(stage string) {
				if stage == "after-attempts" {
					close(verificationPaused)
					<-resumeVerification
				}
			},
		})
	}()

	select {
	case <-verificationPaused:
	case <-time.After(5 * time.Second):
		t.Fatal("Verify() did not reach the transaction checkpoint")
	}
	waitCount := store.database.Stats().WaitCount
	type heartbeatOutcome struct {
		result AttemptHeartbeatResult
		err    error
	}
	heartbeatDone := make(chan heartbeatOutcome, 1)
	go func() {
		result, err := store.acceptAttemptHeartbeat(
			context.Background(),
			AttemptHeartbeatRequest{
				HeartbeatID: testHeartbeatA, Sequence: 1, Proof: proofOf(claimed.Attempt),
			},
			attemptOptions{now: func() time.Time { return testTime.Add(6 * time.Minute) }},
		)
		heartbeatDone <- heartbeatOutcome{result: result, err: err}
	}()

	var early *heartbeatOutcome
	deadline := time.NewTimer(5 * time.Second)
	waiting := false
	for !waiting && early == nil {
		select {
		case outcome := <-heartbeatDone:
			early = &outcome
		case <-deadline.C:
			t.Fatal("heartbeat did not wait for the verification transaction")
		default:
			waiting = store.database.Stats().WaitCount > waitCount
			runtime.Gosched()
		}
	}
	if !deadline.Stop() {
		select {
		case <-deadline.C:
		default:
		}
	}
	close(resumeVerification)
	verificationResumed = true
	if err := <-verificationDone; err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
	if early != nil {
		t.Fatalf("heartbeat completed inside verification snapshot: result=%+v, err=%v", early.result, early.err)
	}
	outcome := <-heartbeatDone
	if outcome.err != nil || !outcome.result.Created {
		t.Fatalf("heartbeat after Verify() = %+v, err=%v", outcome.result, outcome.err)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() after heartbeat error = %v", err)
	}
}

func TestOpenReusesDatabaseIdentityAcrossRestart(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	first, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	firstDiagnostics, err := first.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	secondOptions := openOptions{
		now: func() time.Time { return testTime.Add(24 * time.Hour) },
		random: bytes.NewReader([]byte{
			0xff, 0xee, 0xdd, 0xcc, 0xbb, 0xaa, 0x99, 0x88,
			0x77, 0x66, 0x55, 0x44, 0x33, 0x22, 0x11, 0x00,
		}),
	}
	second, err := open(context.Background(), root, secondOptions)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close() //nolint:errcheck
	secondDiagnostics, err := second.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if secondDiagnostics.DatabaseID != firstDiagnostics.DatabaseID {
		t.Errorf("database identity changed: %q != %q", secondDiagnostics.DatabaseID, firstDiagnostics.DatabaseID)
	}
	if !secondDiagnostics.CreatedAt.Equal(firstDiagnostics.CreatedAt) {
		t.Errorf("database creation time changed: %s != %s", secondDiagnostics.CreatedAt, firstDiagnostics.CreatedAt)
	}
}

func TestOpenHoldsExclusiveProcessLock(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	first, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := open(ctx, root, deterministicOptions()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("contended Open() error = %v, want context deadline", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatalf("Open() after Close error = %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenRejectsInvalidInputsBeforeMutation(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	canceledRoot := filepath.Join(t.TempDir(), "not-created")

	tests := []struct {
		name string
		ctx  context.Context
		root string
		want string
	}{
		{name: "nil context", root: filepath.Join(t.TempDir(), "state"), want: "context is required"},
		{name: "canceled context", ctx: canceled, root: canceledRoot, want: context.Canceled.Error()},
		{name: "empty root", ctx: context.Background(), want: "directory is required"},
		{name: "relative root", ctx: context.Background(), root: "state", want: "must be absolute"},
		{name: "filesystem root", ctx: context.Background(), root: string(filepath.Separator), want: "filesystem root"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := open(test.ctx, test.root, deterministicOptions()); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Open() error = %v, want %q", err, test.want)
			}
		})
	}
	if _, err := os.Lstat(canceledRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canceled Open() mutated root: %v", err)
	}
}

func TestOpenRejectsSymlinkPaths(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	rootLink := filepath.Join(parent, "root-link")
	if err := os.Symlink(target, rootLink); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	if _, err := open(context.Background(), rootLink, deterministicOptions()); err == nil {
		t.Fatal("Open() accepted symbolic-link root")
	}

	root := filepath.Join(parent, "state")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	targetFile := filepath.Join(parent, "target.db")
	if err := os.WriteFile(targetFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetFile, filepath.Join(root, databaseFileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := open(context.Background(), root, deterministicOptions()); err == nil {
		t.Fatal("Open() accepted symbolic-link database")
	}
}

func TestOpenCanRetryAfterIdentityGenerationFailure(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	options := deterministicOptions()
	options.random = errorReader{}
	if _, err := open(context.Background(), root, options); err == nil || !strings.Contains(err.Error(), "generate controller database identity") {
		t.Fatalf("Open() error = %v, want identity generation failure", err)
	}

	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatalf("retry Open() error = %v", err)
	}
	defer store.Close() //nolint:errcheck
}

func TestCloseIsIdempotentAndRejectsFurtherOperations(t *testing.T) {
	store, err := open(context.Background(), filepath.Join(t.TempDir(), "state"), deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
	if _, err := store.Diagnostics(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("Diagnostics() error = %v, want ErrClosed", err)
	}
	if err := store.Verify(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("Verify() error = %v, want ErrClosed", err)
	}
	var nilStore *Store
	if err := nilStore.Close(); err != nil {
		t.Fatalf("nil Close() error = %v", err)
	}
}

func TestOpenHandlesEscapedDatabasePath(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state ?#% directory")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer store.Close() //nolint:errcheck
	if err := store.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestDiagnosticsAndVerifyHonorContext(t *testing.T) {
	store, err := open(context.Background(), filepath.Join(t.TempDir(), "state"), deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.Diagnostics(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Diagnostics() error = %v, want context canceled", err)
	}
	if err := store.Verify(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Verify() error = %v, want context canceled", err)
	}
	//lint:ignore SA1012 exercising the explicit nil-context contract
	if _, err := store.Diagnostics(nil); err == nil {
		t.Fatal("Diagnostics(nil) succeeded")
	}
	//lint:ignore SA1012 exercising the explicit nil-context contract
	if err := store.Verify(nil); err == nil {
		t.Fatal("Verify(nil) succeeded")
	}
}

func deterministicOptions() openOptions {
	return openOptions{
		now: func() time.Time { return testTime },
		random: bytes.NewReader([]byte{
			0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07,
			0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f,
		}),
	}
}

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) {
	return 0, errors.New("random source unavailable")
}

func openRawDatabase(t *testing.T, path string) *sql.DB {
	t.Helper()
	file, err := filelock.OpenPrivate(path, os.O_CREATE|os.O_RDWR)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := sqlite3driver.Open(databaseURI(path, false))
	if err != nil {
		t.Fatal(err)
	}
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Errorf("close raw database: %v", err)
		}
	})
	return database
}

func mutateDatabase(t *testing.T, path, statement string, arguments ...any) {
	t.Helper()
	database := openRawDatabase(t, path)
	if _, err := database.ExecContext(context.Background(), statement, arguments...); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
}

func describeError(err error) string {
	if err == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%T: %v", err, err)
}
