package github

import (
	"strings"
	"testing"
	"time"
)

// The notice names the drafts, notifies nobody, and carries the release marker.
func TestPersonClaimReleasedForDraftsComment(t *testing.T) {
	at := time.Date(2026, 12, 29, 4, 32, 0, 0, time.UTC)
	one := PersonClaimReleasedForDraftsComment("@andy", at, []int{81}, nil, time.Hour)
	for _, want := range []string{personClaimReleasedMarker, "andy held this issue since 2026-12-29 04:32 UTC", "draft #81 had no push or comment from andy for 1 hour", "start from it"} {
		if !strings.Contains(one, want) {
			t.Errorf("the notice does not say %q: %s", want, one)
		}
	}
	if strings.Contains(one, "@") {
		t.Errorf("the notice mentions somebody: %s", one)
	}
	two := PersonClaimReleasedForDraftsComment("andy", at, []int{81, 82}, nil, 90*time.Minute)
	if !strings.Contains(two, "drafts #81 and #82 had") || !strings.Contains(two, "90 minutes") {
		t.Errorf("two drafts: %s", two)
	}
	// A draft that is not for this issue in this repository is named, not
	// offered as a start.
	other := PersonClaimReleasedForDraftsComment("andy", at, nil, []string{"acme/docs#9"}, time.Hour)
	if !strings.Contains(other, "draft acme/docs#9 had") || !strings.Contains(other, "may take the issue. Comment") {
		t.Errorf("a draft elsewhere: %s", other)
	}
	both := PersonClaimReleasedForDraftsComment("andy", at, []int{81}, []string{"#23"}, time.Hour)
	if !strings.Contains(both, "drafts #81 and #23 had") || !strings.Contains(both, "start from #81, on a branch") {
		t.Errorf("one of each: %s", both)
	}
}
