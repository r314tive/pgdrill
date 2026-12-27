package controllerstore

import "testing"

func FuzzAttemptIdentityAndScopeValidation(f *testing.F) {
	f.Add("attempt-aaaaaaaaaaaaaaaaaaaaaaaa", "claim-bbbbbbbbbbbbbbbbbbbbbbbb", "target:pool-a/target-a")
	f.Add("", "", "")
	f.Add("attempt-AAAAAAAAAAAAAAAAAAAAAAAA", "claim-000000000000000000000000", " target:a ")
	f.Fuzz(func(t *testing.T, attemptID, claimID, scope string) {
		attemptFirst := attemptIDPattern.MatchString(attemptID)
		attemptSecond := attemptIDPattern.MatchString(attemptID)
		if attemptFirst != attemptSecond {
			t.Fatal("attempt identity validation is not deterministic")
		}
		claimFirst := claimIDPattern.MatchString(claimID)
		claimSecond := claimIDPattern.MatchString(claimID)
		if claimFirst != claimSecond {
			t.Fatal("claim identity validation is not deterministic")
		}
		first := validateMutationScope(scope)
		second := validateMutationScope(scope)
		if (first == nil) != (second == nil) {
			t.Fatal("mutation scope validation is not deterministic")
		}
	})
}
