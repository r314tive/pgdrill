package controllerstore

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"
)

func FuzzAttemptClaimResolutionSnapshot(f *testing.F) {
	resolvedAt := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	resolution := AttemptClaimResolution{
		DatabaseID: strings.Repeat("a", databaseIdentityLen*2),
		Sequence:   1, ClaimID: "claim-aaaaaaaaaaaaaaaaaaaaaaaa",
		HolderID: "executor-1", LeaseDuration: 5 * time.Minute,
		Disposition: AttemptClaimUnassigned, ResolvedAt: resolvedAt,
	}
	var err error
	resolution.ResolutionID, err = attemptClaimResolutionIdentity(resolution)
	if err != nil {
		f.Fatal(err)
	}
	payload, err := resolution.CanonicalJSON()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(payload)
	f.Add([]byte(`{}`))
	f.Add(append(append([]byte(nil), payload...), '\n'))
	f.Fuzz(func(t *testing.T, candidate []byte) {
		first, firstErr := ParseAttemptClaimResolution(candidate)
		second, secondErr := ParseAttemptClaimResolution(candidate)
		if (firstErr == nil) != (secondErr == nil) {
			t.Fatal("claim resolution parsing is not deterministic")
		}
		if firstErr != nil {
			return
		}
		if !reflect.DeepEqual(first, second) {
			t.Fatal("claim resolution value is not deterministic")
		}
		if err := first.Validate(); err != nil {
			t.Fatalf("accepted claim resolution is invalid: %v", err)
		}
		canonical, err := first.CanonicalJSON()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(canonical, candidate) {
			t.Fatal("accepted claim resolution is not canonical")
		}
	})
}
