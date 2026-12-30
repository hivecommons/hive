package stagelabels

import "testing"

func TestIsDoNotMerge(t *testing.T) {
	for label, want := range map[string]bool{
		"do-not-merge":      true,
		" Do-Not-Merge/WIP": true,
		"do-not-merge/hold": true,
		"hold":              false,
		"do-not-mergeable":  false,
		"":                  false,
	} {
		if got := IsDoNotMerge(label); got != want {
			t.Errorf("IsDoNotMerge(%q) = %v, want %v", label, got, want)
		}
	}
}
