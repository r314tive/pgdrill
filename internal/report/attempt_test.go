package report

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/filelock"
	"github.com/r314tive/pgdrill/internal/model"
)

func TestAttemptReportPathsAndAbsentReadsHaveNoSideEffects(t *testing.T) {
	s := AttemptDirectoryStore{Path: filepath.Join(t.TempDir(), "reports")}
	identity := reportAttemptIdentity(validTestResult())
	path, err := s.ReportPath(identity)
	if err != nil {
		t.Fatal(err)
	}
	owner, _ := identity.OwnershipID()
	if path != filepath.Join(s.Path, "attempt-"+owner, "report.json") || strings.Contains(path, identity.RunID) {
		t.Fatalf("unexpected derived path %q", path)
	}
	if _, found, err := s.Read(context.Background(), identity); err != nil || found {
		t.Fatalf("absent read: found=%v err=%v", found, err)
	}
	if _, err := os.Stat(s.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read created store: %v", err)
	}
	for _, root := range []string{"", "relative", string(filepath.Separator), s.Path + string(filepath.Separator), s.Path + " "} {
		if _, err := (AttemptDirectoryStore{Path: root}).ReportPath(identity); err == nil {
			t.Errorf("accepted invalid root %q", root)
		}
	}
	for _, invalid := range []model.AttemptIdentity{{}, {RunID: identity.RunID, AttemptID: identity.AttemptID, SpecDigest: "bad"}} {
		if _, err := s.ReportPath(invalid); err == nil {
			t.Errorf("accepted invalid identity %+v", invalid)
		}
	}
}

func TestAttemptReportReplacementAndReopen(t *testing.T) {
	s := AttemptDirectoryStore{Path: filepath.Join(t.TempDir(), "reports")}
	result := validTestResult()
	identity := reportAttemptIdentity(result)
	for range 2 {
		if err := s.Write(context.Background(), result); err != nil {
			t.Fatal(err)
		}
	}
	// Finalization may downgrade a report after a previously accepted write.
	result.Status = model.DrillStatusFailed
	result.Failure = model.NewDrillFailure(model.DrillStageReportWrite, errors.New("finalization failed"), nil)
	if err := s.Write(context.Background(), result); err != nil {
		t.Fatal(err)
	}
	reopened := AttemptDirectoryStore{Path: s.Path}
	got, found, err := reopened.Read(context.Background(), identity)
	if err != nil || !found || !reflect.DeepEqual(got, result) {
		t.Fatalf("reopened report: found=%v err=%v status=%s", found, err, got.Status)
	}
	missing := identity
	missing.AttemptID = "absent-attempt"
	if _, found, err := reopened.Read(context.Background(), missing); err != nil || found {
		t.Fatalf("absent attempt: found=%v err=%v", found, err)
	}
	path, _ := s.ReportPath(identity)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, found, err := reopened.Read(context.Background(), identity); err != nil || found {
		t.Fatalf("absent report: found=%v err=%v", found, err)
	}
}

func TestRetainedAttemptReportIsReadOnly(t *testing.T) {
	for _, schema := range []string{model.ReportSchemaV3, model.ReportSchemaV4, model.ReportSchemaV5} {
		t.Run(schema, func(t *testing.T) { testReadOnlyAttemptReport(t, schema) })
	}
}
func testReadOnlyAttemptReport(t *testing.T, schema string) {
	s := AttemptDirectoryStore{Path: filepath.Join(t.TempDir(), "reports")}
	current := validTestResult()
	id := reportAttemptIdentity(current)
	if err := s.Write(t.Context(), current); err != nil {
		t.Fatal(err)
	}
	previous := current
	previous.SchemaVersion = schema
	var historical bytes.Buffer
	if err := WriteCompatibleJSON(&historical, previous); err != nil {
		t.Fatal(err)
	}
	path, err := s.ReportPath(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, historical.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if got, found, err := s.Read(t.Context(), id); err != nil || !found || got.SchemaVersion != schema {
		t.Fatalf("read historical working report: found=%v err=%v", found, err)
	}
	if err := s.Write(t.Context(), current); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("replace historical working report: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, historical.Bytes()) {
		t.Fatalf("historical working report changed: %v", err)
	}
}

func TestAttemptReportsDoNotOverlapDuringConcurrentRetries(t *testing.T) {
	s := AttemptDirectoryStore{Path: filepath.Join(t.TempDir(), "reports")}
	results := []model.DrillResult{validTestResult(), validTestResult()}
	results[1].AttemptID = "attempt-2"
	results[1].Operations = successfulNativeTestOperations(results[1])
	attachTestNativeProof(&results[1])
	attachTestRecoveryProof(&results[1], results[1].StartedAt.Add(10*time.Second))
	for _, result := range results {
		if err := ValidateProduced(result); err != nil {
			t.Fatalf("fixture: %v", err)
		}
	}
	var wg sync.WaitGroup
	for range 4 {
		for _, result := range results {
			wg.Go(func() {
				if err := s.Write(context.Background(), result); err != nil {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
	for _, result := range results {
		got, found, err := s.Read(context.Background(), reportAttemptIdentity(result))
		if err != nil || !found || !reflect.DeepEqual(got, result) {
			t.Fatalf("attempt %s changed: found=%v err=%v", result.AttemptID, found, err)
		}
	}
}

func TestAttemptReportRejectsCorruptionAndIdentitySubstitution(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		t.Run(map[bool]string{false: "wrong identity", true: "invalid JSON"}[corrupt], func(t *testing.T) {
			s := AttemptDirectoryStore{Path: filepath.Join(t.TempDir(), "reports")}
			result := validTestResult()
			identity := reportAttemptIdentity(result)
			if err := s.Write(context.Background(), result); err != nil {
				t.Fatal(err)
			}
			path, _ := s.ReportPath(identity)
			if corrupt {
				if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				other := validTestResult()
				other.ID = "another-run"
				other = attachTestSpec(other)
				if err := (JSONFileSink{Path: path}).Write(context.Background(), other); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, found, err := s.Read(context.Background(), identity); err == nil || found {
				t.Fatalf("accepted invalid report: found=%v err=%v", found, err)
			}
			if err := s.Write(context.Background(), result); err == nil {
				t.Fatal("overwrote invalid report")
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("rejection modified report: %v", err)
			}
		})
	}
}

func TestAttemptReportRejectsUnsafeStoreEntries(t *testing.T) {
	for _, entry := range []string{"root", "attempt", "lock", "report"} {
		for _, fault := range []string{"symlink", "wrong type", "permissions"} {
			t.Run(entry+"/"+fault, func(t *testing.T) {
				if runtime.GOOS == "windows" && (fault == "permissions" || fault == "symlink") {
					t.Skip("requires Unix permissions or unprivileged symlinks")
				}
				s := AttemptDirectoryStore{Path: filepath.Join(t.TempDir(), "reports")}
				result := validTestResult()
				identity := reportAttemptIdentity(result)
				if err := s.Write(context.Background(), result); err != nil {
					t.Fatal(err)
				}
				reportPath, _ := s.ReportPath(identity)
				path := map[string]string{"root": s.Path, "attempt": filepath.Dir(reportPath), "lock": filepath.Join(filepath.Dir(reportPath), ".report.lock"), "report": reportPath}[entry]
				if fault == "permissions" {
					if err := os.Chmod(path, 0o777); err != nil {
						t.Fatal(err)
					}
				} else {
					retained := path + ".retained"
					if err := os.Rename(path, retained); err != nil {
						t.Fatal(err)
					}
					var err error
					if fault == "symlink" {
						err = os.Symlink(retained, path)
					} else if entry == "root" || entry == "attempt" {
						err = os.WriteFile(path, []byte("not a directory"), 0o600)
					} else {
						err = os.Mkdir(path, 0o700)
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				if _, found, err := s.Read(context.Background(), identity); err == nil || found {
					t.Fatalf("unsafe read: found=%v err=%v", found, err)
				}
				if err := s.Write(context.Background(), result); err == nil {
					t.Fatal("unsafe write succeeded")
				}
			})
		}
	}
}

func TestAttemptReportReadDoesNotRecreateMissingLock(t *testing.T) {
	s := AttemptDirectoryStore{Path: filepath.Join(t.TempDir(), "reports")}
	result := validTestResult()
	identity := reportAttemptIdentity(result)
	if err := s.Write(context.Background(), result); err != nil {
		t.Fatal(err)
	}
	path, _ := s.ReportPath(identity)
	lockPath := filepath.Join(filepath.Dir(path), ".report.lock")
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.Read(context.Background(), identity); err == nil || found {
		t.Fatalf("incomplete store accepted: found=%v err=%v", found, err)
	}
	if _, err := os.Stat(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read recreated lock: %v", err)
	}
}

func TestAttemptReportContextsAndLockContention(t *testing.T) {
	s := AttemptDirectoryStore{Path: filepath.Join(t.TempDir(), "reports")}
	result := validTestResult()
	identity := reportAttemptIdentity(result)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, ctx := range []context.Context{nil, canceled} {
		if err := s.Write(ctx, result); err == nil {
			t.Fatal("write accepted invalid context")
		}
		if _, found, err := s.Read(ctx, identity); err == nil || found {
			t.Fatalf("read accepted invalid context: found=%v err=%v", found, err)
		}
	}
	if err := s.Write(context.Background(), model.DrillResult{}); err == nil {
		t.Fatal("invalid report accepted")
	}
	if _, err := os.Stat(s.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid request created storage: %v", err)
	}
	if err := s.Write(context.Background(), result); err != nil {
		t.Fatal(err)
	}
	path, _ := s.ReportPath(identity)
	lock, err := filelock.OpenPrivate(filepath.Join(filepath.Dir(path), ".report.lock"), os.O_RDWR)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := filelock.Lock(context.Background(), lock, filelock.Exclusive); err != nil {
		t.Fatal(err)
	}
	defer filelock.Unlock(lock)
	for _, write := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		if write {
			err = s.Write(ctx, result)
		} else {
			_, _, err = s.Read(ctx, identity)
		}
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("contended operation did not honor deadline: %v", err)
		}
	}
}
