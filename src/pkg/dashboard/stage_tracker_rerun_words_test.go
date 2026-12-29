package dashboard

import (
	"strings"
	"testing"
	"time"
)

// The owner asked of a row that read "Merge queue · refreshing": what does
// that mean? The row says what runs, how far it is, and when it is slow.
func TestTheRefreshedFrontSaysItsCIRunsAgainAndHowFarItIs(t *testing.T) {
	for _, tc := range []struct {
		name           string
		running, usual time.Duration
		notYet         bool
		passed, failed int
		pending        []string
		fact           string
		why            []string
		never          string
	}{
		{name: "in its usual time", running: 14 * time.Minute, usual: 25 * time.Minute, passed: 41, pending: []string{"build-go"},
			fact: "CI re-running on latest v6 (41 of 77 checks done)", why: []string{"14 min ago", "usually takes up to 25 min"}, never: "longer"},
		{name: "slower than usual", running: 52 * time.Minute, usual: 25 * time.Minute, passed: 72, pending: []string{"a", "b", "c", "d", "e"},
			fact: "CI re-running on latest v6, longer than usual (72 of 77 checks done)", why: []string{"52 min ago", "longer than the 25 min", "Still running: a, b, c and 2 more."}},
		{name: "no run times known", running: 52 * time.Minute, passed: 41,
			fact: "CI re-running on latest v6 (41 of 77 checks done)", why: []string{"52 min ago"}, never: "usual"},
		{name: "a finished red check counts as done", running: time.Minute, passed: 40, failed: 1,
			fact: "CI re-running on latest v6 (41 of 77 checks done)"},
		{name: "every check is done", running: 20 * time.Minute, usual: 25 * time.Minute, passed: 77,
			fact: "CI done on latest v6", why: []string{"next pass"}},
		{name: "every check is done and one is red", running: 20 * time.Minute, passed: 76, failed: 1,
			fact: "CI done on latest v6", why: []string{"1 of them failed"}, never: "merges it"},
		{name: "the update is on its way", notYet: true, passed: 77,
			fact: "getting the latest v6", why: []string{"is merging the latest v6"}},
	} {
		it := consistencyPR(80, "running", reviewStateApproved)
		it.BaseRef = "v6"
		it.Preparation = &StageTrackerPreparation{Role: preparationRoleOwner, State: preparationStateCurrent, Refreshing: !tc.notYet, running: tc.running, usual: tc.usual}
		fact, why := stageTrackerRerunWords(it, StageTrackerActivity{ChecksPassed: tc.passed, ChecksFailed: tc.failed, ChecksTotal: 77, ChecksPending: tc.pending})
		if fact != tc.fact || !strings.Contains(fact, " latest ") {
			t.Errorf("%s: fact %q, want %q", tc.name, fact, tc.fact)
		}
		for _, want := range tc.why {
			if !strings.Contains(why, want) {
				t.Errorf("%s: hover %q does not say %q", tc.name, why, want)
			}
		}
		if tc.never != "" && strings.Contains(fact+why, tc.never) {
			t.Errorf("%s: %q / %q says %q", tc.name, fact, why, tc.never)
		}
	}
	if fact, _ := stageTrackerRerunWords(StageTrackerItem{BaseRef: "v6", Preparation: &StageTrackerPreparation{Refreshing: true}}, StageTrackerActivity{}); fact != "CI re-running on latest v6" {
		t.Errorf("no checks counted yet: %q", fact)
	}
}
