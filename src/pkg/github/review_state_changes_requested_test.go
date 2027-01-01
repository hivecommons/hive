package github

import "testing"

func TestIsChangesRequestedReviewState(t *testing.T) {
	for state, want := range map[string]bool{
		"CHANGES_REQUESTED":   true,
		" changes_requested ": true,
		"REQUEST_CHANGES":     true,
		"APPROVED":            false,
		"DISMISSED":           false,
		"COMMENTED":           false,
		"":                    false,
	} {
		if got := IsChangesRequestedReviewState(state); got != want {
			t.Errorf("IsChangesRequestedReviewState(%q) = %v, want %v", state, got, want)
		}
	}
}
