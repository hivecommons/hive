package github

import (
	"strings"
	"testing"
	"time"
)

// The notice names the drafts, notifies nobody, and carries the marker the
// pre-create cover checks read.
func TestPersonClaimReleasedForDraftsComment(t *testing.T) {
	at := time.Date(2026, 12, 29, 4, 32, 0, 0, time.UTC)
	one := PersonClaimReleasedForDraftsComment("@andy", at, []int{81}, time.Hour)
	for _, want := range []string{"<!-- hive:person-claim-released draft=81 -->", "andy held this issue since 2026-12-29 04:32 UTC", "draft #81 had no push or comment from andy for 1 hour", "start from it"} {
		if !strings.Contains(one, want) {
			t.Errorf("the notice does not say %q: %s", want, one)
		}
	}
	if strings.Contains(one, "@") {
		t.Errorf("the notice mentions somebody: %s", one)
	}
	two := PersonClaimReleasedForDraftsComment("andy", at, []int{81, 82}, 90*time.Minute)
	if !strings.Contains(two, "draft=81,82 -->") || !strings.Contains(two, "drafts #81 and #82 had") || !strings.Contains(two, "90 minutes") {
		t.Errorf("two drafts: %s", two)
	}
}
