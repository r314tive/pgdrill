package controllerstore

import (
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"
)

func FuzzLeaseExpirySelection(f *testing.F) {
	f.Add([]byte{0, 1, 255, 128}, uint8(2))
	f.Add([]byte{}, uint8(0))
	f.Fuzz(func(t *testing.T, offsets []byte, rawLimit uint8) {
		if len(offsets) > 200 {
			t.Skip()
		}
		observedAt := time.Unix(1_800_000_000, 0).UTC()
		limit := int(rawLimit%32) + 1
		active := make([]Attempt, 0, len(offsets))
		for index, offset := range offsets {
			active = append(active, Attempt{
				AttemptID:       fmt.Sprintf("attempt-%024x", index),
				CreatedSequence: int64(len(offsets) - index),
				Lease: &AttemptLease{
					ExpiresAt: observedAt.Add(time.Duration(int8(offset)) * time.Second),
				},
			})
		}
		original := make([]Attempt, len(active))
		copy(original, active)
		first, firstRemaining := selectDueLeaseAttempts(active, observedAt, limit)
		second, secondRemaining := selectDueLeaseAttempts(active, observedAt, limit)
		if !reflect.DeepEqual(active, original) {
			t.Fatal("lease expiry selection mutated its input")
		}
		if !reflect.DeepEqual(first, second) || firstRemaining != secondRemaining {
			t.Fatal("lease expiry selection is not deterministic")
		}
		if len(first) > limit {
			t.Fatalf("selected %d attempts with limit %d", len(first), limit)
		}
		dueCount := 0
		for _, attempt := range active {
			if !observedAt.Before(attempt.Lease.ExpiresAt) {
				dueCount++
			}
		}
		if firstRemaining != (dueCount > limit) {
			t.Fatalf("remaining=%v for %d due attempts with limit %d", firstRemaining, dueCount, limit)
		}
		expected := make([]Attempt, 0, dueCount)
		for _, attempt := range active {
			if !observedAt.Before(attempt.Lease.ExpiresAt) {
				expected = append(expected, attempt)
			}
		}
		sort.Slice(expected, func(i, j int) bool {
			if !expected[i].Lease.ExpiresAt.Equal(expected[j].Lease.ExpiresAt) {
				return expected[i].Lease.ExpiresAt.Before(expected[j].Lease.ExpiresAt)
			}
			if expected[i].CreatedSequence != expected[j].CreatedSequence {
				return expected[i].CreatedSequence < expected[j].CreatedSequence
			}
			return expected[i].AttemptID < expected[j].AttemptID
		})
		if len(expected) > limit {
			expected = expected[:limit]
		}
		if !reflect.DeepEqual(first, expected) {
			t.Fatal("selected leases do not match the due-order prefix")
		}
		for index, attempt := range first {
			if observedAt.Before(attempt.Lease.ExpiresAt) {
				t.Fatal("selected a lease before its deadline")
			}
			if index == 0 {
				continue
			}
			previous := first[index-1]
			if previous.Lease.ExpiresAt.After(attempt.Lease.ExpiresAt) {
				t.Fatal("lease expiry selection is not ordered by deadline")
			}
			if previous.Lease.ExpiresAt.Equal(attempt.Lease.ExpiresAt) &&
				previous.CreatedSequence > attempt.CreatedSequence {
				t.Fatal("lease expiry selection is not ordered by creation sequence")
			}
		}
	})
}
