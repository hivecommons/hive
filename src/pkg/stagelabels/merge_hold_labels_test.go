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

func TestIsMergeControl(t *testing.T) {
	for _, label := range []string{
		"lgtm", "approved", "approve", "hold", "on-hold", "hold/review",
		"do-not-merge", "do-not-merge/hold", "do-not-merge/work-in-progress",
		"needs-human", "needs-decision", "decision-needed", "ready-for-review",
		"needs-owner-merge", "hive-pause/some-hive", "merge-method/merge", "LGTM",
		" Hold ",
	} {
		if !IsMergeControl(label) {
			t.Errorf("IsMergeControl(%q) = false, want true", label)
		}
	}
	for _, label := range []string{"", "bug", "techdocs/owned", "approved-direction", "household", "needs-triage"} {
		if IsMergeControl(label) {
			t.Errorf("IsMergeControl(%q) = true, want false", label)
		}
	}
}
